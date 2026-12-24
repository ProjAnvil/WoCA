// scvidx.go is the idle SCV driver on the server: a 30s loop that indexes
// quiet workspaces with the scv binary, injects the documents into memory,
// and exposes the settings page's per-workspace status.

package server

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/projanvil/woca/engine/platform/tenancy"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/scvidx"
)

// scvIdleTick is the idle code-index driver's tick: same granularity
// class as the scheduled-tasks loop it sits beside.
const scvIdleTick = 30 * time.Second

// scvIdleDriver indexes quiet workspaces with SCV and injects the
// generated documents into the memory engine (design:
// docs/superpowers/specs/2026-12-14-idle-scv-code-index-design.md). One
// instance per deployment, started from ServeStarted next to the
// scheduled loop; every decision reads the live settings, so the switch
// takes effect without a restart.
type scvIdleDriver struct {
	srv *Server

	mu       sync.Mutex
	lastBusy map[string]time.Time  // workspace -> last time activity was seen
	running  map[string]bool       // single-flight guard per workspace
	lastRun  map[string]*scvRunSum // workspace -> last run summary
	binErrAt time.Time             // last "scv not found" warn (spam guard)
}

// scvRunSum is one workspace's last index-run outcome — the payload
// behind the settings page's read-only status block.
type scvRunSum struct {
	Workspace  string    `json:"workspace"`
	Project    string    `json:"project"`
	State      string    `json:"state"` // done | skipped | failed | running
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Docs       int       `json:"docs"`
	Forgotten  int       `json:"forgotten"`
	Stored     int       `json:"stored"`
	Error      string    `json:"error,omitempty"`
}

// startScvIdleLoop drives the idle code-indexer until ctx ends. Started
// from ServeStarted, once per deployment.
func (s *Server) startScvIdleLoop(ctx context.Context) {
	if s.settings == nil {
		return // tests and embedders without the settings API
	}
	d := &scvIdleDriver{
		srv:      s,
		lastBusy: map[string]time.Time{},
		running:  map[string]bool{},
		lastRun:  map[string]*scvRunSum{},
	}
	s.scvIdle = d
	go func() {
		ticker := time.NewTicker(scvIdleTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				d.tick(context.WithoutCancel(ctx))
			}
		}
	}()
}

// tick runs one idle pass: collect workspaces, stamp activity, fire the
// ones whose quiet window has elapsed.
func (d *scvIdleDriver) tick(ctx context.Context) {
	st := d.srv.settings.Load()
	if !st.ScvIdleIndex {
		d.mu.Lock()
		d.lastBusy = map[string]time.Time{}
		d.mu.Unlock()
		return
	}
	bin, binErr := scvidx.Locate(st.ScvBin)
	if binErr != nil {
		d.warnBinMissing(binErr)
		return
	}
	delay := time.Duration(st.ScvIdleDelay) * time.Minute
	awaiting := map[string]bool{}
	if d.srv.state != nil {
		for sid, st := range d.srv.state.Snapshot(ctx) {
			if st.Status != "" {
				awaiting[sid] = true // the durable HITL marker ("awaiting")
			}
		}
	}

	for ws, sessions := range d.srv.scvIndexWorkspaces() {
		now := time.Now()
		d.mu.Lock()
		if d.running[ws] {
			d.mu.Unlock()
			continue
		}
		if d.workspaceBusy(ctx, sessions, awaiting) {
			d.lastBusy[ws] = now // activity seen: restart the quiet window
			d.mu.Unlock()
			continue
		}
		last, seen := d.lastBusy[ws]
		if !seen {
			// First sighting of a quiet workspace still owes a full
			// window before it may be indexed.
			d.lastBusy[ws] = now
			d.mu.Unlock()
			continue
		}
		if now.Sub(last) < delay {
			d.mu.Unlock()
			continue
		}
		d.running[ws] = true
		d.mu.Unlock()

		home := st.ScvHome
		if home == "" {
			home, _ = scvidx.DefaultScvHome()
		}
		d.mu.Lock()
		d.lastRun[ws] = &scvRunSum{
			Workspace: ws, Project: scvidx.Slug(ws),
			State: "running", StartedAt: now,
		}
		d.mu.Unlock()

		go d.runOne(ctx, ws, sessions, st, bin, home)
	}
}

