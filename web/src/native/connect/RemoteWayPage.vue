<script setup lang="ts">
// P1 · remote way — private cloud or direct bridge. The machine-plane
// relationship (embedded-bridge enrollment / deregistration) lives here,
// on the remote side, with its two-step inline confirm.
import { useI18n } from 'vue-i18n'
import { CloudUpload, LoaderCircle, MonitorSmartphone } from 'lucide-vue-next'
import type { EmbeddedCloudStatus } from '../bridge'

defineProps<{
  /** Entry ① (wails only): the embedded bridge's base URL. */
  embeddedUrl?: string
  cloud: EmbeddedCloudStatus | null
  confirmingDeregister: boolean
  deregisterPending: boolean
}>()

const emit = defineEmits<{
  back: []
  'open-private': []
  'open-direct': []
  'open-enroll': []
  'arm-deregister': []
  'cancel-deregister': []
  'confirm-deregister': []
}>()

const { t } = useI18n()
</script>

<template>
  <div class="wiz-inner">
    <div class="gate-page-head gate-rise" style="--d: 0ms">
      <button type="button" class="gate-back-btn" :aria-label="t('native.wizard.back')" @click="emit('back')">
        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6" /></svg>
      </button>
      <span class="gate-page-title">{{ t('native.wizard.remoteTitle') }}</span>
    </div>
    <p class="gate-sub gate-rise" style="--d: 40ms">{{ t('native.wizard.chooseSubtitle') }}</p>

    <button type="button" data-testid="tab-private" class="gate-mode-card gate-rise" style="--d: 80ms" @click="emit('open-private')">
      <span class="gate-mode-icon"><CloudUpload :size="19" aria-hidden="true" /></span>
      <span class="gate-mode-text">
        <span class="gate-mode-title">{{ t('native.tabPrivate') }}</span>
        <span class="gate-mode-hint">{{ t('native.wizard.privateHint') }}</span>
      </span>
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="gate-mode-chev"><path d="m9 18 6-6-6-6" /></svg>
    </button>

    <button type="button" data-testid="tab-direct" class="gate-mode-card gate-rise" style="--d: 120ms" @click="emit('open-direct')">
      <span class="gate-mode-icon"><MonitorSmartphone :size="19" aria-hidden="true" /></span>
      <span class="gate-mode-text">
        <span class="gate-mode-title">{{ t('native.tabDirect') }}</span>
        <span class="gate-mode-hint">{{ t('native.wizard.directHint') }}</span>
      </span>
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" class="gate-mode-chev"><path d="m9 18 6-6-6-6" /></svg>
    </button>

    <!-- The machine-plane relationship lives here, on the remote side:
         register this machine's bridge to a private cloud — or, once
         enrolled, break that relationship. Two-step confirm inline (the
         gate page has no app dialog store). -->
    <div v-if="embeddedUrl && !cloud?.enrolled" class="gate-card-links gate-rise" style="--d: 160ms">
      <button type="button" data-testid="embedded-enroll-open" class="gate-quiet-link" @click="emit('open-enroll')">
        <CloudUpload :size="13" aria-hidden="true" />
        {{ t('native.enroll.open') }}
      </button>
    </div>
    <div v-if="embeddedUrl && cloud?.enrolled" class="gate-card-links gate-rise" style="--d: 160ms">
      <button type="button" data-testid="embedded-deregister-arm" class="gate-quiet-link gate-quiet-link--danger" @click="emit('arm-deregister')">
        {{ t('native.enroll.deregister') }}
      </button>
    </div>
    <div v-if="cloud?.enrolled && confirmingDeregister" data-testid="embedded-deregister-confirm" class="gate-profile-confirm gate-rise" style="--d: 180ms">
      <span class="gate-profile-confirm-text">{{ t('native.enroll.deregisterBody') }}</span>
      <span class="gate-profile-confirm-actions">
        <button type="button" class="gate-ghost gate-ghost--sm" @click="emit('cancel-deregister')">
          {{ t('common.cancel') }}
        </button>
        <button
          type="button"
          class="gate-profile-confirm-delete"
          data-testid="embedded-deregister-confirm-btn"
          :disabled="deregisterPending"
          @click="emit('confirm-deregister')"
        >
          <LoaderCircle v-if="deregisterPending" class="gate-spinner" :size="13" aria-hidden="true" />
          {{ t('native.enroll.deregisterConfirm') }}
        </button>
      </span>
    </div>
  </div>
</template>

<style scoped>
/* Page-private structure only — the mode-card anatomy, the page head and
   the inline deregister confirmation are shared front-door visuals in
   styles/gate.css. */
.gate-card-links {
  display: flex;
  gap: 14px;
  padding: 0 4px;
  margin: 2px 0 10px;
}
.gate-quiet-link {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  border: none;
  background: none;
  color: var(--gate-ink-muted);
  cursor: pointer;
  font: inherit;
  font-size: 12px;
  padding: 0;
  transition: color var(--dur-fast) var(--ease-out);
}
.gate-quiet-link:hover {
  color: var(--gate-ink-text-2);
}
.gate-quiet-link--danger:hover {
  color: var(--gate-ink-danger);
}
</style>
