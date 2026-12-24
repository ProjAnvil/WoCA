// Package edgegw implements the edge access point (product design v1.5
// topology split): the control plane's only public component. It is stateless
// by construction (R7) — no database, no files, no registry copy, no
// secrets. Every machine-token check calls home to the service plane;
// config pulls forward to the config plane; client traffic (the bridge's
// SPA, /api/*, SSE) parks here until the target bridge's outbound tunnel
// picks it up and streams the answer back — scenario four: any-place web
// commanding a NAT-hidden bridge.

package edgegw

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/internal/platform/httpx"
	"github.com/projanvil/woca/internal/platform/machineid"
	"github.com/projanvil/woca/internal/webfx"
)

// BridgeCookie carries the selected target bridge (browser flow, v1.6
// entry ②: the direct-link form /edge/select?bridge=<id> sets it).
const BridgeCookie = "woca_edge_bridge"

// BridgeHeader routes one request to a target bridge (native clients,
// which hold no cookies by design).
const BridgeHeader = "X-Woca-Bridge"

// Tunnel cadences and bounds (vars so tests can tighten them).
var (
	pollWaitDefault = 25 * time.Second
	// parkPickupTimeout bounds how long a parked client waits for a
	// tunnel pickup before the edge reports the bridge offline.
	parkPickupTimeout = 30 * time.Second
	// firstByteTimeout bounds a picked-up request whose bridge died
	// before answering. Long streams are safe: only the wait until the
	// first response byte is bounded.
	firstByteTimeout = 120 * time.Second
)

const (
	pollWaitMax = 60 * time.Second
)

// clientBodyLimit bounds forwarded request bodies (base64 inflates
// ~4/3 on the poll payload); a var so tests can tighten it.
var clientBodyLimit = 48 << 20

// Config pins the two private-core planes the edge forwards to.
type Config struct {
	// ServiceURL is the service plane base (registry, heartbeats).
	ServiceURL string
	// ConfigURL is the config plane base (config pulls).
	ConfigURL string
	// ObsURL is the observability plane base — the trace bridge
	// (woca-collector) the /gw/obs/* machine channel forwards into.
	ObsURL string
}

// Edge is the stateless access point.
type Edge struct {
	cfg    Config
	log    zerolog.Logger
	client *http.Client

	// auth is the in-process validation cache (§2.5 R7: ≤60s,
	// non-authoritative, never persisted).
	auth authCache
	// nativeAuth caches the last core introspection per native DPoP
	// token; the proof itself is verified on every request.
	nativeAuth    nativeAuthCache
	nativeLimiter nativeActivateLimiter

	mu      sync.Mutex
	queues  map[string]*bridgeQueue
	parkedN atomic.Int64
}

// New builds the edge over its plane addresses.
func New(cfg Config, log zerolog.Logger) *Edge {
	return &Edge{
		cfg: cfg,
		log: log,
		client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				ForceAttemptHTTP2:   true,
				MaxIdleConns:        64,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		},
		queues: map[string]*bridgeQueue{},
		nativeLimiter: nativeActivateLimiter{
			window:  time.Minute,
			max:     10,
			buckets: map[string]int{},
		},
	}
}

