<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Clock, GripVertical, Pencil, X } from 'lucide-vue-next'
import { useDragReorder } from '../../composables/useDragReorder'
import type { QueuedMessage } from '../../composables/useMessageQueue'

// Parked next messages: shown while a run is busy; flush in list order
// when the run ends (owned by Composer's useMessageQueue). Purely local —
// reorder is an array move, edit restores one item into the composer,
// cancel drops it.
defineProps<{ items: QueuedMessage[] }>()
const emit = defineEmits<{ reorder: [from: number, to: number]; edit: [index: number]; cancel: [index: number] }>()
const { t } = useI18n()

const { draggingIndex, overIndex, dragStart, dragEnd, dragOver, drop } = useDragReorder((from, to) =>
  emit('reorder', from, to),
)
</script>

<template>
  <div class="queue-list queue-badge" role="status">
    <div class="queue-list-head">
      <Clock :size="13" aria-hidden="true" />
      <span class="queue-badge-text">{{ t('chat.queuedBadge') }}</span>
    </div>
    <ul class="queue-list-rows">
      <li
        v-for="(q, i) in items"
        :key="i"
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
        <span class="queue-row-text" :title="q.text">{{ q.text }}</span>
        <button
          class="queue-btn"
          type="button"
          :aria-label="t('chat.queueEdit')"
          :title="t('chat.queueEdit')"
          @click="emit('edit', i)"
        >
          <Pencil :size="12" />
        </button>
        <button
          class="queue-btn"
          type="button"
          :aria-label="t('chat.queueCancel')"
          :title="t('chat.queueCancel')"
          @click="emit('cancel', i)"
        >
          <X :size="12" />
        </button>
      </li>
    </ul>
  </div>
</template>
