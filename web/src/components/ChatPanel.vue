<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ArrowDown, Brain, Check, Menu, PanelRight, Target, Zap } from 'lucide-vue-next'
import ChatItemView from './ChatItemView.vue'
import Composer from './composer/Composer.vue'
import ActivityTrigger from './activity/ActivityTrigger.vue'
import WSkeleton from './ui/WSkeleton.vue'
import { useSessionStore } from '../stores/sessions'
import { useWorkspaceStore } from '../stores/workspace'
import { useMemoryStore } from '../stores/memory'
import { useUiStore } from '../stores/ui'
import { useStickToBottom } from '../composables/useStickToBottom'
import { useElapsedClock } from '../lib/interval'
import { toolEventSummary } from '../lib/toolEvent'
import { greetingSlot } from '../lib/greeting'

// Chat surface: header (session identity + panel toggles), the message
// stream (stick-to-bottom + skeletons + empty state), the streaming
// liveness strip, and the composer. Everything input-shaped lives in
// components/composer/*.
const { t } = useI18n()
const store = useSessionStore()
const workspace = useWorkspaceStore()
const memory = useMemoryStore()
const workspaceStore = useWorkspaceStore()
// ≤640px shell: the left sidebar is a drawer; this header owns its toggle.
const ui = useUiStore()

const busy = computed(() => ['running', 'awaiting', 'queued'].includes(store.activeStatus))

/* ----------------------- message stream: stick to bottom ------------------ */

// Streaming output keeps the view pinned to the bottom while the user is
// there; scrolling up detaches (no yank while reading) and surfaces a
// "jump to latest" pill counting what they missed.
const messagesEl = ref<HTMLElement | null>(null)
const { pinned, missed, follow, jumpToLatest } = useStickToBottom(messagesEl)

// The computed re-evaluates on every transcript mutation (new items and
// in-place streaming growth alike) — exactly the moments to follow.
watch(() => store.activeItems, follow)

// Switching sessions lands at the newest messages, re-pinned.
watch(
  () => store.activeId,
  () => jumpToLatest(),
)

/* ------------------------------ empty state ------------------------------- */

// The single source of truth for the centered "greeting" layout: no items,
// no run in flight, no history fetch — exactly when the transcript is
// genuinely empty. Drives the .chat--greeting layout class, the greeting
// block and the composer's chip row (and the FLIP dock transition).
const composerEl = ref<InstanceType<typeof Composer> | null>(null)
const isGreeting = computed(
  () => store.activeItems.length === 0 && !busy.value && !store.historyLoading,
)
const greetingKey = computed(() => greetingSlot())

// Greeting→conversation is a layout-state transition (auto margins are not
// interpolable), so the position change is compensated with a FLIP: measure
// the composer before the re-render (pre-flush watcher), after nextTick the
// class has re-laid it out, then play the delta as a transform. Runs in both
// directions; mount never animates (no immediate flag).
const prefersReducedMotion = () =>
  typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches

let flipFallbackTimer: number | undefined

watch(isGreeting, async () => {
  const root = composerEl.value?.$el as HTMLElement | undefined
  if (!root || prefersReducedMotion()) return
  const first = root.getBoundingClientRect().top
  await nextTick()
  const last = root.getBoundingClientRect().top
  const dy = first - last
  if (Math.abs(dy) < 1) return
  root.style.transition = 'none'
  root.style.transform = `translateY(${dy}px)`
  requestAnimationFrame(() =>
    requestAnimationFrame(() => {
      const clear = () => {
        root.style.transition = ''
        root.style.transform = ''
        root.removeEventListener('transitionend', clear)
      }
      root.addEventListener('transitionend', clear)
      window.clearTimeout(flipFallbackTimer)
      flipFallbackTimer = window.setTimeout(clear, 400)
      root.style.transition =
        'transform 320ms var(--ease-flip), border-top-color 180ms var(--ease-in-out) 140ms'
      root.style.transform = ''
    }),
  )
})

onBeforeUnmount(() => window.clearTimeout(flipFallbackTimer))

// A run is live but no block has rendered yet (reasoning/answer/tool are all
// lazy-created): show a shimmer placeholder row instead of an empty beat.
const awaitingFirstOutput = computed(() => {
  if (store.activeStatus !== 'running') return false
  const items = store.activeItems
  return items.length > 0 && items[items.length - 1].kind === 'user'
})

