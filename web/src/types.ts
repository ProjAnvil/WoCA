// Shared domain types for the woca web UI. These mirror the Go server's JSON.

export interface Session {
  id: string
  title: string
  updatedAt: string
  /** Whether the transcript has been fetched from the backend. */
  loaded: boolean
  /** Absolute workdir path this session belongs to ('' when unknown). */
  workspace: string
  /** Display name of the workspace (project dir basename). */
  workspaceName: string
  /** Creation origin: 'a2a' marks a side-agent delegated session (drawer
   * badge); empty = user-created. */
  origin?: string
}

/** A named group of sessions sharing one workspace. */
export interface WorkspaceGroup {
  /** Unique key: workspace path (or display name as fallback). */
  key: string
  /** Workspace absolute path ('' for the unnamed default group). */
  path: string
  name: string
  sessions: Session[]
}

// A conversation is a flat, ordered list of items produced by the agent.
export type ChatItem =
  | {
      id: string
      kind: 'user'
      content: string
      attachments?: Attachment[]
      /** Set on live sends (this process) — drives the msg-send entrance. */
      fresh?: boolean
    }
  | {
      id: string
      kind: 'assistant'
      content: string
      streaming: boolean
      /** Unix ms when the bubble first appeared (debug copy button). */
      ts?: number
      /** Backend run that produced this bubble (debug copy button). */
      srcRun?: string
    }
  | {
      id: string
      kind: 'reasoning'
      content: string
      /** True while the model is still streaming this thinking segment. */
      streaming: boolean
      /** Unix ms when the segment started (elapsed/duration labels). */
      startedAt?: number
      /** Total thinking time, set when the segment closes. */
      durationMs?: number
    }
  | {
      id: string
      kind: 'goal_note'
      content: string
      /** True while the goal loop is still appending to this block. */
      streaming: boolean
    }
  | {
      id: string
      kind: 'notice'
      content: string
    }
  | {
      id: string
      kind: 'tool_call'
      toolCallId: string
      name: string
      args: Record<string, unknown>
      /** Tool output merged onto the call's card once it arrives. */
      result?: string
    }
  | { id: string; kind: 'tool_result'; toolCallId: string; content: string }

/** An image attached to a prompt (paste or file picker). */
export interface Attachment {
  id: string
  name: string
  mimeType: string
  /** `data:image/png;base64,…` — used directly in <img :src>. */
  dataUrl: string
  /** Bare base64 payload sent to the run API. */
  base64: string
}

/** One autocomplete entry (skill or subagent) with its description. */
export interface CompletionEntry {
  name: string
  description: string
}

export type RunStatus = 'idle' | 'queued' | 'running' | 'awaiting' | 'done' | 'error'

/** POST /api/runs response — state is 'queued' when another run holds the session gate. */
export interface CreateRunResponse {
  run_id: string
  session_id: string
  state: 'queued' | 'running'
  queue_position: number
}

// --- goal mode (mirror the Go agent's Goal JSON) ---

export type GoalStatus = 'active' | 'paused' | 'blocked' | 'complete' | 'budget_limited'

export interface GoalProgressEntry {
  cycle: number
  summary: string
  verdict: string
  note?: string
}

export interface Goal {
  objective: string
  status: GoalStatus
  session_id?: string
  cycles: number
  max_cycles: number
  tokens_used: number
  max_tokens: number
  progress?: GoalProgressEntry[]
  notes?: string[]
  /** Executor's completion claim awaiting skeptical verification. */
  claimed?: boolean
  claim_evidence?: string
  blocked_reason?: string
  evidence?: string
  created_at: string
  updated_at: string
}

// --- interrupts (mirror the Go server's JSON payloads) ---

export interface QuestionOption {
  label: string
  description?: string
}

export interface Question {
  question: string
  header?: string
  options?: QuestionOption[]
  multi_select?: boolean
}

