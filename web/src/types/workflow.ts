// Workflow-domain shared types: the workflow card's run snapshot (GET
// /api/sessions/{id}/workflow). These mirror the Go server's JSON.

/** One node's card row: the graph node's id, kind, label, and live state. */
export interface WorkflowNodeStatus {
  id: string
  type: string
  label: string
  state: 'pending' | 'running' | 'settled' | 'skipped' | 'failed'
}

/** The card's whole state for one session's workflow run. */
export interface WorkflowSnapshot {
  run_id: string
  name: string
  state: 'running' | 'settled' | 'failed'
  nodes: WorkflowNodeStatus[]
  settled: number
  total: number
  report?: string
  error?: string
}
