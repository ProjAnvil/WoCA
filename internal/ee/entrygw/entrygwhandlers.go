// entrygwhandlers.go mounts the entry-gateway's HTTP faces: the registry
// routes (enroll/request/approve/renew/heartbeat/bridges) and the config
// delivery route, behind the machine-token auth. The token store lives
// in entrygw.go.
package entrygw

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/projanvil/woca/internal/platform/httpx"
	"github.com/projanvil/woca/internal/platform/machineid"
)

// gwBase carries the shared machine-token authentication over the store.
type gwBase struct {
	reg   machineid.Registry
	store *Store
}

// RegistryHandler is the service-plane machine surface (product design
// v1.5 topology split): enrollment, renewal, heartbeats, plus the core-internal
// resolve/bridges routes the edge access point calls back over the private
// network (R7: the edge keeps no registry copy — every check comes home).
// Mounted on woca-scheduler's gateway listener.
type RegistryHandler struct{ gwBase }

// NewRegistryHandler builds the service-plane surface over its store.
func NewRegistryHandler(store *Store) *RegistryHandler {
	return &RegistryHandler{gwBase{reg: store, store: store}}
}

// RegisterRoutes mounts the registry /gw/* routes.
func (h *RegistryHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /gw/enroll", h.handleEnroll)
	mux.HandleFunc("POST /gw/enroll-request", h.handleEnrollRequest)
	mux.HandleFunc("GET /gw/enroll-status", h.handleEnrollStatus)
	// hello is the anonymous posture probe: bridges and operators check
	// the gateway's TLS expectations before enrolling.
	mux.HandleFunc("GET /gw/hello", h.handleHello)
	mux.HandleFunc("POST /gw/renew", h.auth(h.handleRenew))
	mux.HandleFunc("POST /gw/heartbeat", h.auth(h.handleHeartbeat))
	// Core-internal (edge → service plane): token-hash resolution and the
	// live bridge inventory for the edge's selection page. These ride the
	// private network only — never forwarded from the public listener.
	mux.HandleFunc("POST /gw/resolve", h.handleResolve)
	mux.HandleFunc("GET /gw/bridges", h.handleBridges)
}

// ConfigHandler is the config-plane machine surface: the /gw/config pull
// with its own access-token check (the config plane reads the shared
// registry tables — no cross-service call needed).
type ConfigHandler struct {
	gwBase
	cfg ConfigSource
	// Wake, when non-nil, is signaled on every config-plane write; the
	// blocking query selects on it instead of pure polling.
	Wake func() <-chan struct{}
}

// NewConfigHandler builds the config-plane pull surface. Wake, when set,
// returns a channel signaled on every config write — the blocking query
// then returns immediately instead of polling; a 400ms tick stays as the
// safety net so an unset Wake (or a missed signal) never stalls bridges.
func NewConfigHandler(store *Store, cfg ConfigSource) *ConfigHandler {
	return &ConfigHandler{gwBase: gwBase{reg: store, store: store}, cfg: cfg}
}

// RegisterRoutes mounts the config-plane /gw/* routes.
func (h *ConfigHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /gw/config", h.auth(h.handleConfig))
}

// RouteAuth wraps a config-plane /gw route with the machine access-token
// check — for routes the config plane owns beyond the config pull (each
// still resolves the caller's bridge identity against the shared
// registry).
func (h *ConfigHandler) RouteAuth(next http.HandlerFunc) http.HandlerFunc {
	return h.auth(next)
}

