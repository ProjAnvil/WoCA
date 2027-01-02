// Goal-mode shared types (mirror the Go agent's Goal JSON).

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
