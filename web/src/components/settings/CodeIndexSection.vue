<script setup lang="ts">
import { FileCode2 } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'
import { useServerSettingsStore } from '../../stores/serverSettings'
import SectionSaveControl from './SectionSaveControl.vue'
import WInfoTip from '../ui/WInfoTip.vue'

const { t } = useI18n()
const settings = useServerSettingsStore()
// The whole domain can ride the managed overlay on enterprise bridges:
// one key pins the section (same posture as the memory domain).
const locked = () => settings.isManaged('scv-idle-index')

function stateLabel(state: string): string {
  return t(`settings.codeIndex.state.${state}`)
}

function fmtTime(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString()
}
</script>

<template>
  <!-- Idle SCV code indexing -->
  <section class="setting-section">
    <div class="setting-section-title with-actions"><FileCode2 :size="13" style="vertical-align: -2px" /> {{ t('settings.codeIndex.title') }}<SectionSaveControl section="codeindex" /></div>
    <p class="mem-intro">{{ t('settings.codeIndex.intro') }}</p>

    <div class="setting-row">
      <div>
<div class="row-label">{{ t('settings.codeIndex.enable') }}<WInfoTip :text="t('settings.codeIndex.enableHint')" /></div>
      </div>
      <button
        class="switch"
        role="switch"
        :class="{ on: settings.scvIdleIndex }"
        :aria-label="t('settings.codeIndex.enable')"
        :aria-checked="settings.scvIdleIndex"
        @click="!locked() && (settings.scvIdleIndex = !settings.scvIdleIndex)"
      ></button>
    </div>

    <template v-if="settings.scvIdleIndex">
      <div class="setting-row">
        <div>
<div class="row-label">{{ t('settings.codeIndex.delay') }}<WInfoTip :text="t('settings.codeIndex.delayHint')" /></div>
        </div>
        <input
          v-model.number="settings.scvIdleDelay"
          :disabled="locked()"
          :title="locked() ? t('settings.managedTooltip') : undefined"
          class="field"
          style="max-width: 100px"
          type="number"
          min="1"
          max="240"
          step="1"
        />
      </div>

      <div class="setting-row">
        <div>
<div class="row-label">{{ t('settings.codeIndex.bin') }}<WInfoTip :text="t('settings.codeIndex.binHint')" /></div>
        </div>
        <input
          v-model="settings.scvBin"
          :disabled="locked()"
          :title="locked() ? t('settings.managedTooltip') : undefined"
          class="field"
          style="max-width: 320px"
          type="text"
          placeholder="/opt/scv/bin/scv"
        />
      </div>

      <div class="setting-row">
        <div>
<div class="row-label">{{ t('settings.codeIndex.home') }}<WInfoTip :text="t('settings.codeIndex.homeHint')" /></div>
        </div>
        <input
          v-model="settings.scvHome"
          :disabled="locked()"
          :title="locked() ? t('settings.managedTooltip') : undefined"
          class="field"
          style="max-width: 320px"
          type="text"
          placeholder="~/.woca/scv"
        />
      </div>

      <!-- Read-only per-workspace status: the driver's last run summary. -->
      <div v-if="settings.scvIndexRuns.length" class="setting-row" style="flex-direction: column; align-items: stretch">
        <div class="row-label">{{ t('settings.codeIndex.status') }}</div>
        <div
          v-for="run in settings.scvIndexRuns"
          :key="run.workspace"
          class="field"
          style="display: flex; gap: 10px; align-items: baseline; justify-content: space-between"
        >
          <span style="overflow: hidden; text-overflow: ellipsis" :title="run.workspace">{{ run.workspace }}</span>
          <span style="white-space: nowrap">
            {{ stateLabel(run.state) }}
            <template v-if="run.state === 'done'"> · {{ run.docs }} docs → {{ run.stored }}</template>
            <template v-else-if="run.state === 'failed'"> · {{ run.error }}</template>
            <span v-if="fmtTime(run.finished_at)"> · {{ fmtTime(run.finished_at) }}</span>
          </span>
        </div>
      </div>
    </template>
  </section>
</template>
