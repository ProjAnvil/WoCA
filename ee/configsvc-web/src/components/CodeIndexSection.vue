<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { injectCfg } from '../inject'
const { t } = useI18n()
const { s, d, setDraft, save, saving } = injectCfg()

function setEnabled(on: boolean) {
  setDraft('scv_idle_index', on ? 'true' : 'false')
}
const enabled = () => (d('scv_idle_index') !== undefined ? d('scv_idle_index') === 'true' : Boolean(s?.scv_idle_index))
</script>

<template>
  <section class="card">
    <div class="sec-title">{{ t('codeindex.title') }}</div>
    <p class="hint">{{ t('codeindex.intro') }}</p>
    <div class="row">
      <label>{{ t('codeindex.enabled') }}</label>
      <button
        class="switch"
        role="switch"
        type="button"
        :class="{ on: enabled() }"
        :aria-checked="enabled()"
        @click="setEnabled(!enabled())"
      ></button>
    </div>
    <template v-if="enabled()">
      <div class="row">
        <label>{{ t('codeindex.delay') }}</label>
        <input
          class="field"
          style="max-width: 100px"
          type="number"
          min="1"
          max="240"
          :value="s?.scv_idle_delay || 15"
          @change="setDraft('scv_idle_delay', ($event.target as HTMLInputElement).value)"
        />
      </div>
      <div class="row">
        <label>{{ t('codeindex.bin') }}</label>
        <input
          class="field"
          :placeholder="t('codeindex.binPlaceholder')"
          :value="s?.scv_bin"
          @input="setDraft('scv_bin', ($event.target as HTMLInputElement).value)"
        />
      </div>
      <div class="row">
        <label>{{ t('codeindex.home') }}</label>
        <input
          class="field"
          :placeholder="t('codeindex.homePlaceholder')"
          :value="s?.scv_home"
          @input="setDraft('scv_home', ($event.target as HTMLInputElement).value)"
        />
      </div>
    </template>
    <div class="row">
      <span></span>
      <button class="primary" :disabled="saving" @click="save()">{{ t('common.save') }}</button>
    </div>
  </section>
</template>
