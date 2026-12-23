// Transcript parsing: rebuild the UI item list from the backend's
// persisted messages.Message JSON. Pure functions — no store, no i18n —
// so the most intricate slice of session hydration is testable alone.
import type { Attachment, ChatItem, TranscriptMessage } from '../types'

let seq = 0
export const nid = () => `i${Date.now().toString(36)}${(seq++).toString(36)}`

// Harness-injected notification wrappers: background-shell/task completions,
// cron-fired scheduled prompts, input queued while a run was busy, and the
// derived stop notice a cancelled run persists (<run-stopped …/>,
// stopmark.go). Human messages that start with one of these tags are machine
// notifications for the model, never user speech — they render as dim system
// notices. The prefixes stop at the tag name (no closing >) so wrappers
// carrying attributes match too — the same tolerance the Go retain filter
// (runQuestion) applies to these tags.
// Canonical producer of the <tag> wrappers: Format in internal/agent/queue (Go).
const RUN_STOPPED_TAG = '<run-stopped'
const NOTICE_TAGS = [
  '<background-task-completed',
  '<scheduled-task',
  '<a2a-task',
  '<queued-user-input',
  RUN_STOPPED_TAG,
]

// isNoticeContent reports whether a Human message's content is one of the
// harness-injected notification wrappers (raw content, tags included).
// Shared by the reload path (messagesToItems) and the live send path (the
// sessions store's optimistic push) so both render them identically.
export function isNoticeContent(content: string): boolean {
  return NOTICE_TAGS.some((tag) => content.startsWith(tag))
}

// Compaction summaries are the System messages internal/compact puts in
// place of the history it summarized (the Go summaryMarker). They are
// conversation history — the only system messages a persisted transcript
// carries — and render as dim notices with the summary body as their text.
export const COMPACT_SUMMARY_MARKER = '<summary of earlier conversation>'

export function isCompactSummary(m: TranscriptMessage): boolean {
  return m.role === 'system' && (m.content ?? '').startsWith(COMPACT_SUMMARY_MARKER)
}

// compactSummaryBody strips the marker line from a summary's content.
export function compactSummaryBody(content: string): string {
  return content.slice(COMPACT_SUMMARY_MARKER.length).replace(/^\n/, '')
}

// isRunStoppedNotice reports whether notice content is a persisted
// <run-stopped run="…" reason="…"/> wrapper — the stop notice the server
// derives for a cancelled run. Shared by the reload path's dedup seeding
// (the sessions store) and the notice card's copy routing (ChatItemView).
// A live compaction notice: the run-events stream reports that the server
// summarized the conversation (the `compaction` event), and the chat shows a
// dim system notice for it. Its content is a machine tag carrying the token
// estimates — the card renders the localized copy, so the tag never shows.
// This notice is live only: it is not a persisted message, and a reload
// shows the persisted summary card (COMPACT_SUMMARY_MARKER) instead.
// The prefix runs into the first attribute so a longer tag name
// (<context-compacted-…>) is not mistaken for this one.
export const COMPACTED_TAG = '<context-compacted before="'

export function compactedNotice(ev: { before?: number; after?: number }): string {
  return `${COMPACTED_TAG}${ev.before ?? 0}" after="${ev.after ?? 0}"/>`
}

export function isCompactedNotice(content: string): boolean {
  return content.startsWith(COMPACTED_TAG)
}

export function parseCompacted(content: string): { before: number; after: number } {
  const before = Number(/before="(-?\d+)"/.exec(content)?.[1])
  const after = Number(/after="(-?\d+)"/.exec(content)?.[1])
  return { before: Number.isFinite(before) ? before : 0, after: Number.isFinite(after) ? after : 0 }
}

export function isRunStoppedNotice(content: string): boolean {
  return content.startsWith(RUN_STOPPED_TAG)
}

// parseRunStopped defensively extracts the run id and reason from a
// persisted stop tag. The format is fixed by the server (fmt Sprintf with
// double-quoted attributes), but a malformed or missing reason degrades to
// 'user_stop' — the common cancel case — instead of surfacing raw.
export function parseRunStopped(content: string): { run: string; reason: StopCause } {
  const run = /run="([^"]*)"/.exec(content)?.[1] ?? ''
  const reason = /reason="([^"]*)"/.exec(content)?.[1] ?? ''
  return { run, reason: normalizeStopCause(reason) }
}

// The wire-stable stop causes a run can be cancelled with — the web twin of
// the Go constants in internal/server/stopmark.go (user_stop, parked_ttl,
// server_stop, lease_lost), carried by the done event's reason field and the
// persisted <run-stopped …/> tag's reason attribute. Unknown or missing
// values degrade to user_stop so a garbled cause never renders raw.
export type StopCause = 'user_stop' | 'parked_ttl' | 'server_stop' | 'lease_lost'

const STOP_CAUSES: ReadonlySet<string> = new Set(['user_stop', 'parked_ttl', 'server_stop', 'lease_lost'])

export function normalizeStopCause(reason: unknown): StopCause {
  return typeof reason === 'string' && STOP_CAUSES.has(reason) ? (reason as StopCause) : 'user_stop'
}

// Copy routing shared by the live stop notice (the sessions store's done
// handler) and the persisted-tag renderer (ChatItemView) so reload and live
// views agree. Returns chat.* message KEYS only — translation stays at the
// call sites, keeping this module i18n-free like the rest of the file.
export type StopNoticeKey = 'chat.generationStopped' | 'chat.runTimedOut' | 'chat.runServerStopped' | 'chat.runLeaseLost'

