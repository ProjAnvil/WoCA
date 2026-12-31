<script setup lang="ts">
import { MessageSquareText } from 'lucide-vue-next'
import { useI18n } from 'vue-i18n'
import { useServerSettingsStore } from '../../stores/serverSettings'
import SectionSaveControl from './SectionSaveControl.vue'

const { t, te } = useI18n()
const settings = useServerSettingsStore()

// Same managed-overlay posture as the other single-key domains: one key
// pins the section (the org's style rides the config plane).
const locked = () => settings.isManaged('output-style')
</script>

<template>
  <!-- Output style: the assistant's answer-presentation preset -->
  <section class="setting-section">
    <div class="setting-section-title with-actions"><MessageSquareText :size="13" style="vertical-align: -2px" /> {{ t('settings.outputStyle.title') }}<SectionSaveControl section="outputstyle" /></div>
    <p class="mem-intro">{{ t('settings.outputStyle.intro') }}</p>

    <div class="setting-row" style="flex-direction: column; align-items: stretch; gap: 8px">
      <label v-for="s in settings.outputStyles" :key="s" style="display: flex; align-items: baseline; gap: 8px">
        <input
          v-model="settings.outputStyle"
          type="radio"
          name="output-style"
          :value="s"
          :disabled="locked()"
          :title="locked() ? t('settings.managedTooltip') : undefined"
        />
        <!-- te() falls back to the key when a locale lacks it; a style added
             engine-side without locale entries then shows its raw name
             instead of an i18n key. -->
        <span class="row-label">{{ te(`settings.outputStyle.style.${s}`) ? t(`settings.outputStyle.style.${s}`) : s }}</span>
        <span class="field-hint">{{ te(`settings.outputStyle.styleHint.${s}`) ? t(`settings.outputStyle.styleHint.${s}`) : '' }}</span>
      </label>
    </div>
  </section>
</template>