// Handler builds the public listener surface on the shared webfx router.
func (e *Edge) Handler() http.Handler {
	r := webfx.New(webfx.Options{})
	r.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "woca-edge"})
	})
	// Bridge selection (pre-auth): the inventory and the cookie setter.
	r.HandleFunc("GET /api/edge/bridges", e.handleBridgeList)
	r.HandleFunc("GET /edge/select", e.handleSelect)
	// Machine channel: the bridge-facing /gw/* routes forward into the
	// private core — config pulls to the config plane, the registry
	// routes to the service plane. Explicitly enumerated: the
	// core-internal /gw/resolve and /gw/bridges are this edge's
	// call-home hooks and must never answer on the public listener
	// (entrygw's own contract), and /gw/enroll-status must not become an
	// anonymous token dispensary.
	for _, route := range []string{"/gw/enroll", "/gw/enroll-request", "/gw/enroll-status", "/gw/hello", "/gw/renew", "/gw/heartbeat"} {
		r.Handle(route, e.forward(e.cfg.ServiceURL))
	}
	// Identity forwarding (v1.8 §2.7): direct-connect bridges reach the
	// core's auth service through the machine channel — gated by the
	// same machine-token resolution as the tunnel surface. The public
	// listener must never expose the core's identity authority to
	// anonymous callers (login-guessing, blind logout DoS).
	r.Handle("/gw/auth/", e.authTunnel(func(w http.ResponseWriter, r *http.Request) {
		e.forward(e.cfg.ServiceURL).ServeHTTP(w, r)
	}))
	r.Handle("/gw/config", e.forward(e.cfg.ConfigURL))
	// Observability plane (machine channel): enrolled bridges push their
	// OTLP traces/metrics here (WOCA_OTEL_EXPORTER_OTLP_ENDPOINT=
	// <edge>/gw/obs; the token rides the standard Authorization Bearer
	// header via OTEL_EXPORTER_OTLP_HEADERS on the bridge side). The same
	// resolveToken call-home as every other bridge route — an enrolled
	// bridge identity is the only thing this public surface accepts. The
	// /gw/obs prefix is stripped before forwarding: the collector serves
	// the standard /v1/* OTLP paths.
	r.Handle("/gw/obs/", e.authTunnel(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/gw/obs")
		if r2.URL.Path == "" {
			r2.URL.Path = "/"
		}
		e.forward(e.cfg.ObsURL).ServeHTTP(w, r2)
	}))
	// The model catalog bridges pull on demand (§16) rides the same
	// machine channel into the config plane (subtree: list + verify).
	r.Handle("/gw/models", e.forward(e.cfg.ConfigURL))
	r.Handle("/gw/models/", e.forward(e.cfg.ConfigURL))
	// Everything else under /gw/ — including the core-internal resolve
	// and bridges — is not a public machine-channel route.
	r.HandleFunc("/gw/", func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "0004", "unknown gateway route")
	})
	r.HandleFunc("GET /tunnel/poll", e.authTunnel(e.handlePoll))
	r.HandleFunc("POST /tunnel/respond/{id}", e.authTunnel(e.handleRespond))
	// Client auth enforcement (v1.8 §2.2): login and logout are answered
	// AT the edge — the core validates and issues; the cookie is
	// edge-origin. Everything else /api/* is validated per request before
	// tunneling (see serveClient).
	r.HandleFunc("POST /api/auth/login", e.handleClientLogin)
	r.HandleFunc("POST /api/auth/logout", e.handleClientLogout)
	// Native-client credential surface (DPoP devices): activation proxies
	// to the core's machine channel, session reads and revocation verify
	// the RFC 9449 proof at this origin first.
	r.HandleFunc("POST /api/native/activate", e.handleNativeActivate)
	r.HandleFunc("GET /api/native/session", e.handleNativeSession)
	r.HandleFunc("DELETE /api/native/session", e.handleNativeLogout)
	// Everything else is client traffic routed to the selected bridge.
	r.HandleFunc("/", e.serveClient)
	return r.Handler()
}

// forward proxies a machine-channel route into one core plane. Flushing
// stays live so the blocking config query (§2.3 long poll) passes
// through unbuffered.
func (e *Edge) forward(target string) http.Handler {
	if target == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeErr(w, http.StatusInternalServerError, "0500", "edge misconfigured")
		})
	}
	base, err := url.Parse(target)
	if err != nil {
		e.log.Error().Str("target", target).Msg("edge: bad plane URL")
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeErr(w, http.StatusInternalServerError, "0500", "edge misconfigured")
		})
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(base)
			pr.Out.Host = base.Host
		},
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			e.log.Warn().Err(err).Str("plane", target).Msg("edge: plane unreachable")
			writeErr(w, http.StatusBadGateway, "0502", "core plane unreachable")
		},
	}
	return proxy
}

