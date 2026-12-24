// gwsession.go is the gateway channel's runtime half: the config pull
// loop (Pull/PullWait), the heartbeat, config application, and the
// access-token renewal cycle. The client core and state live in
// gwclient.go; the core auth surface in gwauth.go.

package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	settingsstore "github.com/projanvil/woca/internal/settings/store"
)

// ConfigPayload is the config-plane pull response.
type ConfigPayload struct {
	Version  string            `json:"version"`
	Settings map[string]string `json:"settings"`
}

// Pull fetches the config payload (304 on unchanged version yields
// (nil, nil)); every failure keeps the local cache untouched (§3.2).
func (g *GatewayClient) Pull(ctx context.Context) (*ConfigPayload, error) {
	return g.pull(ctx, 0)
}

// PullWait is the blocking-query form of Pull (product design §2.3: the
// push channel is the long poll — a config change returns immediately, an
// unchanged config parks until the wait elapses and yields (nil, nil)).
func (g *GatewayClient) PullWait(ctx context.Context, wait time.Duration) (*ConfigPayload, error) {
	return g.pull(ctx, wait)
}

// pull is the one implementation behind Pull and PullWait: wait == 0 is
// the plain pull, a positive wait parks server-side until the config
// generation moves. The long-poll client outlives the wait window but
// keeps the pinned (or explicitly insecure) transport — TOFU must hold on
// the steady pull path, and self-signed development edges must answer long polls
// too.
func (g *GatewayClient) pull(ctx context.Context, wait time.Duration) (*ConfigPayload, error) {
	g.mu.Lock()
	token, version := g.access, g.lastVersion
	resumed := g.bridgeID != ""
	g.mu.Unlock()
	if token == "" {
		// Lazily resume a persisted identity once (Run does this eagerly;
		// direct pull callers get the same treatment).
		if !resumed {
			if err := g.resume(); err == nil {
				g.mu.Lock()
				token, version = g.access, g.lastVersion
				g.mu.Unlock()
			}
		}
		if token == "" {
			return nil, fmt.Errorf("bridge: gateway channel not enrolled")
		}
	}
	query := ""
	hc := g.hc
	if wait > 0 {
		query = "&wait=" + wait.String()
		hc = &http.Client{Timeout: wait + 15*time.Second, Transport: g.hc.Transport}
	}
	url := g.cfg.URL + "/gw/config?version=" + version + query
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hc.Do(req)
	if err != nil {
		g.markStale(err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		g.mu.Lock()
		g.lastPull = time.Now()
		g.stale = false
		g.mu.Unlock()
		return nil, nil
	case resp.StatusCode == http.StatusOK:
	default:
		err := fmt.Errorf("bridge: config pull: gateway returned %d", resp.StatusCode)
		g.markStale(err)
		return nil, err
	}
	var out ConfigPayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		// Never clear the cache on a parse failure: a bad payload only marks the
		// state STALE, and the previous configuration keeps applying.
		g.markStale(err)
		return nil, err
	}
	g.mu.Lock()
	g.lastPull = time.Now()
	g.lastVersion = out.Version
	g.stale = false
	g.mu.Unlock()
	return &out, nil
}

// Heartbeat ships one status beat to the service plane.
func (g *GatewayClient) Heartbeat(ctx context.Context, status json.RawMessage) error {
	g.mu.Lock()
	token := g.access
	g.mu.Unlock()
	if token == "" {
		return fmt.Errorf("bridge: gateway channel not enrolled")
	}
	body, _ := json.Marshal(status)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+"/gw/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.hc.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("bridge: heartbeat: gateway returned %d", resp.StatusCode)
	}
	return nil
}

