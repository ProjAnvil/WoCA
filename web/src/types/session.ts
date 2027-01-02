// Session-domain shared types: the session list model (entries, workspace
// grouping, summaries) and the per-session context-usage snapshot. These
// mirror the Go server's JSON.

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
