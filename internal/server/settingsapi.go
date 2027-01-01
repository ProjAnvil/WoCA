// settingsapi.go is the settings API: the appSettings wire view (GET) and
// a field-patch table (PUT) that applies updates and triggers the encoded
// side effects — model/memory rebuilds, restarts, live debug logging.

package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/projanvil/woca/engine/settings"
)

func orDefaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// appSettings is the settings API payload. Secret fields are write-only:
// reads expose only whether they are set.
type appSettings struct {
	Provider           string  `json:"provider"`
	Model              string  `json:"model"`
	MaxTokens          int     `json:"max_tokens"`
	Temperature        float64 `json:"temperature"`
	AnthropicBaseURL   string  `json:"anthropic_base_url"`
	OpenAIBaseURL      string  `json:"openai_base_url"`
	AnthropicAPIKeySet bool    `json:"anthropic_api_key_set"`
	OpenAIAPIKeySet    bool    `json:"openai_api_key_set"`
	CheckpointBackend  string  `json:"checkpoint_backend"`
	MemoryBackend      string  `json:"memory_backend"`
	CheckpointDir      string  `json:"checkpoint_dir"`
	PostgresURLSet     bool    `json:"postgres_url_set"`
	Database           string  `json:"database"`
	DebugLog           bool    `json:"debug_log"`
	LogDir             string  `json:"log_dir"`

	// OutputStyle is the answer-presentation preset baked into the system
	// prompt at agent assembly: a saved change applies to sessions started
	// after a restart. Always concrete ("default" when unset) so the radio
	// list always carries a selection. OutputStyles carries the accepted
	// vocabulary so the web radio list cannot drift from the registry
	// (the third copy of the names, after prompt.Styles and
	// settings.KnownOutputStyles).
	OutputStyle  string   `json:"output_style"`
	OutputStyles []string `json:"output_styles"`

	MemoryEngine            string `json:"memory_engine"`
	LadyMDBPath             string `json:"ladym_db_path"`
	LadyMEmbedding          string `json:"ladym_embedding"`
	LadyMEmbeddingModel     string `json:"ladym_embedding_model"`
	LadyMEmbeddingBaseURL   string `json:"ladym_embedding_base_url"`
	LadyMEmbeddingAPIKeySet bool   `json:"ladym_embedding_api_key_set"`
	LadyMLLM                string `json:"ladym_llm"`
	LadyMAutoRetain         bool   `json:"ladym_autoretain"`
	LadyMTopK               int    `json:"ladym_topk"`
	LadyMSystem2            bool   `json:"ladym_system2"`
	LadyMSystem2Interval    int    `json:"ladym_system2_interval"`

	// Message plane (run dispatch): pg | pg+nats, live-reloaded.
	MsgPlaneMode    string `json:"msg_plane_mode"`
	MsgPlaneNATSURL string `json:"msg_plane_nats_url"`
	MsgPlaneSubject string `json:"msg_plane_subject"`
	// ModelWhitelist is the config-plane model allowlist (empty =
	// unrestricted). Read-only: it is only set through the managed
	// overlay (product design §3.1).
	ModelWhitelist string `json:"model_whitelist"`
	// ManagedFields lists settings keys locked by the managed overlay
	// (nil when none); the frontend renders those read-only with a
	// "Managed" banner.
	ManagedFields []string `json:"managed_fields,omitempty"`
	// MsgPlaneAvailable reports whether this deployment dispatches runs at
	// all (the enterprise queue-dispatch form). Personal editions keep the
	// plane section hidden and its keys read-only no-ops.
	MsgPlaneAvailable bool `json:"msg_plane_available"`

	// Langfuse observability plugin: personally configured (settings →
	// plugins). Enterprise deployments own it from the console —
	// LangfuseConsoleManaged is true there and the UI hides the card;
	// serve-side writes are rejected regardless of role.
	LangfuseEnabled        bool   `json:"langfuse_enabled"`
	LangfuseBaseURL        string `json:"langfuse_base_url"`
	LangfusePublicKey      string `json:"langfuse_public_key"`
	LangfuseSecretKeySet   bool   `json:"langfuse_secret_key_set"`
	LangfuseConsoleManaged bool   `json:"langfuse_console_managed"`

	// Idle SCV code indexing (scvidx.go): the driver's live keys plus a
	// read-only per-workspace status block (nil when the driver never
	// started — embedders without the settings API).
	ScvIdleIndex bool        `json:"scv_idle_index"`
	ScvIdleDelay int         `json:"scv_idle_delay"`
	ScvBin       string      `json:"scv_bin"`
	ScvHome      string      `json:"scv_home"`
	ScvIndex     []scvRunSum `json:"scv_index,omitempty"`

	// Local VM sandbox (sandboxlocal.go): the live keys plus the platform
	// capability block. Supported/Reason/CLIVersion come from the probe
	// (a build without one reports unsupported); enabling without support
	// fails runs closed, so the UI disables the switch and shows Reason.
	LocalSandboxEnabled   bool   `json:"local_sandbox_enabled"`
	LocalSandboxImage     string `json:"local_sandbox_image"`
	LocalSandboxSupported bool   `json:"local_sandbox_supported"`
	LocalSandboxReason    string `json:"local_sandbox_reason,omitempty"`
	LocalSandboxVersion   string `json:"local_sandbox_version,omitempty"`

	// Dynamic workflows and concurrency. workflows.enabled and
	// models.max-concurrent are restart-class (the toolset and the model
	// gate freeze at assembly); subagents.over-cap is agent-assembly
	// state (restart-class); the workflow queue keys are re-read per
	// workflow run (live).
	WorkflowsEnabled    bool   `json:"workflows_enabled"`
	WorkflowsMaxAgents  int    `json:"workflows_max_agents"`
	WorkflowsQueueDepth int    `json:"workflows_queue_depth"`
	ModelsMaxConcurrent int    `json:"models_max_concurrent"`
	SubagentsOverCap    string `json:"subagents_over_cap"`
}

