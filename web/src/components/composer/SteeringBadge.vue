<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { GripVertical, X, Zap } from 'lucide-vue-next'
import { useDragReorder } from '../../composables/useDragReorder'
import type { SessionQueueItem } from '../../api/chat'

// Server-queued steering list: while a run is busy, steered input lives
// server-side, ID-addressed. This renders the store's snapshot of
// GET /api/sessions/{id}/queue; reorder/remove emit the intent and the
// store keeps the server authoritative (a raced drain answers 409 and the
// store silently re-reads the fresh order).
const props = defineProps<{ items: SessionQueueItem[] }>()
const emit = defineEmits<{ reorder: [ids: number[]]; remove: [qid: number] }>()
const { t } = useI18n()

const { draggingIndex, overIndex, dragStart, dragEnd, dragOver, drop } = useDragReorder((from, to) => {
  const ids = props.items.map((it) => it.id)
  const [moved] = ids.splice(from, 1)
  if (moved === undefined) return
  ids.splice(to, 0, moved)
  emit('reorder', ids)
})
</script>

<template>
  <div class="queue-list steering-badge" role="status">
    <div class="queue-list-head">
      <Zap :size="13" aria-hidden="true" />
      <span class="queue-badge-text">{{ t('chat.queueListTitle') }}</span>
    </div>
    <ul class="queue-list-rows">
      <li
        v-for="(item, i) in items"
        :key="item.id"
        class="queue-row"
        :class="{ dragging: i === draggingIndex, over: i === overIndex && i !== draggingIndex }"
        draggable="true"
        @dragstart="dragStart(i, $event)"
        @dragend="dragEnd"
        @dragover="dragOver(i, $event)"
        @drop="drop(i, $event)"
      >
        <span class="queue-drag" :aria-label="t('chat.queueDragHandle')" :title="t('chat.queueDragHandle')">
          <GripVertical :size="12" aria-hidden="true" />
        </span>
        <span class="queue-row-text" :title="item.text">{{ item.text }}</span>
        <button
          class="queue-btn"
          type="button"
          :aria-label="t('chat.queueRemove')"
          :title="t('chat.queueRemove')"
          @click="emit('remove', item.id)"
        >
          <X :size="12" />
        </button>
      </li>
    </ul>
  </div>
</template>
