<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Loader2, X } from 'lucide-vue-next'
import type { ChatItem } from '../../types'
import {
  isAppCard,
  isTodoCard,
  isToolFailure,
  isWorkflowCard,
  todoItemsOf,
  workflowGraphName,
} from '../../lib/toolCards'
import { useSettingsStore } from '../../stores/settings'
import WCollapseCard from '../ui/WCollapseCard.vue'
import AppCard from '../AppCard.vue'
import WorkflowCard from '../WorkflowCard.vue'
import TodoCard from '../TodoCard.vue'

// The tool family card: a tool_call renders as one of the specialized
// deliverable cards (app / workflow run / task list, per the pure
// classifiers in lib/toolCards) or the generic input+output card, and an
// orphan tool_result (its call no longer in the transcript) renders a
// standalone output card. One of the kind cards ChatItemView dispatches to.
type ToolItem = Extract<ChatItem, { kind: 'tool_call' | 'tool_result' }>

const props = defineProps<{ item: ToolItem }>()
const emit = defineEmits<{ (e: 'render-tick'): void }>()
const { t } = useI18n()
const settings = useSettingsStore()

const toolName = computed(() => (props.item.kind === 'tool_call' ? props.item.name : ''))
const toolArgs = computed(() => (props.item.kind === 'tool_call' ? JSON.stringify(props.item.args, null, 2) : ''))
// A call without a result is still executing — the header shows a running
// hint instead of the output section.
const toolHasResult = computed(() => props.item.kind === 'tool_call' && props.item.result !== undefined)
const toolResultContent = computed(() =>
  props.item.kind === 'tool_call' ? (props.item.result ?? '') : props.item.content,
)
// Tool failures surface as result strings with a leading "Error:" (the
// executor's convention, e.g. registry.go "Error: %v"). The collapsed header
// encodes the tri-state with shape + fill, never color alone: spinner while
// running, filled check on success, outlined X on failure.
const toolFailed = computed(
  () => props.item.kind === 'tool_call' && props.item.result !== undefined && isToolFailure(props.item.result),
)

// Tool input and output both start collapsed (autoCollapseTools); toggle to
// expand per card.
const collapsed = ref(settings.autoCollapseTools)

// The specialized cards' routing lives in lib/toolCards (pure); the meta
// reads below derive each card's props from the structured args — nothing
// is parsed from the result text.
const showsAppCard = computed(() => isAppCard(props.item))
const showsWorkflowCard = computed(() => isWorkflowCard(props.item))
const showsTodoCard = computed(() => isTodoCard(props.item))

const appMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'AppWrite') return null
  const title = typeof it.args.title === 'string' ? it.args.title : t('chat.app.typeLabel')
  const slug = typeof it.args.slug === 'string' ? it.args.slug : ''
  return { title, slug, running: it.result === undefined }
})

const workflowMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'WorkflowRun') return null
  // The graph name rides the args; the snapshot overrides it once live.
  return {
    name: workflowGraphName(it.args),
    running: it.result === undefined,
    result: it.result,
  }
})

const todoMeta = computed(() => {
  const it = props.item
  if (it.kind !== 'tool_call' || it.name !== 'TodoWrite') return null
  return { todos: todoItemsOf(it.args), running: it.result === undefined }
})
</script>

<template>
  <!-- interactive app (AppWrite): the deliverable IS the card — a sandboxed
       frame the user manipulates, not input/output JSON. -->
  <AppCard
    v-if="showsAppCard && appMeta"
    class="stream-card"
    :title="appMeta.title"
    :slug="appMeta.slug"
    :running="appMeta.running"
    @render-tick="emit('render-tick')"
  />

  <!-- workflow run (WorkflowRun): the run's live card — nodes with
       states, polled while the call is in flight; the report lands with
       the result (reload parity from the persisted transcript). -->
  <WorkflowCard
    v-else-if="showsWorkflowCard && workflowMeta"
    class="stream-card"
    :name="workflowMeta.name"
    :running="workflowMeta.running"
    :result="workflowMeta.result"
  />

  <!-- task list (TodoWrite): the model's declared plan at the call's
       position — a checklist rendered from the structured args, never the
       result text. -->
  <TodoCard
    v-else-if="showsTodoCard && todoMeta"
    class="stream-card"
    :todos="todoMeta.todos"
    :running="todoMeta.running"
  />

  <!-- tool call: input and output share one card (result merges in when it
       arrives; a still-running call shows a live hint instead of the output) -->
  <WCollapseCard
    v-else-if="item.kind === 'tool_call'"
    class="stream-card"
    :title="toolName"
    :meta="toolHasResult ? '' : t('chat.running')"
    :live="!toolHasResult"
    :open="!collapsed"
    @update:open="collapsed = !$event"
  >
    <template #icon>
      <Loader2 v-if="!toolHasResult" :size="13" class="spin tool-status tool-status-running" />
      <!-- Collapsed terminal state must reach screen readers too (the running
           card has meta text; the icons alone were aria-hidden). -->
      <Check
        v-else-if="!toolFailed"
        :size="13"
        class="tool-status tool-status-ok"
        role="img"
        :aria-label="t('chat.toolStatusOk')"
      />
      <X v-else :size="13" class="tool-status tool-status-err" role="img" :aria-label="t('chat.toolStatusErr')" />
    </template>
    <template v-if="!collapsed">
      <div class="tool-section-label">{{ t('chat.input') }}</div>
      <pre class="tool-args tool-io">{{ toolArgs }}</pre>
      <template v-if="toolHasResult">
        <div class="tool-section-label">{{ t('chat.output') }}</div>
        <pre class="tool-output tool-io">{{ toolResultContent }}</pre>
      </template>
    </template>
  </WCollapseCard>

  <!-- tool result (orphan: its call is no longer in the transcript) -->
  <WCollapseCard v-else class="stream-card" :title="t('chat.toolOutput')" :open="!collapsed" @update:open="collapsed = !$event">
    <template v-if="!collapsed">
      <pre class="tool-output">{{ toolResultContent }}</pre>
    </template>
  </WCollapseCard>
</template>