// Run drives the channel until ctx ends: an initial blocking pull, then a
// steady loop of config pulls, heartbeats, and token renewal. The loop is
// failure-tolerant by design — gateway outages mark STALE and never stop
// the bridge.
func (g *GatewayClient) Run(ctx context.Context, st *settingsstore.Store) {
	lg := g.logger()
	if st != nil && g.Apply == nil {
		g.Apply = func(kv map[string]string) error { return applyManaged(st, kv) }
	}
	// Resume an enrolled state if present.
	if err := g.resume(); err != nil {
		lg.Warn().Err(err).Msg("bridge: gateway state resume failed")
	}
	if !g.enrolled() {
		if g.cfg.EnrollmentToken == "" {
			lg.Info().Msg("bridge: no gateway configured — running standalone")
			return
		}
		if err := g.Enroll(ctx, g.cfg.EnrollmentToken); err != nil {
			lg.Error().Err(err).Msg("bridge: gateway enrollment failed (run `woca-bridge gateway enroll` with a fresh token)")
			return
		}
		lg.Info().Str("bridge", g.id()).Msg("bridge: enrolled with the entry gateway")
	}
	if cfg, err := g.Pull(ctx); err != nil {
		lg.Warn().Err(err).Msg("bridge: initial config pull failed; running on cache")
	} else if cfg != nil {
		g.applyConfig(cfg)
	}
	// Beat once at boot: the registry's live window gates edge routing,
	// so a freshly enrolled bridge must not wait out the first interval
	// before web traffic can reach it.
	g.heartbeatOnce(ctx)
	tick := time.NewTicker(gwInterval)
	defer tick.Stop()
	for {
		// The config channel is a blocking query: park up to gwInterval
		// waiting for a version change; a push returns immediately. The
		// park comes first so a change right after boot lands instantly
		// instead of waiting out a whole interval.
		if cfg, err := g.PullWait(ctx, gwInterval); err != nil {
			lg.Warn().Err(err).Msg("bridge: config poll failed (cache stays authoritative)")
		} else if cfg != nil {
			g.applyConfig(cfg)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			g.renewIfNeeded(ctx)
			g.heartbeatOnce(ctx)
		}
	}
}

func (g *GatewayClient) renewIfNeeded(ctx context.Context) {
	g.mu.Lock()
	exp := g.accessExp
	g.mu.Unlock()
	if exp != 0 && time.Until(time.UnixMilli(exp)) < gwRenewMargin {
		lg := g.logger()
		if err := g.Renew(ctx); err != nil {
			lg.Warn().Err(err).Msg("bridge: token renewal failed")
		}
	}
}

func (g *GatewayClient) heartbeatOnce(ctx context.Context) {
	lg := g.logger()
	status := json.RawMessage(`{}`)
	if g.StatusFn != nil {
		if s := g.StatusFn(); len(s) > 0 {
			status = s
		}
	}
	if err := g.Heartbeat(ctx, status); err != nil {
		lg.Warn().Err(err).Msg("bridge: heartbeat failed")
	}
}

func (g *GatewayClient) applyConfig(cfg *ConfigPayload) {
	lg := g.logger()
	if g.Apply == nil {
		return
	}
	// §3.2 red line: an empty payload never clears the cache. A config
	// plane that legitimately manages nothing sends no new version at
	// all; an empty 200 is a fault shape (Claude Code #70181 lesson) —
	// keep the overlay and flag STALE instead.
	if len(cfg.Settings) == 0 {
		err := fmt.Errorf("bridge: config payload carried no settings (version %s)", cfg.Version)
		g.markStale(err)
		return
	}
	if err := g.Apply(cfg.Settings); err != nil {
		lg.Error().Err(err).Msg("bridge: applying managed config failed (dropping offending keys)")
		return
	}
	lg.Info().Str("version", cfg.Version).Msg("bridge: managed config applied")
}

// Renew exchanges the live access token for a fresh one.
func (g *GatewayClient) Renew(ctx context.Context) error {
	g.mu.Lock()
	token := g.access
	g.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.URL+"/gw/renew", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := g.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bridge: renew: gateway returned %d", resp.StatusCode)
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		AccessExpiry int64  `json:"access_expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out); err != nil {
		return err
	}
	g.mu.Lock()
	g.access = out.AccessToken
	g.accessExp = out.AccessExpiry
	g.mu.Unlock()
	return g.saveState()
}
