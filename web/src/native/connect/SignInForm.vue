<script setup lang="ts">
// P5 · local sign-in (user plane) — a single key for an enrolled embedded
// bridge. Reached from the landing page's enrolled card or routed here by
// a rejected enrollment key (the machine stays enrolled).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { KeyRound, LoaderCircle, TriangleAlert } from 'lucide-vue-next'

const props = defineProps<{
  apiKey: string
  /** The enrolled edge, shown in the hint (empty when unknown). */
  edgeUrl: string
  error: string
  pending: boolean
}>()

const emit = defineEmits<{
  'update:apiKey': [value: string]
  submit: []
  back: []
}>()

const { t } = useI18n()

const apiKeyField = computed({
  get: () => props.apiKey,
  set: (value: string) => emit('update:apiKey', value),
})
</script>

<template>
  <div data-testid="enroll-login-step" class="wiz-inner">
    <div class="gate-page-head gate-rise" style="--d: 0ms">
      <button type="button" class="gate-back-btn" :aria-label="t('native.wizard.back')" @click="emit('back')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6" /></svg>
      </button>
      <span class="gate-page-title">{{ t('native.enroll.loginTitle') }}</span>
    </div>
    <p class="gate-sub gate-rise" style="--d: 40ms">
      {{ t('native.enroll.loginHint', { url: edgeUrl }) }}
    </p>
    <form class="gate-rise" style="--d: 80ms" @submit.prevent="emit('submit')">
      <label>
        {{ t('native.apiKeyLabel') }}
        <span class="gate-field">
          <KeyRound :size="16" aria-hidden="true" />
          <input
            v-model="apiKeyField"
            data-testid="enroll-login-key"
            type="password"
            autocomplete="current-password"
            :placeholder="t('native.apiKeyPlaceholder')"
          />
        </span>
      </label>
      <p v-if="error" data-testid="enroll-login-error" class="gate-alert" role="alert">
        <TriangleAlert :size="14" aria-hidden="true" />
        {{ error }}
      </p>
      <button type="submit" class="gate-submit" data-testid="enroll-login-submit" :disabled="pending">
        <LoaderCircle v-if="pending" class="gate-spinner" :size="15" aria-hidden="true" />
        {{ pending ? t('native.connecting') : t('native.enroll.login') }}
      </button>
    </form>
    <p class="gate-foot-note gate-rise" style="--d: 120ms">{{ t('native.enroll.manageHint') }}</p>
  </div>
</template>

<style scoped>
/* Page-private structure only — the page head and the form primitives are
   shared front-door visuals in styles/gate.css. */
.gate-foot-note {
  margin: 8px 0 0;
  text-align: center;
  font-size: var(--text-2xs);
  color: var(--gate-ink-muted);
}
</style>
