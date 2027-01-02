<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ApprovalAsk, InterruptCardData, Question } from '../../types'
import { useSessionStore } from '../../stores/sessions'
import { toErrorMessage } from '../../lib/errors'
import { fmtDuration } from '../../lib/format'
import { askCardAnswer, asksOf, cardAnswer, hitlCardKey, hitlOrigin, hitlRequestId, hitlShortCode, riskTier, safeJsonArgs, sessionRuleKeyOf } from '../../lib/hitl'
import { useAskAnswers } from '../../composables/useAskAnswers'
import OriginBadge from '../activity/OriginBadge.vue'
import HitlAskForm from './HitlAskForm.vue'
import HitlPlanCard from './HitlPlanCard.vue'
import HitlPermissionCard from './HitlPermissionCard.vue'

// One approval card of the HITL stack (§4.2): the shared card frame — origin
// badge + 4-char call-id short code, a 2px risk rail, the timed-out/error
// state row and the action row — dispatching the body by card family to
// HitlAskForm (ask), HitlPlanCard (plan) or HitlPermissionCard
// (permission/approvals). Per-card state machine: pending → answering →
// resolved, or error (inline alert + retry).
const props = defineProps<{
  card: InterruptCardData
  /** Shared elapsed tick from the stack (one interval for all cards). */
  now: number
}>()

const { t } = useI18n()
const store = useSessionStore()

// Card park time (the elapsed label's zero point; the stack owns the tick).
const mountedAt = Date.now()

const asks = computed(() => asksOf(props.card))
const requestId = computed(() => hitlRequestId(props.card))
const key = computed(() => hitlCardKey(props.card))
const origin = computed(() => hitlOrigin(props.card))
const shortCode = computed(() => hitlShortCode(props.card))
const ruleKey = computed(() => sessionRuleKeyOf(props.card))
const isAsk = computed(() => props.card.kind === 'ask')
const isPlan = computed(() => props.card.kind === 'plan')

// The flat payload fields (legacy permission cards and single-ask envelopes).
const flat = computed(() => {
  const p = props.card.payload
  return typeof p === 'object' && p !== null ? (p as Record<string, unknown>) : {}
})
const primaryAsk = computed<ApprovalAsk | null>(() => (asks.value.length === 1 ? asks.value[0] : null))
const toolName = computed(
  () => primaryAsk.value?.tool_name || (typeof flat.value.tool_name === 'string' ? flat.value.tool_name : (isAsk.value ? 'AskUserQuestion' : isPlan.value ? 'ExitPlanMode' : props.card.kind)),
)
const toolArgs = computed<Record<string, unknown> | undefined>(() => primaryAsk.value?.tool_args ?? (flat.value.tool_args as Record<string, unknown> | undefined))
const isReadOnly = computed(() => flat.value.is_read_only === true)
const tier = computed(() => riskTier(toolName.value, toolArgs.value, isReadOnly.value))
const reason = computed(() => primaryAsk.value?.reason || (typeof flat.value.reason === 'string' ? flat.value.reason : ''))
const planText = computed(() => {
  if (!isPlan.value) return ''
  const p = primaryAsk.value?.plan
  if (typeof p === 'string' && p) return p
  return typeof flat.value.plan === 'string' ? flat.value.plan : ''
})
const questions = computed<Question[]>(() => {
  if (!isAsk.value) return []
  const q = primaryAsk.value?.questions ?? flat.value.questions
  return Array.isArray(q) ? (q as Question[]) : []
})

// --- answering ---
type Phase = 'pending' | 'answering' | 'resolved' | 'error'
const phase = ref<Phase>('pending')
const errMsg = ref('')
const busy = computed(() => phase.value === 'answering' || props.card.timedOut === true)

async function answer(outcome: 'allow' | 'deny', grant?: 'session') {
  if (busy.value || phase.value === 'resolved') return
  phase.value = 'answering'
  errMsg.value = ''
  try {
    await store.answerCards([cardAnswer(props.card, outcome, grant)])
    phase.value = 'resolved'
  } catch (e) {
    // Inline alert + retry: the buttons come back, the parked card stays.
    phase.value = 'error'
    errMsg.value = toErrorMessage(e)
  }
}

