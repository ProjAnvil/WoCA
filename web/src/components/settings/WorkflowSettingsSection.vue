<script setup lang="ts">
import { Workflow } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'
import { useServerSettingsStore } from '../../stores/serverSettings'
import SectionSaveControl from './SectionSaveControl.vue'
import WInfoTip from '../ui/WInfoTip.vue'

// The dynamic-workflow plane's settings section. Effect classes differ per
// key and the copy says so: the queue limits apply live, while the
// capability toggle, the model gate, and the over-cap mode freeze at
// assembly (restart-class — the save toast carries restart_required).
const { t } = useI18n()
const settings = useServerSettingsStore()
const locked = () => settings.isManaged('workflows.enabled')

const OVER_CAP_MODES = ['reject', 'queue'] as const
</script>

<template>
  <!-- Dynamic workflows and concurrency -->
  <section class="setting-section">
    <div class="setting-section-title with-actions"><Workflow :size="13" style="vertical-align: -2px" /> {{ t('settings.workflow.title') }}<SectionSaveControl section="workflow" /></div>
    <p class="mem-intro">{{ t('settings.workflow.intro') }}</p>

    <div class="setting-row">
      <div><div class="row-label">{{ t('settings.workflow.enable') }}<WInfoTip :text="t('settings.workflow.enableHint')" /></div></div>
      <button
        class="switch"
        role="switch"
        :class="{ on: settings.workflowsEnabled }"
        :aria-label="t('settings.workflow.enable')"
        :aria-checked="settings.workflowsEnabled"
        @click="!locked() && (settings.workflowsEnabled = !settings.workflowsEnabled)"
      ></button>
    </div>

    <div class="setting-row">
      <div><div class="row-label">{{ t('settings.workflow.maxAgents') }}<WInfoTip :text="t('settings.workflow.maxAgentsHint')" /></div></div>
      <input v-model.number="settings.workflowsMaxAgents" :disabled="locked()" class="field" style="max-width: 100px" type="number" min="1" max="64" step="1" />
    </div>

    <div class="setting-row">
      <div><div class="row-label">{{ t('settings.workflow.queueDepth') }}<WInfoTip :text="t('settings.workflow.queueDepthHint')" /></div></div>
      <input v-model.number="settings.workflowsQueueDepth" :disabled="locked()" class="field" style="max-width: 100px" type="number" min="1" max="4096" step="1" />
    </div>

    <div class="setting-row">
      <div><div class="row-label">{{ t('settings.workflow.modelGate') }}<WInfoTip :text="t('settings.workflow.modelGateHint')" /></div></div>
      <input v-model.number="settings.modelsMaxConcurrent" :disabled="locked()" class="field" style="max-width: 100px" type="number" min="0" max="128" step="1" />
    </div>

    <div class="setting-row">
      <div><div class="row-label">{{ t('settings.workflow.overCap') }}<WInfoTip :text="t('settings.workflow.overCapHint')" /></div></div>
      <select v-model="settings.subagentsOverCap" :disabled="locked()" class="field" style="max-width: 140px">
        <option v-for="m in OVER_CAP_MODES" :key="m" :value="m">{{ t(`settings.workflow.overCapMode.${m}`) }}</option>
      </select>
    </div>
  </section>
</template>
