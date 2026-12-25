import { defineStore } from 'pinia'
import { computed, ref, watch } from 'vue'
import type {
  Attachment,
  CardAnswerEntry,
  ChatItem,
  Goal,
  Interrupt,
  InterruptCardData,
  RunStatus,
  Session,
  SessionDeleteReport,
  WorkspaceGroup,
} from '../types'
import * as api from '../api/client'
import type { SessionQueueItem } from '../api/client'
import i18n from '../i18n'
import { truncate, baseName } from '../lib/format'
import { asksOf, hitlCardKey } from '../lib/hitl'
import { isCompactCommand, isNoticeContent, isRunStoppedNotice, messagesToItems, nid, parseRunStopped, stopNoticeKey } from '../lib/transcript'
import { useAgentStore, isPermissionMode, isThinkingLevel } from './agent'
import { toErrorMessage } from '../lib/errors'
import { useActivityStore } from './activity'
import { createItemMutations } from './sessions/items'
import { createContextTracker } from './sessions/context'
import { createRunStreams } from './sessions/stream'

// demoReply is a canned assistant answer used when the store runs in demo mode
// (no backend), so the standalone demo remains interactive.
function demoReply(prompt: string): string {
  return [
    i18n.global.t('sessions.demo.reply', { prompt: truncate(prompt, 24) }),
    '',
    '```',
    i18n.global.t('sessions.demo.codeBody'),
    '```',
    '',
    i18n.global.t('sessions.demo.realMode'),
    i18n.global.t('sessions.demo.toolCards'),
  ].join('\n')
}

