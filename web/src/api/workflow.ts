// The workflow card's REST surface: the live (or last) workflow run
// snapshot for one session. The card polls this while its WorkflowRun
// tool call is in flight (the AppCard polling idiom — no SSE contract
// change); a 404 (S-B-0004 unknown session, or no run yet in this
// process) simply means nothing to show yet.
import i18n from '../i18n'
import { request } from './transport'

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

/** GET /api/sessions/{id}/workflow — the live workflow run snapshot. */
export function getWorkflowStatus(sessionId: string): Promise<WorkflowSnapshot> {
  return request(
    `/api/sessions/${encodeURIComponent(sessionId)}/workflow`,
    undefined,
    i18n.global.t('api.loadWorkflowFailed'),
  )
}