// authTunnel wraps a tunnel endpoint with the machine-token check —
// resolved at the service plane, every call (R7: no local registry copy).
func (e *Edge) authTunnel(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			writeErr(w, http.StatusUnauthorized, "0001", "unauthorized")
			return
		}
		bridgeID, err := e.resolveToken(r.Context(), token)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "0001", "unauthorized")
			return
		}
		next(w, r.WithContext(withBridgeID(r.Context(), bridgeID)))
	}
}

// resolveToken calls the service plane with the token hash (hashes only —
// no token material crosses the private network).
func (e *Edge) resolveToken(ctx context.Context, token string) (string, error) {
	if e.cfg.ServiceURL == "" {
		return "", errors.New("edge: no service plane configured")
	}
	body, _ := json.Marshal(map[string]string{"token_hash": machineid.HashToken(token)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.cfg.ServiceURL+"/gw/resolve", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("edge: resolve: service plane returned %d", resp.StatusCode)
	}
	var out struct {
		BridgeID string `json:"bridge_id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil || out.BridgeID == "" {
		return "", errors.New("edge: resolve: bad answer")
	}
	return out.BridgeID, nil
}

// Run sweeps stale parking entries so nothing accumulates.
func (e *Edge) Run(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.sweep()
		}
	}
}

func (e *Edge) sweep() {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, q := range e.queues {
		q.mu.Lock()
		for pid, pr := range q.parked {
			age := now.Sub(pr.started)
			if !pr.wasPicked() {
				// Never picked: serveClient's own pickup timeout owns
				// the answer; this is map hygiene only.
				if age > parkPickupTimeout {
					delete(q.parked, pid)
				}
				continue
			}
			// Picked: the entry must survive until the respond claims it
			// or serveClient's first-byte timeout resolves the client —
			// a slow-TTFB bridge (long LLM thinking before the first
			// byte) is exactly the case the pickup sweep used to murder.
			// Beyond that window the handler is long gone; hygiene only.
			if age > firstByteTimeout+10*time.Second {
				delete(q.parked, pid)
			}
		}
		if len(q.parked) == 0 && now.Sub(q.lastPoll) > 4*time.Minute {
			delete(e.queues, id)
		}
		q.mu.Unlock()
	}
}

func bridgeIDFromCtx(ctx context.Context) string {
	id, _ := ctx.Value(bridgeIDKey{}).(string)
	return id
}

type bridgeIDKey struct{}

func withBridgeID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, bridgeIDKey{}, id)
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// tunnelableHeaders additionally strips the X-Woca-* signalling family:
// those headers are edge vocabulary (routing, native request ids) and are
// consumed here — a client must not be able to forge internal signalling
// at the bridge.
func tunnelableHeaders(h http.Header) map[string][]string {
	out := map[string][]string{}
	for k, vs := range h {
		if isHopHeader(k) || strings.HasPrefix(k, "X-Woca-") {
			continue
		}
		out[k] = vs
	}
	return out
}

func isHopHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "proxy-connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

// maxParked bounds the in-flight parking lot (unauthenticated memory DoS
// surface): beyond it the edge sheds load with 503 instead of buffering.
const maxParked = 512

func parseWait(v string) time.Duration {
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Second {
		return 0
	}
	if d > pollWaitMax {
		return pollWaitMax
	}
	return d
}

func requestID() string {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return fmt.Sprintf("rq_%x", time.Now().UnixNano())
	}
	return "rq_" + hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	httpx.WriteJSON(w, code, v)
}

// writeErr emits the standard S-E error envelope (api-standard.md §1).
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	httpx.WriteCoded(w, httpx.CodedError{Status: status, Segment: httpx.SegEdge, Code: code, Message: msg})
}