export interface PermissionPayload {
  tool_name: string
  tool_args: Record<string, unknown>
  reason: string
  is_read_only: boolean
}

export interface AskPayload {
  questions: Question[]
}

export interface PlanPayload {
  plan: string
}

export type Interrupt =
  | { kind: 'permission'; payload: PermissionPayload }
  | { kind: 'ask'; payload: AskPayload }
  | { kind: 'plan'; payload: PlanPayload }

// --- multi-card pauses (the Task 8 interrupt contract) ---

/**
 * One pending card of a parked pause, mirroring the server's interrupt
 * `cards[]` entry. `ns` is the answer key namespace (approval:… /
 * subagent:…); NS-less legacy interrupts are addressed by `id`. `payload`
 * is the per-kind wire payload (legacy flat shapes, or an ApprovalRequest
 * for approvals cards — single-ask envelopes also carry `asks` inside the
 * flat payload for forward-compatible clients). `timedOut` marks cards
 * whose parked TTL fired (the run is being cancelled server-side).
 */
export interface InterruptCardData {
  id: string
  ns: string
  kind: string
  payload: unknown
  timedOut?: boolean
}

/** One ask inside an ApprovalRequest envelope (mirror of agent.Ask). */
export interface ApprovalAsk {
  call_id: string
  tool_name: string
  args_summary?: string
  tool_args?: Record<string, unknown>
  reason?: string
  /** "main" on the root graph; the subagent def name for child asks. */
  origin: string
  /** Rule key an "allow for session" answer would create ("" = none). */
  session_rule_key?: string
  questions?: Question[]
  plan?: string
}

/** The approvals-card payload: every ask of one approval round. */
export interface ApprovalRequest {
  asks: ApprovalAsk[]
}

/** One entry of the list-form answer body {answers: [{key, value}]}. */
export interface CardAnswerEntry {
  key: string
  value: unknown
}

/** One granted session rule key (GET /api/agent/grants). */
export interface GrantInfo {
  key: string
}

// --- transcript (the Go server's messages.Message JSON shape) ---

export interface TranscriptMessage {
  role: string
  content?: string
  tool_calls?: Array<{ id?: string; name: string; args?: Record<string, unknown> }>
  tool_call_id?: string
  /** Multimodal content blocks ({type:"image", mime_type, base64} etc.). */
  content_blocks?: Array<{
    type?: string
    mime_type?: string
    base64?: string
    text?: string
    /** ReasoningBlock text (thinking / reasoning_content). */
    reasoning?: string
  }>
}

export interface SessionSummary {
  id: string
  title: string
  updated_at: string
  message_count: number
  workspace?: string
  workspace_name?: string
  /** Creation origin: 'a2a' marks a side-agent delegated session. */
  origin?: string
  /** Durable run state: 'running' | 'awaiting' (absent = idle). */
  run_status?: 'running' | 'awaiting' | ''
  /** The run behind run_status (the reattach target after a page refresh). */
  run_id?: string
}

// --- workspace (markdown preview) ---

export type FileKind = 'dir' | 'file'

export interface WorkspaceFile {
  name: string
  path: string
  kind: FileKind
  children?: WorkspaceFile[]
  content?: string
}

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

// --- memory (mirror /api/memory) ---

export interface MemoryItem {
  id: string
  layer: string
  type: string
  summary: string
  content: string
  source: string
  tags: string[] | null
  score?: number
  updated_at: number
}

export interface MemoryStats {
  total: number
  layers: Record<string, number>
}

export interface MemoryListResponse {
  engine: string
  items: MemoryItem[]
  total: number
}

export interface MemoryStatsResponse {
  engine: string
  stats: MemoryStats | null
  workspace?: string
}

export interface CJKDictStatus {
  available: boolean
  source: string // file | embedded | none
  variant: string
  dir: string
  bytes: number
}

export interface DictStatusResponse {
  engine: string
  dict: CJKDictStatus | null
}

export interface RememberResponse {
  id: string
  dropped?: boolean
}

