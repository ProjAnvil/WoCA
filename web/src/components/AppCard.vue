<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { AppWindow, Check, Loader2, X } from 'lucide-vue-next'
import WCollapseCard from './ui/WCollapseCard.vue'
import { getWorkspaceFile } from '../api/workspace'
import { watchDirectory, type DirWatch } from '../api/fsWatch'
import { ApiError } from '../api/transport'
import { useSessionStore } from '../stores/sessions'
import {
  APP_DIR,
  APP_HEIGHT_EPSILON_PX,
  APP_INITIAL_HEIGHT_PX,
  appFilePath,
  appFrameUrl,
  parseAppHeight,
} from '../lib/appDoc'

// The inline app card: the AppWrite tool's deliverable rendered in the chat
// stream. The card resolves its state through the JSON file endpoint (under
// the viewing user's own scope) and then mounts the document from the app
// endpoint, which serves the bytes as text/html under a server-controlled
// content policy with the height bootstrap appended — the frame gets
// scripts but no same-origin access and no network egress regardless of what
// the app's own markup says. Isolation replaces sanitization, and every
// failure state (missing / over the cap / unreadable) is terminal for the
// card, with the backend's coded identities mapping to copy.
const props = defineProps<{
  slug: string
  title: string
  /** True while the tool call has not produced its result yet. */
  running: boolean
}>()
const emit = defineEmits<{ (e: 'render-tick'): void }>()

const { t } = useI18n()
const sessions = useSessionStore()

type CardState = 'idle' | 'loading' | 'ready' | 'missing' | 'tooLarge' | 'unreadable' | 'failed'
const state = ref<CardState>('idle')
const contentBytes = ref(0)
const frameUrl = ref('')
const heightPx = ref(APP_INITIAL_HEIGHT_PX)

// A live arrival renders expanded — the app is the answer; a reloaded
// transcript follows the tool-card collapse preference (autoCollapseTools).
const open = ref(props.running)

const frame = ref<HTMLIFrameElement | null>(null)
// Bumping this remounts the frame element: the src URL is stable across
// refreshes, so without a new key the browser would keep the old document.
const frameKey = ref(0)

async function ensureLoaded() {
  if (props.running || state.value !== 'idle') return
  state.value = 'loading'
  try {
    const node = await getWorkspaceFile(appFilePath(props.slug), sessions.activeWorkspace?.path)
    if (!node.content) {
      state.value = 'failed'
      return
    }
    contentBytes.value = node.content.length
    frameUrl.value = appFrameUrl(appFilePath(props.slug), sessions.activeWorkspace?.path)
    state.value = 'ready'
  } catch (e) {
    if (e instanceof ApiError) {
      switch (e.code) {
        case 'S-B-0301':
          state.value = 'missing'
          return
        case 'S-B-0302':
          state.value = 'tooLarge'
          return
        case 'S-B-0303':
          state.value = 'unreadable'
          return
      }
    }
    state.value = 'failed'
  }
}

// Live refresh: re-read the app through the JSON endpoint and remount the
// frame, resetting the height to the placeholder until the new document's
// bootstrap reports. A refresh that finds the file gone lands in the same
// terminal states as a first load — the copy is accurate because the file
// really is gone. A refresh while a fetch is in flight is dropped (the next
// burst or expand re-reads).
async function refresh() {
  if (props.running || state.value === 'loading') return
  state.value = 'idle'
  heightPx.value = APP_INITIAL_HEIGHT_PX
  await ensureLoaded()
  // Bump unconditionally: a ready re-read remounts the frame (the URL is
  // stable, so only a new key loads the new bytes), and an error state has
  // no frame to remount — the bump just reserves a fresh key.
  frameKey.value++
}

// The height handshake: only the frame's own window, with a finite
// in-bounds number — clamped by the shared validator. Reports within the
// hysteresis window do not retrigger the transition.
function onMessage(ev: MessageEvent) {
  const maxVh = Math.round(window.innerHeight * 0.7)
  const next = parseAppHeight(ev, frame.value?.contentWindow ?? null, maxVh)
  if (next === null) return
  if (Math.abs(next - heightPx.value) < APP_HEIGHT_EPSILON_PX) return
  heightPx.value = next
  emit('render-tick')
}

