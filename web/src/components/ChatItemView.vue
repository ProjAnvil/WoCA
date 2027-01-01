<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bell, Brain, Bug, Check, ChevronDown, Copy, Loader2, RotateCcw, Target, X } from 'lucide-vue-next'
import type { ChatItem, TodoItem } from '../types'
import { renderMarkdown, markdownToPlain } from '../lib/markdown'
import { decorateCodeBlocks, highlightCodeBlocks } from '../lib/codeBlocks'
import {
  compactSummaryBody,
  COMPACT_SUMMARY_MARKER,
  isCompactedNotice,
  isRunStoppedNotice,
  parseCompacted,
  parseRunStopped,
  stopNoticeKey,
} from '../lib/transcript'
import { fmtTokens } from '../lib/format'
import { useSmoothStream } from '../composables/useSmoothStream'
import { useSessionStore } from '../stores/sessions'
import { useSettingsStore } from '../stores/settings'
import { useServerSettingsStore } from '../stores/serverSettings'
import { useConfirmStore } from '../stores/confirm'
import { useToastStore } from '../stores/toast'
import { dropLastTurn } from '../api/client'
import Avatar from './Avatar.vue'
import WCollapseCard from './ui/WCollapseCard.vue'
import WDropdown from './ui/WDropdown.vue'
import AppCard from './AppCard.vue'
import WorkflowCard from './WorkflowCard.vue'
import TodoCard from './TodoCard.vue'

const props = defineProps<{ item: ChatItem; undoable?: boolean }>()
const emit = defineEmits<{ (e: 'render-tick'): void }>()
const { t } = useI18n()
const settings = useSettingsStore()
const serverSettings = useServerSettingsStore()
const sessions = useSessionStore()
const confirmDialog = useConfirmStore()
const toast = useToastStore()

// Undo last turn (moved here from the Changes tab header, where the
// session-level action sat next to file-diff controls): drops the most
// recent user+assistant exchange. Only rendered on the last finished
// assistant bubble (ChatPanel computes `undoable`).
const undoBusy = ref(false)
async function undoLastTurn() {
  const sid = sessions.activeId
  if (!sid || undoBusy.value) return
  const ok = await confirmDialog.ask({
    title: t('chat.undoLastTurnTitle'),
    body: t('chat.undoLastTurnBody'),
    confirmLabel: t('chat.undoLastTurn'),
    cancelLabel: t('common.cancel'),
    tone: 'danger',
  })
  if (!ok) return
  undoBusy.value = true
  try {
    await dropLastTurn(sid)
    await sessions.loadSession(sid)
    toast.success(t('chat.turnDropped'))
  } catch (e) {
    toast.error(e)
  } finally {
    undoBusy.value = false
  }
}

const isText = computed(() => props.item.kind === 'user' || props.item.kind === 'assistant')
const isUser = computed(() => props.item.kind === 'user')

// Narrow item.kind inside each computed so the discriminated union yields
// the fields directly — no blind casts on the raw item.
const textContent = computed(() => {
  const it = props.item
  return it.kind === 'user' || it.kind === 'assistant' ? it.content : ''
})
const streaming = computed(() => {
  const it = props.item
  return it.kind === 'assistant' ? it.streaming : false
})

// Word-paced display smoothing: the store stays the source of truth; the
// bubble renders the released prefix while streaming and the exact content
// once settled. Each released chunk re-triggers stick-to-bottom upstream.
const smooth = useSmoothStream({
  content: () => (props.item.kind === 'assistant' ? props.item.content : ''),
  streaming: () => streaming.value,
  onTick: () => emit('render-tick'),
})
const shownContent = computed(() => (streaming.value ? smooth.display.value : textContent.value))
const textHtml = computed(() => (isText.value ? renderMarkdown(shownContent.value) : ''))