// --- runtime agent controls (mirror /api/agent and /api/quota) ---

export type PermissionMode = 'default' | 'acceptEdits' | 'bypassPermissions' | 'readOnly' | 'plan'
export type ThinkingLevel = 'off' | 'low' | 'medium' | 'high'

/** Live agent state shown next to the chat input. */
export interface AgentState {
  provider: string
  model: string
  permission_mode: PermissionMode
  plan_mode: boolean
  thinking: {
    level: ThinkingLevel
    budget: number
    /** False when the current model has no thinking mode (chip disabled). */
    supported: boolean
    /** Levels the provider template allows, e.g. ['low','medium','high']. */
    levels: ThinkingLevel[]
    /** How the provider maps levels onto its knob (hint shown in the drawer). */
    note?: string
  }
}

/** One quota window from the provider's monitor API. */
export interface QuotaWindow {
  /** Server-defined window label ('5h', 'weekly', 'mcp', …). */
  kind: string
  /** Share of the window already spent (0-100). */
  used_percent: number
  /** Epoch-ms reset time (0 when unknown). */
  next_reset_ms: number
}

export interface QuotaInfo {
  available: boolean
  reason?: string
  source?: string
  /** "plan" (windows) or "balance" (prepaid amount). */
  /** 'plan' (windows) or 'balance' (prepaid). */
  type?: 'plan' | 'balance'
  level?: string
  windows?: QuotaWindow[]
  /** Formatted prepaid amount for balance-type providers (e.g. "CNY 110.35"). */
  balance?: string
}

/** GET /api/quota: provider quota plus this process's session usage. */
export interface QuotaResponse {
  quota: QuotaInfo
  session: {
    requests?: number
    input_tokens?: number
    output_tokens?: number
    cache_read_tokens?: number
    cache_write_tokens?: number
    cost_usd?: number
    cost_known?: boolean
    model?: string
  }
}

// --- context usage (GET /api/sessions/{id}/context) ---

/** One line of the context breakdown (heuristic estimate, not exact). */
export interface ContextCategory {
  /** system | memory | tools | tools_extra | history_summary | history_human | history_ai | history_tool */
  key: string
  label: string
  tokens: number
  /** Messages / files / tools in the category. */
  count?: number
  detail?: string
}

/** Provider-reported usage of the most recent model call (exact values). */
export interface ContextLastUsage {
  input_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  output_tokens: number
}

