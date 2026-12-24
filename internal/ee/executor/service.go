// service.go is the sandbox HTTP service: the contract's create/destroy,
// exec/start/output/input/kill, and file endpoints (read/stat/write/mkdir/
// glob/grep) routed through Backend behind auth and lookup middleware.

package executor

// The executor's contract v2 sandbox HTTP service (internal/platform/
// executor/CONTRACT.md): all 15 endpoints plus one internal ops endpoint,
// served entirely through the narrow Backend interface, so the same service
// runs over the FakeBackend in tests and over the docker backend in
// production. Workspace-routed sandboxes hold their workspace's DirLock
// from create to destroy; the workspace directory itself is bind-mounted
// into the container at create (spec §5.3) — there is no upload or sync
// step, and the manual archive import is the only direct write onto the
// volume.
//
// File-surface endpoints are built from the generic Backend's path-mapping
// primitives: read/stat/glob/grep stream a CopyOut tar, write/mkdir pack a
// one-entry CopyIn tar. This keeps every container-side path resolution
// inside the Backend (no host-path assumptions in the service). Exec argv
// is passed through verbatim — commands run inside the container and see
// container paths.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/projanvil/woca/engine/logging"
	nacosrt "github.com/projanvil/woca/internal/ee/nacosrt"
)

// Label keys carried by sandbox containers (design §10.3). Create passes the
// Labels hook's map through verbatim — the shape (which of these keys, with
// what values) is the caller's; /internal/sandboxes filters with them.
const (
	// LabelSandbox marks a container as a woca sandbox ("1"); the GC and
	// the internal listing filter on it.
	LabelSandbox = "woca.sandbox"
	// LabelExecutor is the stable executor identity that created the
	// container ("executor-<host>"): the labeled GC (gc.go) collects this
	// executor's leftovers with it, and only this executor's (a shared
	// daemon's other executors are never touched).
	LabelExecutor = "woca.executor"
	// LabelRun is the owning run's id, when known.
	LabelRun = "woca.run"
	// LabelWorkspace is the workspace the sandbox is routed under.
	LabelWorkspace = "woca.workspace"
)

// ServiceConfig configures the contract v2 sandbox service.
type ServiceConfig struct {
	// Backend provisions and lists sandbox containers (required).
	Backend Backend
	// Store owns the host-side workspace directories; workspace-routed
	// sandboxes bind-mount their directory out of it, and the store's cap
	// bounds the manual archive import. Nil rejects workspace routing
	// explicitly.
	Store *WorkspaceStore
	// MaxConcurrent caps concurrent live sandboxes; 0 means unlimited. A
	// create past the cap answers 503 (design §3.3 rule 4).
	MaxConcurrent int
	// MaxFileBytes caps how many bytes of any single file the
	// file-surface endpoints (read/grep/stat) may pull through CopyOut;
	// a larger file answers 413 naming the file and the cap. Zero or
	// negative defaults to 8 MiB — the same bound as the session output
	// buffer. Glob and archive downloads stream headers/bytes through
	// without buffering, so they are not subject to the per-file cap.
	MaxFileBytes int64
	// Logger receives lifecycle and error logs. The zero value disables
	// logging.
	Logger zerolog.Logger
	// Hardening selects the security posture containers are created with.
	Hardening Hardening
	// Options supplies the live backend execution parameters (image,
	// runtime, network — nacosrt BackendOptions) per create; nil means
	// "no options" and leaves the fields to the backend's judgment.
	Options func() nacosrt.BackendOptions
	// Labels returns the container labels for a sandbox created under the
	// given workspace id (empty when the sandbox is not workspace-routed —
	// the run id, when one exists, is the caller's concern and rides the
	// workspace identity, not this hook). The service passes the map
	// through into CreateSpec.Labels.
	Labels func(workspaceID string) map[string]string
	// ActiveRuns is a passive hook reporting the executor-side run count
	// for the ack heartbeat's Load figure (design §10.1); a nil hook means
	// the heartbeat reports 0. It is deliberately NOT consulted for
	// admission: it counts runs, while MaxConcurrent caps sandboxes — a
	// healthy executor with MaxConcurrent live runs and zero sandboxes
	// must still accept creates.
	ActiveRuns func() int
	// APIKey enables bearer authentication on every endpoint (contract
	// §1) when non-empty. Empty means explicitly unauthenticated — a WARN
	// is logged at startup — on the stated boundary that the executor
	// trusts its fronting network (design §9.2: the key is defense in
	// depth, not the perimeter).
	APIKey string
}

