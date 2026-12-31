// Package settings persists woca's user-facing configuration (provider,
// model, endpoints, storage backends) in the woca database, with API keys and
// DSNs encrypted at rest via AES-256-GCM.

package settings

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Checkpoint backends selectable for graph checkpoint persistence.
const (
	CheckpointNone     = "none"
	CheckpointFile     = "file"
	CheckpointSQLite   = "sqlite"
	CheckpointPostgres = "postgres"
)

// Memory-engine selectors (the ladyM factual-memory subsystem).
const (
	MemoryEngineLadyM  = "ladym"
	MemoryEngineNone   = "none"
	MemoryEngineRemote = "remote"
)

// ladyM embedding providers.
const (
	LadyMEmbeddingInherit = "inherit"
	LadyMEmbeddingHashing = "hashing"
	LadyMEmbeddingOpenAI  = "openai"
	LadyMEmbeddingOllama  = "ollama"
	LadyMEmbeddingHTTP    = "http"
)

// ladyM LLM usage for offline consolidation.
const (
	LadyMLLMInherit = "inherit"
	LadyMLLMNone    = "none"
)

// ladyM numeric defaults and bounds.
const (
	DefaultLadyMTopK            = 6
	DefaultLadyMSystem2Interval = 300
	MaxLadyMTopK                = 20
	MinLadyMSystem2Interval     = 60
)

// MaxThinkingBudget mirrors config.MaxThinkingBudget (the Anthropic extended
// thinking ceiling semantics of MAX_THINKING_TOKENS).
const MaxThinkingBudget = 31999

// Secret names stored encrypted in the secrets table.
const (
	SecretAnthropicAPIKey      = "anthropic_api_key"
	SecretOpenAIAPIKey         = "openai_api_key"
	SecretPostgresURL          = "postgres_url"
	SecretLadyMEmbeddingAPIKey = "ladym_embedding_api_key"
	SecretLadyMAPIPassword     = "ladym_api_password"
	SecretCheckpointPGPassword = "checkpoint_pg_password"
	SecretRelayKey             = "relay_key"
	SecretLangfuseSecretKey    = "langfuse_secret_key"
	SecretSearchCustomKey      = "search_custom_key"
)