/** Context-usage snapshot for the chat input's context indicator. */
export interface ContextInfo {
  model: string
  categories: ContextCategory[]
  estimated_total: number
  last_request?: ContextLastUsage
  /** Auto-compact threshold in tokens (0/absent = disabled). */
  compact_threshold?: number
  /** Model context-window limit in tokens (0/absent = unknown). */
  context_window?: number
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

// --- runtime stats (mirror /api/stats) ---
export interface StatsResponse {
  active_runs: number
  queued_runs: number
  session_queue_depths: Record<string, number>
  teammates: number
  background_tasks: number
  sse_dropped: number
  lsp: { active: number; broken: number }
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

// --- session activity panel (mirror /api/sessions/{id}/activity, PM §4.3) ---
// The literal unions live here — not in api/events.ts — because the SSE
// contract check treats every single-quoted lowercase literal in that file
// as an event name.

/**
 * Which slice of a session's activity an `activity_changed` signal refers
 * to (agent.ActivityKind plus the server's own "wake" driver signal).
 */
export const ACTIVITY_KINDS = ['todos', 'shells', 'tasks', 'crons', 'subagents', 'wake'] as const

export type ActivityKind = (typeof ACTIVITY_KINDS)[number]

/** Who terminated a background item ('' when it ended on its own). */
export type StoppedBy = '' | 'model' | 'user'

/**
 * Lifecycle status of a panel item. Shells: running | completed | failed |
 * stopped; tasks: running | completed | failed | stopped (the two
 * vocabularies coincide, so one union covers both).
 */
export type ItemStatus = 'running' | 'completed' | 'failed' | 'stopped'

/** One TodoWrite item (tools.Todo). */
export interface TodoItem {
  content: string
  status: 'pending' | 'in_progress' | 'completed' | 'cancelled'
  /** Present-tense label shown while the item is in progress. */
  active_form?: string
}

/** The snapshot's todo block; updated_at null = never written this session. */
export interface ActivityTodos {
  items: TodoItem[]
  updated_at: string | null
}

/** One background shell (Bash run_in_background). */
export interface BackgroundShell {
  id: string
  command: string
  status: ItemStatus
  /** Null while running and after a signal kill. */
  exit_code: number | null
  stopped_by: StoppedBy
  started_at: string
  ended_at: string | null
  output_bytes: number
  /** Initiator attribution (graph-native HITL §3.7): "main" or
   * "subagent:<def>#<callID>" — the BackgroundTab initiator column. */
  owner: string
}

/** One background subagent task (Task run_in_background). */
export interface BackgroundTask {
  id: string
  description: string
  subagent: string
  status: ItemStatus
  stopped_by: StoppedBy
  started_at: string
  ended_at: string | null
}

/** One scheduled prompt (ScheduleCron). */
/** A durable scheduled task (GET/POST/PATCH/DELETE /api/scheduled). */
export interface ScheduledTask {
  id: string
  session_id: string
  name: string
  prompt: string
  /** Cron 5-field spec, or "@once" (with due_at) for a one-shot reminder. */
  spec: string
  due_at: string
  enabled: boolean
  next_fire_at: string
  last_fired_at: string
  created_at: string
}

export interface CronEntry {
  id: string
  name: string
  spec: string
  prompt: string
  created_at: string
  last_fired_at: string | null
  /** Null: no fire within the next 366 days. */
  next_fire_at: string | null
}

/** Auto-wake state for the session (snapshot wake block). */
export interface WakeState {
  enabled: boolean
  capped: boolean
  stalled: boolean
  pending_notifications: number
}

/**
 * Lifecycle state of a foreground subagent child (the runs registry's
 * vocabulary, graph-native HITL §3.7): running → waiting ⇄ running →
 * done | failed | stopped.
 */
export type SubagentState = 'running' | 'waiting' | 'done' | 'failed' | 'stopped'

/**
 * One foreground subagent child of the session (activity snapshot's
 * subagents array). The live transcript stays in the child's checkpoint
 * namespace by design; `report` is the final summary the readonly
 * transcript view renders (v1 source decision, Task 12).
 */
export interface SubagentRun {
  def: string
  /** The parent's Task tool-call id — the row identity. */
  call_id: string
  session: string
  /** "subagent:<def>#<callID>" — the shell-owner form. */
  origin: string
  state: SubagentState
  /** At finish, when available. */
  tokens?: number
  report?: string
  started_at: string
  ended_at: string | null
}

/** GET /api/sessions/{id}/activity — the panel's full-state snapshot. */
export interface ActivitySnapshot {
  session_id: string
  /** RFC3339 UTC clock hint for remote/relay elapsed-time math. */
  server_time: string
  todos: ActivityTodos
  shells: BackgroundShell[]
  tasks: BackgroundTask[]
  crons: CronEntry[]
  subagents: SubagentRun[]
  wake: WakeState
}

/** GET …/output?tail_bytes=N — an item's output tail (never in the snapshot). */
export interface OutputTail {
  id: string
  status: ItemStatus
  output: string
  truncated: boolean
  total_bytes: number
}

/**
 * DELETE /api/sessions/{id} response (D2): what the release actually tore
 * down. The before-delete warning comes from the activity snapshot; this
 * reports the confirmed delete's effect.
 */
export interface SessionDeleteReport {
  deleted: boolean
  shells_killed: number
  tasks_stopped: number
  crons_deleted: number
  todos_dropped: boolean
}
