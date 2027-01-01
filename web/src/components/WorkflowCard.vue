<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch, type Component } from 'vue'
import { useI18n } from 'vue-i18n'
import { Check, Circle, CircleDashed, CircleSlash, CircleX, GitFork, Loader2 } from 'lucide-vue-next'
import { getWorkflowStatus, type WorkflowSnapshot } from '../api/workflow'
import { useSettingsStore } from '../stores/settings'
import { useSessionStore } from '../stores/sessions'
import WCollapseCard from './ui/WCollapseCard.vue'

// The WorkflowRun tool's card — the run's live observation surface (the
// ZCode workflow card's shape): the graph's node list with each node's
// state, polled from the session's workflow snapshot while the tool call
// is in flight. A settled card prefers its persisted result text (reload
// parity: the snapshot is process-live, the result travels with the
// transcript), and a failed call never reaches this card at all —
// ChatItemView routes it to the generic tool card, like the app card.
const props = defineProps<{ name: string; running: boolean; result?: string }>()

const { t } = useI18n()
const sessions = useSessionStore()
const settings = useSettingsStore()

const snap = ref<WorkflowSnapshot | null>(null)
// Collapsed default follows the tool-card collapse preference (TodoCard's
// rule); the running card stays readable either way through its meta line.
const collapsed = ref(settings.autoCollapseTools)

const nodeIcons: Record<string, Component> = {
  pending: Circle,
  running: CircleDashed,
  settled: Check,
  skipped: CircleSlash,
  failed: CircleX,
}

const state = computed(() => {
  if (!props.running) return props.result == null ? 'running' : 'settled'
  return snap.value?.state ?? 'running'
})
const title = computed(() => snap.value?.name || props.name || t('chat.workflow.typeLabel'))
const nodes = computed(() => snap.value?.nodes ?? [])
const meta = computed(() => {
  const s = snap.value
  if (s && s.total > 0) {
    return t('chat.workflow.progress', { settled: s.settled, total: s.total })
  }
  return state.value === 'running' ? t('chat.running') : t('chat.toolStatusOk')
})

// Poll only while the call runs (and a session is addressable): each poll
// is a cheap registry read. The last snapshot stays for the settled view;
// a reload degrades to the result text alone.
let timer: ReturnType<typeof setInterval> | null = null
function stopPolling() {
  if (timer != null) {
    clearInterval(timer)
    timer = null
  }
}
async function refresh() {
  const id = sessions.activeId
  if (!id) return
  try {
    snap.value = await getWorkflowStatus(id)
  } catch {
    // 404 (no run yet) or transport failure: the next tick retries while
    // running; a settled card does not need the snapshot at all.
  }
}
watch(
  () => props.running,
  (running) => {
    stopPolling()
    if (running) {
      void refresh()
      timer = setInterval(() => void refresh(), 1500)
    } else {
      void refresh() // one last read so the settled card shows its nodes
    }
  },
  { immediate: true },
)
onBeforeUnmount(stopPolling)
</script>

<template>
  <WCollapseCard
    class="workflow-card"
    :title="title"
    :meta="meta"
    tone="brand"
    :live="state === 'running'"
    :open="!collapsed"
    @update:open="collapsed = !$event"
  >
    <template #icon>
      <Loader2 v-if="state === 'running'" :size="13" class="spin tool-status tool-status-running" />
      <Check v-else-if="state === 'settled'" :size="13" class="tool-status tool-status-ok" role="img" :aria-label="t('chat.toolStatusOk')" />
      <CircleX v-else :size="13" class="tool-status tool-status-err" role="img" :aria-label="t('chat.toolStatusErr')" />
    </template>
    <p v-if="state === 'failed' && snap?.error" class="workflow-error">{{ snap.error }}</p>
    <ul v-if="nodes.length" class="workflow-nodes">
      <li v-for="n in nodes" :key="n.id" class="workflow-node" :data-state="n.state">
        <component :is="nodeIcons[n.state] ?? Circle" :size="12" class="workflow-node-icon" />
        <span class="workflow-node-label">{{ n.label }}</span>
        <span class="workflow-node-kind">{{ t(`chat.workflow.node.${n.type}`) }}</span>
      </li>
    </ul>
    <p v-if="!props.running && props.result" class="workflow-report">{{ props.result }}</p>
  </WCollapseCard>
</template>

<style scoped>
.workflow-nodes {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.workflow-node {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--woca-dim, #888);
}
.workflow-node[data-state='running'] .workflow-node-label,
.workflow-node[data-state='settled'] .workflow-node-label {
  color: var(--woca-text, inherit);
}
.workflow-node-kind {
  font-size: 10px;
  opacity: 0.7;
}
.workflow-node[data-state='skipped'] {
  opacity: 0.5;
}
.workflow-error {
  color: var(--woca-err, #c33);
  font-size: 11px;
}
.workflow-report {
  margin: 6px 0 0;
  white-space: pre-wrap;
  font-size: 12px;
}
</style>