// Decorate fenced blocks (language header + copy) after every settled
// render — mount, content change, stream end; never mid-stream (v-html
// replaces the subtree each tick).
const mdBody = ref<HTMLElement | null>(null)
watch(
  [textHtml, streaming],
  async () => {
    if (streaming.value) return
    await nextTick()
    if (mdBody.value) {
      decorateCodeBlocks(mdBody.value, { copy: t('chat.copyCode'), copied: t('chat.codeCopied') })
      highlightCodeBlocks(mdBody.value)
    }
  },
  { immediate: true, flush: 'post' },
)
const attachments = computed(() => {
  const it = props.item
  return it.kind === 'user' ? it.attachments : undefined
})

const reasoningContent = computed(() => {
  const it = props.item
  return it.kind === 'reasoning' ? it.content : ''
})
const reasoningStreaming = computed(() => {
  const it = props.item
  return it.kind === 'reasoning' ? it.streaming : false
})
// Live thinking stays expanded so the user can watch it; once the answer
// starts the block collapses to its header (click to expand again).
const reasoningOpen = ref(reasoningStreaming.value)
watch(reasoningStreaming, (live) => {
  if (!live) reasoningOpen.value = false
})

const reasoningDurationSec = computed(() => {
  const it = props.item
  if (it.kind !== 'reasoning' || it.durationMs === undefined) return null
  return Math.max(1, Math.round(it.durationMs / 1000))
})

// Live "Thinking · Ns" ticker (livenessTimer precedent in ChatPanel).
const reasoningElapsed = ref(0)
let reasoningTimer: number | undefined
watch(
  reasoningStreaming,
  (live) => {
    window.clearInterval(reasoningTimer)
    if (live) {
      const start = props.item.kind === 'reasoning' ? props.item.startedAt : undefined
      reasoningElapsed.value = start ? Math.max(0, Math.round((Date.now() - start) / 1000)) : 0
      reasoningTimer = window.setInterval(() => {
        reasoningElapsed.value++
      }, 1000)
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => window.clearInterval(reasoningTimer))

const goalNoteContent = computed(() => {
  const it = props.item
  return it.kind === 'goal_note' ? it.content : ''
})
const goalNoteStreaming = computed(() => {
  const it = props.item
  return it.kind === 'goal_note' ? it.streaming : false
})
// Goal-loop narration stays open while the loop runs (banners and per-cycle
// chatter are watchable progress), then collapses to its header when the
// unified reply arrives or the run ends.
const goalNoteOpen = ref(goalNoteStreaming.value)
watch(goalNoteStreaming, (live) => {
  if (!live) goalNoteOpen.value = false
})

const noticeContent = computed(() => {
  const it = props.item
  return it.kind === 'notice' ? it.content : ''
})
// A compaction reads under its own title. Three carriers share it: the live
// notice the auto path's compaction event reports, the manual /compact
// report (streamed as a machine-tag delta, persisted as the command turn's
// AI message — both routed to a notice; the card renders the localized
// copy) and the persisted summary (the System message messagesToItems maps
// to a notice; the summary body is its text).
const compactedLive = computed(() => isCompactedNotice(noticeContent.value))
const compactNotice = computed(() => noticeContent.value.startsWith(COMPACT_SUMMARY_MARKER))
const noticeTitle = computed(() =>
  compactNotice.value || compactedLive.value ? t('chat.compactNotice') : t('chat.notice'),
)
// Persisted stop tags (<run-stopped …/>) route to localized copy instead of
// the raw machine tag, keyed by the typed stop cause: an approval-wait
// timeout (parked_ttl) reads as a timeout, a lifecycle abort (server_stop)
// and a lost run lease (lease_lost) as their own copies, and anything else —
// malformed or unknown reason included — as a plain stop (stopNoticeKey, the
// same routing the live done event's notice uses). Every other notice keeps
// rendering its raw content.
const noticeBody = computed(() => {
  const content = noticeContent.value
  if (compactNotice.value) {
    return compactSummaryBody(content)
  }
  if (compactedLive.value) {
    const { before, after } = parseCompacted(content)
    return t('chat.compactedLive', { before: fmtTokens(before), after: fmtTokens(after) })
  }
  if (isRunStoppedNotice(content)) {
    return t(stopNoticeKey(parseRunStopped(content).reason))
  }
  return content
})
// Notices are static (harness-injected, never streamed): start collapsed.
const noticeOpen = ref(false)

const toolName = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' ? it.name : ''
})
const toolArgs = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' ? JSON.stringify(it.args, null, 2) : ''
})
// A call without a result is still executing — the header shows a running
// hint instead of the output section.
const toolHasResult = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' && it.result !== undefined
})
const toolResultContent = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' ? (it.result ?? '') : it.kind === 'tool_result' ? it.content : ''
})
// Tool failures surface as result strings with a leading "Error:" (the
// executor's convention, e.g. registry.go "Error: %v"). The collapsed header
// encodes the tri-state with shape + fill, never color alone: spinner while
// running, filled check on success, outlined X on failure. Leading
// whitespace must not defeat the test (results can arrive indented).
const toolFailed = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' && it.result !== undefined && /^error:/i.test(String(it.result).trimStart())
})

