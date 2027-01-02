<script setup lang="ts">
// The ask (AskUserQuestion) card body: one block per question — given or
// fallback header, radio/checkbox options with descriptions, or a free-text
// field. Pure rendering: the selection state and handlers come from the
// shared useAskAnswers composable owned by the HitlCard shell, so the
// submit/cancel pair in the shell's action row reads the same state.
import { useI18n } from 'vue-i18n'
import type { Question } from '../../types'

defineProps<{
  /** The card's answer id, namespacing the option inputs (h<id>-q<index>). */
  requestId: string
  questions: Question[]
  /** Selection state from useAskAnswers (option labels, or free text in [0]). */
  selected: Record<number, string[]>
  toggleOption: (qi: number, label: string, multi: boolean) => void
  onFreeText: (qi: number, e: Event) => void
}>()

const { t } = useI18n()
</script>

<template>
  <div v-for="(q, qi) in questions" :key="qi" class="question-block">
    <div class="question-header" :id="qi === 0 ? `hitl-tool-${requestId}` : undefined">{{ q.header || t('chat.questionN', { index: qi + 1 }) }}</div>
    <div class="question-text">{{ q.question }}</div>
    <div v-if="q.options && q.options.length" class="option-list">
      <label v-for="(opt, oi) in q.options" :key="oi" class="option-row">
        <input
          :type="q.multi_select ? 'checkbox' : 'radio'"
          :name="`h${requestId}-q${qi}`"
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
