import type { Ref } from 'vue'
import type { Goal, RunStatus, Session } from '../../types'
import * as api from '../../api/client'
import { toErrorMessage } from '../../lib/errors'
import { nid } from '../../lib/transcript'
import type { ItemMutations } from './items'

export interface GoalDeps {
  demo: Ref<boolean>
  activeId: Ref<string>
  sessions: Ref<Session[]>
  status: Ref<Record<string, RunStatus>>
  error: Ref<Record<string, string>>
  streamingId: Ref<Record<string, string | null>>
  goal: Ref<Record<string, Goal | null>>
  items: ItemMutations
  activeWorkspace: Ref<{ path: string; name: string }>
  attachStream: (
    sid: string,
    rid: string,
    afterDone?: () => void,
    claimRunId?: boolean,
  ) => Promise<void>
}

/*
 * Goal plane: the /goal lifecycle — sendGoalCommand runs a command against
 * the active session (echoing it, applying the goal chip, streaming a
 * started loop) and continueGoalLoop resumes an active goal after an
 * interjected user run finishes.
 */
export function createGoalLifecycle(deps: GoalDeps) {
  const { demo, activeId, sessions, status, error, streamingId, goal, items, activeWorkspace, attachStream } = deps
  const { push } = items

  /*
   * Idle continuation: while a goal is active the user can still interject a
   * normal prompt; the goal loop waits for that run (attachStream wires this
   * as afterDone), then this fires to put the loop back in motion. The resume
   * POST relies on the server's idempotent ensure contract — when the goal
   * should not actually run (paused/complete, or a loop already in flight
   * server-side) it is a no-op returning no run_id — so posting
   * unconditionally after any finished run is always safe.
   */
  async function continueGoalLoop(sid: string) {
    if (demo.value) return
    try {
      const { goal: g } = await api.getGoal(sid)
      goal.value[sid] = g
      if (!g || g.status !== 'active') return
      const s = sessions.value.find((x) => x.id === sid)
      const resp = await api.sendGoalCommand(sid, 'resume', s?.workspace ?? '')
      goal.value[sid] = resp.goal
      if (!resp.run_id) return
      // No admission state on the goal response: claim runId only when the
      // run actually starts, so a queued goal run cannot steal the active
      // run's interrupt/cancel slot.
      await attachStream(sid, resp.run_id, undefined, false)
    } catch {
      /* continuation is best-effort; the resume button remains available */
    }
  }

  // sendGoalCommand runs a /goal command against the active session and shows
  // its output in the chat; when it starts the loop, the run streams in place.
  async function sendGoalCommand(command: string) {
    const sid = activeId.value
    if (!sid) return
    const st = status.value[sid] ?? 'idle'
    if (st === 'running' || st === 'awaiting') return
    if (demo.value) return

    push(sid, { id: nid(), kind: 'user', content: `/goal ${command}`.trim(), fresh: true })
    error.value[sid] = ''
    streamingId.value[sid] = null
    try {
      const resp = await api.sendGoalCommand(sid, command, activeWorkspace.value.path)
      goal.value[sid] = resp.goal
      if (resp.output) {
        push(sid, { id: nid(), kind: 'assistant', content: resp.output, streaming: false, ts: Date.now(), srcRun: resp.run_id || undefined })
      }
      if (resp.run_id) {
        // The goal response carries no admission state: no optimistic
        // "running" — run_queued/run_started on the stream set the status,
        // and runId is claimed only when the run actually starts (a queued
        // goal run must not steal the active run's interrupt/cancel slot).
        await attachStream(sid, resp.run_id, undefined, false)
      } else {
        status.value[sid] = 'done'
      }
    } catch (e) {
      error.value[sid] = toErrorMessage(e)
      status.value[sid] = 'error'
    }
  }

  return { sendGoalCommand, continueGoalLoop }
}

export type GoalLifecycle = ReturnType<typeof createGoalLifecycle>