// The "undo last turn" affordance lives on exactly one bubble — the last
// finished assistant reply. Absent while anything streams (the turn isn't
// complete) or while the session is busy.
const undoableId = computed(() => {
  if (busy.value || store.activeStatus === 'running') return ''
  const items = store.activeItems
  const last = items[items.length - 1]
  return last && last.kind === 'assistant' && !last.streaming ? last.id : ''
})

/* --------------------------- streaming liveness ---------------------------- */

// While a run is active the composer edge shows a liveness strip: a
// breathing dot, the elapsed time, and the latest tool event — "still
// alive, and here is what it is doing right now". The clock starts when
// this tab observes the run (attach-time for runs resumed mid-flight).
const runStartedAt = ref<number | null>(null)
const clock = useElapsedClock()

function fmtElapsed(start: number, now: number): string {
  const sec = Math.max(0, Math.floor((now - start) / 1000))
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return `${m}:${String(s).padStart(2, '0')}`
}

// The label derives from the clock's `now` ref; start()'s immediate tick
// stands in for the old explicit tickElapsed() call, so a fresh run reads
// 0:00 without waiting for the first interval fire.
const elapsedLabel = computed(() =>
  runStartedAt.value === null ? '' : fmtElapsed(runStartedAt.value, clock.now.value),
)

const running = computed(() => store.activeStatus === 'running')

watch(
  running,
  (on) => {
    clock.stop()
    if (on) {
      if (runStartedAt.value === null) runStartedAt.value = Date.now()
      clock.start()
    } else {
      runStartedAt.value = null
    }
  },
  { immediate: true },
)

// When a run ends, pull the pending-change count so the done capsule can
// show "N file changes" and the Changes tab badge stays fresh.
watch(running, (on) => {
  if (!on) void workspaceStore.refreshChanges()
})

// Newest tool event wins; text replies stream via the assistant bubble.
const latestEvent = computed(() => {
  const items = store.activeItems
  for (let i = items.length - 1; i >= 0; i--) {
    const it = items[i]
    if (it.kind === 'tool_call') return toolEventSummary(it.name, it.args)
  }
  return ''
})
</script>