// appSettingsUpdate is the PUT body. Pointer fields distinguish "unchanged"
// (absent) from "clear" (present but empty).
type appSettingsUpdate struct {
	Provider          *string  `json:"provider"`
	Model             *string  `json:"model"`
	MaxTokens         *int     `json:"max_tokens"`
	Temperature       *float64 `json:"temperature"`
	AnthropicBaseURL  *string  `json:"anthropic_base_url"`
	OpenAIBaseURL     *string  `json:"openai_base_url"`
	AnthropicAPIKey   *string  `json:"anthropic_api_key"`
	OpenAIAPIKey      *string  `json:"openai_api_key"`
	CheckpointBackend *string  `json:"checkpoint_backend"`
	MemoryBackend     *string  `json:"memory_backend"`
	CheckpointDir     *string  `json:"checkpoint_dir"`
	PostgresURL       *string  `json:"postgres_url"`
	DebugLog          *bool    `json:"debug_log"`
	OutputStyle       *string  `json:"output_style"`

	MemoryEngine          *string `json:"memory_engine"`
	LadyMDBPath           *string `json:"ladym_db_path"`
	LadyMEmbedding        *string `json:"ladym_embedding"`
	LadyMEmbeddingModel   *string `json:"ladym_embedding_model"`
	LadyMEmbeddingBaseURL *string `json:"ladym_embedding_base_url"`
	LadyMEmbeddingAPIKey  *string `json:"ladym_embedding_api_key"`
	LadyMLLM              *string `json:"ladym_llm"`
	LadyMAutoRetain       *bool   `json:"ladym_autoretain"`
	LadyMTopK             *int    `json:"ladym_topk"`
	LadyMSystem2          *bool   `json:"ladym_system2"`
	LadyMSystem2Interval  *int    `json:"ladym_system2_interval"`

	MsgPlaneMode    *string `json:"msg_plane_mode"`
	MsgPlaneNATSURL *string `json:"msg_plane_nats_url"`
	MsgPlaneSubject *string `json:"msg_plane_subject"`

	LangfuseEnabled   *bool   `json:"langfuse_enabled"`
	LangfuseBaseURL   *string `json:"langfuse_base_url"`
	LangfusePublicKey *string `json:"langfuse_public_key"`
	LangfuseSecretKey *string `json:"langfuse_secret_key"`

	ScvIdleIndex *bool   `json:"scv_idle_index"`
	ScvIdleDelay *int    `json:"scv_idle_delay"`
	ScvBin       *string `json:"scv_bin"`
	ScvHome      *string `json:"scv_home"`

	LocalSandboxEnabled *bool   `json:"local_sandbox_enabled"`
	LocalSandboxImage   *string `json:"local_sandbox_image"`

	WorkflowsEnabled    *bool   `json:"workflows_enabled"`
	WorkflowsMaxAgents  *int    `json:"workflows_max_agents"`
	WorkflowsQueueDepth *int    `json:"workflows_queue_depth"`
	ModelsMaxConcurrent *int    `json:"models_max_concurrent"`
	SubagentsOverCap    *string `json:"subagents_over_cap"`
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	st := s.settings
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "settings database is disabled")
		return
	}
	cfg := st.Load()
	logDir := ""
	if s.agent != nil && s.agent.Obs() != nil {
		logDir = s.agent.Obs().Root()
	}
	payload := appSettings{
		Provider:           cfg.Provider,
		Model:              cfg.Model,
		MaxTokens:          cfg.MaxTokens,
		Temperature:        cfg.Temperature,
		AnthropicBaseURL:   cfg.AnthropicBaseURL,
		OpenAIBaseURL:      cfg.OpenAIBaseURL,
		AnthropicAPIKeySet: st.HasSecret(settings.SecretAnthropicAPIKey),
		OpenAIAPIKeySet:    st.HasSecret(settings.SecretOpenAIAPIKey),
		CheckpointBackend:  cfg.CheckpointBackend,
		CheckpointDir:      cfg.CheckpointDir,
		PostgresURLSet:     st.HasSecret(settings.SecretPostgresURL),
		Database:           st.Path(),
		DebugLog:           cfg.DebugLog,
		LogDir:             logDir,
		OutputStyle:        orDefaultStr(cfg.OutputStyle, settings.OutputStyleDefault),
		OutputStyles:       settings.KnownOutputStyles(),

		MemoryEngine:            cfg.MemoryEngine,
		LadyMDBPath:             cfg.LadyMDBPath,
		LadyMEmbedding:          cfg.LadyMEmbedding,
		LadyMEmbeddingModel:     cfg.LadyMEmbeddingModel,
		LadyMEmbeddingBaseURL:   cfg.LadyMEmbeddingBaseURL,
		LadyMEmbeddingAPIKeySet: st.HasSecret(settings.SecretLadyMEmbeddingAPIKey),
		LadyMLLM:                cfg.LadyMLLM,
		LadyMAutoRetain:         cfg.LadyMAutoRetain,
		LadyMTopK:               cfg.LadyMTopK,
		LadyMSystem2:            cfg.LadyMSystem2,
		LadyMSystem2Interval:    cfg.LadyMSystem2Interval,
		MsgPlaneMode:            orDefaultStr(cfg.MsgPlaneMode, "pg"),
		MsgPlaneNATSURL:         cfg.MsgPlaneNATSURL,
		MsgPlaneSubject:         orDefaultStr(cfg.MsgPlaneSubject, settings.DefaultMsgPlaneSubject),
		MsgPlaneAvailable:       s.dispatch,
		ModelWhitelist:          cfg.ModelWhitelist,
		ManagedFields:           st.ManagedFields(),

		LangfuseEnabled:        cfg.LangfuseEnabled,
		LangfuseBaseURL:        cfg.LangfuseBaseURL,
		LangfusePublicKey:      cfg.LangfusePublicKey,
		LangfuseSecretKeySet:   st.HasSecret(settings.SecretLangfuseSecretKey),
		LangfuseConsoleManaged: s.obsManaged,

		ScvIdleIndex: cfg.ScvIdleIndex,
		ScvIdleDelay: cfg.ScvIdleDelay,
		ScvBin:       cfg.ScvBin,
		ScvHome:      cfg.ScvHome,

		LocalSandboxEnabled: cfg.LocalSandboxEnabled,
		LocalSandboxImage:   cfg.LocalSandboxImage,

		WorkflowsEnabled:    cfg.WorkflowsEnabled,
		WorkflowsMaxAgents:  cfg.WorkflowsMaxAgents,
		WorkflowsQueueDepth: cfg.WorkflowsQueueDepth,
		ModelsMaxConcurrent: cfg.ModelsMaxConcurrent,
		SubagentsOverCap:    cfg.SubagentsOverCap,
	}
	if s.scvIdle != nil {
		payload.ScvIndex = s.scvIdle.scvIndexSnapshot()
	}
	if s.localSandboxProbe != nil {
		if st := s.localSandboxProbe(); st.Supported {
			payload.LocalSandboxSupported = true
			payload.LocalSandboxVersion = st.CLIVersion
		} else {
			payload.LocalSandboxReason = st.Reason
		}
	} else {
		payload.LocalSandboxReason = "this build does not provide the local sandbox"
	}
	writeJSON(w, http.StatusOK, payload)
}

