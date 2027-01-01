// Package configsvc is the standalone settings management plane (design
// §16): a dedicated role that owns configuration read/write, validation,
// export/import, and its console SPA. Business roles (woca-scheduler,
// woca-worker) keep reading the shared settings tables directly — the
// config service is the sole management entry, deployed independently
// behind the gateway's admin port.
//
// Product design v1.8: this console is focused on woca's own settings
// domains (models, storage, memory, dispatch). Tenant and bridge
// governance — credentials, sessions, enrollments, the registration
// inventory, the governance audit — lives on the service plane (the
// tenant ops console and the core identity service). The config package
// carries NO user-identity material: bridges hold zero user credentials
// and validate against the core online.

package configsvc

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/projanvil/woca/internal/platform/httpx"

	"github.com/projanvil/woca/engine/logging"
	"github.com/projanvil/woca/engine/settings"
	"github.com/projanvil/woca/internal/ee/consoleauth"
	"github.com/projanvil/woca/internal/ee/entrygw"
	"github.com/projanvil/woca/internal/ee/nacosrt"
	"github.com/projanvil/woca/internal/ee/tenant"
	"github.com/projanvil/woca/internal/platform/authz"
	settingsstore "github.com/projanvil/woca/internal/settings/store"
	"github.com/projanvil/woca/internal/webfx"
	"github.com/projanvil/woca/internal/wocadb"
	"github.com/rs/zerolog"
)

//go:embed all:spa
var spaFS embed.FS

// Service wires the config plane over a settings store and a tenant store.
type Service struct {
	settings *settingsstore.Store
	tenants  *tenant.Store
	db       *wocadb.DB
	log      zerolog.Logger
	entrygw  *entrygw.ConfigHandler
	console  *consoleauth.Gate
	// publisher is the delivery channel (AttachNacos / AttachPublisher):
	// the pack it receives on every write is the configuration's sole
	// source of truth. A service without one refuses writes.
	publisher nacosrt.Publisher

	// wakeMu/wakeCh implement the config-write broadcast: every notify
	// closes the current channel and installs a fresh one (close-to-
	// broadcast); the entry gateway's blocking query selects on it.
	wakeMu sync.Mutex
	wakeCh chan struct{}
}

// Wake returns the current config-write broadcast channel (close-and-
// replace semantics: a signal wakes every waiter exactly once).
func (s *Service) Wake() <-chan struct{} {
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if s.wakeCh == nil {
		s.wakeCh = make(chan struct{})
	}
	return s.wakeCh
}