<template>
  <div class="chat" :class="{ 'chat--greeting': isGreeting }">
    <header class="chat-header">
      <!-- Hamburger opening the ≤640px sidebar drawer (stores/ui.ts); CSS
           shows it only on drawer shells. aria-controls points at the
           sidebar element; aria-expanded tracks the drawer state. -->
      <button
        class="icon-btn nav-toggle"
        type="button"
        :title="t('chat.toggleSessions')"
        :aria-label="t('chat.toggleSessions')"
        :aria-expanded="ui.sidebarOpen"
        aria-controls="app-sidebar"
        @click="ui.toggleSidebar()"
      >
        <Menu :size="17" />
      </button>
      <div class="chat-title-wrap">
        <span class="chat-title">{{ store.activeSession?.title ?? 'woca' }}</span>
        <span v-if="store.activeStatus === 'queued'" class="task-pill pill-queued">
          <span class="pill-dot" aria-hidden="true" />
          <span class="pill-text">{{ t('chat.queued', { position: store.queuePosition[store.activeId] ?? 1 }) }}</span>
        </span>
        <span v-else-if="running" class="task-pill pill-running" role="status">
          <span class="pill-dot" aria-hidden="true" />
          <!-- Auto-wake run (run_started.auto): the session moving on its own
             gets an explicit "Auto" marker (UIUX §4.3). -->
          <template v-if="store.runAuto[store.activeId]">
            <Zap :size="12" aria-hidden="true" />
            <span class="pill-auto">{{ t('chat.autoRun') }}</span>
          </template>
          <span class="pill-text">{{ t('chat.runningFor', { time: elapsedLabel }) }}</span>
        </span>
        <span v-else-if="store.activeStatus === 'awaiting'" class="task-pill pill-awaiting">
          <span class="pill-dot" aria-hidden="true" />
          <span class="pill-text">{{ t('chat.awaitingConfirm') }}</span>
        </span>
        <button
          v-else-if="store.activeStatus === 'done' && workspaceStore.changes.length"
          class="task-pill pill-done"
          type="button"
          :title="t('chat.doneChangesTitle')"
          @click="workspaceStore.openChangesTab()"
        >
          <Check :size="12" aria-hidden="true" />
          <span class="pill-text">{{ t('chat.doneChanges', { count: workspaceStore.changes.length }) }}</span>
        </button>
        <button
          v-if="store.activeGoal"
          class="goal-chip"
          :class="`s-${store.activeGoal.status}`"
          :title="t('chat.goalChipTitle')"
          @click="store.goalPanelOpen = true"
        >
          <Target :size="13" />
          <span class="goal-chip-text">{{ store.activeGoal.objective }}</span>
          <span class="goal-chip-meta">C{{ store.activeGoal.cycles }}/{{ store.activeGoal.max_cycles }}</span>
        </button>
      </div>
      <!-- Session activity entry (UIUX §3 option A): sits immediately left of
         the Memory button; popover is anchored, non-modal, collapsed by
         default. -->
      <ActivityTrigger @compose="composerEl?.focus()" />
      <button
        class="icon-btn mem-toggle"
        :title="t('chat.memoryTitle')"
        :aria-label="t('chat.memoryTitle')"
        @click="memory.open(store.activeWorkspace?.path ?? '', store.activeWorkspace?.name)"
      >
        <Brain :size="15" />
        <span class="mem-toggle-label">{{ t('chat.memory') }}</span>
      </button>
      <button
        class="icon-btn panel-toggle"
        :class="{ active: workspace.panelOpen }"
        :title="workspace.panelOpen ? t('chat.collapseWorkspace') : t('chat.expandWorkspace')"
        :aria-label="workspace.panelOpen ? t('chat.collapseWorkspace') : t('chat.expandWorkspace')"
        :aria-pressed="workspace.panelOpen"
        @click="workspace.togglePanel()"
      >
        <PanelRight :size="17" />
      </button>
    </header>

    <div class="chat-stream">
      <div ref="messagesEl" class="chat-messages">
        <ChatItemView
          v-for="item in store.activeItems"
          :key="item.id"
          :item="item"
          :undoable="item.id === undoableId"
          @render-tick="follow"
        />
      <Transition name="fade">
        <div v-if="store.historyLoading" class="msg-skeleton-wrap" role="status" aria-busy="true">
          <span class="sr-only">{{ t('common.loading') }}</span>
          <div v-for="i in 3" :key="i" class="msg-skeleton">
            <WSkeleton variant="circle" width="28px" height="28px" />
            <div class="msg-skeleton-body">
              <WSkeleton variant="text" width="62%" />
              <WSkeleton variant="text" width="94%" />
              <WSkeleton variant="text" width="78%" />
            </div>
          </div>
        </div>
      </Transition>
      <Transition name="fade">
        <div v-if="store.activeStatus === 'error'" class="error-banner">
          {{ store.activeError }}
        </div>
      </Transition>
      <div v-if="awaitingFirstOutput" class="message assistant msg-shimmer-row" aria-hidden="true">
        <div class="message-bubble">
          <div class="msg-shimmer-bars"></div>
        </div>
      </div>
      <Transition name="fade">
        <div v-if="isGreeting" class="chat-greeting">
          <h1 class="chat-greeting-text">{{ t(`chat.greeting.${greetingKey}`) }}</h1>
        </div>
      </Transition>
      </div>
      <Transition name="jump-latest">
        <button v-if="!pinned" class="jump-latest" :aria-label="t('chat.jumpToLatest')" @click="jumpToLatest()">
          <ArrowDown :size="14" />
          <span v-if="missed" class="jump-latest-count">{{ missed > 99 ? '99+' : missed }}</span>
          <span class="jump-latest-label">{{ t('chat.jumpToLatest') }}</span>
        </button>
      </Transition>
    </div>

    <Transition name="fade">
      <div v-if="running" class="stream-liveness" role="status">
        <span class="liveness-dot" aria-hidden="true" />
        <!-- The manual /compact command run swaps the generic label for its
             own state (the store's send-time flag); the run is a summarizer
             call, so the elapsed clock yields to it. -->
        <span class="liveness-elapsed">
          {{ store.activeCompacting ? t('chat.compacting') : t('chat.runningFor', { time: elapsedLabel }) }}
        </span>
        <span v-if="latestEvent" class="liveness-event" :title="latestEvent">{{ latestEvent }}</span>
      </div>
    </Transition>

    <Composer ref="composerEl" :greeting="isGreeting" />
  </div>
</template>
