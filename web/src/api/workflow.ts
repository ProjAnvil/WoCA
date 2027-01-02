// The workflow card's REST surface: the live (or last) workflow run
// snapshot for one session. The card polls this while its WorkflowRun
// tool call is in flight (the AppCard polling idiom — no SSE contract
// change); a 404 (S-B-0004 unknown session, or no run yet in this
// process) simply means nothing to show yet.
import i18n from '../i18n'
import type { WorkflowSnapshot } from '../types'
import { request } from './transport'

// Wire types shared across modules live in ../types; re-exported here so
// consumers keep one import path (see client.ts for the rule).
export type { WorkflowNodeStatus, WorkflowSnapshot } from '../types'

/** GET /api/sessions/{id}/workflow — the live workflow run snapshot. */
export function getWorkflowStatus(sessionId: string): Promise<WorkflowSnapshot> {
  return request(
    `/api/sessions/${encodeURIComponent(sessionId)}/workflow`,
    undefined,
    i18n.global.t('api.loadWorkflowFailed'),
  )
}