// broadcast closes the pending wake channel so blocking config queries
// re-check the generation immediately.
func (s *Service) broadcast() {
	s.wakeMu.Lock()
	ch := s.wakeCh
	s.wakeCh = make(chan struct{})
	s.wakeMu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// New builds the service (both stores over the same shared database). db
// backs the config-ack inventory and the pack's shared tables.
func New(st *settingsstore.Store, ts *tenant.Store, db *wocadb.DB, log zerolog.Logger) (*Service, error) {
	// Timestamp columns hold unix milliseconds — BIGINT on postgres
	// (int4 overflows; the house convention).
	tsCol := "INTEGER"
	if db.Dialect == wocadb.DialectPostgres {
		tsCol = "BIGINT"
	}
	if err := db.WithMigrateLock(func(q wocadb.Querier) error {
		ddls := []string{
			`CREATE TABLE IF NOT EXISTS managed_skills (
				name TEXT PRIMARY KEY,
				description TEXT NOT NULL DEFAULT '',
				body TEXT NOT NULL,
				updated_at ` + tsCol + ` NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS managed_mcp (
			name TEXT PRIMARY KEY,
			spec TEXT NOT NULL,
			updated_at ` + tsCol + ` NOT NULL
		)`,
			`CREATE TABLE IF NOT EXISTS sandbox_backends (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			type TEXT NOT NULL DEFAULT 'contract-http',
			endpoint TEXT NOT NULL,
			timeout_ms INTEGER NOT NULL DEFAULT 120000,
			enabled INTEGER NOT NULL DEFAULT 0,
			last_probe_at ` + tsCol + `,
			last_probe_ok INTEGER,
			last_probe_error TEXT,
			options TEXT NOT NULL DEFAULT '',
			created_at ` + tsCol + ` NOT NULL,
			updated_at ` + tsCol + ` NOT NULL
		)`,
		}
		if db.Dialect == wocadb.DialectPostgres {
			// Widen pre-existing int4 columns (the migration landed after
			// the first boot had already created them).
			ddls = append(ddls,
				`ALTER TABLE managed_skills ALTER COLUMN updated_at TYPE BIGINT`,
				`ALTER TABLE managed_mcp ALTER COLUMN updated_at TYPE BIGINT`)
			// options (design §17 sandbox params) arrived after the first
			// v2 deployments: upgrade pre-options tables in place.
			ddls = append(ddls,
				`ALTER TABLE sandbox_backends ADD COLUMN IF NOT EXISTS options TEXT NOT NULL DEFAULT ''`)
		}
		for _, ddl := range ddls {
			if _, err := q.Exec(ddl); err != nil {
				return fmt.Errorf("configsvc: skills/mcp migrate: %w", err)
			}
		}
		if db.Dialect != wocadb.DialectPostgres {
			// SQLite's ADD COLUMN has no IF NOT EXISTS form: the
			// duplicate-column error is the "already there" marker.
			if _, err := q.Exec(`ALTER TABLE sandbox_backends ADD COLUMN options TEXT NOT NULL DEFAULT ''`); err != nil &&
				!strings.Contains(err.Error(), "duplicate column") {
				return fmt.Errorf("configsvc: sandbox backends migrate: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	gwStore, err := entrygw.NewStore(db)
	if err != nil {
		return nil, fmt.Errorf("configsvc: entry gateway: %w", err)
	}
	svc := &Service{settings: st, tenants: ts, db: db, log: logging.Component(log, "configsvc")}
	svc.entrygw = entrygw.NewConfigHandler(gwStore, svc.bridgeConfig)
	svc.entrygw.Wake = svc.Wake
	svc.console = consoleauth.New()
	return svc, nil
}

// AttachNacos wires the delivery channel over the real registry (the
// production entry always calls it; failing the ping aborts startup —
// the config plane cannot run without its registry).
func (s *Service) AttachNacos(ctx context.Context, baseURL string) error {
	c := nacosrt.NewClient(baseURL)
	if err := c.Ping(ctx); err != nil {
		return fmt.Errorf("configsvc: nacos %s: %w", baseURL, err)
	}
	s.AttachPublisher(c)
	s.log.Info().Str("nacos", baseURL).Msg("configsvc: config delivery attached to nacos (sole source of truth)")
	return nil
}

// AttachPublisher wires a delivery-channel implementation (tests inject
// fakes; production goes through AttachNacos).
func (s *Service) AttachPublisher(p nacosrt.Publisher) { s.publisher = p }

// notifyConfig delivers the pack after every write — the single
// delivery path. A publish failure fails the save (the operator retries;
// the pack never half-advances). Without a channel the write fails
// outright: an undeliverable configuration is not a saved configuration.
func (s *Service) notifyConfig() error {
	if s.publisher == nil {
		return fmt.Errorf("configsvc: no delivery channel attached (AttachNacos)")
	}
	if err := nacosrt.PublishPack(context.Background(), s.publisher, s.settings, s.db); err != nil {
		return fmt.Errorf("nacos publish: %w", err)
	}
	s.broadcast()
	return nil
}

// Handler returns the full HTTP handler: the console gate (open or
// session-cookie login), per-route scope checks, and the console SPA on
// non-API paths.
func (s *Service) Handler() http.Handler {
	r := webfx.New(webfx.Options{})
	r.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "woca-config"})
	})
	r.Handle("GET /api/settings", s.requireScope(authz.ScopeSettingsRead, s.handleGet))
	r.Handle("PUT /api/settings", s.requireScope(authz.ScopeSettingsWrite, s.handleUpdate))
	r.Handle("GET /api/settings/export", s.requireScope(authz.ScopeSettingsRead, s.handleExport))
	r.Handle("POST /api/settings/import", s.requireScope(authz.ScopeSettingsWrite, s.handleImport))
	r.Handle("GET /api/config/status", s.requireScope(authz.ScopeSettingsRead, s.handleStatus))
	// Model presets (design §16): named model configurations authored by
	// operators. No active flag — consumers pick.
	r.Handle("GET /api/models", s.requireScope(authz.ScopeSettingsRead, s.handleListModels))
	r.Handle("POST /api/models", s.requireScope(authz.ScopeSettingsWrite, s.handleSaveModel))
	r.Handle("DELETE /api/models/{id}", s.requireScope(authz.ScopeSettingsWrite, s.handleDeleteModel))
	// Operator-delivered skills & MCP (§16): the admin authors them here;
	// enrolled bridges materialize them as their lowest merge layer.
	r.Handle("GET /api/skills", s.requireScope(authz.ScopeSettingsRead, s.handleListManagedSkills))
	r.Handle("PUT /api/skills", s.requireScope(authz.ScopeSettingsWrite, s.handlePutManagedSkill))
	r.Handle("DELETE /api/skills/{name}", s.requireScope(authz.ScopeSettingsWrite, s.handleDeleteManagedSkill))
	r.Handle("GET /api/mcp", s.requireScope(authz.ScopeSettingsRead, s.handleListManagedMCP))
	r.Handle("PUT /api/mcp", s.requireScope(authz.ScopeSettingsWrite, s.handlePutManagedMCP))
	r.Handle("DELETE /api/mcp/{name}", s.requireScope(authz.ScopeSettingsWrite, s.handleDeleteManagedMCP))
	// Sandbox backends (§4.3): registration, the single-enabled toggle,
	// and full-chain verify. Keys ride the encrypted secrets table.
	// The web-search probe runs the same search a managed machine would, so
	// an operator can confirm the chain they are about to ship actually
	// answers. It reaches the public internet, hence the write scope (the
	// same posture as the sandbox verify endpoint).
	r.Handle("POST /api/websearch/test", s.requireScope(authz.ScopeSettingsWrite, s.handleTestWebSearch))
	r.Handle("GET /api/sandboxes", s.requireScope(authz.ScopeSettingsRead, s.handleListSandboxes))
	r.Handle("POST /api/sandboxes", s.requireScope(authz.ScopeSettingsWrite, s.handleCreateSandbox))
	r.Handle("PUT /api/sandboxes/{id}", s.requireScope(authz.ScopeSettingsWrite, s.handleUpdateSandbox))
	r.Handle("DELETE /api/sandboxes/{id}", s.requireScope(authz.ScopeSettingsWrite, s.handleDeleteSandbox))
	r.Handle("POST /api/sandboxes/{id}/verify", s.requireScope(authz.ScopeSettingsWrite, s.handleVerifySandbox))
	// Console SPA: when it was not built (fresh clone, no `make ee-web`),
	// serve a 503 placeholder instead of panicking on the missing
	// index.html inside webfx.SPA.
	if _, err := fs.Stat(spaFS, "spa/index.html"); err != nil {
		r.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// Match webfx.SPA's contract: /api/ never falls back to the
			// placeholder — an unknown API path is a plain 404.
			if strings.HasPrefix(req.URL.Path, "/api/") {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("config console not built; run make ee-web"))
		}))
	} else {
		spaRoot, err := fs.Sub(spaFS, "spa")
		if err != nil {
			panic(err)
		}
		r.Handle("/", webfx.SPA(spaRoot))
	}

	// The config plane keeps the /gw/config pull (v1.5 topology split) plus the
	// model catalog bridges pull on demand (§16: presets are config-plane
	// assets — bridges fetch the list and verify their preferred model
	// here; enrollment/renewal/heartbeat live on the service plane).
	// entrygw's route registrar is mux-typed, so it mounts on a stdlib mux
	// delegated from the router as a subtree (paths stay absolute).
	gwMux := http.NewServeMux()
	s.entrygw.RegisterRoutes(gwMux)
	gwMux.Handle("GET /gw/models", s.entrygw.RouteAuth(s.handleGWListModels))
	gwMux.Handle("POST /gw/models/verify", s.entrygw.RouteAuth(s.handleGWVerifyModel))

	top := webfx.New(webfx.Options{})
	top.Handle("/gw/", gwMux)
	// Console credential exchange: mounted at the top level — the login
	// route must be reachable before a session exists, so it cannot live
	// behind the gate it bootstraps.
	top.HandleFunc("POST /api/console/login", s.console.Login)
	top.HandleFunc("POST /api/console/logout", s.console.Logout)
	// The console surface: open when no credentials are configured,
	// session-gated otherwise. The machine channel and the login route
	// above never pass through this gate.
	top.Handle("/", s.console.Wrap(r.Handler()))
	return top.Handler()
}

