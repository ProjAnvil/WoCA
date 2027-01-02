<script setup lang="ts">
// P3 · bridge selection — the edge fronts several bridges; the user picks
// the one to command. Falls back here only after the private-cloud form
// found an inventory with more than one entry.
import { useI18n } from 'vue-i18n'
import { MonitorSmartphone, TriangleAlert } from 'lucide-vue-next'

defineProps<{
  bridges: EdgeBridge[]
  error: string
}>()

const emit = defineEmits<{
  back: []
  pick: [bridgeId: string]
}>()

const { t } = useI18n()
</script>

<template>
  <div data-testid="bridge-step" class="wiz-inner">
    <div class="gate-page-head gate-rise" style="--d: 0ms">
      <button type="button" class="gate-back-btn" :aria-label="t('native.backToForm')" @click="emit('back')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6" /></svg>
      </button>
      <span class="gate-page-title">{{ t('native.chooseBridge') }}</span>
    </div>
    <p class="gate-sub gate-rise" style="--d: 40ms">{{ t('native.chooseBridgeHint') }}</p>
    <ul class="gate-bridges gate-rise" style="--d: 80ms">
      <li v-for="b in bridges" :key="b.bridge_id">
        <button type="button" class="gate-bridge" @click="emit('pick', b.bridge_id)">
          <MonitorSmartphone :size="16" aria-hidden="true" />
          <code>{{ b.bridge_id }}</code>
          <span class="gate-bridge-live" :class="{ live: b.live }">
            {{ b.live ? '● ' + t('native.bridgeOnline') : '● ' + t('native.bridgeOffline') }}
          </span>
        </button>
      </li>
    </ul>
    <p v-if="error" class="gate-alert" role="alert">
      <TriangleAlert :size="14" aria-hidden="true" />
      {{ error }}
    </p>
  </div>
</template>

<style scoped>
/* Page-private structure only — the page head is a shared front-door
   visual in styles/gate.css. */
.gate-bridges {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.gate-bridge {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 10px 12px;
  border: 1px solid var(--gate-ink-border);
  border-radius: 10px;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font: inherit;
  font-size: 13px;
  transition: border-color var(--dur-fast) var(--ease-out);
}
.gate-bridge:hover {
  border-color: var(--gate-ink-focus-border);
}
.gate-bridge code {
  flex: 1;
  text-align: left;
  font-size: var(--text-xs);
}
.gate-bridge-live {
  color: var(--gate-ink-muted);
  font-size: var(--text-2xs);
}
.gate-bridge-live.live {
  color: var(--gate-ink-ok);
}
</style>
