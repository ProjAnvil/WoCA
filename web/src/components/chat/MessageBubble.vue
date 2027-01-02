<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bug, Check, ChevronDown, Copy, RotateCcw } from 'lucide-vue-next'
import type { ChatItem } from '../../types'
import { renderMarkdown, markdownToPlain } from '../../lib/markdown'
import { decorateCodeBlocks, highlightCodeBlocks } from '../../lib/codeBlocks'
import { useSmoothStream } from '../../composables/useSmoothStream'
import { useSessionStore } from '../../stores/sessions'
import { useServerSettingsStore } from '../../stores/serverSettings'
import { useConfirmStore } from '../../stores/confirm'
import { useToastStore } from '../../stores/toast'
import { dropLastTurn } from '../../api/client'
import Avatar from '../Avatar.vue'
import WDropdown from '../ui/WDropdown.vue'

// The user/assistant text bubble (user right, woca left): avatar, markdown
// body, image attachments, and the hover action bar (split copy button,
// debug context, undo last turn). One of the kind cards ChatItemView
// dispatches to.
type TextItem = Extract<ChatItem, { kind: 'user' | 'assistant' }>

const props = defineProps<{ item: TextItem; undoable?: boolean }>()
const emit = defineEmits<{ (e: 'render-tick'): void }>()
const { t } = useI18n()
const serverSettings = useServerSettingsStore()
const sessions = useSessionStore()
const confirmDialog = useConfirmStore()
const toast = useToastStore()

const isUser = computed(() => props.item.kind === 'user')

const textContent = computed(() => props.item.content)
const streaming = computed(() => props.item.kind === 'assistant' && props.item.streaming)

// Word-paced display smoothing: the store stays the source of truth; the
// bubble renders the released prefix while streaming and the exact content
// once settled. Each released chunk re-triggers stick-to-bottom upstream.
const smooth = useSmoothStream({
  content: () => (props.item.kind === 'assistant' ? props.item.content : ''),
  streaming: () => streaming.value,
  onTick: () => emit('render-tick'),
})
const shownContent = computed(() => (streaming.value ? smooth.display.value : textContent.value))
const textHtml = computed(() => renderMarkdown(shownContent.value))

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

const attachments = computed(() => (props.item.kind === 'user' ? props.item.attachments : undefined))

/* ------------------------------ undo last turn ----------------------------- */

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
  <div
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
</template>
