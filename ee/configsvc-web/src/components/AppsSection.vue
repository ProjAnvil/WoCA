<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { injectCfg } from '../inject'
const { t } = useI18n()
const { s, d, setDraft, save, saving } = injectCfg()

// The switch pins both values (unlike the code-index pin-on): turning the
// capability off is the point of the key, and the pack's pinned-bool
// channel carries the managed false.
function setEnabled(on: boolean) {
  setDraft('apps_enabled', on ? 'true' : 'false')
}
const enabled = () =>
  d('apps_enabled') !== undefined ? d('apps_enabled') === 'true' : Boolean(s?.apps_enabled)

// The wire carries bytes; the field speaks KiB (the operator's unit).
const maxKib = () => {
  const raw = d('apps_max_bytes') !== undefined ? d('apps_max_bytes') : String(s?.apps_max_bytes ?? 262144)
  const n = Number(raw)
  return Number.isFinite(n) && n > 0 ? Math.round(n / 1024) : 256
}
function setMaxKib(v: string) {
  const n = Number(v)
  if (Number.isFinite(n) && n >= 64 && n <= 2048) setDraft('apps_max_bytes', String(n * 1024))
}
</script>

<template>
  <section class="card">
    <div class="sec-title">{{ t('apps.title') }}</div>
    <p class="hint">{{ t('apps.intro') }}</p>
    <div class="row">
      <label>{{ t('apps.enable') }}</label>
      <button
        class="switch"
        role="switch"
        type="button"
        :class="{ on: enabled() }"
        :aria-checked="enabled()"
        @click="setEnabled(!enabled())"
      ></button>
    </div>
    <p class="hint">{{ t('apps.enableHint') }}</p>
    <template v-if="enabled()">
      <div class="row">
        <label>{{ t('apps.maxKib') }}</label>
        <input
          class="field"
          style="max-width: 100px"
          type="number"
          min="64"
          max="2048"
          :value="maxKib()"
          @change="setMaxKib(($event.target as HTMLInputElement).value)"
        />
      </div>
      <p class="hint">{{ t('apps.maxKibHint') }}</p>
    </template>
    <div class="row">
      <span></span>
      <button class="primary" :disabled="saving" @click="save()">{{ t('common.save') }}</button>
    </div>
  </section>
</template>