// patches translates an update into (key, value) pairs for settings.Apply.
// Message-plane keys ride along: the config plane does not know which
// deployment forms dispatch runs, so it stores them; readers that lack the
// dispatch form ignore them (the business plane additionally rejects them
// at its own API).
func (u *update) patches() []patch {
	p := []patch{
		{settings.KeyProvider, u.Provider},
		{settings.KeyModel, u.Model},
		{settings.KeyMaxTokens, intPtr(u.MaxTokens)},
		{settings.KeyTemperature, floatPtr(u.Temperature)},
		{settings.KeyAnthropicBaseURL, u.AnthropicBaseURL},
		{settings.KeyOpenAIBaseURL, u.OpenAIBaseURL},
		{settings.KeyCheckpoint, u.CheckpointBackend},
		{settings.KeyCheckpointDir, u.CheckpointDir},
		{settings.KeyMemoryEngine, u.MemoryEngine},
		{settings.KeyLadyMDBPath, u.LadyMDBPath},
		{settings.KeyLadyMEmbedding, u.LadyMEmbedding},
		{settings.KeyLadyMEmbeddingModel, u.LadyMEmbeddingModel},
		{settings.KeyLadyMEmbeddingBaseURL, u.LadyMEmbeddingBaseURL},
		{settings.KeyLadyMLLM, u.LadyMLLM},
		{settings.KeyLadyMAutoRetain, u.boolPtr(u.LadyMAutoRetain)},
		{settings.KeyLadyMTopK, intPtr(u.LadyMTopK)},
		{settings.KeyLadyMSystem2, u.boolPtr(u.LadyMSystem2)},
		{settings.KeyLadyMSystem2Interval, intPtr(u.LadyMSystem2Interval)},
		{settings.KeyDebugLog, u.boolPtr(u.DebugLog)},
		{settings.KeyLadyMEndpoint, u.LadyMEndpoint},
		{settings.KeyLadyMAPIUsername, u.LadyMAPIUsername},
		{settings.KeyCheckpointPGHost, u.CheckpointPGHost},
		{settings.KeyCheckpointPGPort, u.CheckpointPGPort},
		{settings.KeyCheckpointPGDB, u.CheckpointPGDB},
		{settings.KeyCheckpointPGUser, u.CheckpointPGUser},
		{settings.KeyMsgPlaneMode, u.MsgPlaneMode},
		{settings.KeyMsgPlaneNATSURL, u.MsgPlaneNATSURL},
		{settings.KeyMsgPlaneSubject, u.MsgPlaneSubject},
		{settings.KeyLangfuseEnabled, u.boolPtr(u.LangfuseEnabled)},
		{settings.KeyLangfuseBaseURL, u.LangfuseBaseURL},
		{settings.KeyLangfusePublicKey, u.LangfusePublicKey},
		{settings.KeySearchProviders, jsonListPtr(u.SearchProviders)},
		{settings.KeySearchSearXNGEndpoint, u.SearchSearXNGEndpoint},
		{settings.KeySearchCustomEndpoint, u.SearchCustomEndpoint},
		{settings.KeySearchAllowedDomains, jsonListPtr(u.SearchAllowedDomains)},
		{settings.KeySearchDeniedDomains, jsonListPtr(u.SearchDeniedDomains)},
		// Subagent concurrency cap (graph-native HITL D12): console-managed;
		// settings.Apply enforces the [1,64] range here.
		{settings.KeySubagentsMaxConcurrent, intPtr(u.SubagentsMaxConcurrent)},
		// Idle SCV code indexing: console-managed on bridges; the Apply
		// range check bounds the delay to [1,240].
		{settings.KeyScvIdleIndex, u.boolPtr(u.ScvIdleIndex)},
		{settings.KeyScvIdleDelay, intPtr(u.ScvIdleDelay)},
		{settings.KeyScvBin, u.ScvBin},
		{settings.KeyScvHome, u.ScvHome},
		// Interactive apps (AppWrite tool + chat cards): console-managed;
		// settings.Apply enforces the [64 KiB, 2 MiB] range here. The
		// enabled switch pins both values — the pack's pinned-bool channel
		// carries a managed false.
		{settings.KeyAppsEnabled, u.boolPtr(u.AppsEnabled)},
		{settings.KeyAppsMaxBytes, intPtr(u.AppsMaxBytes)},
		// Dynamic workflows: the enabled switch pins the capability unit
		// (tool + authoring skill, restart-class); the queue limits and
		// the model gate ride the same managed channel per tenant.
		{settings.KeyWorkflowsEnabled, u.boolPtr(u.WorkflowsEnabled)},
		{settings.KeyWorkflowsMaxAgents, intPtr(u.WorkflowsMaxAgents)},
		{settings.KeyWorkflowsQueueDepth, intPtr(u.WorkflowsQueueDepth)},
		{settings.KeyModelsMaxConcurrent, intPtr(u.ModelsMaxConcurrent)},
		{settings.KeySubagentsOverCap, u.SubagentsOverCap},
	}
	// The enterprise plugin set (a JSON array of enabled built-ins) rides
	// as one settings key; present means "pin this set", absent leaves
	// plugins to the bridge's users.
	if raw := jsonListPtr(u.BuiltinPlugins); raw != nil {
		p = append(p, patch{key: settings.KeyBuiltinPlugins, value: raw})
	}
	out := make([]patch, 0, len(p))
	for _, e := range p {
		if e.value != nil {
			out = append(out, e)
		}
	}
	return out
}

