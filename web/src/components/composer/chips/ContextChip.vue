<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Layers } from 'lucide-vue-next'
import { useAgentStore } from '../../../stores/agent'
import { useSessionStore } from '../../../stores/sessions'
import { fmtDuration, fmtTokens } from '../../../lib/format'
import { usePopoverAnchoring } from '../../../composables/usePopoverAnchoring'
import type { ContextCategory } from '../../../types'
import { useChipPopovers } from './chipPopovers'

// The context-usage chip: a hover-dwell (or click-pinned) popover with the
// token breakdown, the window ring, and the cumulative cost-transparency
// block. Usage comes from the session store's context tracker; the
// throttled refresh keeps sweeping the toolbar from fanning out /context
// calls.
const { t } = useI18n()
const store = useSessionStore()
const agent = useAgentStore()

const { ctxPinned, ctxHover, ctxOpen } = useChipPopovers()
const anchor = usePopoverAnchoring()
const { style, card } = anchor

let ctxLeaveTimer: number | undefined
let ctxOpenTimer: number | undefined
let ctxFetchedAt = 0

const ctxAvailable = computed(() => store.activeItems.length > 0)

function ctxEnter(e: Event) {
  if (!ctxAvailable.value) return
  const wrap = anchor.anchorOf(e)
  window.clearTimeout(ctxLeaveTimer)
  // 300ms dwell before the popover opens; the usage request itself is
  // throttled to once per 30s so sweeping the toolbar cannot fan out a
  // burst of /context calls.
  window.clearTimeout(ctxOpenTimer)
  ctxOpenTimer = window.setTimeout(() => {
    ctxHover.value = true
    void anchor.place(wrap)
    if (!store.contextLoading && Date.now() - ctxFetchedAt > 30_000) {
      ctxFetchedAt = Date.now()
      void store.refreshContext()
    }
  }, 300)
}
function ctxLeave() {
  window.clearTimeout(ctxOpenTimer)
  window.clearTimeout(ctxLeaveTimer)
  ctxLeaveTimer = window.setTimeout(() => (ctxHover.value = false), 150)
}

// Click pins the popover open (keyboard/touch parity with hover), fires the
// throttled refreshes, and the next click (or Esc / backdrop) closes it.
function toggleCtx(e: Event) {
  if (!ctxAvailable.value) return
  if (ctxPinned.value) {
    ctxPinned.value = false
    return
  }
  ctxPinned.value = true
  void anchor.place(anchor.anchorOf(e))
  if (!store.contextLoading && Date.now() - ctxFetchedAt > 30_000) {
    ctxFetchedAt = Date.now()
    void store.refreshContext()
  }
  if (!agent.quotaLoading) void agent.refreshQuota()
}

/* ---------------------------- cost transparency ---------------------------- */

// Cumulative usage comes from /api/quota's session block (process lifetime:
// requests + input/output/cache tokens). The chat-session span is derived
// from assistant timestamps — no backend field exists for it.
const RING_C = 2 * Math.PI * 26

const sessionUsage = computed(() => agent.quota?.session ?? null)

const ringTone = computed(() => (ctxWindowPct.value < 60 ? 'ok' : ctxWindowPct.value < 85 ? 'warn' : 'danger'))

const sessionSpanLabel = computed(() => {
  const stamps = store.activeItems
    .map((i) => (i.kind === 'assistant' ? i.ts ?? 0 : 0))
    .filter(Boolean)
  if (stamps.length < 2) return ''
  return fmtDuration(Math.max(...stamps) - Math.min(...stamps))
})

// The provider-reported total of the most recent model call (input + cache
// reads + cache writes) — the exact counterpart of the estimate.
const ctxExact = computed(() => {
  const lr = store.contextInfo?.last_request
  return lr ? lr.input_tokens + lr.cache_read_tokens + lr.cache_write_tokens : 0
})

const ctxShort = computed(() => {
  // The empty value reads as "Not enabled" instead of a bare dash (audit 07:
  // the dash placeholder was unreadable as a status).
  if (!store.contextInfo) return store.contextLoading ? '…' : t('chat.contextUnavailable')
  return ctxExact.value ? fmtTokens(ctxExact.value) : `~${fmtTokens(store.contextInfo.estimated_total)}`
})

const ctxWindowPct = computed(() => {
  const info = store.contextInfo
  return info?.context_window ? Math.min(100, (info.estimated_total / info.context_window) * 100) : 0
})

const ctxCompactPct = computed(() => {
  const info = store.contextInfo
  if (!info?.context_window || !info.compact_threshold) return 0
  // Auto-compaction keys on the conversation alone; the bar shows the whole
  // request. The mark sits where the conversation reaches the threshold:
  // the threshold plus everything in the request that is not conversation.
  const conversation = (info.categories ?? [])
    .filter((c) => c.key.startsWith('history_'))
    .reduce((sum, c) => sum + c.tokens, 0)
  const overhead = Math.max(info.estimated_total - conversation, 0)
  return Math.min(100, ((info.compact_threshold + overhead) / info.context_window) * 100)
})

function ctxCatPct(c: ContextCategory): string {
  const total = store.contextInfo?.estimated_total ?? 0
  return total ? `${Math.max(2, (c.tokens / total) * 100).toFixed(1)}%` : '0%'
}
</script>

