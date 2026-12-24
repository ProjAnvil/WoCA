// edgepages.go is the edge's human-facing surface: the bridge selection
// page and the browser client handler that resolves a session to a
// servable bridge before the tunnel round-trip begins.
package edgegw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/projanvil/woca/internal/ee/entrygw"
)

// handleBridgeList serves the pre-auth bridge inventory (selection UI).
// Only servable bridges are listed: a row the user cannot successfully
// pick (offline zombies, local-trust bridges without a tunnel) is noise
// that dead-ends the picker.
func (e *Edge) handleBridgeList(w http.ResponseWriter, r *http.Request) {
	bridges, err := e.coreBridges(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "0502", "core plane unreachable")
		return
	}
	writeJSON(w, http.StatusOK, servableBridges(bridges))
}

// servableBridges keeps the bridges a client can actually be routed to:
// live, and not local-trust (a closed tunnel parks every request into a
// 30s dead end — R1). Tunnel capability is explicit in the heartbeat;
// unknown (never reported) stays servable for pre-upgrade bridges.
func servableBridges(bridges []entrygw.BridgeInfo) []entrygw.BridgeInfo {
	out := make([]entrygw.BridgeInfo, 0, len(bridges))
	for _, b := range bridges {
		if !b.Live || (b.Tunnel != nil && !*b.Tunnel) {
			continue
		}
		out = append(out, b)
	}
	return out
}