// secrets lists the update's secret writes (non-empty stores, empty clears).
func (u *update) secretPatches() []patch {
	return []patch{
		{settings.SecretCheckpointPGPassword, u.CheckpointPGPassword},
		{settings.SecretPostgresURL, u.PostgresURL},
		{settings.SecretLadyMAPIPassword, u.LadyMAPIPassword},
		{settings.SecretAnthropicAPIKey, u.AnthropicAPIKey},
		{settings.SecretOpenAIAPIKey, u.OpenAIAPIKey},
		{settings.SecretLadyMEmbeddingAPIKey, u.LadyMEmbeddingAPIKey},
		{settings.SecretLangfuseSecretKey, u.LangfuseSecretKey},
		{settings.SecretSearchCustomKey, u.SearchCustomKey},
	}
}

var modelProviders = map[string]bool{"anthropic": true, "openai": true}

func (s *Service) handleListModels(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, []modelPayload{})
		return
	}
	presets, err := s.db.ListModelPresets()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]modelPayload, 0, len(presets))
	for _, p := range presets {
		out = append(out, modelPayload{
			ID: p.ID, Name: p.Name, Provider: p.Provider, Model: p.Model,
			MaxTokens: p.MaxTokens, Temperature: p.Temperature, BaseURL: p.BaseURL,
			KeySet:    s.settings.HasSecret(wocadb.ModelPresetKeySecret(p.ID)),
			UpdatedAt: p.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleSaveModel upserts one preset. An empty id mints one; the API key
// (when non-empty) lands in the encrypted secrets table.
func (s *Service) handleSaveModel(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusServiceUnavailable, "preset storage unavailable")
		return
	}
	var req struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		Provider    string  `json:"provider"`
		Model       string  `json:"model"`
		MaxTokens   int64   `json:"max_tokens"`
		Temperature float64 `json:"temperature"`
		BaseURL     string  `json:"base_url"`
		APIKey      string  `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Model) == "" {
		writeError(w, http.StatusBadRequest, "name and model are required")
		return
	}
	if !modelProviders[req.Provider] {
		writeError(w, http.StatusBadRequest, "provider must be anthropic or openai")
		return
	}
	now := wocadb.Now()
	p := wocadb.ModelPreset{
		ID: req.ID, Name: req.Name, Provider: req.Provider, Model: req.Model,
		MaxTokens: req.MaxTokens, Temperature: req.Temperature, BaseURL: req.BaseURL,
		UpdatedAt: now,
	}
	if p.ID == "" {
		p.ID = fmt.Sprintf("mp-%x", now)
		p.CreatedAt = now
	} else if existing, err := s.db.ListModelPresets(); err == nil {
		for _, e := range existing {
			if e.ID == p.ID {
				p.CreatedAt = e.CreatedAt
				break
			}
		}
	}
	if err := s.db.SaveModelPreset(p); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.APIKey != "" {
		if err := s.settings.SetSecret(wocadb.ModelPresetKeySecret(p.ID), req.APIKey); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.log.Info().Str("preset", p.ID).Str("name", p.Name).Msg("model preset saved via config plane")
	if err := s.notifyConfig(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, modelPayload{
		ID: p.ID, Name: p.Name, Provider: p.Provider, Model: p.Model,
		MaxTokens: p.MaxTokens, Temperature: p.Temperature, BaseURL: p.BaseURL,
		KeySet:    s.settings.HasSecret(wocadb.ModelPresetKeySecret(p.ID)),
		UpdatedAt: p.UpdatedAt,
	})
}

func (s *Service) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeError(w, http.StatusServiceUnavailable, "preset storage unavailable")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "preset id is required")
		return
	}
	if err := s.db.DeleteModelPreset(id); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info().Str("preset", id).Msg("model preset deleted via config plane")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func updateKeys(u *update) []string {
	var keys []string
	for _, p := range u.patches() {
		keys = append(keys, p.key)
	}
	for _, p := range u.secretPatches() {
		if p.value != nil {
			keys = append(keys, p.key)
		}
	}
	return keys
}

// spaWithFallback is retired: the shared webfx.SPA helper serves the
// identical contract (asset → client-route fallback → index.html, /api/
// never falls back).

func writeJSON(w http.ResponseWriter, status int, v any) {
	httpx.WriteJSON(w, status, v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	httpx.WriteError(w, status, msg)
}

func formatFloat(f float64) string {
	if f == 0 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
