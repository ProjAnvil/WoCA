<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Brain } from 'lucide-vue-next'
import type { ChatItem } from '../../types'
import WCollapseCard from '../ui/WCollapseCard.vue'
import { useElapsedClock } from '../../lib/interval'

// The thinking-process card: a collapsible stream card, live while the
// model streams this reasoning segment. One of the kind cards ChatItemView
// dispatches to.
type ReasoningItem = Extract<ChatItem, { kind: 'reasoning' }>

const props = defineProps<{ item: ReasoningItem }>()
const { t } = useI18n()

const reasoningContent = computed(() => props.item.content)
const reasoningStreaming = computed(() => props.item.streaming)
// Live thinking stays expanded so the user can watch it; once the answer
// starts the block collapses to its header (click to expand again).
const reasoningOpen = ref(reasoningStreaming.value)
watch(reasoningStreaming, (live) => {
  if (!live) reasoningOpen.value = false
})

const reasoningDurationSec = computed(() => {
  if (props.item.durationMs === undefined) return null
  return Math.max(1, Math.round(props.item.durationMs / 1000))
})

// Live "Thinking · Ns" ticker (the liveness-clock pattern in ChatPanel): the
// shared elapsed clock runs while the segment streams and the seconds
// derive from its `now` — start()'s immediate refresh is the seed the old
// hand-rolled timer computed at stream-open.
const clock = useElapsedClock()
watch(
  reasoningStreaming,
  (live) => {
    if (live) clock.start()
    else clock.stop()
  },
  { immediate: true },
)
const reasoningElapsed = computed(() => {
  const start = props.item.startedAt
  return start ? Math.max(0, Math.round((clock.now.value - start) / 1000)) : 0
})
</script>

<template>
  <WCollapseCard
    class="stream-card"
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
</template>