// Ask-card selections (option labels, or free text) per question index — the
// composable shared with the legacy InterruptModal; HitlAskForm renders it.
const { selected, toggleOption, onFreeText, answersOf } = useAskAnswers()
async function submitAsk() {
  const answers = answersOf(questions.value.length)
  phase.value = 'answering'
  try {
    await store.answerCards([askCardAnswer(props.card, answers)])
    phase.value = 'resolved'
  } catch (e) {
    phase.value = 'error'
    errMsg.value = toErrorMessage(e)
  }
}
async function cancelAsk() {
  // Per-card cancel ruling (T8): a cancelled ask is an empty answer entry.
  phase.value = 'answering'
  try {
    await store.answerCards([askCardAnswer(props.card, [])])
    phase.value = 'resolved'
  } catch (e) {
    phase.value = 'error'
    errMsg.value = toErrorMessage(e)
  }
}

const elapsed = computed(() => fmtDuration(props.now - mountedAt))

const actionLabel = (what: string) => `${what} · ${origin.value} · ${toolName.value}`

// The rule key is a wildcard-truncated pattern (the server's GrantKey: first
// two command words + "*", the url host, the top path segment); the tooltip
// carries the FULL rule material — the owning ask's complete args — so hover
// and assistive tech reveal exactly what a session grant would allowlist.
const ruleKeyArgsText = computed(() => {
  if (!ruleKey.value) return ''
  const ask = asks.value.find((a) => a.session_rule_key)
  const args = ask?.tool_args ?? toolArgs.value
  return args ? safeJsonArgs(args) : ''
})
const ruleKeyTitle = computed(() => {
  const base = t('chat.sessionRuleKey', { key: ruleKey.value })
  return ruleKeyArgsText.value ? `${base}\n${ruleKeyArgsText.value}` : base
})
</script>

<template>
  <div
    class="hitl-card interrupt-card card"
    :class="[`tier-${tier}`, { 'is-timed-out': card.timedOut }]"
    role="group"
    tabindex="-1"
    :aria-labelledby="`hitl-tool-${requestId}`"
    :data-key="key"
  >
    <div class="hitl-card-head">
      <OriginBadge :origin="origin" />
      <span class="hitl-short-code" :title="requestId">#{{ shortCode }}</span>
      <span class="hitl-elapsed">{{ elapsed }}</span>
    </div>

    <div class="hitl-card-body">
      <!-- ask (AskUserQuestion) card -->
      <HitlAskForm
        v-if="isAsk"
        :request-id="requestId"
        :questions="questions"
        :selected="selected"
        :toggle-option="toggleOption"
        :on-free-text="onFreeText"
      />
      <!-- plan card -->
      <HitlPlanCard v-else-if="isPlan" :request-id="requestId" :reason="reason" :plan-text="planText" />
      <!-- permission / approvals card -->
      <HitlPermissionCard
        v-else
        :request-id="requestId"
        :tool-name="toolName"
        :reason="reason"
        :asks="asks"
        :primary-ask="primaryAsk"
        :tool-args="toolArgs"
      />
    </div>

    <div v-if="card.timedOut" class="hitl-card-state hitl-timed-out">{{ t('chat.requestTimedOut') }}</div>
    <div v-else-if="errMsg" class="hitl-card-state hitl-error" role="alert">
      {{ errMsg }} · <button class="hitl-retry" type="button" @click="phase = 'pending'">{{ t('common.retry') }}</button>
    </div>

    <div v-if="!card.timedOut" class="interrupt-actions">
      <!-- ask cards: submit / cancel -->
      <template v-if="isAsk">
        <button class="btn" type="button" :disabled="busy" @click="cancelAsk">{{ t('chat.requestCancelled') }}</button>
        <button class="btn btn-primary" type="button" :disabled="busy" @click="submitAsk">{{ t('chat.submit') }}</button>
      </template>
      <!-- permission / plan / approvals cards: deny = outlined secondary,
           allow-for-session = ghost, allow-once = filled primary. -->
      <template v-else>
        <button
          class="btn hitl-btn-deny"
          type="button"
          :disabled="busy"
          :data-testid="`hitl-deny-${requestId}`"
          :aria-label="actionLabel(t('chat.denyRequest'))"
          @click="answer('deny')"
        >
          {{ t('chat.denyRequest') }}
        </button>
        <!-- The rule key a session answer creates: its own readable line
             directly above the session button it belongs to (never a chip
             inside the button). -->
        <span
          v-if="ruleKey"
          class="hitl-rule-key"
          :data-testid="`hitl-rule-key-${requestId}`"
          :title="ruleKeyTitle"
        >{{ ruleKey }}</span>
        <button
          v-if="ruleKey"
          class="btn hitl-btn-ghost hitl-btn-session"
          type="button"
          :disabled="busy"
          :data-testid="`hitl-grant-session-${requestId}`"
          :aria-label="actionLabel(t('chat.approveSession'))"
          @click="answer('allow', 'session')"
        >
          {{ t('chat.approveSession') }}
        </button>
        <button
          class="btn btn-primary hitl-btn-allow"
          type="button"
          :disabled="busy"
          :data-testid="`hitl-allow-${requestId}`"
          :aria-label="actionLabel(t('chat.approveOnce'))"
          @click="answer('allow')"
        >
          {{ t('chat.approveOnce') }}
        </button>
      </template>
    </div>
  </div>
