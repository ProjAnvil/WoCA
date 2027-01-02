// Settings-domain shared types: the settings page's surface — server
// settings, the claude environment, built-in plugins, and web search.
// These mirror the Go server's JSON.

// --- settings (mirror the Go server's /api/settings JSON) ---

export type CheckpointBackend = 'none' | 'file' | 'sqlite' | 'postgres'
/** The selectable provider names (mirrors the server's four). */
export type ProviderName = AppSettings['provider']
export type MemoryBackend = 'none' | 'memory' | 'sqlite' | 'postgres'

export interface AppSettings {
  provider: 'anthropic' | 'openai'
  model: string
  max_tokens: number
  temperature: number
  anthropic_base_url: string
  openai_base_url: string
  anthropic_api_key_set: boolean
  openai_api_key_set: boolean
  checkpoint_backend: CheckpointBackend
  memory_backend: MemoryBackend
  checkpoint_dir: string
  postgres_url_set: boolean
  database: string
  /** Harness observability log (graph/state/session/message traces). */
  debug_log: boolean
  /** Where observability logs live (~/.woca/logs), empty when unwired. */
  log_dir: string
  /** Answer-presentation preset baked into the system prompt ("default" when unset). */
  output_style: string
  /** The accepted output_style vocabulary, served so the radio list cannot drift from the engine registry. */
  output_styles?: string[]
  memory_engine: 'ladym' | 'remote' | 'none'
  ladym_db_path: string
  ladym_embedding: string
  ladym_embedding_model: string
  ladym_embedding_base_url: string
  ladym_embedding_api_key_set: boolean
  ladym_llm: string
  ladym_autoretain: boolean
  ladym_topk: number
  ladym_system2: boolean
  ladym_system2_interval: number
  /** Message plane (run dispatch): pg | pg+nats (live-reloaded). */
  msg_plane_mode: 'pg' | 'pg+nats'
  /** False on personal editions — the plane section stays hidden. */
  msg_plane_available: boolean
  langfuse_enabled?: boolean
  langfuse_base_url?: string
  langfuse_public_key?: string
  langfuse_secret_key_set?: boolean
  langfuse_console_managed?: boolean
  msg_plane_nats_url: string
  msg_plane_subject: string
  model_whitelist: string
  managed_fields?: string[]
  /** Idle SCV code indexing: driver keys (live-applied). */
  scv_idle_index: boolean
  scv_idle_delay: number
  scv_bin: string
  scv_home: string
  /** Read-only per-workspace last-run summaries (absent without a driver). */
  scv_index?: ScvIndexRun[]
  /** Local VM sandbox (personal edition): live keys (next-run effect). */
  local_sandbox_enabled: boolean
  local_sandbox_image: string
  workflows_enabled?: boolean
  workflows_max_agents?: number
  workflows_queue_depth?: number
  models_max_concurrent?: number
  subagents_over_cap?: string
  /** False with a reason when the platform/CLI cannot run the sandbox. */
  local_sandbox_supported: boolean
  local_sandbox_reason?: string
  local_sandbox_version?: string
}

/** One workspace's last idle code-index run (read-only status block). */
export interface ScvIndexRun {
  workspace: string
  project: string
  state: 'done' | 'skipped' | 'failed' | 'running'
  started_at: string
  finished_at: string
  docs: number
  forgotten: number
  stored: number
  error?: string
}

/** PUT /api/settings body — absent fields are unchanged; empty strings clear. */
export interface AppSettingsUpdate {
  provider?: string
  model?: string
  max_tokens?: number
  temperature?: number
  anthropic_base_url?: string
  openai_base_url?: string
  anthropic_api_key?: string
  openai_api_key?: string
  checkpoint_backend?: string
  memory_backend?: string
  checkpoint_dir?: string
  postgres_url?: string
  debug_log?: boolean
  output_style?: string
  memory_engine?: string
  ladym_db_path?: string
  ladym_embedding?: string
  ladym_embedding_model?: string
  ladym_embedding_base_url?: string
  ladym_embedding_api_key?: string
  ladym_llm?: string
  ladym_autoretain?: boolean
  ladym_topk?: number
  ladym_system2?: boolean
  ladym_system2_interval?: number
  msg_plane_mode?: string
  msg_plane_nats_url?: string
  msg_plane_subject?: string
  langfuse_enabled?: boolean
  langfuse_base_url?: string
  langfuse_public_key?: string
  langfuse_secret_key?: string
  scv_idle_index?: boolean
  scv_idle_delay?: number
  scv_bin?: string
  scv_home?: string
  local_sandbox_enabled?: boolean
  local_sandbox_image?: string
  workflows_enabled?: boolean
  workflows_max_agents?: number
  workflows_queue_depth?: number
  models_max_concurrent?: number
  subagents_over_cap?: string
}

// --- claude environment (mirror /api/claude-env) ---

/** One skill detected under ~/.claude/skills. */
export interface ClaudeSkillEntry {
  name: string
  description: string
  source: string
}

/** One MCP server detected in ~/.claude.json's global mcpServers. */
export interface ClaudeMCPServer {
  name: string
  type: 'http' | 'sse' | 'stdio'
  url?: string
  command?: string
  has_env?: boolean
}

export interface ClaudeEnvState {
  skills: ClaudeSkillEntry[]
  mcp: ClaudeMCPServer[]
  selected: { skills: string[]; mcp: string[] }
}

// --- plugins (mirror /api/plugins) ---

/** One built-in capability plugin (browser / pdf …) with runtime state. */
export interface PluginStatus {
  name: string
  kind: 'golang' | 'python'
  version?: string
  description?: string
  tools: string[]
  runtime?: string
  enabled: boolean
  state: 'not_installed' | 'installing' | 'ready' | 'error'
  detail?: string
  log?: string[]
}

export interface PluginsResponse {
  plugins: PluginStatus[]
}

// --- web search (settings -> Web search) ---

/** One entry in the web-search backend catalog. */
export interface WebSearchProvider {
  id: string
  name: string
  description: string
  needs_endpoint: boolean
  enabled: boolean
  /** 1-based position in the failover order; 0 when not enabled. */
  order: number
}

export interface WebSearchState {
  providers: WebSearchProvider[]
  /** The failover order — a subset of the catalog ids. */
  enabled: string[]
  searxng_endpoint: string
  custom_endpoint: string
  /** Whether a bearer key is stored; the key itself is never returned. */
  custom_key_set: boolean
  allowed_domains: string[]
  denied_domains: string[]
  /** Keys locked by the organization; the UI renders them read-only. */
  managed_fields: string[]
}

export interface WebSearchUpdate {
  providers: string[]
  searxng_endpoint: string
  custom_endpoint: string
  /** Empty means "leave the stored key alone". */
  custom_key?: string
  allowed_domains: string[]
  denied_domains: string[]
}

export interface WebSearchTestResult {
  ok: boolean
  provider?: string
  results: number
  latency_ms: number
  sample?: string
  error?: string
}

// --- model catalog (mirror /api/models — the private-cloud form) ---

export interface ModelPreset {
  id: string
  name: string
  provider: string
  model: string
  max_tokens?: number
  temperature?: number
  base_url?: string
}

// --- managed delivery (Org config: config-plane skills & MCP) ---

export interface ManagedSkill {
  name: string
  description?: string
}

export interface ManagedMCPServer {
  name: string
  type: string
  url?: string
  command?: string
}

export interface ManagedDelivery {
  skills: ManagedSkill[]
  mcp: ManagedMCPServer[]
}