// Service is the executor sandbox service: the 15 contract endpoints plus
// GET /internal/sandboxes, over one Backend.
type Service struct {
	cfg ServiceConfig
	log zerolog.Logger

	mu        sync.Mutex
	sandboxes map[string]*sandbox
	// creating counts creates between Backend.Create and the registry
	// insert (see handleCreate): the labeled GC defers its container
	// sweep while one is in flight, so a mid-provision sandbox is never
	// collected as a leftover.
	creating atomic.Int32

	handler   http.Handler
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// NewService builds the sandbox service, starts the idle-session reaper,
// and returns it as an http.Handler. The concrete *Service also exposes
// ActiveRuns and Close for the executor entrypoint.
func NewService(cfg ServiceConfig) http.Handler {
	// zerolog's zero value is a valid no-op logger; stamped lines attribute
	// to the executor component.
	log := logging.Component(cfg.Logger, "executor")
	if cfg.APIKey == "" {
		log.Warn().Msg("sandbox service authentication is disabled (empty API key); relying on network isolation")
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = 8 << 20
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		cfg:       cfg,
		log:       log,
		sandboxes: map[string]*sandbox{},
		ctx:       ctx,
		cancel:    cancel,
	}
	s.handler = s.withAuth(s.routes())
	s.wg.Add(1)
	go s.reapSessions()
	return s
}

var _ http.Handler = (*Service)(nil)

// ServeHTTP implements http.Handler.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// ActiveRuns reports the number of live sandboxes in the registry — the
// admission counter for MaxConcurrent, and the figure an executor may
// report as its ack Load when it has no separate run count.
func (s *Service) ActiveRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sandboxes)
}

// ActiveSandboxes snapshots the live registry for the labeled GC
// (gc.go): the ids of every sandbox this service owns, and whether a
// create is currently in flight (the GC defers its whole container
// sweep while one is, so a sandbox between Backend.Create and its
// registry insert is never collected as a leftover).
func (s *Service) ActiveSandboxes() (live map[string]struct{}, creating bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	live = make(map[string]struct{}, len(s.sandboxes))
	for id := range s.sandboxes {
		live[id] = struct{}{}
	}
	return live, s.creating.Load() > 0
}

// Close stops the reaper and every session pump, force-removes every
// container, and releases every workspace lock. Idempotent; returns the
// first teardown error encountered (containers gone are fine, containers
// that refuse removal are not — the labeled GC catches those later).
func (s *Service) Close() error {
	var firstErr error
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
		s.mu.Lock()
		live := make([]*sandbox, 0, len(s.sandboxes))
		for _, sbx := range s.sandboxes {
			live = append(live, sbx)
		}
		s.sandboxes = map[string]*sandbox{}
		s.mu.Unlock()
		for _, sbx := range live {
			if err := sbx.destroy(context.Background(), s.log); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

// --- routing and plumbing ----------------------------------------------------

func (s *Service) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sandbox/create", s.handleCreate)
	mux.HandleFunc("POST /sandbox/{id}/exec", s.withSandbox(s.handleExec))
	mux.HandleFunc("POST /sandbox/{id}/start", s.withSandbox(s.handleStart))
	mux.HandleFunc("GET /sandbox/{id}/sessions/{sid}/output", s.withSession(s.handleOutput))
	mux.HandleFunc("POST /sandbox/{id}/sessions/{sid}/input", s.withSession(s.handleInput))
	mux.HandleFunc("POST /sandbox/{id}/sessions/{sid}/kill", s.withSession(s.handleKill))
	mux.HandleFunc("GET /sandbox/{id}/read", s.withSandbox(s.handleRead))
	mux.HandleFunc("POST /sandbox/{id}/write", s.withSandbox(s.handleWrite))
	mux.HandleFunc("GET /sandbox/{id}/stat", s.withSandbox(s.handleStat))
	mux.HandleFunc("POST /sandbox/{id}/mkdir", s.withSandbox(s.handleMkdir))
	mux.HandleFunc("POST /sandbox/{id}/glob", s.withSandbox(s.handleGlob))
	mux.HandleFunc("POST /sandbox/{id}/grep", s.withSandbox(s.handleGrep))
	mux.HandleFunc("PUT /sandbox/{id}/archive", s.withSandbox(s.handlePutArchive))
	mux.HandleFunc("GET /sandbox/{id}/archive", s.withSandbox(s.handleGetArchive))
	mux.HandleFunc("DELETE /sandbox/{id}", s.handleDestroy) // idempotent 2xx per §3.15
	mux.HandleFunc("GET /internal/sandboxes", s.handleInternalSandboxes)
	return mux
}

// withAuth enforces the bearer token on every endpoint when configured.
func (s *Service) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := s.cfg.APIKey; key != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(key)) != 1 {
				writeErr(w, http.StatusUnauthorized, "invalid or missing bearer token")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type sandboxHandler func(sbx *sandbox, w http.ResponseWriter, r *http.Request)

func (s *Service) withSandbox(h sandboxHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sbx := s.lookup(r.PathValue("id"))
		if sbx == nil {
			writeErr(w, http.StatusNotFound, "unknown sandbox "+r.PathValue("id"))
			return
		}
		h(sbx, w, r)
	}
}

