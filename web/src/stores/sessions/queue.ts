import { watch, type Ref } from 'vue'
import type { RunStatus } from '../../types'
import { toErrorMessage } from '../../lib/errors'
import * as api from '../../api/client'
import type { SessionQueueItem } from '../../api/client'

export interface QueueDeps {
  demo: Ref<boolean>
  activeId: Ref<string>
  // The active session's status: busy states (running/awaiting/queued) keep
  // the 2s snapshot poll alive.
  activeStatus: Ref<RunStatus>
  // Server-authoritative queue snapshot per session (owned by the
  // orchestrator; the editable steering list renders through activeQueue).
  queue: Ref<Record<string, SessionQueueItem[]>>
  runId: Ref<Record<string, string>>
  // Text steered into the active run's live input (see the orchestrator's
  // cancel() for the resubmission contract).
  pendingSteers: Ref<Record<string, string[]>>
  error: Ref<Record<string, string>>
}

/*
 * Queue plane: the server-authoritative queued-input list (the editable
 * steering list) — steering text into the live run's input, the snapshot
 * refetch, optimistic reorder/remove with the documented race contracts,
 * and the light 2s poll that keeps the list truthful while the session
 * is busy.
 */
export function createQueueEditor(deps: QueueDeps) {
  const { demo, activeId, activeStatus, queue, runId, pendingSteers, error } = deps

  // steer feeds text into the active run's live input immediately (Codex-
  // style mid-turn steering) instead of waiting for it to finish. Silently a
  // no-op without a live run — the composer only calls this while busy with
  // status 'running'. The POST landing refetches the queue snapshot so the
  // editable list reflects the server's id-addressed entry right away.
  function steer(text: string) {
    const sid = activeId.value
    const rid = runId.value[sid]
    const prompt = text.trim()
    if (!prompt || !sid || !rid) return
    const arr = pendingSteers.value[sid] ?? []
    arr.push(prompt)
    pendingSteers.value[sid] = arr
    void api.queueRunInput(rid, prompt).then(
      () => void refreshQueue(sid),
      (e) => {
        error.value[sid] = toErrorMessage(e)
      },
    )
  }

  // refreshQueue re-reads one session's server-queue snapshot. Failures are
  // silent by design: the list is a notice, not a critical surface — the
  // last snapshot stays rendered and the next poll / terminal refetch
  // retries.
  async function refreshQueue(sid: string) {
    if (!sid || demo.value) return
    try {
      queue.value[sid] = await api.sessionQueue(sid)
    } catch {
      /* keep the last snapshot */
    }
  }

  // reorderQueue rearranges the session's queued input server-side. The
  // drop applies optimistically (the POST round-trip must not freeze the
  // row under the cursor), then the response snapshot wins. A 409
  // S-B-0202 means a drain raced the reorder — the documented contract is
  // to silently re-read the authoritative order, never wedge the list.
  async function reorderQueue(ids: number[]) {
    const sid = activeId.value
    if (!sid || demo.value) return
    const current = queue.value[sid] ?? []
    const byId = new Map(current.map((it) => [it.id, it]))
    const optimistic = ids.map((id) => byId.get(id)).filter((it): it is SessionQueueItem => !!it)
    if (optimistic.length === current.length) queue.value[sid] = optimistic
    try {
      queue.value[sid] = await api.reorderSessionQueue(sid, ids)
    } catch (e) {
      if (!(e instanceof api.ApiError && e.code === 'S-B-0202')) error.value[sid] = toErrorMessage(e)
      void refreshQueue(sid)
    }
  }

  // deleteQueuedInput drops one queued input by id. Optimistic removal,
  // then the DELETE response snapshot wins; any failure (404 = already
  // drained or foreign) re-reads the truth instead of surfacing an error.
  async function deleteQueuedInput(qid: number) {
    const sid = activeId.value
    if (!sid || demo.value) return
    queue.value[sid] = (queue.value[sid] ?? []).filter((it) => it.id !== qid)
    try {
      queue.value[sid] = await api.deleteQueuedInput(sid, qid)
    } catch {
      void refreshQueue(sid)
    }
  }

  // While the active session is busy, drains consume queued entries
  // server-side with no dedicated event, so a light 2s poll keeps the list
  // truthful; idle sessions stop polling. The terminal refetch leaves the
  // last snapshot rendered — entries that outlive a run go out with the
  // next one (run-start prepend / wake driver), so the list stays honest.
  let queuePoll: ReturnType<typeof setInterval> | null = null
  watch(
    [activeId, activeStatus],
    ([sid, st]) => {
      if (queuePoll !== null) {
        clearInterval(queuePoll)
        queuePoll = null
      }
      if (!sid) return
      void refreshQueue(sid)
      if (['running', 'awaiting', 'queued'].includes(st)) {
        queuePoll = setInterval(() => void refreshQueue(sid), 2000)
      }
    },
    { immediate: true },
  )

  return { steer, refreshQueue, reorderQueue, deleteQueuedInput }
}

export type QueueEditor = ReturnType<typeof createQueueEditor>
