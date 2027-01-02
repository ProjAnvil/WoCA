<script setup lang="ts">
// The permission / approvals card body: the reason line, then either the
// classic single-tool block (tool name + args preview) or, for multi-ask
// envelopes, one block per ask. Owns the args preview — the 2KB tail cut
// and the collapsed-lines estimate with its expand toggle — via the pure
// helpers in lib/hitl.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ApprovalAsk } from '../../types'
import { ARGS_COLLAPSED_LINES, capArgs, estimateLines, safeJsonArgs } from '../../lib/hitl'

const props = defineProps<{
  requestId: string
  toolName: string
  reason: string
  asks: ApprovalAsk[]
  /** The single ask of an envelope card, else null (legacy flat cards). */
  primaryAsk: ApprovalAsk | null
  toolArgs: Record<string, unknown> | undefined
}>()

const { t } = useI18n()

// Args body: a wrapping `pre` (pre-wrap + overflow-wrap anywhere) keeps every
// character reachable on any viewport; over 2KB the tail is cut (payload
// safety). Collapsed it caps at ARGS_COLLAPSED_LINES until the toggle
// expands it — the toggle only appears when the wrapped-line estimate
// (28 mono chars/line) exceeds the cap. The estimate is deliberately
// conservative: under-estimating capacity merely shows a harmless no-op
// toggle, while over-estimating it would clip text with no toggle.
const argsText = computed(() => capArgs(props.primaryAsk?.args_summary || safeJsonArgs(props.toolArgs)))
const argsOverflows = computed(() => estimateLines(argsText.value) > ARGS_COLLAPSED_LINES)
const argsOpen = ref(false)

// Per-ask args view model, keyed by call_id. Computed once per props change:
// the stack's shared 1s elapsed tick re-renders every card each second, and
// the helpers used to re-run capArgs/estimateLines (and JSON.stringify on
// the args) per render — twice per ask — straight inside the template.
const askArgs = computed<Record<string, { text: string; overflows: boolean }>>(() => {
  const map: Record<string, { text: string; overflows: boolean }> = {}
  for (const a of props.asks) {
    const text = capArgs(a.args_summary || safeJsonArgs(a.tool_args))
    map[a.call_id] = { text, overflows: estimateLines(text) > ARGS_COLLAPSED_LINES }
  }
  return map
})
const askArgsOpen = ref<Record<string, boolean>>({})
</script>

<template>
  <p v-if="reason" class="intr-reason">{{ reason }}</p>
  <!-- single ask (or legacy flat card): the classic one-tool card -->
  <div v-if="primaryAsk || asks.length === 0" class="hitl-tool">
    <span :id="`hitl-tool-${requestId}`" class="hitl-tool-name">{{ toolName }}</span>
    <pre v-if="argsText" class="hitl-tool-args" :class="{ 'is-collapsed': !argsOpen }">{{ argsText }}</pre>
    <button
      v-if="argsOverflows"
      class="hitl-args-toggle"
      type="button"
      :data-testid="`hitl-args-toggle-${requestId}`"
      :aria-expanded="argsOpen ? 'true' : 'false'"
      @click="argsOpen = !argsOpen"
    >
      {{ argsOpen ? t('chat.collapseArgs') : t('chat.expandArgs') }}
    </button>
  </div>
  <!-- multi-ask envelope: one block per ask, buttons fan out -->
  <div v-else class="hitl-ask-rows" role="list">
    <div v-for="a in asks" :key="a.call_id" class="hitl-tool" role="listitem">
      <span class="hitl-tool-name">{{ a.tool_name }}</span>
      <pre
        v-if="askArgs[a.call_id]?.text"
        class="hitl-tool-args"
        :class="{ 'is-collapsed': !askArgsOpen[a.call_id] }"
      >{{ askArgs[a.call_id].text }}</pre>
      <button
        v-if="askArgs[a.call_id]?.overflows"
        class="hitl-args-toggle"
        type="button"
        :data-testid="`hitl-args-toggle-${a.call_id}`"
        :aria-expanded="askArgsOpen[a.call_id] ? 'true' : 'false'"
        @click="askArgsOpen[a.call_id] = !askArgsOpen[a.call_id]"
      >
        {{ askArgsOpen[a.call_id] ? t('chat.collapseArgs') : t('chat.expandArgs') }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.hitl-tool {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-2);
  min-width: 0;
}
.hitl-tool-name {
  font-weight: 600;
}
/* Args body: pre-wrap + overflow-wrap anywhere keeps every character
 * reachable at any viewport; collapsed it caps at 8 lines (lh-xs scale)
 * until the toggle beneath expands it. */
.hitl-tool-args {
  margin: 0;
  width: 100%;
  box-sizing: border-box;
  padding: var(--space-3);
  background: var(--surface-2);
  border-radius: var(--radius-sm);
  font-family: var(--font-mono);
  font-size: var(--text-xs);
  line-height: var(--lh-xs);
  color: var(--text-2);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  overflow: hidden;
}
.hitl-tool-args.is-collapsed {
  max-height: calc(var(--lh-xs) * 8 + var(--space-3) * 2);
}
.hitl-args-toggle {
  background: none;
  border: none;
  padding: 0;
  font-size: var(--text-xs);
  color: var(--link);
  text-decoration: underline;
  cursor: pointer;
}
.hitl-args-toggle:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 1px;
}
.hitl-ask-rows {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}
</style>
