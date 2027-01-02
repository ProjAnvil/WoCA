<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useSessionStore } from '../stores/sessions'
import WPanelShell from './ui/WPanelShell.vue'
import WButton from './ui/WButton.vue'
import { renderMarkdown } from '../lib/markdown'
import { decorateCodeBlocks } from '../lib/codeBlocks'
import { safeJsonArgs } from '../lib/hitl'
import { useAskAnswers } from '../composables/useAskAnswers'

const { t } = useI18n()
const store = useSessionStore()
const intr = computed(() => store.activeInterrupt)

// Ask selections share the card stack's composable (the legacy face keeps
// its own instance); a replaced interrupt resets the pending picks.
const { selected, toggleOption, onFreeText, answersOf, reset } = useAskAnswers()
watch(intr, () => {
  reset()
}, { immediate: true })

const planHtml = computed(() =>
  intr.value?.kind === 'plan' ? renderMarkdown(intr.value.payload.plan) : '',
)

// Language header + copy button on fenced blocks in the plan body.
const mdBody = ref<HTMLElement | null>(null)
watch(
  planHtml,
  async () => {
    await nextTick()
    if (mdBody.value)
      decorateCodeBlocks(mdBody.value, { copy: t('chat.copyCode'), copied: t('chat.codeCopied') })
  },
  { immediate: true, flush: 'post' },
)

function approve() {
  void store.answerInterrupt(true)
}
function deny() {
  void store.answerInterrupt(false)
}
function skip() {
  void store.answerInterrupt(true, [])
}
function submitAnswers() {
  const qs = intr.value?.kind === 'ask' ? intr.value.payload.questions : []
  void store.answerInterrupt(true, answersOf(qs.length))
}

// Legacy face: the shell below adds dialog semantics + the Tab trap only
// (bound active while the interrupt renders); the card's own visibility and
// answering logic stays untouched.
</script>

<template>
  <Transition name="panel-pop">
    <WPanelShell v-if="intr" class="overlay" :active="!!intr">
      <div class="card interrupt-card">
      <div class="card-head">
        <span class="card-title">
          <template v-if="intr.kind === 'permission'">{{ t('chat.permissionTitle') }}</template>
          <template v-else-if="intr.kind === 'plan'">{{ t('chat.planTitle') }}</template>
          <template v-else>{{ t('chat.inputTitle') }}</template>
        </span>
      </div>

      <div class="card-body">
        <!-- permission -->
        <template v-if="intr.kind === 'permission'">
          <p class="intr-reason">{{ intr.payload.reason }}</p>
          <div class="field-label">{{ t('chat.toolArgs') }}</div>
          <!-- Safe serialization: one unserializable args payload (BigInt,
               cycles) must render nothing instead of crashing the modal. -->
          <pre class="tool-args">{{ safeJsonArgs(intr.payload.tool_args) }}</pre>
        </template>

        <!-- plan -->
        <template v-else-if="intr.kind === 'plan'">
          <div ref="mdBody" class="markdown-body" v-html="planHtml"></div>
        </template>

        <!-- ask -->
        <template v-else-if="intr.kind === 'ask'">
          <div v-for="(q, qi) in intr.payload.questions" :key="qi" class="question-block">
            <div class="question-header">{{ q.header || t('chat.questionN', { index: qi + 1 }) }}</div>
            <div class="question-text">{{ q.question }}</div>

            <div v-if="q.options && q.options.length" class="option-list">
              <label v-for="(opt, oi) in q.options" :key="oi" class="option-row">
                <input
                  :type="q.multi_select ? 'checkbox' : 'radio'"
                  :name="`q${qi}`"
                  :checked="(selected[qi] ?? []).includes(opt.label)"
                  @change="toggleOption(qi, opt.label, !!q.multi_select)"
                />
                <span class="option-label">{{ opt.label }}</span>
                <span v-if="opt.description" class="option-desc">{{ opt.description }}</span>
              </label>
            </div>
            <input
              v-else
              class="field"
              :value="(selected[qi] ?? [])[0] ?? ''"
              :placeholder="t('chat.answerPlaceholder')"
              @input="onFreeText(qi, $event)"
            />
          </div>
        </template>
      </div>

      <div class="interrupt-actions">
        <template v-if="intr.kind === 'ask'">
          <WButton variant="secondary" @click="skip">{{ t('chat.skip') }}</WButton>
          <WButton variant="primary" @click="submitAnswers">{{ t('chat.submit') }}</WButton>
        </template>
        <template v-else>
          <WButton variant="secondary" @click="deny">{{ t('chat.deny') }}</WButton>
          <WButton variant="primary" @click="approve">{{ t('chat.allow') }}</WButton>
        </template>
      </div>
      </div>
    </WPanelShell>
  </Transition>
</template>
