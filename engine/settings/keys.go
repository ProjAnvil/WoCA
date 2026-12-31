// settings/keys.go declares the managed settings keys, their help text,
// and secret classification, with the typed Apply/KeyValue parsing
// shared by the config CLI and the web settings API.

package settings

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Setting keys shared by `woca config`, the TUI /settings command, and the
// web settings API. Secret keys are stored encrypted in the secrets table.
const (
	KeyProvider               = "provider"
	KeyModel                  = "model"
	KeyMaxTokens              = "max-tokens"
	KeyTemperature            = "temperature"
	KeyThinkingBudget         = "thinking-budget"
	KeyAnthropicBaseURL       = "anthropic-base-url"
	KeyOpenAIBaseURL          = "openai-base-url"
	KeyAnthropicAPIKey        = "anthropic-api-key"
	KeyOpenAIAPIKey           = "openai-api-key"
	KeyClaudeSkills           = "claude-skills"
	KeyClaudeMCP              = "claude-mcp"
	KeyBuiltinPlugins         = "builtin-plugins"
	KeyBuiltinSkills          = "builtin-skills"
	KeyDisabledPlugins        = "disabled-plugins"
	KeyCheckpoint             = "checkpoint"
	KeyCheckpointDir          = "checkpoint-dir"
	KeyPostgresURL            = "postgres-url"
	KeyMemoryEngine           = "memory-engine"
	KeyLadyMDBPath            = "ladym-db-path"
	KeyLadyMEmbedding         = "ladym-embedding"
	KeyLadyMEmbeddingModel    = "ladym-embedding-model"
	KeyLadyMEmbeddingBaseURL  = "ladym-embedding-base-url"
	KeyLadyMEmbeddingAPIKey   = "ladym-embedding-api-key"
	KeyLadyMLLM               = "ladym-llm"
	KeyLadyMAutoRetain        = "ladym-autoretain"
	KeyLadyMTopK              = "ladym-topk"
	KeyLadyMSystem2           = "ladym-system2"
	KeyLadyMSystem2Interval   = "ladym-system2-interval"
	KeyLadyMEndpoint          = "ladym-endpoint"
	KeyLadyMAPIUsername       = "ladym-api-username"
	KeyLadyMAPIPassword       = "ladym-api-password"
	KeyDebugLog               = "debug-log"
	KeyMsgPlaneMode           = "msg-plane-mode"
	KeyCheckpointPGHost       = "checkpoint-pg-host"
	KeyCheckpointPGPort       = "checkpoint-pg-port"
	KeyCheckpointPGDB         = "checkpoint-pg-db"
	KeyCheckpointPGUser       = "checkpoint-pg-user"
	KeyMsgPlaneNATSURL        = "msg-plane-nats-url"
	KeyMsgPlaneSubject        = "msg-plane-subject"
	KeyModelWhitelist         = "model-whitelist"
	KeyOutputStyle            = "output-style"
	KeyRelayURL               = "relay-url"
	KeyLangfuseEnabled        = "langfuse-enabled"
	KeyLangfuseBaseURL        = "langfuse-base-url"
	KeyLangfusePublicKey      = "langfuse-public-key"
	KeyLangfuseSecretKey      = "langfuse-secret-key"
	KeySandboxArchiveMaxBytes = "sandbox-archive-max-bytes"
	// Local VM sandbox (personal edition, Apple's container framework):
	// when enabled, serve runs execute their agent-visible commands inside
	// a per-run Linux micro-VM with the workspace bind-mounted and no
	// network egress. The image key overrides the sandbox's OCI image.
	KeyLocalSandboxEnabled = "local-sandbox-enabled"
	KeyLocalSandboxImage   = "local-sandbox-image"
	// Idle wake driver (background loop closure): auto-wake re-runs the
	// agent on queued notifications while idle; auto-wake-limit caps the
	// wake chain (a user-initiated run resets it).
	KeyAutoWake      = "auto-wake"
	KeyAutoWakeLimit = "auto-wake-limit"
	// Subagent concurrency cap (graph-native HITL D12): the maximum
	// concurrently active foreground subagent children per session; over-cap
	// Task calls are rejected with a reason, never queued.
	KeySubagentsMaxConcurrent = "subagents.max-concurrent"
	// Web search. The provider list carries the enable/disable state: a
	// backend is on when its id is present, so an enterprise overlay can
	// pin the exact allowed set by listing it. The id vocabulary lives in
	// searchproviders.go (arch-cleanup F6: settings must not import the
	// websearch capability package).
	KeySearchProviders       = "search-providers"
	KeySearchSearXNGEndpoint = "search-searxng-endpoint"
	KeySearchCustomEndpoint  = "search-custom-endpoint"
	KeySearchCustomKey       = "search-custom-key"
	KeySearchAllowedDomains  = "search-allowed-domains"
	KeySearchDeniedDomains   = "search-denied-domains"
	// Idle SCV code indexing (LadyM v0.11.0 dropped its code indexer; code
	// structure comes from SCV): the driver indexes quiet workspaces and
	// injects the generated documents into the memory engine.
	KeyScvIdleIndex = "scv-idle-index"
	KeyScvIdleDelay = "scv-idle-delay"
	KeyScvBin       = "scv-bin"
	KeyScvHome      = "scv-home"
	// Interactive apps (AppWrite tool + inline app cards): apps-enabled
	// gates the capability unit at toolset assembly (tool and authoring
	// skill register only when on); apps-max-bytes bounds one app file,
	// enforced at the write and again at the card's read path.
	KeyAppsEnabled  = "apps-enabled"
	KeyAppsMaxBytes = "apps-max-bytes"
	// Dynamic workflows: workflows.enabled gates the workflow toolset and
	// its authoring skill at assembly (the same capability-unit shape as
	// apps-enabled); workflows.max-agents caps concurrently running
	// workflow task sessions; workflows.queue-depth bounds the pending
	// task queue — a fan-out deeper than the queue fails the run, never a
	// silent trim.
	KeyWorkflowsEnabled    = "workflows.enabled"
	KeyWorkflowsMaxAgents  = "workflows.max-agents"
	KeyWorkflowsQueueDepth = "workflows.queue-depth"
	// Model-call concurrency: models.max-concurrent caps in-flight model
	// requests per assembled agent (0 = unlimited); over-cap calls queue.
	KeyModelsMaxConcurrent = "models.max-concurrent"
	// subagents.over-cap picks what a foreground Task over
	// subagents.max-concurrent does: reject (the D12 default) or queue at
	// the child node until a slot frees.
	KeySubagentsOverCap = "subagents.over-cap"
)