// Orchestrating session store: list/selection/workspace grouping plus the
// send/goal/interrupt lifecycle. The three planes live in ./sessions/*:
// items.ts (live-block mutations), context.ts (usage snapshot), stream.ts
// (server run state + SSE attach/reattach).
export const useSessionStore = defineStore('sessions', () => {
  const sessions = ref<Session[]>([])
  const activeId = ref('')

  const items = ref<Record<string, ChatItem[]>>({})
  // True while a session's transcript is being fetched (message skeletons).
  const historyLoading = ref(false)
  const status = ref<Record<string, RunStatus>>({})
  // 1-based queue position while a run waits on the session gate (backend
  // admission; absent = not queued).
  const queuePosition = ref<Record<string, number>>({})
  const error = ref<Record<string, string>>({})
  const runId = ref<Record<string, string>>({})
  // Parked interrupt cards per session, in pause order: one entry per
  // pending card of the parked pause (multi-card stacks, design §4). The
  // legacy single-card shape is derived (activeInterrupt) so InterruptModal
  // keeps rendering old-style pauses; HitlStack renders everything else.
  const interrupt = ref<Record<string, InterruptCardData[] | null>>({})
  // Text submitted via send() while a run is active: queued into the live
  // run's input immediately (Codex-style steering) rather than waiting for
  // it to finish. Cleared on completion; resubmitted as a fresh turn if the
  // run is canceled before it lands (see cancel()).
  const pendingSteers = ref<Record<string, string[]>>({})
  // Server-authoritative queue snapshot per session (the editable steering
  // list): pending mid-turn input in delivery order, keyed by the stable
  // ids the reorder/remove endpoints address. Refetched after every steer
  // lands and at every run-terminal transition; a light poll keeps it
  // fresh while the session is busy (drains consume entries with no
  // event of their own).
  const queue = ref<Record<string, SessionQueueItem[]>>({})
  const streamingId = ref<Record<string, string | null>>({})
  // The reasoning (thinking) item currently streaming for a session.
  const reasoningId = ref<Record<string, string | null>>({})
  // The goal-loop narration block currently streaming for a session (cycle
  // banners + per-cycle chatter; never an answer bubble).
  const goalNoteId = ref<Record<string, string | null>>({})
  // Goal mode: per-session goal snapshot + whether the goal loop is running.
  const goal = ref<Record<string, Goal | null>>({})
  const goalRunning = ref<Record<string, boolean>>({})
  const goalPanelOpen = ref(false)
  // Session activity popover (F3): the open flag lives here (goalPanelOpen
  // precedent) so the header trigger and the ⌘K palette share one source.
  const activityPanelOpen = ref(false)
  // True while a session's live run was auto-started by the wake driver
  // (run_started.auto) — the header marks such runs "auto" (UIUX §4.3).
  // Cleared when the run reaches done/error.
  const runAuto = ref<Record<string, boolean>>({})
  // True while a session's live run is the manual /compact command run —
  // set at send time (the command carries no event marker of its own), so
  // the liveness row can show "Compacting context…" instead of the generic
  // running state. Cleared when the run reaches done/error or is cancelled.
  const compacting = ref<Record<string, boolean>>({})
  // Session activity panel state (F2): keyed by session inside the store;
  // this orchestrator only triggers its lifecycle (switch/delete/demo).
  const activity = useActivityStore()

  // --- demo mode (the standalone demo app seeds this instead of the backend) ---
  const demo = ref(false)

  const mutations = createItemMutations({ items, streamingId, reasoningId, goalNoteId, runId })
  const { list, push, closeStreaming, closeReasoning, closeGoalNote } = mutations

  // Stopped-run marker (audit): a stopped run's trace is covered by a live
  // signal and a persisted one. Live: the SSE done event's cancelled flag
  // (other tabs, replays, reattach) and cancel()'s own confirmed stop (the
  // cancelling tab aborts its stream before done can arrive). Persisted: the
  // <run-stopped …/> tag a cancelled run's derived history ends with, which
  // the reload path (loadSession → messagesToItems) rebuilds as a notice.
  // All routes funnel through this per-run-guarded notice push — one marker
  // per run, never two when the paths race; the reload path seeds the guard
  // from the persisted tags' run ids (the run attribute is the live key).
  const stoppedRunNotices = new Set<string>()
  // reason is the done event's typed stop cause; unknown or missing values
  // route to the user-stop copy (stopNoticeKey degrades defensively), the
  // same routing the persisted tag renders on reload.
  function pushStoppedNotice(sid: string, rid: string, reason?: string) {
    if (!rid || stoppedRunNotices.has(rid)) return
    stoppedRunNotices.add(rid)
    push(sid, { id: nid(), kind: 'notice', content: i18n.global.t(stopNoticeKey(reason)) })
  }

  const { contextInfo, contextLoading, contextError, refreshContext } = createContextTracker({
    activeId,
    items,
    demo,
  })

  // Sessions with a createRun POST in flight. The server's global `running`
  // event races the POST response; without this marker maybeReattach would
  // treat our own just-started run as a foreign one (local status is still
  // the previous turn's) and rebuild items from the pre-run disk snapshot,
  // wiping the optimistic user bubble send() just pushed.
  const sending = new Set<string>()

  const streams = createRunStreams({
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
    items: mutations,
    sending,
    onRunCancelled: (sid, rid, reason) => pushStoppedNotice(sid, rid, reason),
    loadSession: (id) => loadSession(id),
    refreshContext: () => refreshContext(),
    refreshQueue: (sid) => void refreshQueue(sid),
  })
  const { serverRunState, runStateOf, seedRunState, connectGlobalEvents, maybeReattach, attachStream, abortRun } = streams

  const activeSession = computed(() => sessions.value.find((s) => s.id === activeId.value))
  const activeItems = computed(() => items.value[activeId.value] ?? [])
  const activeStatus = computed(() => status.value[activeId.value] ?? 'idle')
  const activeError = computed(() => error.value[activeId.value] ?? '')
  // The legacy single-card view: only a pure legacy pause (one NS-less card
  // of a legacy kind) surfaces here; multi-card pauses, approvals envelopes
  // and NS-keyed cards belong to the HitlStack (activeHitlCards below).
  const activeInterrupt = computed<Interrupt | null>(() => {
    const cards = interrupt.value[activeId.value]
    if (!cards || cards.length !== 1) return null
    const c = cards[0]
    if (c.kind === 'approvals' || c.ns) return null
    return { kind: c.kind, payload: c.payload } as unknown as Interrupt
  })
  // The stack's card list: every pause the HitlStack renders (more than one
  // pending card, an approvals envelope, or an NS-keyed new-topology card).
  const activeHitlCards = computed<InterruptCardData[] | null>(() => {
    const cards = interrupt.value[activeId.value]
    if (!cards || !cards.length) return null
    if (cards.length > 1 || cards.some((c) => c.kind === 'approvals' || c.ns)) return cards
    return null
  })
  const activeGoal = computed(() => goal.value[activeId.value] ?? null)
  const activePendingSteers = computed(() => pendingSteers.value[activeId.value] ?? [])
  // The active session's server-queue snapshot (the editable steering list).
  const activeQueue = computed(() => queue.value[activeId.value] ?? [])
  // The active session's live run is the manual /compact command run.
  const activeCompacting = computed(() => !!compacting.value[activeId.value])

  // Sessions grouped by workspace (list is newest-first, so groups are too).
  // The key is the workspace path when known, falling back to its name.
  const workspaceGroups = computed<WorkspaceGroup[]>(() => {
    const groups: WorkspaceGroup[] = []
    const byKey = new Map<string, WorkspaceGroup>()
    for (const s of sessions.value) {
      const path = s.workspace ?? ''
      const name = s.workspaceName || (path ? baseName(path) : '') || i18n.global.t('sessions.defaultWorkspace')
      const key = path || `name:${name}`
      let g = byKey.get(key)
      if (!g) {
        g = { key, path, name, sessions: [] }
        byKey.set(key, g)
        groups.push(g)
      }
      g.sessions.push(s)
    }
    return groups
  })

  const activeWorkspace = computed(() => {
    const s = activeSession.value
    if (s) {
      return { path: s.workspace ?? '', name: s.workspaceName || (s.workspace ? baseName(s.workspace) : '') || i18n.global.t('sessions.defaultWorkspace') }
    }
    const g = workspaceGroups.value[0]
    return g ? { path: g.path, name: g.name } : { path: '', name: i18n.global.t('sessions.defaultWorkspace') }
  })

  const activeWorkspaceKey = computed(() => {
    const ws = activeWorkspace.value
    return ws.path || `name:${ws.name}`
  })

  function ensureMaps(id: string) {
    if (!items.value[id]) items.value[id] = []
    if (!status.value[id]) status.value[id] = 'idle'
    if (!interrupt.value[id]) interrupt.value[id] = null
    if (!streamingId.value[id]) streamingId.value[id] = null
    if (!(id in goal.value)) goal.value[id] = null
    if (!(id in goalRunning.value)) goalRunning.value[id] = false
    if (!(id in goalNoteId.value)) goalNoteId.value[id] = null
  }

  function setDemo(v: boolean) {
    demo.value = v
    activity.setDemo(v)
  }
  function seed(seedSessions: Session[], itemsMap: Record<string, ChatItem[]>) {
    sessions.value = seedSessions.map((s) => ({
      ...s,
      workspace: s.workspace ?? '',
      workspaceName: s.workspaceName ?? '',
    }))
    items.value = { ...itemsMap }
    if (seedSessions.length) {
      activeId.value = seedSessions[0].id
      for (const s of seedSessions) ensureMaps(s.id)
    }
  }
  function triggerInterrupt(intr: Interrupt) {
    const sid = activeId.value
    if (!sid) return
    interrupt.value[sid] = [{ id: '', ns: '', kind: intr.kind, payload: intr.payload }]
    status.value[sid] = 'awaiting'
  }

  async function init() {
    // The global events stream must live on EVERY boot path: a fresh
    // install (empty list) and a failed listing still need activity_changed
    // / wake / session-state signals — otherwise the first session's
    // activity badge and run state never update until a reload.
    connectGlobalEvents()
    try {
      const list = await api.listSessions()
      if (list.length === 0) {
        await createSession()
        return
      }
      sessions.value = list.map((s) => ({
        id: s.id,
        title: s.title,
        updatedAt: s.updated_at,
        loaded: false,
        workspace: s.workspace ?? '',
        workspaceName: s.workspace_name ?? (s.workspace ? baseName(s.workspace) : i18n.global.t('sessions.defaultWorkspace')),
        origin: s.origin,
      }))
      activeId.value = sessions.value[0].id
      seedRunState(list)
      await loadSession(sessions.value[0].id)
      // A run still in flight from before the refresh: stream it again.
      maybeReattach(activeId.value)
    } catch {
      await createSession()
    }
  }

  async function createSession(workspace?: { path?: string; name?: string }) {
    const wsPath = workspace?.path ?? activeWorkspace.value.path
    const wsName = workspace?.name ?? activeWorkspace.value.name
    let id = ''
    let path = wsPath
    let name = wsName
    try {
      const resp = await api.createSession(wsPath)
      id = resp.session_id
      // Prefer the server's resolved values (it expands ~ to an absolute path
      // and derives the display name) so later runs reuse the same workspace.
      path = resp.workspace ?? wsPath
      name = resp.workspace_name ?? wsName
    } catch {
      id = `tmp-${nid()}`
    }
    sessions.value = [
      { id, title: i18n.global.t('sessions.newSession'), updatedAt: '', loaded: true, workspace: path, workspaceName: name },
      ...sessions.value,
    ]
    ensureMaps(id)
    activeId.value = id
    // A fresh session starts empty: clear the previous session's snapshot so
    // the context chip shows its disabled state, not stale numbers.
    contextInfo.value = null
    contextError.value = ''
  }

  async function loadSession(id: string) {
    const s = sessions.value.find((x) => x.id === id)
    if (!s) return
    ensureMaps(id)
    if (!s.loaded) {
      historyLoading.value = true
      try {
        const { messages } = await api.getSession(id)
        const built = messagesToItems(messages)
        items.value[id] = built
        // Persisted stop notices claim their run ids in the stopped-run
        // guard so a later live cancelled-done for the same run (reattach
        // replay racing the reloaded history) cannot double-card it.
        for (const it of built) {
          if (it.kind === 'notice' && isRunStoppedNotice(it.content)) {
            const rid = parseRunStopped(it.content).run
            if (rid) stoppedRunNotices.add(rid)
          }
        }
        s.loaded = true
      } catch {
        items.value[id] = []
      } finally {
        historyLoading.value = false
      }
    }
    // Refresh the goal chip (sidecar-backed after a server restart).
    api.getGoal(id).then((g) => {
      goal.value[id] = g.goal
      goalRunning.value[id] = g.running
    }).catch(() => {})
    // Context snapshot once this session's items are loaded (the empty-check
    // inside needs the final transcript, not the pre-load state).
    if (id === activeId.value) void refreshContext()
  }

  async function setActive(id: string) {
    activeId.value = id
    // The activity panel follows the active session (PM §F2): schedule its
    // snapshot refetch before the (slower) transcript load so both land
    // together; a cached session keeps its snapshot meanwhile.
    activity.refresh(id)
    await loadSession(id)
    // Switching onto a session whose run lives on the server (started in
    // another tab / before a refresh): pick its stream back up.
    maybeReattach(id)
  }

  // removeSession deletes a session server-side and drops all of its local
  // state, returning the D2 teardown report (what the release actually
  // killed/stopped/removed) for the caller to surface. Deleting the active
  // session switches to the newest remaining session of the same workspace
  // (else the newest overall, else a fresh one). A session with a live run
  // refuses — stop it first.
  async function removeSession(id: string): Promise<SessionDeleteReport | null> {
    const st = status.value[id] ?? 'idle'
    if (st === 'running' || st === 'awaiting' || st === 'queued') {
      throw new Error(i18n.global.t('sessions.sessionBusyDeleteFirst'))
    }
    const report = demo.value ? null : await api.deleteSession(id)
    const target = sessions.value.find((s) => s.id === id)
    const wsPath = target?.workspace ?? ''
    sessions.value = sessions.value.filter((s) => s.id !== id)
    for (const m of [items, status, queuePosition, error, runId, interrupt, streamingId, reasoningId, goalNoteId, goal, goalRunning, runAuto, compacting, queue]) {
      delete m.value[id]
    }
    activity.forget(id)
    if (serverRunState.value[id]) {
      const next = { ...serverRunState.value }
      delete next[id]
      serverRunState.value = next
    }
    if (activeId.value === id) {
      const next =
        sessions.value.find((s) => s.workspace === wsPath) ?? sessions.value[0]
      if (next) await setActive(next.id)
      else await createSession(wsPath ? { path: wsPath } : undefined)
    }
    return report
  }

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

  async function send(text: string, attachments?: Attachment[], comments?: Array<{ file: string; line: number; text: string }>) {
    const sid = activeId.value
    const prompt = text.trim()
    if ((!prompt && !attachments?.length) || !sid) return
    const st = status.value[sid] ?? 'idle'
    // A run already in flight no longer blocks: the backend queues the new
    // run behind it (per-session admission). Awaiting still drops — answer
    // the interrupt first.
    if (st === 'awaiting') return

    // /goal commands execute server-side without a model turn; set/resume
    // start the goal loop and stream it like a normal run. Match "/goal"
    // followed by whitespace or end-of-input so "/goals" is NOT intercepted.
    if (/^\/goal(\s|$)/.test(prompt)) {
      await sendGoalCommand(prompt.slice('/goal'.length).trim())
      return
    }

    // Runtime agent commands (permission mode / thinking / quota) run against
    // the dedicated APIs instead of a model turn.
    if (await tryAgentCommand(prompt)) return

    // Tagged notifications are harness-injected, never user speech: the
    // isNoticeContent rule messagesToItems applies on reload keeps the live
    // optimistic item and the reloaded transcript identical. (The command
    // echoes below push "/…"-prefixed strings — they can never match a tag.)
    if (isNoticeContent(prompt)) {
      push(sid, { id: nid(), kind: 'notice', content: prompt })
    } else {
      push(sid, {
        id: nid(),
        kind: 'user',
        content: prompt,
        attachments: attachments?.length ? attachments : undefined,
        fresh: true,
      })
    }
    error.value[sid] = ''
    interrupt.value[sid] = null
    streamingId.value[sid] = null

    const s = sessions.value.find((x) => x.id === sid)
    // Match every placeholder spelling: the pre-i18n zh literal (legacy
    // sessions), the server's English default title, the active locale's
    // rendering, and an empty title.
    if (s && (s.title === '\u65B0\u4F1A\u8BDD' || s.title === 'New session' || s.title === i18n.global.t('sessions.newSession') || !s.title)) {
      s.title = truncate(prompt || attachments?.[0]?.name || i18n.global.t('sessions.imageMessage'), 40)
    }

    if (demo.value) {
      push(sid, { id: nid(), kind: 'assistant', content: demoReply(prompt), streaming: false })
      status.value[sid] = 'done'
      return
    }

    // Mark the send in flight for its whole POST window: the global events
    // stream may deliver this run's `running` state before createRun
    // resolves, and maybeReattach must not treat it as a foreign run.
    sending.add(sid)
    // A /compact command run gets its own in-progress affordance (the
    // liveness row's "Compacting context…"): the command carries no event
    // marker, so the draft is the signal (same whole-word rule the server's
    // parseCompactPrompt applies).
    compacting.value[sid] = isCompactCommand(prompt)
    try {
      const payload = (attachments ?? []).map((a) => ({
        name: a.name,
        mime_type: a.mimeType,
        data: a.base64,
      }))
      const res = await api.createRun(sid, prompt, activeWorkspace.value.path, payload, comments)
      // The response reports whether the run started or queued behind the
      // session gate; run_started on the stream flips queued → running. A
      // queued run leaves runId on the active run (claim only on promotion).
      status.value[sid] = res.state === 'queued' ? 'queued' : 'running'
      if (res.state === 'queued') queuePosition.value[sid] = res.queue_position
      // The status assignment above re-enables the reattach guard; drop the
      // marker before awaiting the stream so maybeReattach stays available
      // if this stream later dies mid-run.
      sending.delete(sid)
      // After an interjected user run finishes, an active goal keeps looping
      // (Codex's session-idle continuation scheduling).
      await attachStream(sid, res.run_id, () => void continueGoalLoop(sid), res.state !== 'queued')
    } catch (e) {
      sending.delete(sid)
      closeStreaming(sid)
      error.value[sid] = toErrorMessage(e)
      status.value[sid] = 'error'
      delete compacting.value[sid]
    }
  }

  // tryAgentCommand handles /permissions, /thinking and /quota in the chat
  // box: the user message is echoed, the command runs against /api/agent (or
  // /api/quota), and a non-streaming assistant bubble shows the result.
  // Returns false (sending falls through to a model turn) for other prompts
  // or when no backend is connected.
  async function tryAgentCommand(prompt: string): Promise<boolean> {
    if (demo.value) return false
    const sid = activeId.value
    if (!sid) return false
    const cmd = prompt.split(/\s+/)[0]
    const arg = prompt.split(/\s+/)[1] ?? ''
    if (cmd !== '/permissions' && cmd !== '/thinking' && cmd !== '/quota') return false

    const agentCtl = useAgentStore()
    push(sid, { id: nid(), kind: 'user', content: prompt, fresh: true })
    status.value[sid] = 'running'
    error.value[sid] = ''
    let out = ''
    try {
      if (cmd === '/permissions') {
        if (arg && isPermissionMode(arg)) {
          await agentCtl.setMode(arg)
          out =
            i18n.global.t('sessions.commands.permissionSwitched', {
              label: agentCtl.modeLabel,
              mode: agentCtl.mode,
            }) + '\n'
        } else {
          await agentCtl.load()
          out =
            i18n.global.t('sessions.commands.permissionCurrent', {
              label: agentCtl.modeLabel,
              mode: agentCtl.mode,
            }) + '\n'
        }
      } else if (cmd === '/thinking') {
        if (arg && isThinkingLevel(arg)) {
          await agentCtl.setThinking(arg)
          out =
            i18n.global.t('sessions.commands.thinkingSet', {
              label: agentCtl.thinkingLabel,
              budget: agentCtl.thinkingBudget,
            }) + '\n'
        } else {
          await agentCtl.load()
          out =
            i18n.global.t('sessions.commands.thinkingCurrent', {
              label: agentCtl.thinkingLabel,
              budget: agentCtl.thinkingBudget,
            }) + '\n'
        }
      } else {
        await agentCtl.refreshQuota()
        out = agentCtl.quotaText + '\n'
      }
      push(sid, { id: nid(), kind: 'assistant', content: out, streaming: false, ts: Date.now() })
    } catch (e) {
      // Failures must also leave feedback in the chat (a banner disappears
      // when the state flips again; a chat bubble does not).
      const msg = toErrorMessage(e)
      push(sid, {
        id: nid(),
        kind: 'assistant',
        content: i18n.global.t('sessions.commands.failed', { message: msg }),
        streaming: false,
        ts: Date.now(),
      })
    }
    status.value[sid] = 'done'
    return true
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

  async function answerInterrupt(approve: boolean, answers?: string[]) {
    const sid = activeId.value
    const rid = runId.value[sid]
    const cards = interrupt.value[sid]
    if (!cards?.length) return
    const intr = activeInterrupt.value
    // Demo mode (no live run): just clear the interrupt.
    if (!rid || demo.value) {
      interrupt.value[sid] = null
      status.value[sid] = 'done'
      return
    }
    try {
      const body = intr?.kind === 'ask' ? { answers: answers ?? [] } : { approve }
      await api.answerRun(rid, body)
      interrupt.value[sid] = null
      status.value[sid] = 'running'
    } catch (e) {
      error.value[sid] = toErrorMessage(e)
      status.value[sid] = 'error'
      interrupt.value[sid] = null
    }
  }

  // answerCards answers a subset of the parked cards with the list-form body
  // {answers: [{key, value}]} (Task 8 contract): entries address cards by
  // their NS-keyed answer key; cards without an entry re-park server-side,
  // so the optimistic removal only drops what this call answered.
  async function answerCards(entries: CardAnswerEntry[]) {
    const sid = activeId.value
    const rid = runId.value[sid]
    const cards = interrupt.value[sid]
    if (!cards?.length || !entries.length) return
    if (!rid || demo.value) {
      interrupt.value[sid] = null
      status.value[sid] = 'done'
      return
    }
    try {
      await api.answerRun(rid, { answers: entries })
      const answered = new Set(entries.map((e) => e.key))
      // A session-grant entry collapses the server's same-rule-key siblings
      // (their ask decisions predate the grant): mirror that here so the
      // optimistic remainder matches what actually re-parks.
      const grantedKeys = new Set<string>()
      for (const e of entries) {
        const dec = (e.value as { decisions?: Record<string, { grant?: string }> })?.decisions ?? {}
        const card = cards.find((c) => hitlCardKey(c) === e.key)
        for (const a of asksOf(card ?? ({ payload: {} } as never))) {
          if (dec[a.call_id]?.grant === 'session' && a.session_rule_key) {
            grantedKeys.add(a.session_rule_key)
          }
        }
      }
      const rest = cards.filter((c) => {
        if (answered.has(hitlCardKey(c))) return false
        if (!grantedKeys.size) return true
        const asks = asksOf(c)
        return !(asks.length && asks.every((a) => a.session_rule_key && grantedKeys.has(a.session_rule_key)))
      })
      if (rest.length) {
        interrupt.value[sid] = rest
      } else {
        interrupt.value[sid] = null
        status.value[sid] = 'running'
      }
    } catch (e) {
      // The parked cards stay for retry; the failing card surfaces the
      // error inline (HitlCard) and the session error channel records it.
      error.value[sid] = toErrorMessage(e)
      throw e
    }
  }

  function cancel() {
    const sid = activeId.value
    if (!sid) return
    const rid = runId.value[sid]
    // Only a still-live run earns a stop marker: a click racing the run's
    // own completion (the POST succeeds on a finished run too) must not
    // stamp "stopped" over a cleanly persisted answer.
    const wasBusy = ['running', 'awaiting', 'queued'].includes(status.value[sid] ?? 'idle')
    if (rid) abortRun(rid)
    closeStreaming(sid)
    closeReasoning(sid)
    closeGoalNote(sid)
    interrupt.value[sid] = null
    // The aborted stream never delivers its terminal event, so the local
    // compacting flag clears here (a cancelled /compact never compacted).
    delete compacting.value[sid]
    // A run canceled with steers still pending resubmits them as a fresh
    // turn immediately (Codex parity) instead of losing them.
    const steers = pendingSteers.value[sid]
    pendingSteers.value[sid] = []
    if (!rid) {
      status.value[sid] = 'done'
      return
    }
    // Only flip to done once the server confirms the cancel; if the request
    // fails the run is still live, so surface the error instead of silently
    // pretending the run ended (the attached stream will keep updating it).
    api.cancelRun(rid).then(
      () => {
        status.value[sid] = 'done'
        // The local stream was aborted above before the server's
        // synthesized tool_result events could arrive — flip every open
        // tool card (no result yet) to the local aborted terminal so no
        // spinner survives the stop. Live view only: a reload rebuilds from
        // the persisted transcript, where the server's synthesized results
        // are the truth (spec 2026-11-19-cancel-partial-output D5).
        const ls = items.value[sid]
        if (ls?.length) {
          const aborted = i18n.global.t('chat.toolAborted')
          items.value[sid] = ls.map((it) =>
            it.kind === 'tool_call' && it.result === undefined ? { ...it, result: aborted } : it,
          )
        }
        // Mark the stopped run through the same guarded push the stream
        // path uses.
        if (wasBusy) pushStoppedNotice(sid, rid)
        // The aborted stream never delivers its terminal event, so the
        // queue snapshot re-reads here: undrained steers stay server-side
        // (the wake driver / next run takes them) whatever the resubmission
        // below does, and the list must show that truth.
        void refreshQueue(sid)
        if (steers && steers.length) void send(steers.join('\n'))
      },
      (e) => {
        error.value[sid] = toErrorMessage(e)
        status.value[sid] = 'error'
      },
    )
  }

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

  // removeQueuedInput drops one queued input by id. Optimistic removal,
  // then the DELETE response snapshot wins; any failure (404 = already
  // drained or foreign) re-reads the truth instead of surfacing an error.
  async function removeQueuedInput(qid: number) {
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

  return {
    sessions,
    activeId,
    activeSession,
    activeItems,
    activeStatus,
    // Raw per-session status map (exposed alongside runId/queuePosition for
    // read-only consumers and component tests).
    status,
    activeError,
    activeInterrupt,
    // The parked-card map (read-only consumers and component tests; the
    // write paths are the stream handlers and the answer actions below).
    interrupt,
    activeHitlCards,
    activeGoal,
    activePendingSteers,
    // The active session's server-queue snapshot (editable steering list)
    // and the actions over it — see refreshQueue/reorderQueue/
    // removeQueuedInput above.
    activeQueue,
    refreshQueue,
    reorderQueue,
    removeQueuedInput,
    goal,
    goalRunning,
    goalPanelOpen,
    activityPanelOpen,
    // True while the session's current run was auto-started by the wake
    // driver — the header's running pill marks it "auto" (UIUX §4.3).
    runAuto,
    // True while the session's current run is the manual /compact command
    // run — the liveness row swaps in the "Compacting context…" state.
    compacting,
    activeCompacting,
    runId,
    queuePosition,
    workspaceGroups,
    historyLoading,
    activeWorkspace,
    activeWorkspaceKey,
    serverRunState,
    runStateOf,
    contextInfo,
    contextLoading,
    contextError,
    refreshContext,
    init,
    demo,
    loadSession,
    createSession,
    setActive,
    removeSession,
    send,
    sendGoalCommand,
    continueGoalLoop,
    answerInterrupt,
    answerCards,
    cancel,
    steer,
    setDemo,
    seed,
    triggerInterrupt,
  }
})