type sessionHandler func(sbx *sandbox, ses *procSession, w http.ResponseWriter, r *http.Request)

func (s *Service) withSession(h sessionHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sbx := s.lookup(r.PathValue("id"))
		if sbx == nil {
			writeErr(w, http.StatusNotFound, "unknown sandbox "+r.PathValue("id"))
			return
		}
		ses := sbx.session(r.PathValue("sid"))
		if ses == nil {
			writeErr(w, http.StatusNotFound, "unknown session "+r.PathValue("sid"))
			return
		}
		h(sbx, ses, w, r)
	}
}

func (s *Service) lookup(id string) *sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sandboxes[id]
}

// isRemovedErr reports whether err is (wraps) the backend's "already
// removed" sentinel.
func isRemovedErr(err error) bool { return errors.Is(err, ErrRemoved) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// decodeBody decodes the request body into v; an empty body passes with all
// defaults (contract endpoints tolerate advisory bodies), malformed JSON is
// a 400.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request body: "+err.Error())
		return false
	}
	return true
}

// absolutePath validates a container-side path: present and absolute
// (contract §3.8: "absolute path inside the sandbox").
func absolutePath(w http.ResponseWriter, p string) bool {
	if p == "" || !strings.HasPrefix(p, "/") {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("path %q must be an absolute container path", p))
		return false
	}
	return true
}

// envPairs converts the contract's env object into sorted "K=V" entries.
func envPairs(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, k+"="+m[k])
	}
	return out
}