// Tool input and output both start collapsed (autoCollapseTools); toggle to
// expand per card.
const collapsed = ref(settings.autoCollapseTools)

// The AppWrite tool's card is the app itself, not the generic input/output
// card: metadata rides the structured args (title, slug), so the branch
// derives everything from them — nothing is parsed from the result text.
// Both mapping layers (live stream, transcript reload) produce this same
// tool_call shape, so reload parity is structural. A FAILED call (result
// begins with "Error:") falls through to the generic tool card: no app
// file exists, and the app-shaped "no longer in the workspace" copy would
// misdescribe a validation rejection.
const isAppCard = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' && it.name === 'AppWrite' && !/error:/i.test(String(it.result ?? '').trimStart())
})
const appMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'AppWrite') return null
  const title = typeof it.args.title === 'string' ? it.args.title : t('chat.app.typeLabel')
  const slug = typeof it.args.slug === 'string' ? it.args.slug : ''
  return { title, slug, running: it.result === undefined }
})

// The WorkflowRun tool's card: the run's live observation surface — the
// graph's nodes with their states, polled from the session's workflow
// snapshot while the call runs. A FAILED call (result begins with
// "Error:") falls through to the generic tool card, same posture as the
// app card: the error text is the deliverable there.
const isWorkflowCard = computed(() => {
  const it = props.item
  return it.kind === 'tool_call' && it.name === 'WorkflowRun' && !/error:/i.test(String(it.result ?? '').trimStart())
})
const workflowMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'WorkflowRun') return null
  // The graph name rides the args; the snapshot overrides it once live.
  let name = ''
  try {
    const raw = typeof it.args.graph === 'string' ? it.args.graph : ''
    if (raw) name = (JSON.parse(raw) as { name?: string }).name ?? ''
  } catch {
    name = ''
  }
  return { name, running: it.result === undefined, result: it.result as string | undefined }
})

// The TodoWrite tool's card is the session's task list at the call's
// position — Codex's update_plan card. The checklist rides the structured
// args (todos: content/status/active_form), nothing is parsed from the
// result text. By default TodoWrite replaces the list wholesale (the tool
// description's "send every item each time"), so each card is a snapshot
// of its own call and the last call's card is the current state. A merge
// call (merge:true) carries only a delta in its args — untouched
// pre-existing items never appear in them, so the args cannot reconstruct
// the merged list; those calls fall back to the generic tool card (whose
// result text shows the merged list), keeping the card's whole-list
// invariant true. Like the app card, both mapping layers (live stream,
// transcript reload) produce this same tool_call shape, so reload parity is
// structural — and a FAILED call (result begins with "Error:") falls back
// to the generic tool card too: the list never landed, and a checklist
// would misdescribe a rejected write.
const isTodoCard = computed(() => {
  const it = props.item
  return (
    it.kind === 'tool_call' &&
    it.name === 'TodoWrite' &&
    it.args.merge !== true &&
    !/error:/i.test(String(it.result ?? '').trimStart())
  )
})