// Settings-update side effects, combined as bit flags per field.
const (
	effModel    uint8 = 1 << iota // rebuild the chat model
	effMemory                     // rebuild the memory engine
	effRestart                    // takes effect after a server restart
	effDebugLog                   // flip the observability store live
)

// fieldPatch is one updatable settings field: the settings key, whether the
// request touched it, the encoded value for settings.Apply, and the side
// effects applying it triggers. The table replaces one handwritten
// if-Apply-flag block per field.
type fieldPatch struct {
	key     string
	set     bool
	value   string
	effects uint8
}

func strPatch(key string, p *string, effects uint8) fieldPatch {
	if p == nil {
		return fieldPatch{key: key, effects: effects}
	}
	return fieldPatch{key: key, set: true, value: *p, effects: effects}
}

func intPatch(key string, p *int, effects uint8) fieldPatch {
	if p == nil {
		return fieldPatch{key: key, effects: effects}
	}
	return fieldPatch{key: key, set: true, value: strconv.Itoa(*p), effects: effects}
}

func floatPatch(key string, p *float64, effects uint8) fieldPatch {
	if p == nil {
		return fieldPatch{key: key, effects: effects}
	}
	return fieldPatch{key: key, set: true, value: ftoa(*p), effects: effects}
}

func boolPatch(key string, p *bool, effects uint8) fieldPatch {
	if p == nil {
		return fieldPatch{key: key, effects: effects}
	}
	return fieldPatch{key: key, set: true, value: strconv.FormatBool(*p), effects: effects}
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	st := s.settings
	if st == nil {
		writeError(w, http.StatusServiceUnavailable, "settings database is disabled")
		return
	}
	var req appSettingsUpdate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	patches := []fieldPatch{
		// Model keys rebuild the live chat model.
		strPatch(settings.KeyProvider, req.Provider, effModel),
		strPatch(settings.KeyModel, req.Model, effModel),
		intPatch(settings.KeyMaxTokens, req.MaxTokens, effModel),
		floatPatch(settings.KeyTemperature, req.Temperature, effModel),
		strPatch(settings.KeyAnthropicBaseURL, req.AnthropicBaseURL, effModel),
		strPatch(settings.KeyOpenAIBaseURL, req.OpenAIBaseURL, effModel),
		// Storage backends only take effect after a restart.
		strPatch(settings.KeyCheckpoint, req.CheckpointBackend, effRestart),
		strPatch(settings.KeyCheckpointDir, req.CheckpointDir, effRestart),
		// The output style is baked into the system prompt at agent
		// assembly (agentbuild's BuildWithStyle); RebuildModel swaps only
		// the model, so a saved style applies after a restart — the TUI's
		// /output-style command is the live-switching exception.
		strPatch(settings.KeyOutputStyle, req.OutputStyle, effRestart),
		// Memory-engine keys participate in engine construction: they
		// trigger a live rebuild (no restart required).
		strPatch(settings.KeyMemoryEngine, req.MemoryEngine, effMemory),
		strPatch(settings.KeyLadyMDBPath, req.LadyMDBPath, effMemory),
		strPatch(settings.KeyLadyMEmbedding, req.LadyMEmbedding, effMemory),
		strPatch(settings.KeyLadyMEmbeddingModel, req.LadyMEmbeddingModel, effMemory),
		strPatch(settings.KeyLadyMEmbeddingBaseURL, req.LadyMEmbeddingBaseURL, effMemory),
		strPatch(settings.KeyLadyMLLM, req.LadyMLLM, effMemory),
		// Per-run keys are re-read on each turn: no rebuild, no restart.
		boolPatch(settings.KeyLadyMAutoRetain, req.LadyMAutoRetain, 0),
		intPatch(settings.KeyLadyMTopK, req.LadyMTopK, 0),
		boolPatch(settings.KeyLadyMSystem2, req.LadyMSystem2, 0),
		intPatch(settings.KeyLadyMSystem2Interval, req.LadyMSystem2Interval, 0),
		boolPatch(settings.KeyDebugLog, req.DebugLog, effDebugLog),
		// The idle code-index driver re-reads these every tick: no
		// rebuild, no restart.
		boolPatch(settings.KeyScvIdleIndex, req.ScvIdleIndex, 0),
		intPatch(settings.KeyScvIdleDelay, req.ScvIdleDelay, 0),
		strPatch(settings.KeyScvBin, req.ScvBin, 0),
		strPatch(settings.KeyScvHome, req.ScvHome, 0),
		// The local sandbox is re-read at run start (decorateRunSandbox):
		// changes apply to the next run, no rebuild, no restart.
		boolPatch(settings.KeyLocalSandboxEnabled, req.LocalSandboxEnabled, 0),
		strPatch(settings.KeyLocalSandboxImage, req.LocalSandboxImage, 0),
		// The workflow toolset and the model gate freeze at assembly;
		// over-cap is agent-assembly state — all three are restart-class.
		boolPatch(settings.KeyWorkflowsEnabled, req.WorkflowsEnabled, effRestart),
		intPatch(settings.KeyWorkflowsMaxAgents, req.WorkflowsMaxAgents, 0),
		intPatch(settings.KeyWorkflowsQueueDepth, req.WorkflowsQueueDepth, 0),
		intPatch(settings.KeyModelsMaxConcurrent, req.ModelsMaxConcurrent, effRestart),
		strPatch(settings.KeySubagentsOverCap, req.SubagentsOverCap, effRestart),
	}

	// The message plane is an enterprise feature (design §5.4): it only
	// exists where runs are dispatched to workers. Requests from a
	// personal edition (no queue dispatch) are rejected rather than
	// silently storing keys nothing will read.
	if !s.dispatch {
		for _, f := range []struct {
			set bool
			k   string
		}{
			{req.MsgPlaneMode != nil, settings.KeyMsgPlaneMode},
			{req.MsgPlaneNATSURL != nil, settings.KeyMsgPlaneNATSURL},
			{req.MsgPlaneSubject != nil, settings.KeyMsgPlaneSubject},
		} {
			if f.set {
				writeError(w, http.StatusBadRequest, f.k+" is an enterprise message-plane setting; this deployment does not dispatch runs")
				return
			}
		}
	} else {
		// Message-plane keys are resolved per dispatch/claim by the plane
		// (internal/ee/msgplane), so changes apply live — no rebuild, no
		// restart, and the PG queue keeps executing throughout.
		patches = append(patches,
			strPatch(settings.KeyMsgPlaneMode, req.MsgPlaneMode, 0),
			strPatch(settings.KeyMsgPlaneNATSURL, req.MsgPlaneNATSURL, 0),
			strPatch(settings.KeyMsgPlaneSubject, req.MsgPlaneSubject, 0),
		)
	}

	// The Langfuse plugin is a personal-form surface (settings → plugins):
	// enterprise deployments own observability from the console (config
	// plane), so serve-side user writes are rejected regardless of role —
	// the mirror image of the message-plane gate above.
	if s.obsManaged {
		for _, f := range []struct {
			set bool
			k   string
		}{
			{req.LangfuseEnabled != nil, settings.KeyLangfuseEnabled},
			{req.LangfuseBaseURL != nil, settings.KeyLangfuseBaseURL},
			{req.LangfusePublicKey != nil, settings.KeyLangfusePublicKey},
			{req.LangfuseSecretKey != nil, settings.KeyLangfuseSecretKey},
		} {
			if f.set {
				writeError(w, http.StatusBadRequest, f.k+" is managed by the enterprise console; configure observability there")
				return
			}
		}
	} else {
		// The sink is installed at agent assembly: changes take effect
		// after a restart (like the storage backends).
		patches = append(patches,
			boolPatch(settings.KeyLangfuseEnabled, req.LangfuseEnabled, effRestart),
			strPatch(settings.KeyLangfuseBaseURL, req.LangfuseBaseURL, effRestart),
			strPatch(settings.KeyLangfusePublicKey, req.LangfusePublicKey, effRestart),
		)
	}

	cfg := st.Load()
	var applied uint8
	// Model whitelist (config plane): the model choice must stay inside
	// the managed allowlist when one is installed (§3.1 — list-free
	// choices fail closed).
	if req.Model != nil && *req.Model != "" && cfg.ModelWhitelist != "" &&
		!modelAllowed(*req.Model, cfg.ModelWhitelist) {
		writeError(w, http.StatusBadRequest, "model not in the configured allowlist")
		return
	}
	for _, p := range patches {
		if !p.set {
			continue
		}
		if err := settings.Apply(&cfg, p.key, p.value); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		applied |= p.effects
	}
	if err := st.Save(cfg); err != nil {
		if errors.Is(err, settings.ErrManagedLocked) {
			// Managed domains are read-only from the client (§3.1):
			// the config plane is the authority.
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Secrets: non-empty value stores (encrypted); present-but-empty clears.
	secrets := []fieldPatch{
		strPatch(settings.SecretAnthropicAPIKey, req.AnthropicAPIKey, effModel),
		strPatch(settings.SecretOpenAIAPIKey, req.OpenAIAPIKey, effModel),
		strPatch(settings.SecretPostgresURL, req.PostgresURL, effRestart),
		strPatch(settings.SecretLadyMEmbeddingAPIKey, req.LadyMEmbeddingAPIKey, effMemory),
		strPatch(settings.SecretLangfuseSecretKey, req.LangfuseSecretKey, effRestart),
	}
	for _, sec := range secrets {
		if !sec.set {
			continue
		}
		if err := st.SetSecret(sec.key, sec.value); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		applied |= sec.effects
	}

	applyErr := ""
	if applied&effModel != 0 && s.rebuildModel != nil {
		if err := s.rebuildModel(); err != nil {
			applyErr = err.Error()
		}
	}
	if applied&effMemory != 0 && s.rebuildMemory != nil {
		if err := s.rebuildMemory(); err != nil {
			if applyErr != "" {
				applyErr += "; "
			}
			applyErr += err.Error()
		}
	}
	// The observability log toggles live (no restart): flip the store right
	// after the settings row is saved.
	if applied&effDebugLog != 0 && s.agent != nil && s.agent.Obs() != nil {
		s.agent.Obs().SetEnabled(cfg.DebugLog)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"restart_required": applied&effRestart != 0,
		"apply_error":      applyErr,
	})
}

func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// modelAllowed reports whether model is listed in the comma-separated
// whitelist.
func modelAllowed(model, whitelist string) bool {
	for m := range strings.SplitSeq(whitelist, ",") {
		if strings.TrimSpace(m) == model {
			return true
		}
	}
	return false
}
