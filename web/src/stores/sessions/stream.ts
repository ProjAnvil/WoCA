import { ref, type Ref } from 'vue'
import type { Goal, InterruptCardData, RunStatus, Session } from '../../types'
import { hitlCardKey } from '../../lib/hitl'
import { toErrorMessage } from '../../lib/errors'
import i18n from '../../i18n'
import * as api from '../../api/client'
import type { CompactionPayload, RunStartedPayload } from '../../api/events'
import { compactedNotice, isCompactedTag, nid } from '../../lib/transcript'
import { useActivityStore } from '../activity'
import type { ItemMutations } from './items'

function isAbortError(value: unknown): boolean {
  return typeof value === 'object' && value !== null && 'name' in value && value.name === 'AbortError'
}

export interface StreamDeps {
  demo: Ref<boolean>
  activeId: Ref<string>
  sessions: Ref<Session[]>
  status: Ref<Record<string, RunStatus>>
  interrupt: Ref<Record<string, InterruptCardData[] | null>>
  error: Ref<Record<string, string>>
  queuePosition: Ref<Record<string, number>>
  runId: Ref<Record<string, string>>
  // Text steered into the active run's live input (see sessions.ts steer());
  // cleared once the run reaches a terminal state.
  pendingSteers: Ref<Record<string, string[]>>
  streamingId: Ref<Record<string, string | null>>
  reasoningId: Ref<Record<string, string | null>>
  goalNoteId: Ref<Record<string, string | null>>
  goal: Ref<Record<string, Goal | null>>
  goalRunning: Ref<Record<string, boolean>>
  // True while a session's live run was auto-started by the wake driver —
  // set from run_started.auto, cleared on done/error.
  runAuto: Ref<Record<string, boolean>>
  // True while a session's live run is the manual /compact command run —
  // set at send time (the liveness row's "Compacting context…" state),
  // cleared on done/error.
  compacting: Ref<Record<string, boolean>>
  items: ItemMutations
  // Sends with a createRun POST in flight own the run they are about to
  // attach to — reattaching over them would reload the pre-run disk
  // snapshot and wipe the optimistic user bubble.
  sending: Set<string>
  /** A run ended via the done event's cancelled flag (stopped run): the
   * orchestrator parks its localized stop notice (guarded per run id). The
   * reason is the event's typed stop cause (user_stop/parked_ttl/
   * server_stop/lease_lost; unknown or missing degrades to user_stop). */
  onRunCancelled: (sid: string, rid: string, reason?: string) => void
  loadSession: (id: string) => Promise<void>
  refreshContext: () => Promise<void>
  /** Re-reads the session's queue snapshot at run-terminal transitions
   * (done/error): the drain cycle is over, so what the buffer still holds
   * is exactly what the next run would prepend — the editable steering
   * list must re-sync to it. */
  refreshQueue: (sid: string) => void
}

/*
 * Run-stream plane: the server-truth run state map (sidebar badge +
 * refresh reattach), the global /api/events subscription, per-run SSE
 * attachment, and the replay-based reattach for runs this tab lost.
 */