// The wire-stable todo statuses (the web twin of tools.Todo's Status values
// in engine/tools/todo.go); anything else degrades to pending so a garbled
// arg never renders raw.
const TODO_STATUSES: ReadonlySet<string> = new Set(['pending', 'in_progress', 'completed', 'cancelled'])

function isTodoStatus(value: unknown): value is TodoItem['status'] {
  return typeof value === 'string' && TODO_STATUSES.has(value)
}

// todoItemsOf normalizes the args' todos array into TodoItem rows — the same
// tolerant per-field reads the app card applies to its args (title, slug):
// non-objects drop out, unknown statuses degrade to pending, and only
// non-empty active_form strings pass through.
function todoItemsOf(args: Record<string, unknown>): TodoItem[] {
  const raw = args.todos
  if (!Array.isArray(raw)) return []
  const out: TodoItem[] = []
  for (const entry of raw) {
    if (typeof entry !== 'object' || entry === null) continue
    const e = entry as Record<string, unknown>
    out.push({
      content: typeof e.content === 'string' ? e.content : '',
      status: isTodoStatus(e.status) ? e.status : 'pending',
      ...(typeof e.active_form === 'string' && e.active_form ? { active_form: e.active_form } : {}),
    })
  }
  return out
}

const todoMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'TodoWrite') return null
  return { todos: todoItemsOf(it.args), running: it.result === undefined }
})

/* -------------------------------- copy actions ---------------------------- */

const copied = ref<'md' | 'plain' | 'debug' | ''>('')
const copyMenuOpen = ref(false)

function flash(kind: 'md' | 'plain' | 'debug') {
  copied.value = kind
  window.setTimeout(() => {
    copied.value = ''
  }, 1800)
}

function copyText(text: string, kind: 'md' | 'plain' | 'debug') {
  void navigator.clipboard.writeText(text).then(
    () => flash(kind),
    () => flash(kind),
  )
}

// The assistant content is already markdown source — copy it verbatim.
function copyMarkdown() {
  copyText(textContent.value, 'md')
}

// "Copy as plain text": strip structural markers for targets that have no
// markdown support (Slack-style chats, documents).
function copyPlain() {
  copyText(markdownToPlain(textContent.value), 'plain')
}

const copiedAnnouncement = computed(() =>
  copied.value === 'md'
    ? t('chat.copiedMarkdown')
    : copied.value === 'plain'
      ? t('chat.copiedPlain')
      : '',
)

// The debug bug copies the log-retrieval context for this bubble: workspace,
// session, run, timestamp, and where the matching log files live.
function copyDebugInfo() {
  // ts / srcRun only exist on the assistant variant — narrow, don't cast.
  const it = props.item
  const ts = it.kind === 'assistant' ? it.ts : undefined
  const srcRun = it.kind === 'assistant' ? it.srcRun : undefined
  const ws = sessions.activeWorkspace
  const sid = sessions.activeId
  const logDir = serverSettings.logDir || '~/.woca/logs'
  const lines = [
    '## woca debug context',
    '',
    `- time: ${ts ? new Date(ts).toISOString() : new Date().toISOString()}`,
    `- workspace: ${ws?.path || '(unknown)'}${ws?.name ? ` (${ws.name})` : ''}`,
    `- session: ${sid || '(unknown)'}`,
    `- run: ${srcRun || sessions.runId?.[sid || ''] || '(ended; see session trace)'}`,
    `- message: content ${textContent.value.length} chars${streaming.value ? ' (still streaming)' : ''}`,
    '',
    'logs (debug-log must be enabled when the message was produced):',
    `- main:    ${logDir}/woca.log`,
    `- session: ${logDir}/ws-<name>-<hash8>/<session>.jsonl`,
    `- message: ${logDir}/ws-<name>-<hash8>/<session>/<run>.json`,
  ]
  copyText(lines.join('\n'), 'debug')
}
</script>

