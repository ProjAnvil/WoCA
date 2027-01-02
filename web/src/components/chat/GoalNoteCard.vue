<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Target } from 'lucide-vue-next'
import type { ChatItem } from '../../types'
import WCollapseCard from '../ui/WCollapseCard.vue'

// Goal-loop narration: cycle banners + per-cycle chatter as collapsible
// progress, never an answer bubble (the run ends with one unified reply).
// One of the kind cards ChatItemView dispatches to.
type GoalNoteItem = Extract<ChatItem, { kind: 'goal_note' }>

const props = defineProps<{ item: GoalNoteItem }>()
const { t } = useI18n()

const goalNoteContent = computed(() => props.item.content)
const goalNoteStreaming = computed(() => props.item.streaming)
// The narration stays open while the loop runs (banners and per-cycle
// chatter are watchable progress), then collapses to its header when the
// unified reply arrives or the run ends.
const goalNoteOpen = ref(goalNoteStreaming.value)
watch(goalNoteStreaming, (live) => {
  if (!live) goalNoteOpen.value = false
})
</script>

<template>
  <WCollapseCard
    class="stream-card"
    :title="goalNoteStreaming ? t('chat.goalLoopLive') : t('chat.goalLoopDone')"
    :meta="goalNoteStreaming ? '' : t('chat.charCount', { count: goalNoteContent.length })"
    tone="brand"
    :live="goalNoteStreaming"
    :open="goalNoteOpen"
    @update:open="goalNoteOpen = $event"
  >
    <template #icon><Target :size="13" class="goal-note-icon" /></template>
    <pre class="tool-output reasoning-body">{{ goalNoteContent }}</pre>
    <span v-if="goalNoteStreaming" class="cursor reasoning-cursor"></span>
  </WCollapseCard>
</template>