// --- lifecycle -----------------------------------------------------------------

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace string `json:"workspace"`
		Cwd       string `json:"cwd"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	workspace := body.Workspace
	if workspace == "" {
		// §1: when routed, the workspace identity also rides the header.
		workspace = r.Header.Get("X-Woca-Workspace")
	}
	if workspace != "" && !ValidWorkspaceID(workspace) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid workspace id %q", workspace))
		return
	}

	// Admission (§3.3 rule 4): this service's live sandboxes against the
	// configured cap. The cfg.ActiveRuns hook is a different unit (runs
	// for the ack heartbeat) and never gates this check.
	if s.cfg.MaxConcurrent > 0 && s.ActiveRuns() >= s.cfg.MaxConcurrent {
		writeErr(w, http.StatusServiceUnavailable, "sandbox service at capacity")
		return
	}

	// The workspace lock is taken before anything is created and held
	// until destroy (design §4): two sandboxes may never share a host
	// workspace. Busy is 503 — the workspace is not wedged, just taken.
	var lock *DirLock
	var workspaceDir string
	if workspace != "" {
		if s.cfg.Store == nil {
			writeErr(w, http.StatusInternalServerError, "workspace routing requires a workspace store")
			return
		}
		dir, err := s.cfg.Store.Dir(workspace)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		lock, err = LockDir(dir)
		if err != nil {
			if errors.Is(err, ErrWorkspaceBusy) {
				writeErr(w, http.StatusServiceUnavailable, "workspace "+workspace+" is busy (another sandbox holds it)")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		workspaceDir = dir
	}

	spec := CreateSpec{Hardening: s.cfg.Hardening}
	if s.cfg.Options != nil {
		opts := s.cfg.Options()
		if err := opts.Normalize(); err != nil {
			_ = lock.Close()
			writeErr(w, http.StatusInternalServerError, "backend options: "+err.Error())
			return
		}
		spec.Image, spec.Runtime, spec.Network = opts.Image, opts.Runtime, opts.Network
	}
	if s.cfg.Labels != nil {
		spec.Labels = s.cfg.Labels(workspace)
	}
	spec.WorkDir = body.Cwd
	if spec.WorkDir == "" {
		spec.WorkDir = sandboxWorkspacePath
	}
	// The mount (spec §5.3): the workspace directory rides the spec, and
	// the backend bind-mounts it onto /workspace — the sandbox works on
	// the volume in place, there is nothing to upload.
	spec.WorkspaceDir = workspaceDir

	// In-flight marker for the labeled GC: the container exists in the
	// daemon before its registry entry does, so while this request runs
	// ActiveSandboxes reports creating=true and the GC defers its sweep.
	s.creating.Add(1)
	defer s.creating.Add(-1)

	c, err := s.cfg.Backend.Create(r.Context(), spec)
	if err != nil {
		_ = lock.Close()
		writeErr(w, http.StatusInternalServerError, "create container: "+err.Error())
		return
	}

	sbx := &sandbox{id: c.ID(), container: c, workspace: workspace, lock: lock}
	s.mu.Lock()
	s.sandboxes[sbx.id] = sbx
	s.mu.Unlock()
	s.log.Info().Str("sandbox", sbx.id).Str("workspace", workspace).Msg("sandbox created")
	writeJSON(w, http.StatusOK, map[string]string{"sandbox_id": sbx.id})
}

func (s *Service) handleDestroy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	sbx := s.sandboxes[id]
	delete(s.sandboxes, id)
	s.mu.Unlock()
	if sbx == nil {
		w.WriteHeader(http.StatusNoContent) // idempotent per §3.15
		return
	}
	if err := sbx.destroy(r.Context(), s.log); err != nil {
		s.log.Error().Err(err).Str("sandbox", id).Msg("sandbox destroy failed")
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info().Str("sandbox", id).Msg("sandbox destroyed")
	w.WriteHeader(http.StatusNoContent)
}

// --- process surface --------------------------------------------------------------

// --- file surface -------------------------------------------------------------------

// --- archive surface ------------------------------------------------------------------

// --- internal ops endpoint ---------------------------------------------------------------

// handleInternalSandboxes serves GET /internal/sandboxes?run=<id>&workspace=<id>:
// the executor's ops surface (not part of contract v2) listing live sandbox
// containers by label — the demo's "no leftover containers" assertion and
// the labeled GC's discovery both build on it (design §10.3, §11.2).
func (s *Service) handleInternalSandboxes(w http.ResponseWriter, r *http.Request) {
	filter := map[string]string{LabelSandbox: "1"}
	if v := r.URL.Query().Get("run"); v != "" {
		filter[LabelRun] = v
	}
	if v := r.URL.Query().Get("workspace"); v != "" {
		filter[LabelWorkspace] = v
	}
	containers, err := s.cfg.Backend.List(r.Context(), filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "list sandboxes: "+err.Error())
		return
	}
	type entry struct {
		ID      string            `json:"id"`
		Running bool              `json:"running"`
		Labels  map[string]string `json:"labels"`
	}
	out := struct {
		Sandboxes []entry `json:"sandboxes"`
	}{Sandboxes: make([]entry, 0, len(containers))}
	for _, c := range containers {
		st, err := c.State(r.Context())
		if err != nil {
			continue // a container that cannot be stated is being torn down
		}
		out.Sandboxes = append(out.Sandboxes, entry{ID: c.ID(), Running: st.Running, Labels: st.Labels})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- session reaper ------------------------------------------------------------------------

// reapSessions closes sessions nobody has touched for the idle TTL, so a
// client that leaks a session cannot keep its process alive forever
// (contract §5's server-side TTL safety net).
func (s *Service) reapSessions() {
	defer s.wg.Done()
	iv := sessionIdleTTL / 3
	if iv > time.Second {
		iv = time.Second
	}
	if iv < 20*time.Millisecond {
		iv = 20 * time.Millisecond
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			s.mu.Lock()
			live := make([]*sandbox, 0, len(s.sandboxes))
			for _, sbx := range s.sandboxes {
				live = append(live, sbx)
			}
			s.mu.Unlock()
			for _, sbx := range live {
				sbx.reapIdle(now, sessionIdleTTL)
			}
		}
	}
}