</template>

<style scoped>
.hitl-card {
  position: relative;
  border-left: 2px solid var(--border);
}
/* The risk rail (act-row precedent): color is the signal, never the only one. */
.hitl-card.tier-neutral {
  border-left-color: var(--muted);
}
.hitl-card.tier-warn {
  border-left-color: var(--warn);
}
.hitl-card.tier-danger {
  border-left-color: var(--danger);
}
.hitl-card.is-timed-out {
  opacity: 0.7;
}
.hitl-card-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-6) 0;
}
.hitl-short-code {
  font-family: var(--font-mono);
  font-size: var(--text-xs);
  color: var(--muted);
}
.hitl-elapsed {
  margin-inline-start: auto;
  font-size: var(--text-xs);
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.hitl-card-body {
  padding: 10px 20px;
}
.hitl-card-state {
  padding: 6px 20px;
  font-size: var(--text-xs);
}
.hitl-timed-out {
  color: var(--muted);
}
.hitl-error {
  color: var(--danger-text);
}
.hitl-retry {
  background: none;
  border: none;
  padding: 0;
  color: var(--link);
  text-decoration: underline;
  cursor: pointer;
  font: inherit;
}
/* Rule key: its own readable line (mono, wraps anywhere) directly above
 * the session button it belongs to — no longer a chip inside the button. */
.hitl-rule-key {
  flex-basis: 100%;
  text-align: end;
  font-family: var(--font-mono);
  font-size: var(--text-xs);
  line-height: var(--lh-xs);
  color: var(--warn-text);
  overflow-wrap: anywhere;
}
/* Allow-for-session = ghost tier (WButton's w-btn--ghost grammar): the
 * filled primary stays with allow-once, deny keeps the outlined default. */
.hitl-btn-ghost {
  background: transparent;
  border-color: transparent;
  color: var(--text-2);
}
.hitl-btn-ghost:hover {
  background: var(--surface-hover);
  color: var(--text);
}
/* ≤480: the row stacks — deny full-width on its own line above, the two
 * allow actions share the line below (the rule-key line sits between). */
@media (max-width: 480px) {
  .hitl-btn-deny {
    flex-basis: 100%;
  }
  .hitl-btn-session,
  .hitl-btn-allow {
    flex: 1 1 0;
    min-width: 0;
  }
}
</style>
