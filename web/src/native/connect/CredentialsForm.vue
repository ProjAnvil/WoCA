<script setup lang="ts">
// P2A / P2B · credential forms — one form for both flavors: the private
// cloud (p2a) and the direct bridge (p2b) ask the same URL + key pair;
// only the labels and placeholders swap. The fields are owned by the
// ConnectView shell (a saved profile can prefill them, and the API key
// must survive the bridge-selection step), so they flow through v-model.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Globe, KeyRound, LoaderCircle, TriangleAlert } from 'lucide-vue-next'

const props = defineProps<{
  flavor: 'private' | 'direct'
  serverUrl: string
  apiKey: string
  validation: string
  error: string
  pending: boolean
}>()

const emit = defineEmits<{
  'update:serverUrl': [value: string]
  'update:apiKey': [value: string]
  submit: []
  back: []
}>()

const { t } = useI18n()

const urlLabel = computed(() =>
  props.flavor === 'direct' ? t('native.urlLabelDirect') : t('native.urlLabelPrivate'),
)
const urlPlaceholder = computed(() =>
  props.flavor === 'direct' ? t('native.urlPlaceholderDirect') : t('native.urlPlaceholderPrivate'),
)

const serverUrlField = computed({
  get: () => props.serverUrl,
  set: (value: string) => emit('update:serverUrl', value),
})
const apiKeyField = computed({
  get: () => props.apiKey,
  set: (value: string) => emit('update:apiKey', value),
})

const apiKeyInput = ref<HTMLInputElement | null>(null)
// After a saved profile prefills this form the shell focuses the key.
function focusApiKey() {
  apiKeyInput.value?.focus()
}
defineExpose({ focusApiKey })
</script>

<template>
  <form class="wiz-inner" @submit.prevent="emit('submit')">
    <div class="gate-page-head gate-rise" style="--d: 0ms">
      <button type="button" class="gate-back-btn" :aria-label="t('native.wizard.back')" @click="emit('back')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6" /></svg>
      </button>
      <span class="gate-page-title">
        {{ flavor === 'direct' ? t('native.wizard.formDirectTitle') : t('native.wizard.formPrivateTitle') }}
      </span>
    </div>
    <p class="gate-sub gate-rise" style="--d: 40ms">
      {{ flavor === 'direct' ? t('native.wizard.formDirectSubtitle') : t('native.wizard.formPrivateSubtitle') }}
    </p>
    <div class="gate-rise" style="--d: 80ms">
      <label>
        {{ urlLabel }}
        <span class="gate-field">
          <Globe :size="16" aria-hidden="true" />
          <input
            v-model="serverUrlField"
            data-testid="url-input"
            type="url"
            autocomplete="url"
            :placeholder="urlPlaceholder"
            spellcheck="false"
          />
        </span>
      </label>
      <label>
        {{ t('native.apiKeyLabel') }}
        <span class="gate-field">
          <KeyRound :size="16" aria-hidden="true" />
          <input
            ref="apiKeyInput"
            v-model="apiKeyField"
            data-testid="api-key-input"
            type="password"
            autocomplete="off"
            :placeholder="t('native.apiKeyPlaceholder')"
          />
        </span>
      </label>
      <p v-if="validation" data-testid="connection-validation" class="gate-alert" role="alert">
        <TriangleAlert :size="14" aria-hidden="true" />
        {{ validation }}
      </p>
      <p v-if="error" class="gate-alert" role="alert">
        <TriangleAlert :size="14" aria-hidden="true" />
        {{ error }}
      </p>
      <button type="submit" class="gate-submit" :disabled="pending">
        <LoaderCircle v-if="pending" class="gate-spinner" :size="15" aria-hidden="true" />
        {{ pending ? t('native.connecting') : t('native.connect') }}
      </button>
    </div>
  </form>
</template>
<!-- No scoped styles: the page head and the form primitives (gate-field,
     gate-alert, gate-submit) are shared front-door visuals in
     styles/gate.css. -->
