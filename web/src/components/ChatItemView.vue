<script setup lang="ts">
import type { ChatItem } from '../types'
import MessageBubble from './chat/MessageBubble.vue'
import ReasoningCard from './chat/ReasoningCard.vue'
import GoalNoteCard from './chat/GoalNoteCard.vue'
import NoticeCard from './chat/NoticeCard.vue'
import ToolCallCard from './chat/ToolCallCard.vue'

// Kind-dispatch shell for one conversation item: each ChatItem kind renders
// through its focused card under ./chat/ (text bubbles, thinking, goal-loop
// narration, notices, and the tool family incl. the specialized app /
// workflow / task-list cards). The outer contract is stable — `{ item,
// undoable }` props in, `render-tick` out (streamed content and the app
// card's height changes re-trigger stick-to-bottom in ChatPanel).
const props = defineProps<{ item: ChatItem; undoable?: boolean }>()
const emit = defineEmits<{ (e: 'render-tick'): void }>()
</script>

<template>
  <!-- user / assistant text: bubble + avatar (user right, woca left) -->
  <MessageBubble
    v-if="item.kind === 'user' || item.kind === 'assistant'"
    :item="item"
    :undoable="undoable"
    @render-tick="emit('render-tick')"
  />
  <!-- reasoning (thinking process): collapsible card, live while streaming -->
  <ReasoningCard v-else-if="item.kind === 'reasoning'" :item="item" />
  <!-- goal-loop narration -->
  <GoalNoteCard v-else-if="item.kind === 'goal_note'" :item="item" />
  <!-- harness notification: compact dim system notice -->
  <NoticeCard v-else-if="item.kind === 'notice'" :item="item" />
  <!-- tool family: specialized deliverable cards, the generic input/output
       card, and orphan results -->
  <ToolCallCard v-else :item="item" @render-tick="emit('render-tick')" />
</template>