<template>
  <!-- user / assistant text: bubble + avatar (user right, woca left) -->
  <div
    v-if="isText"
    class="message"
    :class="[isUser ? 'user' : 'assistant', { 'message--new': isUser && item.kind === 'user' && item.fresh }]"
  >
    <Avatar :kind="isUser ? 'user' : 'woca'" />
    <div class="message-bubble">
      <div v-if="attachments?.length" class="msg-attachments">
        <img
          v-for="a in attachments"
          :key="a.id"
          :src="a.dataUrl"
          :alt="a.name"
          class="msg-attachment-img"
        />
      </div>
      <div v-if="textContent" ref="mdBody" class="markdown-body" v-html="textHtml"></div>
      <span v-if="streaming" class="cursor"></span>
      <!-- hover action bar: split copy button (markdown source by default,
           plain text via the side menu) + debug context (when the
           observability log is enabled in settings) -->
      <div v-if="!isUser && !streaming" class="bubble-actions" :class="{ 'is-menu-open': copyMenuOpen }">
        <button
          class="bubble-action copy-main"
          :title="t('chat.copyMarkdown')"
          :aria-label="t('chat.copyMarkdown')"
          @click="copyMarkdown()"
        >
          <Check v-if="copied === 'md'" :size="12" />
          <Copy v-else :size="12" />
        </button>
        <WDropdown v-model="copyMenuOpen">
          <template #trigger>
            <button
              class="bubble-action copy-side"
              :title="t('chat.copyMenu')"
              :aria-label="t('chat.copyMenu')"
            >
              <ChevronDown :size="12" />
            </button>
          </template>
          <template #menu>
            <button role="menuitem" type="button" @click="copyMarkdown(); copyMenuOpen = false">
              <Check :size="12" /> {{ t('chat.copyMarkdown') }}
            </button>
            <button role="menuitem" type="button" @click="copyPlain(); copyMenuOpen = false">
              <Copy :size="12" /> {{ t('chat.copyPlain') }}
            </button>
          </template>
        </WDropdown>
        <button
          v-if="serverSettings.debugLog"
          class="bubble-action debug"
          :title="t('chat.copyDebug')"
          :aria-label="t('chat.copyDebug')"
          @click="copyDebugInfo()"
        >
          <Check v-if="copied === 'debug'" :size="12" />
          <Bug v-else :size="13" />
        </button>
        <button
          v-if="undoable && !undoBusy"
          class="bubble-action undo-turn"
          :title="t('chat.undoLastTurnTitle')"
          :aria-label="t('chat.undoLastTurnTitle')"
          @click="undoLastTurn()"
        >
          <RotateCcw :size="12" />
        </button>
        <span class="sr-only" role="status" aria-live="polite">{{ copiedAnnouncement }}</span>
      </div>
    </div>
  </div>

  <!-- reasoning (thinking process): collapsible card, live while streaming -->
  <WCollapseCard class="stream-card"     v-else-if="item.kind === 'reasoning'"
    :title="reasoningStreaming ? t('chat.thinkingLive') : t('chat.thinkingDone')"
    :meta="reasoningStreaming
      ? t('chat.thinkingSeconds', { count: reasoningElapsed })
      : reasoningDurationSec !== null
        ? t('chat.thoughtFor', { count: reasoningDurationSec })
        : t('chat.charCount', { count: reasoningContent.length })"
    tone="brand"
    :live="reasoningStreaming"
    :open="reasoningOpen"
    @update:open="reasoningOpen = $event"
  >
    <template #icon><Brain :size="13" class="reasoning-icon" /></template>
    <pre class="tool-output reasoning-body">{{ reasoningContent }}</pre>
    <span v-if="reasoningStreaming" class="cursor reasoning-cursor"></span>
  </WCollapseCard>

  <!-- goal-loop narration: cycle banners + per-cycle chatter as collapsible
       progress, never an answer bubble (the run ends with one unified reply) -->
  <WCollapseCard class="stream-card"     v-else-if="item.kind === 'goal_note'"
    :title="goalNoteStreaming ? t('chat.goalLoopLive') : t('chat.goalLoopDone')"
    :meta="goalNoteStreaming ? '' : t('chat.charCount', { count: goalNoteContent.length })"
    tone="brand"
    :live="goalNoteStreaming"
    :open="goalNoteOpen"
    @update:open="goalNoteOpen = $event"
  >
    <template #icon><Target :size="13" class="goal-note-icon" /></template>
    <pre class="tool-output reasoning-body">{{ goalNoteContent }}</pre>
    <span v-if="goalNoteStreaming" class="cursor reasoning-cursor"></span>
  </WCollapseCard>

  <!-- harness notification (background completion / scheduled task / queued
       input / persisted run stop / compaction): compact dim system notice —
       collapsed monospace card, no avatar, never a user bubble -->
  <WCollapseCard class="stream-card" v-else-if="item.kind === 'notice'" :title="noticeTitle" :open="noticeOpen" @update:open="noticeOpen = $event">
    <template #icon><Bell :size="13" /></template>
    <template v-if="noticeOpen">
      <pre class="tool-output">{{ noticeBody }}</pre>
    </template>
  </WCollapseCard>

  <!-- interactive app (AppWrite): the deliverable IS the card — a sandboxed
       frame the user manipulates, not input/output JSON. Structured args
       carry the metadata; the generic tool card never renders for this
       name. -->
  <AppCard
    v-else-if="isAppCard && appMeta"
    class="stream-card"
    :title="appMeta.title"
    :slug="appMeta.slug"
    :running="appMeta.running"
    @render-tick="emit('render-tick')"
  />

  <!-- workflow run (WorkflowRun): the run's live card — nodes with
       states, polled while the call is in flight; the report lands with
       the result (reload parity from the persisted transcript). -->
  <WorkflowCard
    v-else-if="isWorkflowCard && workflowMeta"
    class="stream-card"
    :name="workflowMeta.name"
    :running="workflowMeta.running"
    :result="workflowMeta.result"
  />

  <!-- task list (TodoWrite): the model's declared plan at the call's
       position — a checklist rendered from the structured args, never the
       result text; the generic tool card never renders for this name. -->
  <TodoCard
    v-else-if="isTodoCard && todoMeta"
    class="stream-card"
    :todos="todoMeta.todos"
    :running="todoMeta.running"
  />

  <!-- tool call: input and output share one card (result merges in when it
       arrives; a still-running call shows a live hint instead of the output) -->
  <WCollapseCard class="stream-card"     v-else-if="item.kind === 'tool_call'"
    :title="toolName"
    :meta="toolHasResult ? '' : t('chat.running')"
    :live="!toolHasResult"
    :open="!collapsed"
    @update:open="collapsed = !$event"
  >
    <template #icon>
      <Loader2 v-if="!toolHasResult" :size="13" class="spin tool-status tool-status-running" />
      <!-- Collapsed terminal state must reach screen readers too (the running
           card has meta text; the icons alone were aria-hidden). -->
      <Check
        v-else-if="!toolFailed"
        :size="13"
        class="tool-status tool-status-ok"
        role="img"
        :aria-label="t('chat.toolStatusOk')"
      />
      <X v-else :size="13" class="tool-status tool-status-err" role="img" :aria-label="t('chat.toolStatusErr')" />
    </template>
    <template v-if="!collapsed">
      <div class="tool-section-label">{{ t('chat.input') }}</div>
      <pre class="tool-args tool-io">{{ toolArgs }}</pre>
      <template v-if="toolHasResult">
        <div class="tool-section-label">{{ t('chat.output') }}</div>
        <pre class="tool-output tool-io">{{ toolResultContent }}</pre>
      </template>
    </template>
  </WCollapseCard>

  <!-- tool result (orphan: its call is no longer in the transcript) -->
  <WCollapseCard class="stream-card" v-else :title="t('chat.toolOutput')" :open="!collapsed" @update:open="collapsed = !$event">
    <template v-if="!collapsed">
      <pre class="tool-output">{{ toolResultContent }}</pre>
    </template>
  </WCollapseCard>
</template>
