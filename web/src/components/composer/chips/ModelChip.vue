<script setup lang="ts">
import { computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bot } from 'lucide-vue-next'
import { useAgentStore } from '../../../stores/agent'
import { useServerSettingsStore } from '../../../stores/serverSettings'
import { usePreference } from '../../../native/preferences'
import { usePopoverAnchoring } from '../../../composables/usePopoverAnchoring'
import { useChipPopovers } from './chipPopovers'

// The preferred model: picked from the console-configured catalog only
// (the bridge is never hard-bound to one provider — switching verifies
// with the catalog authority and applies from the next model call).
// Persisted through the preferences adapter so the native client keeps it
// in its app storage, not stray WebView localStorage.
const { t } = useI18n()
const agent = useAgentStore()
const catalog = useServerSettingsStore()

const { pop, toggle } = useChipPopovers()
const anchor = usePopoverAnchoring()
const { style, card } = anchor

const preferredId = usePreference<string>('woca.pref.model', '')

// One-time migration from the legacy key this panel used to write directly
// (bypassing the adapter): seed the canonical key once, then leave the
// legacy value alone.
if (!preferredId.value) {
  const legacy = window.localStorage.getItem('woca.pref.modelPreset')
  if (legacy) preferredId.value = legacy
}

const currentModelName = computed(
  () =>
    catalog.models.find((m) => m.id === preferredId.value)?.name ||
    catalog.models[0]?.name ||
    agent.state?.model ||
    '',
)

async function pickModel(id: string) {
  preferredId.value = id
  pop.value = ''
  await catalog.applyModel(id)
  await agent.load()
}

onMounted(() => {
  if (!preferredId.value && catalog.models.length) {
    preferredId.value = catalog.models[0].id
  }
  void catalog.ensureModels()
})
</script>

<template>
  <div v-if="catalog.models.length" class="ctl-wrap">
    <button
      class="ctl-chip"
      :class="{ open: pop === 'model' }"
      :title="t('chat.modelChange')"
      :aria-expanded="pop === 'model'"
      @click="toggle('model', $event, anchor)"
    >
      <Bot :size="13" />
      <span>{{ currentModelName }}</span>
    </button>
    <div v-if="pop === 'model'" ref="card" class="ctl-pop" :style="style">
      <div class="ctl-pop-header">{{ t('chat.modelPick') }}</div>
      <button
        v-for="m in catalog.models"
        :key="m.id"
        class="ctl-opt"
        :class="{ active: (preferredId || catalog.models[0]?.id) === m.id }"
        type="button"
        @click="pickModel(m.id)"
      >
        <span class="ctl-opt-name">{{ m.name }}<span class="ctl-opt-key">{{ m.model }}</span></span>
        <span class="ctl-opt-desc">{{ m.provider }}</span>
      </button>
    </div>
  </div>
</template>