// coreBridges fetches the registration inventory from the service plane —
// the stateless way: ask home, never cache a copy (R7).
func (e *Edge) coreBridges(ctx context.Context) ([]entrygw.BridgeInfo, error) {
	if e.cfg.ServiceURL == "" {
		return nil, errors.New("edge: no service plane configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.cfg.ServiceURL+"/gw/bridges", nil)
	if err != nil {
		return nil, err
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("edge: bridges: service plane returned %d", resp.StatusCode)
	}
	var bridges []entrygw.BridgeInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&bridges); err != nil {
		return nil, err
	}
	return bridges, nil
}

// handleSelect sets the target-bridge cookie (?bridge=<id>) and returns
// to the SPA root; without an id it renders the selection page.
func (e *Edge) handleSelect(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("bridge"))
	if id == "" {
		e.writeSelectionPage(w, r)
		return
	}
	// A local-trust bridge must not be selected: its tunnel is closed by
	// design and every client request would park into a 30s dead end.
	if bridges, err := e.coreBridges(r.Context()); err == nil {
		for _, b := range bridges {
			if b.BridgeID == id && b.Tunnel != nil && !*b.Tunnel {
				writeErr(w, http.StatusForbidden, "0003", "this bridge does not accept remote client traffic (local trust)")
				return
			}
		}
	}
	// Secure follows the connection unless the operator forces it on:
	// TLS terminates at a reverse proxy in the outsourced-edge shapes
	// (CF Tunnel / Tailscale Funnel, design §5.4), where r.TLS is nil.
	forceSecure := os.Getenv("WOCA_EDGE_SECURE_COOKIE") == "1"
	http.SetCookie(w, &http.Cookie{
		Name:     BridgeCookie,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || forceSecure,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// writeSelectionPage renders the minimal built-in bridge picker (no
// secrets, no assets — a stateless page that asks the service plane for
// the live list on every load). Only servable bridges are offered: an
// unpickable row (offline, local-trust) is a dead end, not a choice.
func (e *Edge) writeSelectionPage(w http.ResponseWriter, r *http.Request) {
	bridges, err := e.coreBridges(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "0502", "core plane unreachable")
		return
	}
	var rows strings.Builder
	for _, b := range servableBridges(bridges) {
		fmt.Fprintf(&rows,
			`<li><a href="/edge/select?bridge=%s"><code>%s</code> <span style="color:#2fbf71">● online</span></a></li>`,
			url.QueryEscape(b.BridgeID), b.BridgeID)
	}
	if rows.Len() == 0 {
		rows.WriteString(`<li style="color:#8b93a1">No bridge is currently online.</li>`)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><title>woca · Select bridge</title>
<style>body{font:14px/1.5 system-ui,sans-serif;background:#14161a;color:#e6e8ec;display:flex;justify-content:center;padding-top:12vh}
.card{background:#1b1e24;border:1px solid #2a2e37;border-radius:14px;padding:28px;width:min(420px,90vw)}
h1{font-size:18px;margin:0 0 6px}p{color:#9aa3b2;margin:0 0 18px;font-size:13px}
ul{list-style:none;margin:0;padding:0;display:flex;flex-direction:column;gap:8px}
a{color:#7fa5ff;text-decoration:none;display:flex;justify-content:space-between;padding:10px 12px;border:1px solid #2a2e37;border-radius:8px}
a:hover{border-color:#4f7cff}code{font-size:13px}</style></head><body><div class="card">
<h1>woca edge · Select target bridge</h1><p>Select the bridge to command, or open a direct link carrying the bridge id.</p><ul>%s</ul></div></body></html>`,
		rows.String())
}

// serveClient parks one client request for the selected bridge's tunnel.
func (e *Edge) serveClient(w http.ResponseWriter, r *http.Request) {
	bridgeID := e.targetBridge(w, r)
	if bridgeID == "" {
		return // selection page written or error already sent
	}
	// Auth enforcement (v1.8 §2.2): /api/* client traffic (other than
	// the intercepted login/logout above) validates against the core
	// before tunneling — the bridge never sees the credential, only the
	// assertion. Non-API paths (the SPA) tunnel anonymously; the bridge's
	// own R2 anonymous list applies there. Native DPoP clients carry a
	// per-request proof and validate on their own path.
	var actor *ActorAssertion
	if strings.HasPrefix(r.URL.Path, "/api/") {
		assert, err := e.validateClientAPI(r)
		if err != nil {
			switch {
			case errors.Is(err, errCoreAuthDown):
				writeErr(w, http.StatusServiceUnavailable, "0502", "private core unreachable")
			case errors.Is(err, errRevokedCredential):
				writeErr(w, http.StatusUnauthorized, "0002", "credential revoked")
			default:
				writeErr(w, http.StatusUnauthorized, "0001", "unauthorized")
			}
			return
		}
		actor = &assert
	}
	// Bound and capture the body before parking (it travels base64 in
	// the poll payload).
	var body []byte
	if r.Body != nil {
		b, err := io.ReadAll(io.LimitReader(r.Body, int64(clientBodyLimit)+1))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "0100", "bad request body")
			return
		}
		if len(b) > clientBodyLimit {
			writeErr(w, http.StatusRequestEntityTooLarge, "0100", "request too large for the tunnel")
			return
		}
		body = b
	}
	headers := tunnelableHeaders(r.Header)
	// Credentials stay at the edge — the bridge sees the assertion, never
	// the session token (§2.2); anonymous traffic forwards no edge-origin
	// cookies either. The DPoP proof is bound to this origin and dies
	// with the request.
	delete(headers, "Cookie")
	delete(headers, "Authorization")
	delete(headers, "DPoP")
	p := &parked{
		id:        requestID(),
		w:         w,
		method:    r.Method,
		path:      r.URL.Path,
		query:     r.URL.RawQuery,
		client:    r.RemoteAddr,
		headers:   headers,
		body:      body,
		actor:     actor,
		picked:    make(chan struct{}),
		firstByte: make(chan struct{}),
		done:      make(chan struct{}),
		started:   time.Now(),
	}
	if e.parkedN.Load() >= maxParked {
		writeErr(w, http.StatusServiceUnavailable, "0503", "edge busy")
		return
	}
	e.parkedN.Add(1)
	defer e.parkedN.Add(-1)
	q := e.queue(bridgeID)
	q.put(p)
	ctx := r.Context()
	select {
	case q.parking <- p:
	case <-time.After(parkPickupTimeout):
		if q.take(p.id) == p {
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "bridge offline (no tunnel pickup)"})
			return
		}
		waitDoneOrGrace(p)
		return
	case <-ctx.Done():
		if q.take(p.id) == p {
			return
		}
		// A respond claimed the request mid-flight: never return while
		// the relay may still hold the writer — net/http closes it on
		// handler return and the concurrent write is a data race.
		p.abandon.Store(true)
		waitDoneOrGrace(p)
		return
	}
	close(p.picked)
	p.pickState.Store(true)
	// Picked: the respond stream owns the writer now. Guard the window
	// until the first byte — a bridge that died right after pickup must
	// not hang the client.
	timer := time.NewTimer(firstByteTimeout)
	defer timer.Stop()
	select {
	case <-p.firstByte:
	case <-p.done:
		return
	case <-timer.C:
		if q.take(p.id) == p {
			p.abandon.Store(true)
			writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "bridge tunnel stalled"})
			return
		}
		p.abandon.Store(true)
		waitDoneOrGrace(p)
		return
	case <-ctx.Done():
		p.abandon.Store(true)
	}
	// First byte seen (or the client is gone): the handler must not
	// return until the relay finished — returning early hands the writer
	// back to net/http while the respond goroutine may still write.
	<-p.done
}

// targetBridge resolves the request's target: explicit header (native) or
// cookie (browser), else the single registered bridge, else the selection
// page. Empty return means the response is already written.
func (e *Edge) targetBridge(w http.ResponseWriter, r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get(BridgeHeader)); id != "" {
		return id
	}
	if c, err := r.Cookie(BridgeCookie); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	bridges, err := e.coreBridges(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "0502", "core plane unreachable")
		return ""
	}
	// Auto-route counts SERVABLE bridges only: stale registrations
	// (offline zombies from old container generations) cannot serve
	// traffic, and neither can a local-trust bridge whose tunnel is
	// closed — a single servable bridge goes straight through even when
	// the registry holds several rows. The selection page appears only
	// when two or more bridges could actually answer.
	live := servableBridges(bridges)
	switch len(live) {
	case 0:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no bridge online"})
		return ""
	case 1:
		return live[0].BridgeID
	default:
		e.writeSelectionPage(w, r)
		return ""
	}
}
