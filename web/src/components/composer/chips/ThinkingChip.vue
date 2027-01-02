<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Lightbulb } from 'lucide-vue-next'
import { THINKING_BUDGETS, THINKING_LABELS, useAgentStore } from '../../../stores/agent'
import { useToastStore } from '../../../stores/toast'
import { usePopoverAnchoring } from '../../../composables/usePopoverAnchoring'
import type { ThinkingLevel } from '../../../types'
import { useChipPopovers } from './chipPopovers'

// The thinking-level chip: provider-template capability gates it (models
// without a thinking mode keep it disabled), picks go through the agent
// store and apply from the next model call.
const { t } = useI18n()
const agent = useAgentStore()
const toast = useToastStore()

const { pop, toggle } = useChipPopovers()
const anchor = usePopoverAnchoring()
const { style, card } = anchor

async function pickThinking(level: ThinkingLevel) {
  try {
    await agent.setThinking(level)
  } catch (e) {
    toast.error(e)
    return
  }
  pop.value = ''
}
</script>

<template>
  <div class="ctl-wrap">
    <button
      class="ctl-chip"
      :class="{ open: pop === 'thinking', disabled: !agent.thinkingSupported }"
      :title="
        agent.thinkingSupported
          ? t('chat.thinkingChange')
          : t('chat.thinkingUnsupported', { model: agent.state?.model ?? t('chat.currentModel') })
      "
      :aria-expanded="pop === 'thinking'"
      :disabled="!agent.thinkingSupported"
      @click="agent.thinkingSupported && toggle('thinking', $event, anchor)"
    >
      <Lightbulb :size="13" />
      <span>{{ t('chat.thinkingLabel') }}·{{ agent.thinkingSupported ? agent.thinkingLabel : t('chat.unsupported') }}</span>
    </button>
    <div v-if="pop === 'thinking'" ref="card" class="ctl-pop" :style="style">
      <div class="ctl-pop-header">
        {{ t('chat.thinkingLevel') }}
        <span v-if="agent.thinkingNote" class="ctl-pop-note">{{ agent.thinkingNote }}</span>
      </div>
      <button
        v-for="level in (['off', ...agent.thinkingLevels] as ThinkingLevel[])"
        :key="level"
        class="ctl-opt"
        :class="{ active: agent.thinkingLevel === level }"
        type="button"
        @click="pickThinking(level)"
      >
        <span class="ctl-opt-name"
          >{{ THINKING_LABELS[level]
          }}<span class="ctl-opt-key">{{
            THINKING_BUDGETS[level] ? `${THINKING_BUDGETS[level]} tokens` : t('chat.off')
          }}</span></span
        >
      </button>
    </div>
  </div>
</template>