// DefaultAppsMaxBytes is the default size cap of one interactive app file
// (256 KiB); Min/MaxAppsMaxBytes bound the settable range (64 KiB–2 MiB).
const (
	DefaultAppsMaxBytes = 262144
	MinAppsMaxBytes     = 65536
	MaxAppsMaxBytes     = 2097152
)

// DefaultScvIdleDelay is the quiet window in minutes before the idle
// driver indexes a workspace; MaxScvIdleDelay bounds it from above.
const (
	DefaultScvIdleDelay = 15
	MaxScvIdleDelay     = 240
)

// DefaultSandboxArchiveMaxBytes is the default workspace-archive size cap
// for the worker's sandbox round-trip (512 MiB, design §10.3 m-7).
const DefaultSandboxArchiveMaxBytes int64 = 536870912

// Output-style names (the system prompt's answer-presentation presets).
//
// Ownership (same rule as the web-search provider ids, arch-cleanup F6):
// the vocabulary lives here, hardcoded, because Apply must reject unknown
// style names on write and the storage layer must not import the
// prompt-building package (engine/prompt) to learn them. The prompt side
// keeps its own registry in engine/prompt/outputstyles.go; the drift test
// there (TestStyleNamesMatchSettingsVocabulary) fails when the two lists
// diverge, so a style added to the prompt without this list is a test
// failure, not a runtime surprise.
const (
	OutputStyleDefault     = "default"
	OutputStyleConcise     = "concise"
	OutputStyleExplanatory = "explanatory"
	OutputStyleLearning    = "learning"
)

// KnownOutputStyles lists the style names accepted in output-style, in the
// prompt registry's display order.
func KnownOutputStyles() []string {
	return []string{
		OutputStyleDefault,
		OutputStyleConcise,
		OutputStyleExplanatory,
		OutputStyleLearning,
	}
}

// DefaultMsgPlaneSubject is the default run-dispatch notification subject.
// It mirrors the message plane's own constant so the settings surface does
// not depend on the enterprise plane package.
const DefaultMsgPlaneSubject = "runs.dispatch"

// DefaultAutoWakeLimit is the default cap on chained auto-wake runs. A
// stored 0 (or absent row) loads as this default; a stored negative value
// loads as 0 = unlimited.
const DefaultAutoWakeLimit = 20

// DefaultSubagentsMaxConcurrent is the default foreground-subagent
// concurrency cap (graph-native HITL D12): 8 concurrently active children
// per session. A stored 0 (or absent row) loads as this default.
const DefaultSubagentsMaxConcurrent = 8

// MaxSubagentsConcurrent bounds subagents.max-concurrent from above: each
// active child is a full agent graph, so an unbounded cap would let one
// session fan out without limit.
const MaxSubagentsConcurrent = 64

// Workflow-plane bounds: max-agents caps concurrently running workflow
// task sessions; queue-depth bounds the pending task queue.
const (
	DefaultWorkflowsMaxAgents  = 8
	MaxWorkflowsMaxAgents      = 64
	DefaultWorkflowsQueueDepth = 256
	MinWorkflowsQueueDepth     = 1
	MaxWorkflowsQueueDepth     = 4096
)

// MaxModelsMaxConcurrent bounds models.max-concurrent from above; 0 means
// unlimited (the default — no limiter is installed).
const MaxModelsMaxConcurrent = 128

// Subagent over-cap modes.
const (
	SubagentsOverCapReject = "reject"
	SubagentsOverCapQueue  = "queue"
)

// KeyNames lists all settable keys in display order.
func KeyNames() []string {
	return []string{
		KeyProvider, KeyModel, KeyMaxTokens, KeyTemperature, KeyThinkingBudget,
		KeyAnthropicBaseURL, KeyOpenAIBaseURL,
		KeyAnthropicAPIKey, KeyOpenAIAPIKey,
		KeyClaudeSkills, KeyClaudeMCP, KeyBuiltinPlugins, KeyBuiltinSkills,
		KeyDisabledPlugins,
		KeyCheckpoint, KeyCheckpointDir, KeyPostgresURL, KeyOutputStyle,
		KeyMemoryEngine, KeyLadyMDBPath, KeyLadyMEmbedding, KeyLadyMEmbeddingModel,
		KeyLadyMEmbeddingBaseURL, KeyLadyMEmbeddingAPIKey, KeyLadyMLLM, KeyLadyMAutoRetain,
		KeyLadyMTopK, KeyLadyMSystem2, KeyLadyMSystem2Interval,
		KeyLadyMEndpoint, KeyLadyMAPIUsername, KeyLadyMAPIPassword,
		KeyDebugLog,
		KeyMsgPlaneMode, KeyMsgPlaneNATSURL, KeyMsgPlaneSubject,
		KeyCheckpointPGHost, KeyCheckpointPGPort, KeyCheckpointPGDB, KeyCheckpointPGUser,
		KeyLangfuseEnabled, KeyLangfuseBaseURL, KeyLangfusePublicKey, KeyLangfuseSecretKey,
		KeySandboxArchiveMaxBytes,
		KeyLocalSandboxEnabled, KeyLocalSandboxImage,
		KeyAutoWake, KeyAutoWakeLimit,
		KeySubagentsMaxConcurrent,
		KeySearchProviders, KeySearchSearXNGEndpoint, KeySearchCustomEndpoint,
		KeySearchCustomKey, KeySearchAllowedDomains, KeySearchDeniedDomains,
		KeyScvIdleIndex, KeyScvIdleDelay, KeyScvBin, KeyScvHome,
		KeyAppsEnabled, KeyAppsMaxBytes,
		KeyWorkflowsEnabled, KeyWorkflowsMaxAgents, KeyWorkflowsQueueDepth,
		KeyModelsMaxConcurrent, KeySubagentsOverCap,
	}
}