<template>
  <div
    class="ctl-wrap"
    @mouseenter="ctxEnter"
    @mouseleave="ctxLeave"
    @keydown.esc="ctxPinned = false"
  >
    <button
      class="ctl-chip"
      :class="{ open: ctxOpen, disabled: !ctxAvailable }"
      type="button"
      :title="ctxAvailable ? t('chat.ctxUsageTitle') : t('chat.ctxUsageUnavailable')"
      :aria-expanded="ctxOpen"
      aria-haspopup="dialog"
      :disabled="!ctxAvailable"
      @click="toggleCtx($event)"
    >
      <Layers :size="13" />
      <span>{{ t('chat.context') }} {{ ctxAvailable ? ctxShort : t('chat.contextUnavailable') }}</span>
    </button>
    <div
      v-if="ctxOpen"
      ref="card"
      class="ctl-pop ctx-pop"
      :style="style"
      @mouseenter="ctxEnter"
      @mouseleave="ctxLeave"
    >
      <div class="ctl-pop-header">
        {{ t('chat.ctxBreakdown') }}
        <span v-if="store.contextInfo?.model" class="ctl-pop-note">{{ store.contextInfo.model }}</span>
      </div>
      <div class="ctx-body">
        <div v-if="store.contextError" class="ctx-error">{{ store.contextError }}</div>
        <template v-else-if="store.contextInfo">
          <div v-if="ctxExact" class="ctx-exact">
            <span class="ctx-exact-num">{{ fmtTokens(ctxExact) }}</span>
            <span class="ctx-exact-detail">
              {{
                t('chat.ctxExactDetail', {
                  input: fmtTokens(store.contextInfo.last_request!.input_tokens),
                  cacheRead: fmtTokens(store.contextInfo.last_request!.cache_read_tokens),
                  cacheWrite: fmtTokens(store.contextInfo.last_request!.cache_write_tokens),
                })
              }}
            </span>
          </div>
          <div v-else class="ctx-exact-detail">{{ t('chat.ctxNoExact') }}</div>
          <div class="ctx-estimate">
            {{ t('chat.ctxEstimate') }} <b>~{{ fmtTokens(store.contextInfo.estimated_total) }}</b> tokens
          </div>
          <div v-if="store.contextInfo.context_window" class="ctx-window">
            <svg
              class="ctx-ring"
              viewBox="0 0 60 60"
              role="img"
              :aria-label="t('chat.ctxRingLabel', { pct: ctxWindowPct.toFixed(0) })"
            >
              <circle class="ctx-ring-track" cx="30" cy="30" r="26" />
              <circle
                class="ctx-ring-fill"
                :class="ringTone"
                cx="30"
                cy="30"
                r="26"
                :stroke-dasharray="RING_C"
                :stroke-dashoffset="RING_C * (1 - ctxWindowPct / 100)"
              />
              <text x="30" y="34" class="ctx-ring-text">{{ ctxWindowPct.toFixed(0) }}%</text>
            </svg>
            <div class="ctx-window-cols">
              <div class="ctx-bar">
                <div class="ctx-bar-fill" :style="{ width: ctxWindowPct + '%' }"></div>
                <div
                  v-if="ctxCompactPct"
                  class="ctx-bar-mark"
                  :style="{ left: ctxCompactPct + '%' }"
                  :title="t('chat.compactThreshold')"
                ></div>
              </div>
              <div class="ctx-bar-label">
                {{
                  t('chat.ctxWindowLabel', {
                    used: fmtTokens(store.contextInfo.estimated_total),
                    total: fmtTokens(store.contextInfo.context_window),
                    pct: ctxWindowPct.toFixed(0),
                  })
                }}
              </div>
            </div>
          </div>
          <div v-if="store.contextInfo.compact_threshold" class="ctx-compact">
            {{ t('chat.compactThreshold') }} {{ fmtTokens(store.contextInfo.compact_threshold) }} tokens
          </div>
          <div class="ctx-cats">
            <div v-for="c in store.contextInfo.categories" :key="c.key" class="ctx-cat">
              <div class="ctx-cat-head">
                <span class="ctx-cat-label">
                  {{ c.label }}<span v-if="c.detail" class="ctx-cat-detail">{{ c.detail }}</span>
                </span>
                <span class="ctx-cat-tokens">
                  ~{{ fmtTokens(c.tokens) }}<span v-if="c.count"> · {{ c.count }}</span>
                </span>
              </div>
              <div class="ctx-cat-bar"><div class="ctx-cat-fill" :style="{ width: ctxCatPct(c) }"></div></div>
            </div>
          </div>
          <div v-if="sessionUsage" class="ctx-cumulative">
            <div class="ctx-cum-title">{{ t('chat.ctxCumulative') }}</div>
            <div class="ctx-cum-rows">
              <span>{{ t('chat.ctxReqCount', { count: sessionUsage.requests ?? 0 }) }}</span>
              <span>{{ t('chat.ctxIn', { tokens: fmtTokens(sessionUsage.input_tokens ?? 0) }) }}</span>
              <span>{{ t('chat.ctxOut', { tokens: fmtTokens(sessionUsage.output_tokens ?? 0) }) }}</span>
              <span>{{ t('chat.ctxCacheHit', { tokens: fmtTokens(sessionUsage.cache_read_tokens ?? 0) }) }}</span>
            </div>
            <div class="ctx-cum-note">
              {{ t('chat.ctxCumulativeNote') }}<template v-if="sessionSpanLabel"> · {{ t('chat.ctxSessionSpan', { span: sessionSpanLabel }) }}</template>
            </div>
          </div>
          <div class="ctx-foot">{{ t('chat.ctxFoot') }}</div>
        </template>
        <div v-else class="ctx-foot">{{ t('common.loading') }}</div>
      </div>
    </div>
  </div>
</template>