export function stopNoticeKey(reason: unknown): StopNoticeKey {
  switch (normalizeStopCause(reason)) {
    case 'parked_ttl':
      return 'chat.runTimedOut'
    case 'server_stop':
      return 'chat.runServerStopped'
    case 'lease_lost':
      return 'chat.runLeaseLost'
    default:
      return 'chat.generationStopped'
  }
}

// Rebuild the UI item list from the backend's transcript (messages.Message
// JSON). Tool calls and results are preserved across turns this way. Human
// multimodal blocks become attachment thumbnails.
//
// Goal-loop machinery renders as loop progress, not chat: <goal-cycle> human
// messages are harness-injected continuation prompts (never user speech), and
// AI text inside a goal segment is per-cycle chatter. The segment ends at the
// <goal-report>-wrapped unified reply or the next real user message.
export function messagesToItems(msgs: TranscriptMessage[]): ChatItem[] {
  // Tool results land on their call's card (input + output in one card).
  // First-wins: a call id appears once per transcript.
  const results = new Map<string, string>()
  for (const m of msgs) {
    if (m.role === 'tool' && m.tool_call_id && !results.has(m.tool_call_id)) {
      results.set(m.tool_call_id, m.content ?? '')
    }
  }
  const out: ChatItem[] = []
  const consumed = new Set<string>()
  let inGoal = false
  for (const m of msgs) {
    switch (m.role) {
      case 'human':
      case 'user': {
        const content = m.content ?? ''
        if (content.startsWith('<goal-cycle')) {
          inGoal = true
          break // harness-injected goal continuation prompt — not user speech
        }
        if (content.startsWith('<relevant-memory')) {
          // ladyM recall context injected after tool results — model input,
          // never user speech (same class of harness message as goal-cycle).
          break
        }
        if (isNoticeContent(content)) {
          // Harness-injected notification (background completion, scheduled
          // task, queued input, persisted run stop): a dim system notice,
          // not a user bubble. Like the harness messages above it does not
          // end a goal segment — the loop keeps narrating past it until the
          // unified reply.
          out.push({ id: nid(), kind: 'notice', content })
          break
        }
        inGoal = false
        out.push({
          id: nid(),
          kind: 'user',
          content,
          attachments: imageAttachments(m),
        })
        break
      }
      case 'ai':
      case 'assistant':
        // Rebuild the thinking block from the persisted reasoning content
        // blocks so reloaded sessions show what the model thought.
        const reasoning = (m.content_blocks ?? [])
          .filter((b) => b.type === 'reasoning' && b.reasoning)
          .map((b) => b.reasoning ?? '')
          .join('')
        if (reasoning) {
          out.push({ id: nid(), kind: 'reasoning', content: reasoning, streaming: false })
        }
        const content = m.content ?? ''
        if (inGoal && content.startsWith('<goal-report>')) {
          // The run's single unified reply: the one goal text shown as an
          // assistant bubble, with the persistence markers stripped.
          out.push({ id: nid(), kind: 'assistant', content: stripGoalReport(content), streaming: false })
        } else if (inGoal) {
          if (content) {
            out.push({ id: nid(), kind: 'goal_note', content, streaming: false })
          }
        } else if (content) {
          out.push({ id: nid(), kind: 'assistant', content, streaming: false })
        }
        for (const tc of m.tool_calls ?? []) {
          const call: Extract<ChatItem, { kind: 'tool_call' }> = {
            id: nid(),
            kind: 'tool_call',
            toolCallId: tc.id ?? '',
            name: tc.name,
            args: tc.args ?? {},
          }
          const res = results.get(tc.id ?? '')
          if (res !== undefined) {
            call.result = res
            consumed.add(tc.id ?? '')
          }
          out.push(call)
        }
        break
      case 'system':
        // A compaction summary stays visible: it is what now stands in for
        // the messages it replaced. Any other system message is assembled
        // prompt and never rendered.
        if (isCompactSummary(m)) {
          out.push({ id: nid(), kind: 'notice', content: m.content ?? '' })
        }
        break
      case 'tool':
        // Merged above when its call is in the transcript; orphan results
        // (call trimmed away) keep a standalone card.
        if (!consumed.has(m.tool_call_id ?? '')) {
          out.push({
            id: nid(),
            kind: 'tool_result',
            toolCallId: m.tool_call_id ?? '',
            content: m.content ?? '',
          })
        }
        break
    }
  }
  return out
}

// stripGoalReport removes the <goal-report> persistence markers the backend
// wraps the goal run's unified reply with (they identify it on reload).
export function stripGoalReport(content: string): string {
  return content.replace(/^<goal-report>\n/, '').replace(/\n<\/goal-report>$/, '')
}

// imageAttachments extracts image content blocks from a human message.
export function imageAttachments(m: TranscriptMessage): Attachment[] | undefined {
  const imgs = (m.content_blocks ?? []).filter((b) => b.type === 'image' && b.base64)
  if (!imgs.length) return undefined
  return imgs.map((b, i) => ({
    id: nid() + i,
    name: `image-${i + 1}`,
    mimeType: b.mime_type ?? 'image/png',
    dataUrl: `data:${b.mime_type ?? 'image/png'};base64,${b.base64}`,
    base64: b.base64 ?? '',
  }))
}

