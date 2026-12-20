<script setup lang="ts">
import { Box } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'
import { useServerSettingsStore } from '../../stores/serverSettings'
import SectionSaveControl from './SectionSaveControl.vue'
import WInfoTip from '../ui/WInfoTip.vue'

const { t } = useI18n()
const settings = useServerSettingsStore()
// Same managed-overlay posture as the other personal domains: one key
// pins the section.
const locked = () => settings.isManaged('local-sandbox-enabled')
</script>

<template>
  <!-- Local VM sandbox (personal edition) -->
  <section class="setting-section">
    <div class="setting-section-title with-actions"><Box :size="13" style="vertical-align: -2px" /> {{ t('settings.sandbox.title') }}<SectionSaveControl section="sandbox" /></div>
    <p class="mem-intro">{{ t('settings.sandbox.intro') }}</p>

    <!-- Capability banner: an unsupported platform/CLI disables the switch
         (enabling without support fails runs closed server-side). -->
    <div v-if="!settings.localSandboxSupported" class="setting-row" style="flex-direction: column; align-items: stretch">
      <div class="row-label">{{ t('settings.sandbox.unsupported') }}</div>
      <div class="field" style="white-space: pre-wrap">{{ settings.localSandboxReason }}</div>
    </div>

    <div class="setting-row">
      <div>
        <div class="row-label">{{ t('settings.sandbox.enable') }}<WInfoTip :text="t('settings.sandbox.enableHint')" /></div>
        <div v-if="settings.localSandboxVersion" class="field-hint">{{ t('settings.sandbox.version', { version: settings.localSandboxVersion }) }}</div>
      </div>
      <button
        class="switch"
        role="switch"
        :class="{ on: settings.localSandboxEnabled }"
        :disabled="!settings.localSandboxSupported || locked()"
        :aria-label="t('settings.sandbox.enable')"
        :aria-checked="settings.localSandboxEnabled"
        @click="settings.localSandboxSupported && !locked() && (settings.localSandboxEnabled = !settings.localSandboxEnabled)"
      ></button>
    </div>

    <template v-if="settings.localSandboxEnabled">
      <div class="setting-row">
        <div>
          <div class="row-label">{{ t('settings.sandbox.image') }}<WInfoTip :text="t('settings.sandbox.imageHint')" /></div>
        </div>
        <input
          v-model="settings.localSandboxImage"
          :disabled="locked()"
          :title="locked() ? t('settings.managedTooltip') : undefined"
          class="field"
          style="max-width: 320px"
          type="text"
          :placeholder="t('settings.sandbox.imagePlaceholder')"
        />
      </div>
    </template>
  </section>
</template>
