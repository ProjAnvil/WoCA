<script setup lang="ts">
import { computed, ref, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Circle, CircleCheck, CircleDashed, CircleX, ListChecks, Loader2 } from 'lucide-vue-next'
import { useSettingsStore } from '../stores/settings'
import type { TodoItem } from '../types'
import WCollapseCard from './ui/WCollapseCard.vue'

// The TodoWrite tool's card — the session's task list rendered inline at the
// call's position (Codex's update_plan card). Each card is a snapshot of ITS
// OWN call's structured args: by default TodoWrite replaces the list
// wholesale (the tool description's "send every item each time"), so the
// last call's card always shows the current state, with no live store
// subscription (the activity panel remains the live surface). Merge calls
// carry only a delta in their args and never reach this card — ChatItemView
// routes them to the generic tool card, whose result text shows the merged
// list. Status is encoded in icon shape + sr-only text, never color alone
// (UIUX §4.5); the in-progress row breathes like the running pill.
const props = defineProps<{ todos: TodoItem[]; running: boolean }>()

const { t } = useI18n()
const settings = useSettingsStore()

// Collapsed default follows the tool-card collapse preference.
const collapsed = ref(settings.autoCollapseTools)

const doneCount = computed(() => props.todos.filter((x) => x.status === 'completed').length)

const ICONS: Record<TodoItem['status'], Component> = {
  pending: Circle,
  in_progress: CircleDashed,
  completed: CircleCheck,
  cancelled: CircleX,
}
</script>

<template>
  <!-- Header icon mirrors the tool card's tri-state minus the failure shape:
       a failed call never reaches this card (ChatItemView routes it to the
       generic tool card), so only spinner and check exist here. -->
  <WCollapseCard
    class="todo-card"
    :title="t('chat.todo.typeLabel')"
    :meta="running ? t('chat.running') : t('chat.todo.progress', { done: doneCount, total: todos.length })"
    tone="brand"
    :live="running"
    :open="!collapsed"
    @update:open="collapsed = !$event"
  >
    <template #icon>
      <Loader2 v-if="running" :size="13" class="spin tool-status tool-status-running" />
      <Check
        v-else
        :size="13"
        class="tool-status tool-status-ok"
        role="img"
        :aria-label="t('chat.toolStatusOk')"
      />
    </template>
    <ul v-if="todos.length" class="todo-list">
      <li v-for="(it, i) in todos" :key="i" class="todo-row" :class="`s-${it.status}`" :title="it.content">
        <component :is="ICONS[it.status]" :size="14" class="todo-icon" aria-hidden="true" />
        <span class="sr-only">{{ t(`chat.todo.status.${it.status}`) }} — </span>
        <span class="todo-text">
          <!-- The present-tense label leads while the item runs (Codex parity). -->
          {{ it.status === 'in_progress' && it.active_form ? it.active_form : it.content }}
        </span>
      </li>
    </ul>
    <div v-else class="todo-empty">
      <ListChecks :size="16" aria-hidden="true" />
      <span>{{ t('chat.todo.empty') }}</span>
    </div>
  </WCollapseCard>
</template>

<style scoped>
.todo-list {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: var(--gap-list);
}
.todo-row {
  display: flex;
  align-items: baseline;
  gap: var(--space-3);
  padding: var(--space-2) var(--space-2);
  border-radius: var(--radius-sm);
  font-size: var(--text-sm);
  line-height: var(--lh-sm);
  color: var(--text-2);
}
.todo-row.s-in_progress {
  color: var(--text);
}
.todo-row.s-in_progress .todo-icon {
  color: var(--brand);
  animation: task-pill-breathe 1.6s ease-in-out infinite;
}
.todo-row.s-completed {
  color: var(--muted);
}
.todo-row.s-completed .todo-text {
  text-decoration: line-through;
}
.todo-row.s-completed .todo-icon {
  color: var(--ok);
}
.todo-row.s-cancelled {
  color: var(--muted);
}
.todo-row.s-cancelled .todo-icon {
  color: var(--muted);
}
.todo-row.s-pending .todo-icon {
  color: var(--muted);
}
.todo-icon {
  flex-shrink: 0;
  transform: translateY(2px);
}
.todo-text {
  min-width: 0;
  overflow-wrap: anywhere;
}
.todo-empty {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: var(--space-2);
  padding: var(--space-4) var(--space-5);
  color: var(--muted);
  font-size: var(--text-sm);
}
</style>
