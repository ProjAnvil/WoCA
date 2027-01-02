import type { Ref } from 'vue'
import type { Attachment, InterruptCardData, RunStatus, Session } from '../../types'
import * as api from '../../api/client'
import i18n from '../../i18n'
import { truncate } from '../../lib/format'
import { toErrorMessage } from '../../lib/errors'
import { isCompactCommand, isNoticeContent, nid } from '../../lib/transcript'
import { useAgentStore, isPermissionMode, isThinkingLevel } from '../agent'
import type { ItemMutations } from './items'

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

// Compatibility matrix for the placeholder title the first message replaces:
// the pre-i18n zh literal (legacy sessions), the server's English default,
// the active locale's rendering, and an empty title. All four spellings must
// keep matching — do not prune the "dead-looking" literals.
export function newSessionTitleMatches(title: string): boolean {
  return (
    title === '\u65B0\u4F1A\u8BDD' ||
    title === 'New session' ||
    title === i18n.global.t('sessions.newSession') ||
    !title
  )
}

export interface SendDeps {
  demo: Ref<boolean>
  activeId: Ref<string>
  sessions: Ref<Session[]>
  status: Ref<Record<string, RunStatus>>
  error: Ref<Record<string, string>>
  interrupt: Ref<Record<string, InterruptCardData[] | null>>
  streamingId: Ref<Record<string, string | null>>
  queuePosition: Ref<Record<string, number>>
  // True while the session's live run is the manual /compact command run —
  // set at send time (the liveness row's "Compacting context…" state),
  // cleared on done/error or cancel.
  compacting: Ref<Record<string, boolean>>
  items: ItemMutations
  // Sends with a createRun POST in flight own the run they are about to
  // attach to — maybeReattach must not treat it as a foreign run (see
  // stream.ts).
  sending: Set<string>
  activeWorkspace: Ref<{ path: string; name: string }>
  attachStream: (
    sid: string,
    rid: string,
    afterDone?: () => void,
    claimRunId?: boolean,
  ) => Promise<void>
  sendGoalCommand: (command: string) => Promise<void>
  continueGoalLoop: (sid: string) => Promise<void>
}

/*
 * Send plane (command routing): the composer's submit path. A prompt is
 * routed in order — /goal commands to the goal lifecycle, runtime agent
 * commands (/permissions, /thinking, /quota) to the agent APIs — and
 * everything else becomes a model turn: optimistic user bubble, createRun,
 * and the stream attachment that renders the answer.
 */
export function createCommandRouter(deps: SendDeps) {
  const {
    demo,
    activeId,
    sessions,
    status,
    error,
    interrupt,
    streamingId,
    queuePosition,
    compacting,
    items,
    sending,
    activeWorkspace,
    attachStream,
    sendGoalCommand,
    continueGoalLoop,
  } = deps
  const { push, closeStreaming } = items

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
    if (s && newSessionTitleMatches(s.title)) {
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

  return { send }
}

export type CommandRouter = ReturnType<typeof createCommandRouter>