// SecretFor maps a setting key to its secret name; ok is false for
// non-secret keys.
func SecretFor(key string) (string, bool) {
	switch key {
	case KeyAnthropicAPIKey:
		return SecretAnthropicAPIKey, true
	case KeyOpenAIAPIKey:
		return SecretOpenAIAPIKey, true
	case KeyPostgresURL:
		return SecretPostgresURL, true
	case KeyLadyMEmbeddingAPIKey:
		return SecretLadyMEmbeddingAPIKey, true
	case KeyLadyMAPIPassword:
		return SecretLadyMAPIPassword, true
	case "checkpoint-pg-password":
		return SecretCheckpointPGPassword, true
	case KeyLangfuseSecretKey:
		return SecretLangfuseSecretKey, true
	case KeySearchCustomKey:
		return SecretSearchCustomKey, true
	}
	return "", false
}

// ManagedSecretKeys maps the config-package wire keys to the secret names
// they deliver. One table, two consumers: the config plane (sender) and
// the bridge's applyManaged (receiver) — a secret that exists on only one
// side would silently drop from deliveries, so the vocabulary lives here.
var ManagedSecretKeys = map[string]string{
	"anthropic-api-key":      SecretAnthropicAPIKey,
	"openai-api-key":         SecretOpenAIAPIKey,
	"checkpoint-pg-password": SecretCheckpointPGPassword,
	"ladym-api-password":     SecretLadyMAPIPassword,
	"langfuse-secret-key":    SecretLangfuseSecretKey,
	"search-custom-key":      SecretSearchCustomKey,
}

// KeyHelp returns a short usage line for a key.
func KeyHelp(key string) string {
	switch key {
	case KeyProvider:
		return "provider: anthropic | openai (vendor gateways ride a standard provider plus base-url)"
	case KeyModel:
		return "default model name (e.g. claude-sonnet-4-5, gpt-4o, glm-4.6, deepseek-chat)"
	case KeyMaxTokens:
		return "max output tokens (> 0)"
	case KeyTemperature:
		return "sampling temperature (0-2)"
	case KeyThinkingBudget:
		return "extended-thinking budget in tokens (0-31999; 0 = off; provider-mapped)"
	case KeyAnthropicBaseURL:
		return "anthropic API base URL"
	case KeyOpenAIBaseURL:
		return "openai API base URL"
	case KeyAnthropicAPIKey:
		return "anthropic API key (stored encrypted)"
	case KeyOpenAIAPIKey:
		return "openai API key (stored encrypted)"
	case KeyClaudeSkills:
		return "enabled ~/.claude skill names as a JSON array"
	case KeyClaudeMCP:
		return "enabled ~/.claude.json MCP server names as a JSON array (connected at startup)"
	case KeyBuiltinPlugins:
		return "enabled built-in tool plugins as a JSON array (browser, pdf, office; runtime installed from Settings → Plugins)"
	case KeyBuiltinSkills:
		return "allowlist of built-in method skills as a JSON array (empty = all; user/workspace skills of the same name shadow them)"
	case KeyDisabledPlugins:
		return "installed plugin names skipped at load as a JSON array (empty = all enabled; see /plugins)"
	case KeyCheckpoint:
		return "checkpoint backend: none | file | sqlite | postgres (default sqlite; file keeps a sqlite checkpoints.db inside checkpoint-dir)"
	case KeyCheckpointDir:
		return "directory for the file checkpoint backend"
	case KeyOutputStyle:
		return "answer presentation style: default | concise | explanatory | learning (applies to sessions started after a restart; the TUI /output-style command switches live)"
	case KeyPostgresURL:
		return "postgres DSN for postgres backends (stored encrypted)"
	case KeyMemoryEngine:
		return "factual memory engine: ladym | remote | none (default ladym personal, remote for enterprise deployments)"
	case KeyLadyMDBPath:
		return "ladym sqlite db path (default ~/.woca/ladym.db)"
	case KeyLadyMEmbedding:
		return "embedding: inherit | hashing | openai | ollama | http (default inherit)"
	case KeyLadyMEmbeddingModel:
		return "embedding model (openai default text-embedding-3-small)"
	case KeyLadyMEmbeddingBaseURL:
		return "embedding base URL (inherit uses openai-base-url)"
	case KeyLadyMEmbeddingAPIKey:
		return "embedding API key (stored encrypted; empty inherits openai-api-key)"
	case KeyLadyMLLM:
		return "offline consolidation LLM: inherit | none (default inherit)"
	case KeyLadyMAutoRetain:
		return "auto-remember each run's Q/A and record an episode: true | false"
	case KeyLadyMTopK:
		return "recall top-k per model turn (1-20, default 6)"
	case KeyLadyMSystem2:
		return "background consolidation after runs (uses LLM): true | false"
	case KeyLadyMSystem2Interval:
		return "min seconds between System 2 cycles per workspace (>=60, default 300)"
	case KeyLadyMEndpoint:
		return "ladyM enterprise API endpoint (scheme://host:port); required when memory-engine is remote"
	case KeyLadyMAPIUsername:
		return "ladyM enterprise API username (Basic auth users table)"
	case KeyLadyMAPIPassword:
		return "ladyM enterprise API password (stored encrypted)"
	case KeyDebugLog:
		return "harness observability log (graph/state/session/message traces to ~/.woca/logs): true | false"
	case KeyMsgPlaneMode:
		return "run dispatch message plane: pg | pg+nats (default pg; pg+nats adds NATS dispatch notifications on top of the PG queue)"
	case KeyMsgPlaneNATSURL:
		return "NATS server URL for pg+nats mode (nats://host:port)"
	case KeyMsgPlaneSubject:
		return "dispatch notification subject (default runs.dispatch)"
	case KeyModelWhitelist:
		return "config-plane model allowlist (comma-separated model ids; empty = unrestricted; managed-only)"
	case KeyCheckpointPGHost:
		return "checkpoint postgres host (shown when checkpoint backend is postgres; password goes in the checkpoint-pg-password secret)"
	case KeyCheckpointPGPort:
		return "checkpoint postgres port (default 5432)"
	case KeyCheckpointPGDB:
		return "checkpoint postgres database (default woca)"
	case KeyCheckpointPGUser:
		return "checkpoint postgres user"
	case KeyLangfuseEnabled:
		return "langfuse observability plugin: true | false (personal forms; enterprise forms receive it from the console)"
	case KeyLangfuseBaseURL:
		return "langfuse base URL (scheme://host, e.g. https://cloud.langfuse.com)"
	case KeyLangfusePublicKey:
		return "langfuse public API key (pk-lf-…)"
	case KeyLangfuseSecretKey:
		return "langfuse secret API key (stored encrypted)"
	case KeySandboxArchiveMaxBytes:
		return "max bytes of the workspace tar.gz the worker uploads to / downloads from a sandbox (default 536870912 = 512 MiB)"
	case KeyLocalSandboxEnabled:
		return "run serve-session commands inside a per-run local Linux VM sandbox (Apple container; macOS on Apple Silicon): true | false"
	case KeyLocalSandboxImage:
		return "OCI image for the local VM sandbox (empty = docker.io/library/debian:bookworm-slim)"
	case KeyAutoWake:
		return "start a run automatically when notifications arrive while idle: true | false"
	case KeyAutoWakeLimit:
		return "max chained auto-wake runs before capping (a user run resets the chain; set -1 for unlimited; default 20)"
	case KeySubagentsMaxConcurrent:
		return "max concurrently active foreground subagent children per session (1-64, default 8; see subagents.over-cap for the over-cap behavior)"
	case KeySearchProviders:
		return "web-search backends in failover order as a JSON array (ddg-html, ddg-lite, searxng, tavily, custom); a backend is enabled by being listed"
	case KeySearchSearXNGEndpoint:
		return "base URL of the SearXNG instance used by the searxng web-search backend (for example https://searx.internal.example.com)"
	case KeySearchCustomEndpoint:
		return "JSON web-search API endpoint for the custom backend (the --search-api surface)"
	case KeySearchCustomKey:
		return "bearer key for search-custom-endpoint (stored encrypted)"
	case KeySearchAllowedDomains:
		return "web-search results are limited to these hosts; empty means unrestricted"
	case KeySearchDeniedDomains:
		return "web-search results from these hosts are dropped; wins over search-allowed-domains"
	case KeyScvIdleIndex:
		return "index quiet workspaces with SCV and inject the documents into memory: true | false"
	case KeyScvIdleDelay:
		return "quiet minutes before a workspace is indexed (1-240, default 15)"
	case KeyScvBin:
		return "scv executable path override (empty = autodetect $SCV_HOME/bin/scv, ~/.scv-native/bin/scv, PATH)"
	case KeyScvHome:
		return "SCV home the idle driver manages (empty = ~/.woca/scv)"
	case KeyAppsEnabled:
		return "enable the AppWrite tool and interactive app cards in chat answers: true | false"
	case KeyAppsMaxBytes:
		return "maximum size in bytes of one interactive app file (65536-2097152, default 262144 = 256 KiB)"
	case KeyWorkflowsEnabled:
		return "enable the workflow toolset (graph authoring tool + builtin skill) in assembled runs: true | false"
	case KeyWorkflowsMaxAgents:
		return "max concurrently running workflow task sessions (1-64, default 8)"
	case KeyWorkflowsQueueDepth:
		return "max pending workflow tasks in the queue (1-4096, default 256); a deeper fan-out fails the run, never a silent trim"
	case KeyModelsMaxConcurrent:
		return "max in-flight model requests per assembled agent (0-128, 0 = unlimited, default 0); over-cap calls queue"
	case KeySubagentsOverCap:
		return "what a foreground Task over subagents.max-concurrent does: reject (default) or queue"
	}
	return "unknown key"
}