onMounted(() => {
  window.addEventListener('message', onMessage)
  // The state fetch is eager (cheap, bounded by apps-per-session) so the
  // card can show the real size while collapsed; the frame itself stays
  // lazy — an app's scripts never run until the card is open.
  void ensureLoaded()
})
onBeforeUnmount(() => {
  window.removeEventListener('message', onMessage)
  stopWatch()
})
// Collapsed cards stay lazy: the frame mounts (and the app runs) only when
// the card is open; the content fetch rides along.
watch(open, (v) => {
  if (v) {
    // Expand after a completed load re-reads once — a collapsed card does
    // not keep a watch open (each watch is a server-side poll), so this is
    // where changes made while folded surface.
    if (state.value === 'ready') void refresh()
    else void ensureLoaded()
  } else {
    stopWatch()
  }
})
watch(
  () => props.running,
  (r, was) => {
    // The result just arrived: fetch on the next tick so the card is live.
    if (was && !r && open.value) void ensureLoaded()
  },
)

// The change watch runs only while the card is open and loaded: the
// directory stream is an enhancement surface with a terminal failure
// posture (a refused or failed watch simply stops automatic refresh), and
// idle cards must not hold server-side polling open. The fs endpoints take
// absolute paths (the folder browser's jail semantics), so the watch rides
// the session workspace's absolute root; no workspace resolution means no
// watch (the expand re-read still refreshes the card).
let dirWatch: DirWatch | null = null
function stopWatch() {
  dirWatch?.stop()
  dirWatch = null
}
watch(
  [open, state],
  ([isOpen, st]) => {
    const wsRoot = sessions.activeWorkspace?.path ?? ''
    if (isOpen && st === 'ready' && wsRoot) {
      if (dirWatch) return
      dirWatch = watchDirectory(`${wsRoot}/${APP_DIR}`, () => void refresh())
    } else {
      stopWatch()
    }
  },
  { immediate: true },
)

const meta = computed(() => {
  if (props.running) return t('chat.running')
  switch (state.value) {
    case 'loading':
      return t('chat.app.loading')
    case 'ready':
      return t('chat.app.meta', { type: t('chat.app.typeLabel'), kib: Math.max(1, Math.round(contentBytes.value / 1024)) })
    // idle (collapsed, not yet fetched), errors, and the fallback carry the
    // type label — "loading" copy belongs only to an in-flight fetch.
    default:
      return t('chat.app.typeLabel')
  }
})

const errorCopy = computed(() => {
  switch (state.value) {
    case 'missing':
      return t('chat.app.missing')
    case 'tooLarge':
      return t('chat.app.tooLarge')
    case 'unreadable':
      return t('chat.app.unreadable')
    case 'failed':
      return t('chat.app.loadFailed')
    default:
      return ''
  }
})

const ariaLabel = computed(() => `${t('chat.app.typeLabel')}: ${props.title}`)
</script>

<template>
  <WCollapseCard
    class="stream-card app-card"
    :title="title"
    :meta="meta"
    tone="brand"
    :live="running"
    :open="open"
    @update:open="open = $event"
  >
    <template #icon>
      <Loader2 v-if="running" :size="13" class="spin tool-status tool-status-running" />
      <X
        v-else-if="errorCopy"
        :size="13"
        class="tool-status tool-status-err"
        role="img"
        :aria-label="t('chat.toolStatusErr')"
      />
      <AppWindow v-else :size="13" class="tool-status app-type-icon" />
    </template>
    <!-- The stage: the skeleton while unresolved or collapsed, the
         sandboxed frame when open and ready, a terminal banner otherwise.
         The frame mounts only when the card is open — an inert, hidden
         iframe still loads and executes its document, so collapsed cards
         never run the app. -->
    <div
      v-if="running || state === 'idle' || state === 'loading' || (state === 'ready' && !open)"
      class="app-stage"
      aria-busy="true"
    >
      <div class="msg-shimmer-bars app-skeleton"></div>
    </div>
    <div v-else-if="state === 'ready'" class="app-stage">
      <iframe
        ref="frame"
        :key="frameKey"
        class="app-frame"
        sandbox="allow-scripts"
        referrerpolicy="no-referrer"
        :src="frameUrl"
        :title="ariaLabel"
        :style="{ height: `${heightPx}px` }"
      ></iframe>
    </div>
    <div v-else class="app-error" role="alert">{{ errorCopy }}</div>
  </WCollapseCard>
</template>

<style scoped>
.app-stage {
  padding: var(--space-2) var(--space-4) var(--space-4);
}
.app-skeleton {
  min-height: 72px;
}
.app-frame {
  display: block;
  width: 100%;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--bg);
  color-scheme: light dark;
}
.app-error {
  margin: var(--space-2) var(--space-4) var(--space-4);
  padding: var(--space-3) var(--space-4);
  border: 1px solid color-mix(in srgb, var(--danger-text) 35%, var(--border));
  border-radius: var(--radius-md);
  background: color-mix(in srgb, var(--danger-text) 8%, transparent);
  color: var(--text-2);
  font-size: var(--text-sm);
}
</style>
