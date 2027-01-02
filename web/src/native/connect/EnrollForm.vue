<script setup lang="ts">
// P4 · enrollment (machine plane) — the three-field registration: edge URL
// + one-time enrollment token + API key. The field values and the classed
// error handling stay in the ConnectView shell; this is the form surface.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { CloudUpload, Globe, KeyRound, LoaderCircle, TriangleAlert } from 'lucide-vue-next'

const props = defineProps<{
  url: string
  token: string
  apiKey: string
  validation: string
  error: string
  pending: boolean
}>()

const emit = defineEmits<{
  'update:url': [value: string]
  'update:token': [value: string]
  'update:apiKey': [value: string]
  submit: []
  back: []
}>()

const { t } = useI18n()

const urlField = computed({
  get: () => props.url,
  set: (value: string) => emit('update:url', value),
})
const tokenField = computed({
  get: () => props.token,
  set: (value: string) => emit('update:token', value),
})
const apiKeyField = computed({
  get: () => props.apiKey,
  set: (value: string) => emit('update:apiKey', value),
})
</script>

<template>
  <div data-testid="enroll-step" class="wiz-inner">
    <div class="gate-page-head gate-rise" style="--d: 0ms">
      <button type="button" class="gate-back-btn" :aria-label="t('native.wizard.back')" @click="emit('back')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6" /></svg>
      </button>
      <span class="gate-page-title">{{ t('native.enroll.title') }}</span>
    </div>
    <p class="gate-sub gate-rise" style="--d: 40ms">{{ t('native.enroll.subtitle') }}</p>
    <form class="gate-rise" style="--d: 80ms" @submit.prevent="emit('submit')">
      <label>
        {{ t('native.enroll.edgeUrl') }}
        <span class="gate-field">
          <Globe :size="16" aria-hidden="true" />
          <input
            v-model="urlField"
            data-testid="enroll-url"
            type="url"
            autocomplete="url"
            :placeholder="t('native.enroll.edgePlaceholder')"
            spellcheck="false"
          />
        </span>
      </label>
      <label>
        {{ t('native.enroll.tokenLabel') }}
        <span class="gate-field">
          <CloudUpload :size="16" aria-hidden="true" />
          <input
            v-model="tokenField"
            data-testid="enroll-token"
            type="password"
            autocomplete="off"
            :placeholder="t('native.enroll.tokenPlaceholder')"
          />
        </span>
      </label>
      <p class="gate-hint">{{ t('native.enroll.tokenHint') }}</p>
      <label>
        {{ t('native.apiKeyLabel') }}
        <span class="gate-field">
          <KeyRound :size="16" aria-hidden="true" />
          <input
            v-model="apiKeyField"
            data-testid="enroll-key"
            type="password"
            autocomplete="current-password"
            :placeholder="t('native.apiKeyPlaceholder')"
          />
        </span>
      </label>
      <p v-if="validation" data-testid="enroll-validation" class="gate-alert" role="alert">
        <TriangleAlert :size="14" aria-hidden="true" />
        {{ validation }}
      </p>
      <p v-if="error" data-testid="enroll-error" class="gate-alert" role="alert">
        <TriangleAlert :size="14" aria-hidden="true" />
        {{ error }}
      </p>
      <button type="submit" class="gate-submit" data-testid="enroll-submit" :disabled="pending">
        <LoaderCircle v-if="pending" class="gate-spinner" :size="15" aria-hidden="true" />
        {{ pending ? t('native.enroll.working') : t('native.enroll.submit') }}
      </button>
    </form>
  </div>
</template>

<style scoped>
/* Page-private structure only — the page head and the form primitives are
   shared front-door visuals in styles/gate.css. */
.gate-hint {
  margin: -6px 0 0;
  font-size: var(--text-2xs);
  color: var(--gate-ink-muted);
}
</style>