// runOne executes one workspace's analysis and injection off the tick
// goroutine, then re-arms the quiet window.
func (d *scvIdleDriver) runOne(ctx context.Context, ws string, sessions []string, st settings.Settings, bin, home string) {
	defer func() {
		d.mu.Lock()
		d.running[ws] = false
		d.lastBusy[ws] = time.Now() // a finished run re-enters the quiet window
		d.mu.Unlock()
	}()

	provider, baseURL, model, key := d.srv.scvModelCreds(st)
	res := scvidx.Run(ctx, scvidx.RunInput{
		Workspace: ws, ScvHome: home, Bin: bin,
		Provider: provider, BaseURL: baseURL, Model: model, APIKey: key,
	})

	sum := &scvRunSum{
		Workspace: ws, Project: scvidx.Slug(ws),
		State: res.State, StartedAt: time.Now(), FinishedAt: time.Now(),
		Docs: len(res.Docs),
	}
	if res.Err != nil {
		sum.Error = res.Err.Error()
	}

	if eng := d.srv.memEngineLive(); eng != nil {
		inj, err := scvidx.Inject(d.injectCtx(sessions), eng, ws, res, sum.Project)
		if err != nil {
			d.srv.log.Warn().Err(err).Str("workspace", ws).Msg("scv idle index inject failed")
			if sum.Error == "" {
				sum.Error = err.Error()
			}
		}
		sum.Forgotten, sum.Stored = inj.Forgotten, inj.Stored
	}
	switch res.State {
	case scvidx.StateDone:
		d.srv.log.Info().Str("workspace", ws).Int("docs", len(res.Docs)).Int("stored", sum.Stored).
			Msg("scv idle index complete")
	case scvidx.StateSkipped:
		d.srv.log.Info().Str("workspace", ws).Msg("scv idle index skipped (unchanged)")
	default:
		d.srv.log.Warn().Str("workspace", ws).Err(res.Err).Msg("scv idle index failed")
	}

	d.mu.Lock()
	d.lastRun[ws] = sum
	d.mu.Unlock()
}

// injectCtx derives the injection context: the server lifecycle parent
// plus the workspace's tenant, restored from its most recent session's
// run rows — the same best-effort derivation the wake driver uses. A
// personal deployment stays tenantless (the embedded engine scopes by
// the plain workspace string).
func (d *scvIdleDriver) injectCtx(sessions []string) context.Context {
	if d.srv.ledger == nil || len(sessions) == 0 {
		return d.srv.rootCtx
	}
	tenant, err := d.srv.ledger.SessionTenant(d.srv.rootCtx, sessions[0])
	if err != nil || tenant == "" {
		return d.srv.rootCtx
	}
	return tenancy.NewContext(d.srv.rootCtx, tenancy.Context{TenantID: tenant})
}

// warnBinMissing logs the missing-binary problem at most once a minute;
// the alternative is the same warning every tick.
func (d *scvIdleDriver) warnBinMissing(err error) {
	d.mu.Lock()
	recent := time.Since(d.binErrAt) < time.Minute
	d.binErrAt = time.Now()
	d.mu.Unlock()
	if !recent {
		d.srv.log.Warn().Err(err).Msg("scv idle index enabled but the scv binary was not found")
	}
}

// scvIndexSnapshot returns the per-workspace last-run summaries for the
// settings payload, newest first.
func (d *scvIdleDriver) scvIndexSnapshot() []scvRunSum {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]scvRunSum, 0, len(d.lastRun))
	for _, sum := range d.lastRun {
		out = append(out, *sum)
	}
	slices.SortFunc(out, func(a, b scvRunSum) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return -c // newest first
		}
		return cmp.Compare(a.Workspace, b.Workspace)
	})
	return out
}

// scvModelCreds resolves the model the documents are generated with:
// the settings' provider/model plus the matching secret and base URL.
// An empty model means a structure-only run (graph, no documents).
func (s *Server) scvModelCreds(st settings.Settings) (provider, baseURL, model, key string) {
	if st.Model == "" {
		return "", "", "", ""
	}
	provider, model = st.Provider, st.Model
	secret := settings.SecretAnthropicAPIKey
	baseURL = st.AnthropicBaseURL
	if st.Provider != "anthropic" {
		secret = settings.SecretOpenAIAPIKey
		baseURL = st.OpenAIBaseURL
	}
	if s.settings != nil {
		key = s.settings.GetSecret(secret)
	}
	return provider, baseURL, model, key
}

// scvIndexWorkspaces groups the alive sessions' workspaces and adds the
// server workdir; the values are each workspace's session ids.
func (s *Server) scvIndexWorkspaces() map[string][]string {
	out := map[string][]string{}
	if s.workdir != "" {
		out[s.workdir] = nil
	}
	if s.sessions == nil {
		return out
	}
	list, err := s.sessions.list()
	if err != nil {
		s.log.Debug().Err(err).Msg("scv idle index: session listing failed")
		return out
	}
	for _, sum := range list {
		if sum.Workspace == "" || s.sessions.isDeleted(sum.ID) {
			continue
		}
		out[sum.Workspace] = append(out[sum.Workspace], sum.ID)
	}
	return out
}

// workspaceBusy reports whether any session of the workspace holds
// activity: the in-process admission gate (running or queued), a durable
// active run (cross-restart truth), or a durable run state such as the
// HITL "awaiting" marker.
func (d *scvIdleDriver) workspaceBusy(ctx context.Context, sessions []string, awaiting map[string]bool) bool {
	for _, sid := range sessions {
		if awaiting[sid] {
			return true
		}
		if d.srv.admission != nil && d.srv.admission.busy(sid) {
			return true
		}
		if d.srv.ledger != nil {
			if _, active, err := d.srv.ledger.ActiveRun(ctx, sid); err == nil && active {
				return true
			}
		}
	}
	return false
}