export function createRunStreams(deps: StreamDeps) {
  const {
    demo,
    activeId,
    sessions,
    status,
    interrupt,
    error,
    queuePosition,
    runId,
    pendingSteers,
    streamingId,
    reasoningId,
    goalNoteId,
    goal,
    goalRunning,
    runAuto,
    compacting,
    items,
    sending,
    onRunCancelled,
    loadSession,
    refreshContext,
    refreshQueue,
  } = deps
  const { appendDelta, appendReasoning, appendGoalNote, addToolCall, addToolResult, closeStreaming, closeReasoning, closeGoalNote } = items

  // Server-truth run state per session (running / awaiting), seeded from the
  // session list and kept live by the global /api/events stream. This is the
  // authoritative signal for the sidebar badge — it survives page refreshes
  // and reflects runs other tabs started, unlike the local status map which
  // only covers streams this tab attached.
  const serverRunState = ref<Record<string, { status: 'running' | 'awaiting'; runId: string }>>({})
  let eventsSource: api.EventStream | null = null
  const runStreamControllers = new Map<string, AbortController>()
  const reattaching = new Set<string>()

  // runStateOf merges both signals: the local status map (instant, but only
  // for streams this tab attached) and the server state (authoritative,
  // survives refresh, covers other tabs). A dead local stream falls through
  // to the server value, so a run that outlived the stream still shows busy.
  function runStateOf(sid: string): 'running' | 'awaiting' | '' {
    const local = status.value[sid] ?? 'idle'
    if (local === 'awaiting') return 'awaiting'
    if (local === 'running' || local === 'queued') return 'running'
    return serverRunState.value[sid]?.status ?? ''
  }

  function seedRunState(list: { id: string; run_status?: string; run_id?: string }[]) {
    const next: Record<string, { status: 'running' | 'awaiting'; runId: string }> = {}
    for (const s of list) {
      if (s.run_status === 'running' || s.run_status === 'awaiting') {
        next[s.id] = { status: s.run_status, runId: s.run_id ?? '' }
      }
    }
    serverRunState.value = next
  }

  // connectGlobalEvents subscribes to /api/events. Native EventSource
  // reconnects on its own; every (re)connection is seeded with the current
  // snapshot server-side, which keeps the map fresh without polling. The
  // activity/wake/onOpen consumers live in the activity store (F2): this
  // owner just dispatches. Handlers must never throw — on the native
  // transport a throwing handler surfaces as reconnect jitter — so the
  // dispatch boundary routes any escape into the store's explicit
  // per-session error channel (stored, rendered — not swallowed).
  function connectGlobalEvents() {
    if (demo.value || eventsSource) return
    const activity = useActivityStore()
    const dispatch = (sid: string, run: () => void) => {
      try {
        run()
      } catch (e) {
        activity.noteError(sid, e)
      }
    }
    eventsSource = api.streamEvents({
      onSessionState: (ev) => {
        if (ev.status === 'running' || ev.status === 'awaiting') {
          serverRunState.value = {
            ...serverRunState.value,
            [ev.session_id]: { status: ev.status, runId: ev.run_id ?? '' },
          }
          // A run started elsewhere (or before a refresh) in the visible
          // session: reattach its stream so the chat streams live again.
          if (ev.session_id === activeId.value) maybeReattach(ev.session_id)
        } else if (serverRunState.value[ev.session_id]) {
          const next = { ...serverRunState.value }
          delete next[ev.session_id]
          serverRunState.value = next
        }
      },
      // A session created outside this tab (A2A side-agent delegation):
      // insert it into the drawer list live — the event carries the full
      // summary, so no refetch. Deduped: a reconnect after the insert never
      // arrives for an id the list already holds (created sessions don't
      // rebroadcast), but a same-tab fallback listing may race the event.
      onSessionCreated: (ev) =>
        dispatch(ev.id, () => {
          if (sessions.value.some((s) => s.id === ev.id)) return
          sessions.value = [
            {
              id: ev.id,
              title: ev.title || i18n.global.t('sessions.newSession'),
              updatedAt: ev.updated_at,
              loaded: false,
              workspace: ev.workspace ?? '',
              workspaceName:
                ev.workspace_name ??
                (ev.workspace ? ev.workspace.split('/').pop()! : i18n.global.t('sessions.defaultWorkspace')),
              origin: ev.origin,
            },
            ...sessions.value,
          ]
        }),
      onWakeCapped: (ev) => dispatch(ev.session, () => activity.onWakeCapped(ev, activeId.value)),
      onActivityChanged: (ev) =>
        dispatch(ev.session_id, () => activity.onActivityChanged(ev, activeId.value)),
      onOpen: () => dispatch(activeId.value, () => activity.onStreamOpen(activeId.value)),
    })
  }

  // maybeReattach resubscribes a session's live run after this tab lost its
  // stream (page refresh, or the run started in another tab). The replay
  // rebuilds the chat tail and restores a parked interrupt card.
  async function maybeReattach(sid: string) {
    const st = serverRunState.value[sid]
    if (!st || !st.runId || demo.value) return
    const local = status.value[sid] ?? 'idle'
    if (local === 'running' || local === 'queued' || local === 'awaiting') return
    // A send whose POST is still in flight owns the run it is about to
    // attach to — reattaching here would reload the pre-run snapshot over
    // its optimistic user bubble (see `sending` above).
    if (sending.has(sid)) return
    if (reattaching.has(st.runId)) return
    reattaching.add(st.runId)
    try {
      // Rebuild the item list from the on-disk transcript first. Runs
      // persist only at completion, so disk is always the pre-run snapshot —
      // replaying onto it appends exactly this run's events. This also
      // prevents duplicates when a broken earlier stream already applied
      // part of the run to the live items.
      const s = sessions.value.find((x) => x.id === sid)
      if (s) s.loaded = false
      interrupt.value[sid] = null
      await loadSession(sid)
      streamingId.value[sid] = null
      reasoningId.value[sid] = null
      goalNoteId.value[sid] = null
      await attachStream(sid, st.runId)
    } finally {
      reattaching.delete(st.runId)
    }
  }

  // attachStream subscribes to a run's SSE stream, updating this session's
  // chat items and goal chip. afterDone runs once the stream ends (used for
  // the goal loop's idle auto-continue after an interjected user run).
  //
  // claimRunId=false keeps runId[sid] on the run that currently owns the
  // session: a queued run must never steal the single answerInterrupt/cancel
  // slot (its interrupt-free lifetime makes the slot belong to the active
  // run by construction). The run_started handler claims the slot when a
  // queued run is promoted — at that point the previous run is guaranteed
  // terminal (the backend releases the gate only after persisting it).
  async function attachStream(
    sid: string,
    rid: string,
    afterDone?: () => void,
    claimRunId = true,
  ) {
    if (claimRunId) runId.value[sid] = rid
    runStreamControllers.get(rid)?.abort()
    const controller = new AbortController()
    runStreamControllers.set(rid, controller)
    try {
      await api.streamRun(rid, {
        onDelta: (t) => {
          // The manual /compact command streams its report as one delta
          // carrying the machine tag: divert it to the notice card — the
          // same card the compaction event below shows — instead of an
          // assistant bubble quoting the raw tag.
          if (isCompactedTag(t)) {
            items.push(sid, { id: nid(), kind: 'notice', content: t.trim() })
            return
          }
          appendDelta(sid, t)
        },
        onReasoning: (t) => appendReasoning(sid, t),
        onGoalNote: (t) => appendGoalNote(sid, t),
        onCompaction: (ev: CompactionPayload) => {
          // The server summarized the conversation ahead of this run's next
          // request. The live transcript keeps what it shows, so this notice
          // is where the user learns of it (a reload shows the summary).
          items.push(sid, { id: nid(), kind: 'notice', content: compactedNotice(ev) })
        },
        onToolCall: (tc) => addToolCall(sid, tc),
        onToolResult: (tr) => addToolResult(sid, tr),
        onInterrupt: (ev) => {
          // Park every pending card of the pause, in event order. The
          // reattach path REPLAYS the same interrupt events from history —
          // dedupe by answer key so a replay never stacks duplicate cards
          // (design §4 edge cases); a genuine re-park of the same pause
          // folds into the existing card too.
          const incoming: InterruptCardData[] = ev.cards?.length
            ? ev.cards.map((c) => ({ id: c.id, ns: c.ns ?? '', kind: c.kind, payload: c.payload }))
            : ev.kind && ev.kind !== 'multi'
              ? [{ id: '', ns: '', kind: ev.kind, payload: ev.payload }]
              : []
          const cur = interrupt.value[sid] ?? []
          const seen = new Set(cur.map(hitlCardKey))
          const next = [...cur]
          for (const c of incoming) {
            const key = hitlCardKey(c)
            if (seen.has(key)) continue
            seen.add(key)
            next.push(c)
          }
          interrupt.value[sid] = next
          status.value[sid] = 'awaiting'
        },
        onInterruptResolved: () => {
          // Fired live on answer and on replay: a satisfied interrupt must
          // never linger as an unanswered card (the refresh-reattach path
          // replays answered interrupts too). A partial answer re-parks the
          // remainder as a fresh interrupt event right after this.
          interrupt.value[sid] = null
          if (status.value[sid] === 'awaiting') status.value[sid] = 'running'
        },
        onTimeout: () => {
          // The parked TTL fired server-side: the run is being cancelled
          // and the terminal done follows. Cards persist in their "timed
          // out" state (buttons disabled) until then — never a run error.
          const cards = interrupt.value[sid]
          if (cards?.length) interrupt.value[sid] = cards.map((c) => ({ ...c, timedOut: true }))
        },
        onGoal: (ev) => {
          goal.value[sid] = ev.goal
          goalRunning.value[sid] = ev.running
        },
        onRunQueued(pos) {
          status.value[sid] = 'queued'
          queuePosition.value[sid] = pos
        },
        onQueuePosition(pos) {
          queuePosition.value[sid] = pos
        },
        onRunStarted(ev: RunStartedPayload) {
          status.value[sid] = 'running'
          delete queuePosition.value[sid]
          runId.value[sid] = rid
          // Wake-driver runs carry auto=true; user runs leave it absent.
          // The header's running pill marks auto runs (UIUX §4.3) until the
          // terminal done/error clears the flag.
          runAuto.value[sid] = ev?.auto === true
        },
        onResync() {
          // The gap exceeds the server's replay window (or a seq jump was
          // detected): fall back to refetching the full session messages.
          // loadSession skips already-loaded sessions, so reset loaded first
          // to force the refetch; after the rebuild the old streaming bubble
          // slots are stale — clear them so later deltas open fresh bubbles.
          const s = sessions.value.find((x) => x.id === sid)
          if (s) s.loaded = false
          void loadSession(sid).then(() => {
            streamingId.value[sid] = null
            reasoningId.value[sid] = null
          })
        },
        onDone: (cancelled, reason) => {
          closeStreaming(sid)
          closeReasoning(sid)
          closeGoalNote(sid)
          // A terminal event ends any parked interrupt too (TTL-cancelled
          // asks never get an interrupt_resolved of their own).
          interrupt.value[sid] = null
          status.value[sid] = 'done'
          delete queuePosition.value[sid]
          delete runAuto.value[sid]
          delete compacting.value[sid]
          pendingSteers.value[sid] = []
          refreshQueue(sid)
          // A cancelled run persists its partial transcript, synthesized
          // tool results and the stop tag server-side (spec
          // 2026-11-19-cancel-partial-output), but the LIVE view still
          // needs the localized marker here — other tabs, replays and
          // reattach see this event, not the persisted history; a reload
          // rebuilds from the transcript (the cancelling tab aborts its
          // stream before this event and marks via cancel() instead). The
          // done event's typed cause routes the copy (stopNoticeKey).
          if (cancelled) onRunCancelled(sid, rid, reason)
          afterDone?.()
          // The terminal SSE event fires just before the server persists the
          // final transcript, so let the save land before re-reading it.
          if (sid === activeId.value) window.setTimeout(() => void refreshContext(), 500)
        },
        onError: (msg) => {
          closeStreaming(sid)
          closeReasoning(sid)
          closeGoalNote(sid)
          interrupt.value[sid] = null
          error.value[sid] = msg
          status.value[sid] = 'error'
          delete queuePosition.value[sid]
          delete runAuto.value[sid]
          delete compacting.value[sid]
          pendingSteers.value[sid] = []
          refreshQueue(sid)
        },
      }, controller.signal)
    } catch (e) {
      if (controller.signal.aborted && isAbortError(e)) {
        if (runStreamControllers.get(rid) === controller) {
          closeStreaming(sid)
          closeReasoning(sid)
          closeGoalNote(sid)
        }
        return
      }
      closeStreaming(sid)
      closeReasoning(sid)
      closeGoalNote(sid)
      error.value[sid] = toErrorMessage(e)
      status.value[sid] = 'error'
      delete queuePosition.value[sid]
      refreshQueue(sid)
    } finally {
      if (runStreamControllers.get(rid) === controller) runStreamControllers.delete(rid)
    }
  }

  function abortRun(rid: string) {
    runStreamControllers.get(rid)?.abort()
  }

  return { serverRunState, runStateOf, seedRunState, connectGlobalEvents, maybeReattach, attachStream, abortRun }
}

export type RunStreams = ReturnType<typeof createRunStreams>
