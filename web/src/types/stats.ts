// Runtime measurement shared types: provider quota (/api/quota) and
// process-level runtime stats (/api/stats). These mirror the Go server's JSON.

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
