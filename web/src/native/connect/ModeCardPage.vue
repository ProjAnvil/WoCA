<script setup lang="ts">
// P0 · mode choice — the wizard's landing page: brand, saved connections
// (the promoted hero plus the quiet list), the local/remote mode cards and
// the trust foot. Navigation is the shell's page machine; this page only
// emits semantic intents upward.
import { useI18n } from 'vue-i18n'
import { HardDrive, Server, ShieldCheck, TriangleAlert } from 'lucide-vue-next'
import type { EmbeddedCloudStatus, ProfileSummary } from '../bridge'
import SavedProfileRow from './SavedProfileRow.vue'

defineProps<{
  authorizationRequired?: boolean
  error: string
  /** The signed-in profile promoted to the one-tap hero card, or null. */
  heroProfile: ProfileSummary | null
  listedProfiles: ProfileSummary[]
  pendingProfileId: number | null
  deletingProfileId: number | null
  confirmingDeleteId: number | null
  profileNote: string
  /** Entry ① (wails only): the embedded bridge's base URL. */
  embeddedUrl?: string
  cloud: EmbeddedCloudStatus | null
  deregisterNote: string
}>()

const emit = defineEmits<{
  'open-remote': []
  'use-embedded': []
  'open-sign-in': []
  'use-profile': [profile: ProfileSummary]
  'arm-delete': [profile: ProfileSummary]
  'cancel-delete': []
  'confirm-delete': [profile: ProfileSummary]
}>()

const { t } = useI18n()
</script>

<template>
  <div class="wiz-inner">
    <div class="gate-brand gate-rise" style="--d: 80ms">
      <div class="gate-logo" aria-hidden="true">
        <svg width="22" height="22" viewBox="0 0 24 24" fill="none">
          <path
            d="M4 7l2.4 10h2.2L11 9.6 13.4 17h2.2L18 7h-2.1l-1.6 7.2L12 7h-2L7.7 14.2 6.1 7H4z"
            fill="currentColor"
          />
        </svg>
      </div>
      <span class="gate-wordmark">WOCA</span>
      <span class="gate-brand-tag">CONNECT</span>
    </div>

    <p v-if="authorizationRequired" class="gate-notice gate-rise" style="--d: 100ms">
      <TriangleAlert :size="15" aria-hidden="true" />
      {{ t('native.authorizationRequired') }}
    </p>
    <p v-if="error" class="gate-alert gate-rise" style="--d: 100ms" role="alert">
      <TriangleAlert :size="14" aria-hidden="true" />
      {{ error }}
    </p>

    <!-- Saved connections: the active profile rises to a one-tap hero above
         the mode cards; the rest stay a quiet list that prefills the
         matching form. -->
    <div
      v-if="heroProfile || listedProfiles.length"
      data-testid="saved-profiles"
      class="gate-saved gate-rise"
      style="--d: 120ms"
    >
      <SavedProfileRow
        v-if="heroProfile"
        :profile="heroProfile"
        hero
        :pending-profile-id="pendingProfileId"
        :deleting-profile-id="deletingProfileId"
        :confirming-delete-id="confirmingDeleteId"
        @resume="emit('use-profile', heroProfile)"
        @arm-delete="emit('arm-delete', heroProfile)"
        @cancel-delete="emit('cancel-delete')"
        @confirm-delete="emit('confirm-delete', heroProfile)"
      />
      <p v-if="listedProfiles.length" class="gate-section-title">{{ t('native.profiles.title') }}</p>
      <ul v-if="listedProfiles.length" class="gate-profiles">
        <li v-for="p in listedProfiles" :key="p.id" class="gate-profile-row">
          <SavedProfileRow
            :profile="p"
            :pending-profile-id="pendingProfileId"
            :deleting-profile-id="deletingProfileId"
            :confirming-delete-id="confirmingDeleteId"
            @resume="emit('use-profile', p)"
            @arm-delete="emit('arm-delete', p)"
            @cancel-delete="emit('cancel-delete')"
            @confirm-delete="emit('confirm-delete', p)"
          />
        </li>
      </ul>
      <p v-if="profileNote" class="gate-profile-note" role="status">{{ profileNote }}</p>
    </div>

    <!-- Local mode: the embedded bridge — same mode-card anatomy as the
         remote card below. Enrolled swaps in the badge and the sign-in
         exit; enrollment itself lives on the remote page (it is a
         cloud-side relationship, not a local-mode action). -->
    <button
      v-if="embeddedUrl"
      type="button"
      data-testid="embedded-entry"
      class="gate-mode-card gate-rise"
      :class="{ enrolled: cloud?.enrolled }"
      style="--d: 160ms"
      @click="cloud?.enrolled ? emit('open-sign-in') : emit('use-embedded')"
    >
      <span class="gate-mode-icon"><HardDrive :size="19" aria-hidden="true" /></span>
      <span class="gate-mode-text">
        <span class="gate-mode-title-row">
          <span class="gate-mode-title">{{ t('native.embeddedTitle') }}</span>
          <span v-if="cloud?.enrolled" class="gate-mode-badge">{{ t('native.enroll.registeredBadge') }}</span>
        </span>
        <span class="gate-mode-hint">{{ cloud?.enrolled ? t('native.wizard.embeddedEnrolledHint') : t('native.embeddedHint') }}</span>
        <span v-if="cloud?.enrolled && cloud.bridge_id" class="gate-mode-sub">{{ cloud.bridge_id }}</span>
      </span>
      <span v-if="!cloud?.enrolled" data-testid="embedded-connect" class="gate-mode-cta">{{ t('native.embeddedUse') }} →</span>
      <span v-else data-testid="embedded-signin" class="gate-mode-cta">{{ t('native.enroll.login') }} →</span>
    </button>
    <p v-if="deregisterNote" class="gate-profile-note" role="status">{{ deregisterNote }}</p>

    <!-- Remote mode: the second axis choice. -->
    <button type="button" data-testid="remote-open" class="gate-mode-card gate-rise" style="--d: 200ms" @click="emit('open-remote')">
      <span class="gate-mode-icon"><Server :size="19" aria-hidden="true" /></span>
      <span class="gate-mode-text">
        <span class="gate-mode-title">{{ t('native.wizard.remoteTitle') }}</span>
        <span class="gate-mode-hint">{{ t('native.wizard.remoteHint') }}</span>
      </span>
      <span class="gate-mode-cta">{{ t('native.wizard.remoteCta') }}</span>
    </button>

    <p class="gate-foot gate-rise" style="--d: 240ms">
      <ShieldCheck aria-hidden="true" />
      {{ t('native.keyHint') }}
    </p>
  </div>
</template>

<style scoped>
/* Page-private structure only — the mode-card anatomy (including the
   enrolled badge row and bridge id) is shared front-door visual in
   styles/gate.css. */
.gate-section-title {
  margin: 0 0 10px;
  font-size: var(--text-2xs);
  font-weight: 600;
  letter-spacing: 0.08em;
  text-transform: uppercase;
  color: var(--gate-ink-faint);
  text-align: left;
}
.gate-saved {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 6px;
}
.gate-profiles {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.gate-profile-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.gate-profile-note {
  margin: 0;
  font-size: 12px;
  color: var(--gate-ink-muted);
  text-align: left;
}
</style>