// handleResolve maps a hashed access token to its bridge id — the
// stateless edge's authentication callback (R7). Hashes only: no token
// material ever crosses this route.
func (h *RegistryHandler) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TokenHash string `json:"token_hash"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil ||
		len(req.TokenHash) != 64 {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	bridgeID, err := h.reg.ResolveAccess(r.Context(), req.TokenHash)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusNotFound, Segment: httpx.SegGateway, Code: "0004", Message: "unknown"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"bridge_id": bridgeID})
}

// handleBridges lists the registered, unrevoked bridges with heartbeat
// freshness — the edge's target-selection inventory and the console's
// registration view.
func (h *RegistryHandler) handleBridges(w http.ResponseWriter, r *http.Request) {
	bridges, err := h.store.ListBridges(r.Context())
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, bridges)
}

type enrollRequest struct {
	EnrollmentToken string `json:"enrollment_token"`
	PublicKey       []byte `json:"public_key"`
}

// handleEnroll consumes a one-time enrollment token and registers the
// machine's public key (the only anonymous /gw route).
func (h *RegistryHandler) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req enrollRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil ||
		!machineid.ValidEnrollment(req.EnrollmentToken) || len(req.PublicKey) == 0 || len(req.PublicKey) > 512 {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	if _, err := machineid.ParsePublicKeyPEM(req.PublicKey); err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	bridgeID, err := h.reg.ConsumeEnrollment(r.Context(), machineid.HashToken(req.EnrollmentToken), req.PublicKey, EnrollmentTTL)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusUnauthorized, Segment: httpx.SegGateway, Code: "0001", Message: "enrollment rejected"})
		return
	}
	token, exp, err := h.reg.IssueAccess(r.Context(), bridgeID, AccessTTL)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	h.store.AuditEvent(r.Context(), "bridge.enrolled", bridgeID, r.RemoteAddr)
	writeJSON(w, http.StatusOK, map[string]any{
		"bridge_id": bridgeID, "access_token": token, "access_expires_at": exp,
	})
}

// handleHello reports the gateway's connection posture (anonymous): the
// service identity plus whether certificate-less bridge connections are
// allowed (development mode).
func (h *RegistryHandler) handleHello(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service":        "woca-entrygw",
		"allow_insecure": h.store.AllowInsecure(context.Background()),
	})
}

// handleEnrollRequest is the worker-led flow: register the machine key,
// print the fingerprint, wait for the console approval.
func (h *RegistryHandler) handleEnrollRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PublicKey []byte `json:"public_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil ||
		len(req.PublicKey) == 0 || len(req.PublicKey) > 512 {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	if _, err := machineid.ParsePublicKeyPEM(req.PublicKey); err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	fp, err := h.store.SubmitEnrollmentRequest(r.Context(), req.PublicKey)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"fingerprint": fp})
}

// handleEnrollStatus polls for the console approval (202 until approved).
func (h *RegistryHandler) handleEnrollStatus(w http.ResponseWriter, r *http.Request) {
	token, ok, err := h.store.PollApproval(r.Context(), r.URL.Query().Get("fingerprint"))
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	if !ok {
		writeGW(w, http.StatusAccepted, "pending approval")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"enrollment_token": token})
}

func (h *RegistryHandler) handleRenew(w http.ResponseWriter, r *http.Request) {
	token, exp, err := h.reg.RenewAccess(r.Context(), machineid.HashToken(bearer(r)), AccessTTL)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusUnauthorized, Segment: httpx.SegGateway, Code: "0001", Message: "unauthorized"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"access_token": token, "access_expires_at": exp})
}

// handleConfig serves the config-plane payload; If-None-Match style
// versioning: an unchanged version yields 304 with an empty body (the
// bridge must never treat that as "clear the cache" — §3.2). A ?wait=
// duration turns the request into a blocking query (Syncthing/Consul
// style, product design §2.3): the response parks until the version
// moves or the wait elapses, so a push becomes "the next poll returns
// immediately".
func (h *ConfigHandler) handleConfig(w http.ResponseWriter, r *http.Request) {
	bridgeID := bridgeIDFromCtx(r.Context())
	known := r.URL.Query().Get("version")
	wait := parseWait(r.URL.Query().Get("wait"))

	version, settings, err := h.cfg(r.Context(), bridgeID)
	if err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	if known != "" && known == version {
		if wait == 0 {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		deadline := time.Now().Add(wait)
		for known == version {
			if r.Context().Err() != nil {
				return
			}
			if time.Now().After(deadline) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if h.Wake != nil {
				select {
				case <-h.Wake():
				case <-time.After(400 * time.Millisecond):
					// Safety net: a missed signal must not stall the
					// bridge's pull loop.
				case <-r.Context().Done():
					return
				}
			} else {
				select {
				case <-time.After(400 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			if version, settings, err = h.cfg(r.Context(), bridgeID); err != nil {
				httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "settings": settings})
}

// parseWait bounds the blocking-query duration (max 60s, min 1s).
func parseWait(v string) time.Duration {
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Second {
		return 0
	}
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	return d
}

func (h *RegistryHandler) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	body := json.RawMessage{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&body); err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusBadRequest, Segment: httpx.SegGateway, Code: "0100", Message: "invalid request"})
		return
	}
	if err := h.store.Heartbeat(r.Context(), bridgeIDFromCtx(r.Context()), body); err != nil {
		httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusInternalServerError, Segment: httpx.SegGateway, Code: "0500", Message: "unavailable"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// auth wraps a /gw route with the machine access-token check.
func (h *gwBase) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusUnauthorized, Segment: httpx.SegGateway, Code: "0001", Message: "unauthorized"})
			return
		}
		bridgeID, err := h.reg.ResolveAccess(r.Context(), machineid.HashToken(token))
		if err != nil {
			httpx.WriteCoded(w, httpx.CodedError{Status: http.StatusUnauthorized, Segment: httpx.SegGateway, Code: "0001", Message: "unauthorized"})
			return
		}
		next(w, r.WithContext(withBridgeID(r.Context(), bridgeID)))
	}
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