// Apply sets cfg's field for key to value, validating enums and numbers.
func Apply(cfg *Settings, key, value string) error {
	value = strings.TrimSpace(value)
	switch key {
	case KeyProvider:
		switch value {
		case "anthropic", "openai":
		default:
			return fmt.Errorf("provider must be anthropic or openai (vendor gateways ride a standard provider plus base-url), got %q", value)
		}
		cfg.Provider = value
	case KeyModel:
		cfg.Model = value
	case KeyMaxTokens:
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("max-tokens must be a positive integer, got %q", value)
		}
		cfg.MaxTokens = n
	case KeyTemperature:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || f < 0 || f > 2 {
			return fmt.Errorf("temperature must be a number in [0,2], got %q", value)
		}
		cfg.Temperature = f
	case KeyThinkingBudget:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > MaxThinkingBudget {
			return fmt.Errorf("thinking-budget must be an integer in [0,%d], got %q", MaxThinkingBudget, value)
		}
		cfg.ThinkingBudget = n
	case KeyAnthropicBaseURL:
		cfg.AnthropicBaseURL = value
	case KeyOpenAIBaseURL:
		cfg.OpenAIBaseURL = value
	case KeyAnthropicAPIKey, KeyOpenAIAPIKey, KeyPostgresURL, KeyLadyMEmbeddingAPIKey, KeyLangfuseSecretKey, KeySearchCustomKey:
		return fmt.Errorf("%s is a secret; use SetSecret", key)
	case KeyClaudeSkills:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.ClaudeSkills = list
	case KeyClaudeMCP:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.ClaudeMCP = list
	case KeyBuiltinPlugins:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.BuiltinPlugins = list
	case KeyBuiltinSkills:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.BuiltinSkills = list
	case KeyDisabledPlugins:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.DisabledPlugins = list
	case KeyCheckpoint:
		switch value {
		case CheckpointNone, CheckpointFile, CheckpointSQLite, CheckpointPostgres:
		default:
			return fmt.Errorf("checkpoint must be none|file|sqlite|postgres, got %q", value)
		}
		cfg.CheckpointBackend = value
	case KeyCheckpointDir:
		cfg.CheckpointDir = value
	case KeyOutputStyle:
		// Fail-closed on writes, tolerant on reads: a typo is rejected here
		// rather than silently skipping the style section, while a stored
		// unknown value (a style removed in a newer woca) still loads —
		// Normalize deliberately leaves OutputStyle as-is.
		switch value {
		case "", OutputStyleDefault, OutputStyleConcise, OutputStyleExplanatory, OutputStyleLearning:
		default:
			return fmt.Errorf("output-style must be one of %s, got %q", strings.Join(KnownOutputStyles(), " | "), value)
		}
		cfg.OutputStyle = value
	case KeyMemoryEngine:
		switch value {
		case MemoryEngineLadyM, MemoryEngineNone, MemoryEngineRemote:
		default:
			return fmt.Errorf("memory-engine must be ladym|none|remote, got %q", value)
		}
		cfg.MemoryEngine = value
	case KeyLadyMDBPath:
		cfg.LadyMDBPath = value
	case KeyLadyMEmbedding:
		switch value {
		case LadyMEmbeddingInherit, LadyMEmbeddingHashing, LadyMEmbeddingOpenAI, LadyMEmbeddingOllama, LadyMEmbeddingHTTP:
		default:
			return fmt.Errorf("ladym-embedding must be inherit|hashing|openai|ollama|http, got %q", value)
		}
		cfg.LadyMEmbedding = value
	case KeyLadyMEmbeddingModel:
		cfg.LadyMEmbeddingModel = value
	case KeyLadyMEmbeddingBaseURL:
		cfg.LadyMEmbeddingBaseURL = value
	case KeyLadyMLLM:
		switch value {
		case LadyMLLMInherit, LadyMLLMNone:
		default:
			return fmt.Errorf("ladym-llm must be inherit|none, got %q", value)
		}
		cfg.LadyMLLM = value
	case KeyLadyMAutoRetain:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.LadyMAutoRetain = b
	case KeyLadyMTopK:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > MaxLadyMTopK {
			return fmt.Errorf("ladym-topk must be an integer in [1,%d], got %q", MaxLadyMTopK, value)
		}
		cfg.LadyMTopK = n
	case KeyLadyMSystem2:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.LadyMSystem2 = b
	case KeyLadyMSystem2Interval:
		n, err := strconv.Atoi(value)
		if err != nil || n < MinLadyMSystem2Interval {
			return fmt.Errorf("ladym-system2-interval must be an integer >= %d, got %q", MinLadyMSystem2Interval, value)
		}
		cfg.LadyMSystem2Interval = n
	case KeyLadyMEndpoint:
		if value != "" && !strings.Contains(value, "://") {
			return fmt.Errorf("ladym-endpoint must be scheme://host:port, got %q", value)
		}
		cfg.LadyMEndpoint = value
	case KeyLadyMAPIUsername:
		cfg.LadyMAPIUsername = value
	case KeyDebugLog:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.DebugLog = b
	case KeyMsgPlaneMode:
		switch value {
		case "", "pg", "pg+nats":
		default:
			return fmt.Errorf("msg-plane-mode must be pg or pg+nats, got %q", value)
		}
		cfg.MsgPlaneMode = value
	case KeyMsgPlaneNATSURL:
		if value != "" && !strings.Contains(value, "://") {
			return fmt.Errorf("msg-plane-nats-url must be nats://host:port, got %q", value)
		}
		cfg.MsgPlaneNATSURL = value
	case KeyModelWhitelist:
		cfg.ModelWhitelist = value
	case KeyMsgPlaneSubject:
		cfg.MsgPlaneSubject = value
	case KeyCheckpointPGHost:
		cfg.CheckpointPGHost = value
	case KeyCheckpointPGPort:
		if value != "" {
			if n, err := strconv.Atoi(value); err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("checkpoint-pg-port must be an integer in [1,65535], got %q", value)
			}
		}
		cfg.CheckpointPGPort = value
	case KeyCheckpointPGDB:
		cfg.CheckpointPGDB = value
	case KeyCheckpointPGUser:
		cfg.CheckpointPGUser = value
	case KeyLangfuseEnabled:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.LangfuseEnabled = b
	case KeyLangfuseBaseURL:
		if value != "" && !strings.Contains(value, "://") {
			return fmt.Errorf("langfuse-base-url must be scheme://host, got %q", value)
		}
		cfg.LangfuseBaseURL = value
	case KeyLangfusePublicKey:
		cfg.LangfusePublicKey = value
	case KeyRelayURL:
		if value != "" {
			if !strings.Contains(value, "://") {
				return fmt.Errorf("relay-url must be scheme://host, got %q", value)
			}
			if err := checkRelayURLTLS(value); err != nil {
				return err
			}
		}
		cfg.RelayURL = value
	case KeySandboxArchiveMaxBytes:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n <= 0 {
			return fmt.Errorf("sandbox-archive-max-bytes must be a positive integer, got %q", value)
		}
		cfg.SandboxArchiveMaxBytes = n
	case KeyLocalSandboxEnabled:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.LocalSandboxEnabled = b
	case KeyLocalSandboxImage:
		if strings.ContainsAny(value, " \t") {
			return fmt.Errorf("local-sandbox-image must be a single image reference, got %q", value)
		}
		cfg.LocalSandboxImage = value
	case KeyAutoWake:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.AutoWake = b
	case KeyAutoWakeLimit:
		// Any integer is valid: 0 falls back to the default on load, and a
		// negative value is the stored spelling of "unlimited" (loads as 0).
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("auto-wake-limit must be an integer, got %q", value)
		}
		cfg.AutoWakeLimit = n
	case KeyScvIdleIndex:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.ScvIdleIndex = b
	case KeyScvIdleDelay:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > MaxScvIdleDelay {
			return fmt.Errorf("scv-idle-delay must be an integer in [1,%d], got %q", MaxScvIdleDelay, value)
		}
		cfg.ScvIdleDelay = n
	case KeyScvBin:
		cfg.ScvBin = value
	case KeyScvHome:
		cfg.ScvHome = value
	case KeyAppsEnabled:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.AppsEnabled = b
	case KeyAppsMaxBytes:
		n, err := strconv.Atoi(value)
		if err != nil || n < MinAppsMaxBytes || n > MaxAppsMaxBytes {
			return fmt.Errorf("apps-max-bytes must be an integer in [%d,%d], got %q", MinAppsMaxBytes, MaxAppsMaxBytes, value)
		}
		cfg.AppsMaxBytes = n
	case KeySubagentsMaxConcurrent:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > MaxSubagentsConcurrent {
			return fmt.Errorf("subagents.max-concurrent must be an integer in [1,%d], got %q", MaxSubagentsConcurrent, value)
		}
		cfg.SubagentsMaxConcurrent = n
	case KeyWorkflowsEnabled:
		b, err := ParseBool(value)
		if err != nil {
			return err
		}
		cfg.WorkflowsEnabled = b
	case KeyWorkflowsMaxAgents:
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > MaxWorkflowsMaxAgents {
			return fmt.Errorf("workflows.max-agents must be an integer in [1,%d], got %q", MaxWorkflowsMaxAgents, value)
		}
		cfg.WorkflowsMaxAgents = n
	case KeyWorkflowsQueueDepth:
		n, err := strconv.Atoi(value)
		if err != nil || n < MinWorkflowsQueueDepth || n > MaxWorkflowsQueueDepth {
			return fmt.Errorf("workflows.queue-depth must be an integer in [%d,%d], got %q", MinWorkflowsQueueDepth, MaxWorkflowsQueueDepth, value)
		}
		cfg.WorkflowsQueueDepth = n
	case KeyModelsMaxConcurrent:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 || n > MaxModelsMaxConcurrent {
			return fmt.Errorf("models.max-concurrent must be an integer in [0,%d], got %q", MaxModelsMaxConcurrent, value)
		}
		cfg.ModelsMaxConcurrent = n
	case KeySubagentsOverCap:
		switch value {
		case SubagentsOverCapReject, SubagentsOverCapQueue:
			cfg.SubagentsOverCap = value
		default:
			return fmt.Errorf("subagents.over-cap must be %q or %q, got %q", SubagentsOverCapReject, SubagentsOverCapQueue, value)
		}
	case KeySearchProviders:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		// Unknown ids are rejected so a typo cannot silently disable the
		// whole chain — the same rule the plugin API applies.
		known := map[string]bool{}
		for _, id := range KnownSearchProviderIDs() {
			known[id] = true
		}
		seen := map[string]bool{}
		for _, id := range list {
			if !known[id] {
				return fmt.Errorf("unknown web-search provider %q; known: %s",
					id, strings.Join(KnownSearchProviderIDs(), ", "))
			}
			if seen[id] {
				return fmt.Errorf("web-search provider %q listed twice", id)
			}
			seen[id] = true
		}
		cfg.SearchProviders = list
	case KeySearchSearXNGEndpoint, KeySearchCustomEndpoint:
		if err := checkSearchEndpoint(key, value); err != nil {
			return err
		}
		if key == KeySearchSearXNGEndpoint {
			cfg.SearchSearXNGEndpoint = value
		} else {
			cfg.SearchCustomEndpoint = value
		}
	case KeySearchAllowedDomains:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.SearchAllowedDomains = list
	case KeySearchDeniedDomains:
		list, err := ParseNameList(value)
		if err != nil {
			return err
		}
		cfg.SearchDeniedDomains = list
	default:
		return fmt.Errorf("unknown settings key %q", key)
	}
	return nil
}