// Settings is the persisted configuration. Secrets (API keys, the postgres
// DSN) are deliberately not part of this struct; they live in the secrets
// table and are accessed via Store secrets methods.
type Settings struct {
	Provider    string  `json:"provider"`
	Model       string  `json:"model"`
	MaxTokens   int     `json:"max_tokens"`
	Temperature float64 `json:"temperature"`
	// ThinkingBudget is the extended-thinking budget in tokens (0 = off).
	// Switchable at runtime from the chat UI; the provider template maps it
	// to budget_tokens / reasoning_effort / a plain thinking switch.
	ThinkingBudget        int    `json:"thinking_budget"`
	AnthropicBaseURL      string `json:"anthropic_base_url"`
	OpenAIBaseURL         string `json:"openai_base_url"`
	CheckpointBackend     string `json:"checkpoint_backend"`
	CheckpointDir         string `json:"checkpoint_dir"`
	OutputStyle           string `json:"output_style"`
	MemoryEngine          string `json:"memory_engine"`
	LadyMDBPath           string `json:"ladym_db_path"`
	LadyMEmbedding        string `json:"ladym_embedding"`
	LadyMEmbeddingModel   string `json:"ladym_embedding_model"`
	LadyMEmbeddingBaseURL string `json:"ladym_embedding_base_url"`
	LadyMLLM              string `json:"ladym_llm"`
	LadyMAutoRetain       bool   `json:"ladym_autoretain"`
	LadyMTopK             int    `json:"ladym_topk"`
	LadyMSystem2          bool   `json:"ladym_system2"`
	LadyMSystem2Interval  int    `json:"ladym_system2_interval"`
	LadyMEndpoint         string `json:"ladym_endpoint"`
	LadyMAPIUsername      string `json:"ladym_api_username"`
	DebugLog              bool   `json:"debug_log"`
	// ModelWhitelist is the config-plane model allowlist (comma-separated
	// model ids; empty means unrestricted). Managed-only: the bridge
	// validates model choices against it (product design §3.1).
	ModelWhitelist string `json:"model_whitelist"`
	// RelayURL is the personal remote relay base URL persisted by
	// `woca relay connect` (the key lives in the secrets table under
	// SecretRelayKey). Empty = local-only.
	RelayURL string `json:"relay_url"`
	// Message plane (run dispatch): "pg" (default) keeps the PG queue
	// alone; "pg+nats" adds NATS dispatch notifications on top. Live
	// reload — resolved per operation by internal/ee/msgplane.
	MsgPlaneMode    string `json:"msg_plane_mode"`
	MsgPlaneNATSURL string `json:"msg_plane_nats_url"`
	MsgPlaneSubject string `json:"msg_plane_subject"`
	// Per-subsystem postgres connection parts (design: the console
	// collects host/port/db/user as plain rows and only the password as a
	// secret; the consumer assembles the DSN). Empty host + a legacy
	// postgres_url secret falls back to that DSN.
	CheckpointPGHost string `json:"checkpoint_pg_host"`
	CheckpointPGPort string `json:"checkpoint_pg_port"`
	CheckpointPGDB   string `json:"checkpoint_pg_db"`
	CheckpointPGUser string `json:"checkpoint_pg_user"`
	// ClaudeSkills lists the ~/.claude skill names enabled for the agent
	// (checkbox selection in settings; JSON array in the DB).
	ClaudeSkills []string `json:"claude_skills"`
	// ClaudeMCP lists the ~/.claude.json global MCP server names enabled at
	// agent startup.
	ClaudeMCP []string `json:"claude_mcp"`
	// BuiltinPlugins lists the built-in capability plugins (woca-plugins/
	// tree: browser, pdf, office) whose agent tools are enabled.
	BuiltinPlugins []string `json:"builtin_plugins"`
	// BuiltinSkills is an allowlist of built-in method skills (woca-plugins/
	// skills tree). Empty means all of them; user and workspace skills of
	// the same name shadow the built-ins regardless.
	BuiltinSkills []string `json:"builtin_skills"`
	// DisabledPlugins lists installed plugin names skipped at load
	// (plugins.LoadFiltered); empty means every installed plugin is enabled.
	DisabledPlugins []string `json:"disabled_plugins"`
	// Langfuse observability plugin (personal forms configure it from the
	// settings UI; enterprise forms receive it from the config plane).
	// The secret key lives in the secrets table (SecretLangfuseSecretKey).
	LangfuseEnabled   bool   `json:"langfuse_enabled"`
	LangfuseBaseURL   string `json:"langfuse_base_url"`
	LangfusePublicKey string `json:"langfuse_public_key"`
	// SandboxArchiveMaxBytes caps the workspace tar.gz the worker
	// uploads to / downloads from a sandbox backend, in both directions
	// (design §10.3 m-7). Zero means the DefaultSandboxArchiveMaxBytes.
	SandboxArchiveMaxBytes int64 `json:"sandbox_archive_max_bytes"`
	// Local VM sandbox (personal edition, Apple's container framework):
	// when enabled, serve runs execute their agent-visible commands inside
	// a per-run Linux micro-VM (workspace bind-mounted at /workspace, no
	// network egress, file plane jailed to the workspace). Read live at
	// run start — changes apply to the next run, no restart. The image is
	// the sandbox's OCI image; empty means the executor default.
	LocalSandboxEnabled bool   `json:"local_sandbox_enabled"`
	LocalSandboxImage   string `json:"local_sandbox_image"`
	// SearchProviders is the ordered list of enabled web-search backends
	// (the provider id vocabulary in searchproviders.go, for example
	// "ddg-html", "ddg-lite", "searxng", "tavily", "generic"). Order is
	// the failover order. Empty means the built-in default chain.
	//
	// Enabling is expressed by presence in this list rather than by a
	// per-backend bool: a managed overlay cannot lock a false or an empty
	// value, because both are indistinguishable from "not managed".
	// A non-empty list therefore pins the exact allowed set.
	SearchProviders []string `json:"search_providers"`
	// SearchSearXNGEndpoint is the base URL of a SearXNG instance
	// (self-hosted or public). Required by the "searxng" provider.
	SearchSearXNGEndpoint string `json:"search_searxng_endpoint"`
	// SearchCustomEndpoint is a user-supplied JSON search API (the
	// --search-api surface). This is the extension point for user-defined
	// routes: today a single endpoint, later a named list.
	// Its bearer key lives in the secrets table (SecretSearchCustomKey).
	SearchCustomEndpoint string `json:"search_custom_endpoint"`
	// SearchAllowedDomains / SearchDeniedDomains filter search results by
	// host before they reach the model. Empty means no filtering;
	// denied wins over allowed.
	SearchAllowedDomains []string `json:"search_allowed_domains"`
	SearchDeniedDomains  []string `json:"search_denied_domains"`
	// AutoWake runs the idle wake driver: when a notification queues while
	// no run is active, a run starts automatically to consume it.
	// AutoWakeLimit caps the chained auto-wake runs (a user-initiated run
	// resets the chain); 0 means unlimited, and DefaultAutoWakeLimit applies
	// when the key is unset or stored as 0.
	AutoWake      bool `json:"auto_wake"`
	AutoWakeLimit int  `json:"auto_wake_limit"`
	// SubagentsMaxConcurrent caps the concurrently active foreground
	// subagent children per session (graph-native HITL D12): over-cap Task
	// calls are rejected with a reason, never queued. Read at agent
	// assembly (internal/agentbuild seeds the agent's runs registry with
	// it); zero loads as DefaultSubagentsMaxConcurrent.
	SubagentsMaxConcurrent int `json:"subagents_max_concurrent"`
	// SubagentsOverCap picks the over-cap behavior for foreground Task
	// calls: "reject" (the D12 default) or "queue" at the child node.
	// Read at agent assembly together with SubagentsMaxConcurrent.
	SubagentsOverCap string `json:"subagents_over_cap"`
	// Idle SCV code indexing: when on, the server's idle driver runs the
	// SCV analyzer over each workspace after it stays quiet for
	// ScvIdleDelay minutes and injects the generated documents into the
	// memory engine (source "woca:scv"). ScvBin/ScvHome override the scv
	// executable and the SCV home the driver manages; empty autodetects
	// the binary and defaults the home to ~/.woca/scv. Read live by the
	// driver — no restart effect.
	ScvIdleIndex bool   `json:"scv_idle_index"`
	ScvIdleDelay int    `json:"scv_idle_delay"`
	ScvBin       string `json:"scv_bin"`
	ScvHome      string `json:"scv_home"`
	// Interactive apps: AppsEnabled gates the AppWrite tool and its builtin
	// authoring skill at toolset assembly (registered only when on — the
	// model has no awareness of the capability when off). AppsMaxBytes
	// bounds one app file, enforced at the write and again at the card's
	// read path; zero loads as DefaultAppsMaxBytes. Both apply to runs
	// assembled after the change — no mid-run revocation.
	AppsEnabled  bool `json:"apps_enabled"`
	AppsMaxBytes int  `json:"apps_max_bytes"`
	// Dynamic workflows: WorkflowsEnabled gates the workflow toolset and
	// its builtin authoring skill at toolset assembly (registered only
	// when on). WorkflowsMaxAgents caps concurrently running workflow
	// task sessions; WorkflowsQueueDepth bounds the pending task queue (a
	// deeper fan-out fails the run). ModelsMaxConcurrent caps in-flight
	// model requests per assembled agent (0 = unlimited, no limiter).
	WorkflowsEnabled    bool `json:"workflows_enabled"`
	WorkflowsMaxAgents  int  `json:"workflows_max_agents"`
	WorkflowsQueueDepth int  `json:"workflows_queue_depth"`
	ModelsMaxConcurrent int  `json:"models_max_concurrent"`
}