// checkSearchEndpoint validates a web-search endpoint. Unlike the relay URL
// these are reached over the open internet, so the TLS red line does not
// apply; what matters is that the value parses as an http(s) URL, because a
// garbage endpoint only shows up later as an opaque fetch failure.
func checkSearchEndpoint(key, value string) error {
	if value == "" {
		return nil // clearing is allowed
	}
	u, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("%s must be a valid URL, got %q", key, value)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s must use http or https, got %q", key, value)
	}
	if u.Host == "" {
		return fmt.Errorf("%s is missing a host, got %q", key, value)
	}
	return nil
}

// checkRelayURLTLS enforces the TLS fail-closed red line for the personal
// relay (same spirit as internal/relay.CheckBind): the wcr_ key rides
// every tunnel poll as a Bearer credential, so a plain-HTTP relay URL on a
// non-loopback host would send the entire trust credential in cleartext.
// Loopback http stays legal for development. Enforced here — the Apply
// choke point — so `woca relay connect`, `woca config set relay-url`, and
// the web settings API all refuse it. (The WOCA_RELAY_URL environment
// path bypasses Apply by design: an explicit operator choice, like
// --insecure.)
func checkRelayURLTLS(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("relay-url %q: %w", raw, err)
	}
	if u.Scheme != "http" {
		return nil
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("relay-url %q is plain HTTP on a non-loopback host: the relay key would travel in cleartext — use https:// (TLS)", raw)
}

// Describe renders the settings for terminals: one line per key, secrets
// masked. secretSet reports whether a secret name is stored.
func Describe(cfg Settings, secretSet func(string) bool, dbPath string) string {
	mask := func(name string) string {
		if secretSet(name) {
			return "(set, encrypted)"
		}
		return "(not set)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "database: %s\n", dbPath)
	fmt.Fprintf(&b, "provider: %s\n", cfg.Provider)
	fmt.Fprintf(&b, "model: %s\n", orDefault(cfg.Model, "(provider default)"))
	fmt.Fprintf(&b, "max-tokens: %s\n", orDefault(strconv.Itoa(cfg.MaxTokens), "(default)"))
	fmt.Fprintf(&b, "temperature: %s\n", orDefault(strconv.FormatFloat(cfg.Temperature, 'f', -1, 64), "(default)"))
	fmt.Fprintf(&b, "thinking-budget: %s\n", orDefault(strconv.Itoa(cfg.ThinkingBudget), "0 (off)"))
	fmt.Fprintf(&b, "anthropic-base-url: %s\n", orDefault(cfg.AnthropicBaseURL, "(default)"))
	fmt.Fprintf(&b, "openai-base-url: %s\n", orDefault(cfg.OpenAIBaseURL, "(default)"))
	fmt.Fprintf(&b, "anthropic-api-key: %s\n", mask(SecretAnthropicAPIKey))
	fmt.Fprintf(&b, "openai-api-key: %s\n", mask(SecretOpenAIAPIKey))
	fmt.Fprintf(&b, "claude-skills: %s\n", orDefault(FormatNameList(cfg.ClaudeSkills), "(none)"))
	fmt.Fprintf(&b, "claude-mcp: %s\n", orDefault(FormatNameList(cfg.ClaudeMCP), "(none)"))
	fmt.Fprintf(&b, "builtin-plugins: %s\n", orDefault(FormatNameList(cfg.BuiltinPlugins), "(none)"))
	fmt.Fprintf(&b, "builtin-skills: %s\n", orDefault(FormatNameList(cfg.BuiltinSkills), "(all)"))
	fmt.Fprintf(&b, "disabled-plugins: %s\n", orDefault(FormatNameList(cfg.DisabledPlugins), "(none)"))
	fmt.Fprintf(&b, "checkpoint: %s\n", orDefault(cfg.CheckpointBackend, CheckpointSQLite))
	fmt.Fprintf(&b, "checkpoint-dir: %s\n", orDefault(cfg.CheckpointDir, "(default)"))
	fmt.Fprintf(&b, "postgres-url: %s\n", mask(SecretPostgresURL))
	fmt.Fprintf(&b, "memory-engine: %s\n", orDefault(cfg.MemoryEngine, MemoryEngineLadyM))
	fmt.Fprintf(&b, "ladym-db-path: %s\n", orDefault(cfg.LadyMDBPath, "(default ~/.woca/ladym.db)"))
	fmt.Fprintf(&b, "ladym-embedding: %s\n", orDefault(cfg.LadyMEmbedding, LadyMEmbeddingInherit))
	fmt.Fprintf(&b, "ladym-embedding-model: %s\n", orDefault(cfg.LadyMEmbeddingModel, "(default)"))
	fmt.Fprintf(&b, "ladym-embedding-base-url: %s\n", orDefault(cfg.LadyMEmbeddingBaseURL, "(inherit)"))
	fmt.Fprintf(&b, "ladym-embedding-api-key: %s\n", mask(SecretLadyMEmbeddingAPIKey))
	fmt.Fprintf(&b, "ladym-llm: %s\n", orDefault(cfg.LadyMLLM, LadyMLLMInherit))
	fmt.Fprintf(&b, "ladym-autoretain: %s\n", strconv.FormatBool(cfg.LadyMAutoRetain))
	fmt.Fprintf(&b, "ladym-topk: %s\n", orDefault(strconv.Itoa(cfg.LadyMTopK), strconv.Itoa(DefaultLadyMTopK)))
	fmt.Fprintf(&b, "ladym-system2: %s\n", strconv.FormatBool(cfg.LadyMSystem2))
	fmt.Fprintf(&b, "ladym-system2-interval: %s\n", orDefault(strconv.Itoa(cfg.LadyMSystem2Interval), strconv.Itoa(DefaultLadyMSystem2Interval)))
	fmt.Fprintf(&b, "debug-log: %s\n", strconv.FormatBool(cfg.DebugLog))
	fmt.Fprintf(&b, "msg-plane-mode: %s\n", orDefault(cfg.MsgPlaneMode, "pg"))
	fmt.Fprintf(&b, "msg-plane-nats-url: %s\n", orDefault(cfg.MsgPlaneNATSURL, "(unset)"))
	fmt.Fprintf(&b, "msg-plane-subject: %s\n", orDefault(cfg.MsgPlaneSubject, "runs.dispatch"))
	fmt.Fprintf(&b, "checkpoint-pg-host: %s\n", orDefault(cfg.CheckpointPGHost, "(unset)"))
	fmt.Fprintf(&b, "checkpoint-pg-port: %s\n", orDefault(cfg.CheckpointPGPort, "5432"))
	fmt.Fprintf(&b, "checkpoint-pg-db: %s\n", orDefault(cfg.CheckpointPGDB, "woca"))
	fmt.Fprintf(&b, "checkpoint-pg-user: %s\n", orDefault(cfg.CheckpointPGUser, "(unset)"))
	fmt.Fprintf(&b, "langfuse-enabled: %s\n", strconv.FormatBool(cfg.LangfuseEnabled))
	fmt.Fprintf(&b, "langfuse-base-url: %s\n", orDefault(cfg.LangfuseBaseURL, "(unset)"))
	fmt.Fprintf(&b, "langfuse-public-key: %s\n", orDefault(cfg.LangfusePublicKey, "(unset)"))
	fmt.Fprintf(&b, "langfuse-secret-key: %s\n", mask(SecretLangfuseSecretKey))
	fmt.Fprintf(&b, "sandbox-archive-max-bytes: %s\n", orDefault(strconv.FormatInt(cfg.SandboxArchiveMaxBytes, 10), strconv.FormatInt(DefaultSandboxArchiveMaxBytes, 10)))
	fmt.Fprintf(&b, "auto-wake: %s\n", strconv.FormatBool(cfg.AutoWake))
	fmt.Fprintf(&b, "auto-wake-limit: %s\n", strconv.Itoa(cfg.AutoWakeLimit))
	fmt.Fprintf(&b, "subagents.max-concurrent: %s\n", orDefault(strconv.Itoa(cfg.SubagentsMaxConcurrent), strconv.Itoa(DefaultSubagentsMaxConcurrent)))
	fmt.Fprintf(&b, "subagents.over-cap: %s\n", orDefault(cfg.SubagentsOverCap, SubagentsOverCapReject))
	fmt.Fprintf(&b, "workflows.enabled: %s\n", strconv.FormatBool(cfg.WorkflowsEnabled))
	fmt.Fprintf(&b, "workflows.max-agents: %s\n", orDefault(strconv.Itoa(cfg.WorkflowsMaxAgents), strconv.Itoa(DefaultWorkflowsMaxAgents)))
	fmt.Fprintf(&b, "workflows.queue-depth: %s\n", orDefault(strconv.Itoa(cfg.WorkflowsQueueDepth), strconv.Itoa(DefaultWorkflowsQueueDepth)))
	fmt.Fprintf(&b, "models.max-concurrent: %s\n", strconv.Itoa(cfg.ModelsMaxConcurrent))
	return b.String()
}

// KeyValue returns the raw value of a non-secret settings key ("" when the
// key is unknown or unset).
func KeyValue(cfg Settings, key string) string {
	switch key {
	case KeyProvider:
		return cfg.Provider
	case KeyModel:
		return cfg.Model
	case KeyMaxTokens:
		return strconv.Itoa(cfg.MaxTokens)
	case KeyTemperature:
		return strconv.FormatFloat(cfg.Temperature, 'f', -1, 64)
	case KeyThinkingBudget:
		return strconv.Itoa(cfg.ThinkingBudget)
	case KeyAnthropicBaseURL:
		return cfg.AnthropicBaseURL
	case KeyOpenAIBaseURL:
		return cfg.OpenAIBaseURL
	case KeyClaudeSkills:
		return FormatNameList(cfg.ClaudeSkills)
	case KeyClaudeMCP:
		return FormatNameList(cfg.ClaudeMCP)
	case KeyBuiltinPlugins:
		return FormatNameList(cfg.BuiltinPlugins)
	case KeyBuiltinSkills:
		return FormatNameList(cfg.BuiltinSkills)
	case KeyDisabledPlugins:
		return FormatNameList(cfg.DisabledPlugins)
	case KeyCheckpoint:
		return cfg.CheckpointBackend
	case KeyCheckpointDir:
		return cfg.CheckpointDir
	case KeyOutputStyle:
		return cfg.OutputStyle
	case KeyMemoryEngine:
		return cfg.MemoryEngine
	case KeyLadyMDBPath:
		return cfg.LadyMDBPath
	case KeyLadyMEmbedding:
		return cfg.LadyMEmbedding
	case KeyLadyMEmbeddingModel:
		return cfg.LadyMEmbeddingModel
	case KeyLadyMEmbeddingBaseURL:
		return cfg.LadyMEmbeddingBaseURL
	case KeyLadyMLLM:
		return cfg.LadyMLLM
	case KeyLadyMAutoRetain:
		return strconv.FormatBool(cfg.LadyMAutoRetain)
	case KeyLadyMTopK:
		return strconv.Itoa(cfg.LadyMTopK)
	case KeyLadyMSystem2:
		return strconv.FormatBool(cfg.LadyMSystem2)
	case KeyLadyMSystem2Interval:
		return strconv.Itoa(cfg.LadyMSystem2Interval)
	case KeyLadyMEndpoint:
		return cfg.LadyMEndpoint
	case KeyLadyMAPIUsername:
		return cfg.LadyMAPIUsername
	case KeyDebugLog:
		return strconv.FormatBool(cfg.DebugLog)
	case KeyMsgPlaneMode:
		return cfg.MsgPlaneMode
	case KeyMsgPlaneNATSURL:
		return cfg.MsgPlaneNATSURL
	case KeyMsgPlaneSubject:
		return cfg.MsgPlaneSubject
	case KeyCheckpointPGHost:
		return cfg.CheckpointPGHost
	case KeyCheckpointPGPort:
		return cfg.CheckpointPGPort
	case KeyCheckpointPGDB:
		return cfg.CheckpointPGDB
	case KeyCheckpointPGUser:
		return cfg.CheckpointPGUser
	case KeyRelayURL:
		return cfg.RelayURL
	case KeyLangfuseEnabled:
		return strconv.FormatBool(cfg.LangfuseEnabled)
	case KeyLangfuseBaseURL:
		return cfg.LangfuseBaseURL
	case KeyLangfusePublicKey:
		return cfg.LangfusePublicKey
	case KeySandboxArchiveMaxBytes:
		return strconv.FormatInt(cfg.SandboxArchiveMaxBytes, 10)
	case KeyLocalSandboxEnabled:
		return strconv.FormatBool(cfg.LocalSandboxEnabled)
	case KeyLocalSandboxImage:
		return cfg.LocalSandboxImage
	case KeyAutoWake:
		return strconv.FormatBool(cfg.AutoWake)
	case KeyAutoWakeLimit:
		return strconv.Itoa(cfg.AutoWakeLimit)
	case KeyScvIdleIndex:
		return strconv.FormatBool(cfg.ScvIdleIndex)
	case KeyScvIdleDelay:
		return strconv.Itoa(cfg.ScvIdleDelay)
	case KeyScvBin:
		return cfg.ScvBin
	case KeyScvHome:
		return cfg.ScvHome
	case KeyAppsEnabled:
		return strconv.FormatBool(cfg.AppsEnabled)
	case KeyAppsMaxBytes:
		return strconv.Itoa(cfg.AppsMaxBytes)
	case KeySubagentsMaxConcurrent:
		return strconv.Itoa(cfg.SubagentsMaxConcurrent)
	case KeyWorkflowsEnabled:
		return strconv.FormatBool(cfg.WorkflowsEnabled)
	case KeyWorkflowsMaxAgents:
		return strconv.Itoa(cfg.WorkflowsMaxAgents)
	case KeyWorkflowsQueueDepth:
		return strconv.Itoa(cfg.WorkflowsQueueDepth)
	case KeyModelsMaxConcurrent:
		return strconv.Itoa(cfg.ModelsMaxConcurrent)
	case KeySubagentsOverCap:
		return cfg.SubagentsOverCap
	case KeySearchProviders:
		return FormatNameList(cfg.SearchProviders)
	case KeySearchSearXNGEndpoint:
		return cfg.SearchSearXNGEndpoint
	case KeySearchCustomEndpoint:
		return cfg.SearchCustomEndpoint
	case KeySearchAllowedDomains:
		return FormatNameList(cfg.SearchAllowedDomains)
	case KeySearchDeniedDomains:
		return FormatNameList(cfg.SearchDeniedDomains)
	}
	return ""
}

// ParseNameList decodes a JSON string-array setting value (used by
// claude-skills / claude-mcp).
func ParseNameList(v string) ([]string, error) {
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("expected a JSON array of names, got %q", v)
	}
	return out, nil
}

// ParseBool accepts the spellings users actually type for boolean settings.
func ParseBool(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "on", "yes", "y":
		return true, nil
	case "false", "0", "off", "no", "n":
		return false, nil
	}
	return false, fmt.Errorf("expected true/false, got %q", v)
}

func orDefault(v, def string) string {
	if v == "" || v == "0" {
		return def
	}
	return v
}