// Default returns the default settings: sqlite storage under ~/.woca.
// System 2 consolidation defaults on: it is the only door from L1 episodes
// into L2 facts (auto-retain writes episodes, never facts), and with the
// default offline classifier a cycle costs no LLM calls.
func Default() Settings {
	return Settings{
		Provider:               "anthropic",
		CheckpointBackend:      CheckpointSQLite,
		MemoryEngine:           MemoryEngineLadyM,
		LadyMAutoRetain:        true,
		LadyMSystem2:           true,
		AutoWake:               true,
		AutoWakeLimit:          DefaultAutoWakeLimit,
		SubagentsMaxConcurrent: DefaultSubagentsMaxConcurrent,
		ScvIdleDelay:           DefaultScvIdleDelay,
		AppsEnabled:            true,
		AppsMaxBytes:           DefaultAppsMaxBytes,
		SubagentsOverCap:       SubagentsOverCapReject,
		WorkflowsEnabled:       true,
		WorkflowsMaxAgents:     DefaultWorkflowsMaxAgents,
		WorkflowsQueueDepth:    DefaultWorkflowsQueueDepth,
	}
}

// Normalize fills empty fields with defaults and validates backend names.
func (s Settings) Normalize() (Settings, error) {
	out := s
	if out.Provider == "" {
		out.Provider = "anthropic"
	}
	switch out.Provider {
	case "anthropic", "openai":
	default:
		return out, fmt.Errorf("settings: unknown provider %q", out.Provider)
	}
	switch out.CheckpointBackend {
	case "", CheckpointNone:
		out.CheckpointBackend = CheckpointNone
	case CheckpointFile, CheckpointSQLite, CheckpointPostgres:
	default:
		return out, fmt.Errorf("settings: unknown checkpoint backend %q", out.CheckpointBackend)
	}
	switch out.MemoryEngine {
	case "":
		out.MemoryEngine = MemoryEngineLadyM
	case MemoryEngineLadyM, MemoryEngineNone, MemoryEngineRemote:
	default:
		return out, fmt.Errorf("settings: unknown memory engine %q", out.MemoryEngine)
	}
	switch out.LadyMEmbedding {
	case "":
		out.LadyMEmbedding = LadyMEmbeddingInherit
	case LadyMEmbeddingInherit, LadyMEmbeddingHashing, LadyMEmbeddingOpenAI, LadyMEmbeddingOllama, LadyMEmbeddingHTTP:
	default:
		return out, fmt.Errorf("settings: unknown ladym embedding %q", out.LadyMEmbedding)
	}
	switch out.LadyMLLM {
	case "":
		out.LadyMLLM = LadyMLLMInherit
	case LadyMLLMInherit, LadyMLLMNone:
	default:
		return out, fmt.Errorf("settings: unknown ladym llm %q", out.LadyMLLM)
	}
	if out.SandboxArchiveMaxBytes == 0 {
		out.SandboxArchiveMaxBytes = DefaultSandboxArchiveMaxBytes
	}
	switch out.SubagentsOverCap {
	case "":
		out.SubagentsOverCap = SubagentsOverCapReject
	case SubagentsOverCapReject, SubagentsOverCapQueue:
	default:
		return out, fmt.Errorf("settings: unknown subagent over-cap mode %q", out.SubagentsOverCap)
	}
	if out.WorkflowsMaxAgents == 0 {
		out.WorkflowsMaxAgents = DefaultWorkflowsMaxAgents
	}
	if out.WorkflowsQueueDepth == 0 {
		out.WorkflowsQueueDepth = DefaultWorkflowsQueueDepth
	}
	if out.LadyMTopK == 0 {
		out.LadyMTopK = DefaultLadyMTopK
	}
	if out.LadyMSystem2Interval == 0 {
		out.LadyMSystem2Interval = DefaultLadyMSystem2Interval
	}
	if out.AutoWakeLimit == 0 {
		out.AutoWakeLimit = DefaultAutoWakeLimit
	}
	if out.AutoWakeLimit < 0 {
		out.AutoWakeLimit = 0 // a stored negative is the unlimited spelling
	}
	if out.SubagentsMaxConcurrent <= 0 {
		out.SubagentsMaxConcurrent = DefaultSubagentsMaxConcurrent
	}
	if out.SubagentsMaxConcurrent > 64 {
		out.SubagentsMaxConcurrent = 64 // Apply validates writes; direct DB loads clamp too
	}
	if out.ScvIdleDelay <= 0 {
		out.ScvIdleDelay = DefaultScvIdleDelay
	}
	if out.ScvIdleDelay > MaxScvIdleDelay {
		out.ScvIdleDelay = MaxScvIdleDelay
	}
	if out.AppsMaxBytes == 0 {
		out.AppsMaxBytes = DefaultAppsMaxBytes
	}
	if out.AppsMaxBytes < MinAppsMaxBytes {
		out.AppsMaxBytes = MinAppsMaxBytes // Apply rejects out-of-range writes; direct DB loads clamp
	}
	if out.AppsMaxBytes > MaxAppsMaxBytes {
		out.AppsMaxBytes = MaxAppsMaxBytes
	}
	out.ScvBin = strings.TrimSpace(out.ScvBin)
	out.ScvHome = strings.TrimSpace(out.ScvHome)
	return out, nil
}

// Store reads and writes settings plus encrypted secrets in a woca database.

// formatNameList encodes a name list for the settings table ("[]" for empty
// so an empty selection round-trips).
func FormatNameList(list []string) string {
	if list == nil {
		list = []string{}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// q rewrites the single placeholder style used by woca queries: statements

func PostgresDSN(host, port, dbname, user, password string) string {
	if port == "" {
		port = "5432"
	}
	if dbname == "" {
		dbname = "woca"
	}
	u := "postgres://" + url.UserPassword(user, password).String() + "@" + host + ":" + port + "/" + dbname
	return u + "?sslmode=disable"
}

// CheckpointPostgresDSN assembles the checkpoint saver's DSN from the
// per-subsystem settings, falling back to the legacy postgres_url secret
// when no host is configured (older deployments).
func CheckpointPostgresDSN(cfg Settings, password string) string {
	if cfg.CheckpointPGHost == "" {
		return ""
	}
	return PostgresDSN(cfg.CheckpointPGHost, cfg.CheckpointPGPort, cfg.CheckpointPGDB, cfg.CheckpointPGUser, password)
}
