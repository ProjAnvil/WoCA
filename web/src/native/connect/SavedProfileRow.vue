<script setup lang="ts">
// One row of the saved-connections list (the login history). The hero is
// the same row promoted: a signed-in profile rises to the one-tap resume
// card above the mode cards; every other state stays a quiet list row that
// prefills the matching form page. The hero/list difference is props, not
// a second template — the card body and the inline delete confirmation
// exist once.
import { useI18n } from 'vue-i18n'
import { LoaderCircle, Trash2 } from 'lucide-vue-next'
import type { ProfileSummary } from '../bridge'
import { profileLabel } from './profile'

defineProps<{
  profile: ProfileSummary
  /** Promoted shape: the active profile with its one-tap resume call. */
  hero?: boolean
  /** The profile operation currently in flight (any row), or null. */
  pendingProfileId: number | null
  deletingProfileId: number | null
  /** The row whose inline delete confirmation is open, or null. */
  confirmingDeleteId: number | null
}>()

const emit = defineEmits<{
  resume: []
  'arm-delete': []
  'cancel-delete': []
  'confirm-delete': []
}>()

const { t } = useI18n()

function profileBadgeKey(p: ProfileSummary): string {
  if (p.session_state === 'active') return 'native.profiles.signedIn'
  if (p.session_state === 'expired') return 'native.profiles.expired'
  return 'native.profiles.signedOut'
}
</script>

<template>
  <div class="gate-profile">
    <button
      type="button"
      class="gate-profile-main"
      :class="{ 'gate-hero': hero }"
      :disabled="pendingProfileId !== null || deletingProfileId !== null"
      @click="emit('resume')"
    >
      <LoaderCircle
        v-if="pendingProfileId === profile.id"
        class="gate-spinner"
        :size="hero ? 16 : 15"
        aria-hidden="true"
      />
      <span
        v-else
        class="gate-profile-dot"
        :class="hero ? 'active' : profile.session_state"
        aria-hidden="true"
      />
      <span class="gate-profile-text">
        <span class="gate-profile-url">
          {{ profileLabel(profile) }}
          <em v-if="hero" class="gate-profile-tag">{{ t('native.profiles.lastUsed') }}</em>
        </span>
        <span class="gate-profile-meta">
          {{ profile.server_url }}<template v-if="profile.bridge_id"> · {{ profile.bridge_id }}</template>
        </span>
      </span>
      <span v-if="hero" class="gate-profile-badge active">{{ t('native.profiles.signedIn') }}</span>
      <span v-else class="gate-profile-badge" :class="profile.session_state">{{ t(profileBadgeKey(profile)) }}</span>
      <span v-if="hero" class="gate-hero-cta">{{ t('native.profiles.resume') }}</span>
      <span v-else class="gate-profile-cta">{{ t('native.profiles.reconnect') }}</span>
    </button>
    <button
      type="button"
      class="gate-profile-delete"
      :aria-label="t('native.profiles.deleteTitle')"
      :disabled="deletingProfileId !== null || pendingProfileId !== null"
      @click="emit('arm-delete')"
    >
      <Trash2 :size="14" aria-hidden="true" />
    </button>
  </div>
  <div v-if="confirmingDeleteId === profile.id" data-testid="profile-delete-confirm" class="gate-profile-confirm">
    <span class="gate-profile-confirm-text">
      {{ t('native.profiles.deleteBody', { label: profileLabel(profile) }) }}
    </span>
    <span class="gate-profile-confirm-actions">
      <button type="button" class="gate-ghost gate-ghost--sm" @click="emit('cancel-delete')">
        {{ t('common.cancel') }}
      </button>
      <button
        type="button"
        class="gate-profile-confirm-delete"
        :disabled="deletingProfileId !== null"
        @click="emit('confirm-delete')"
      >
        <LoaderCircle v-if="deletingProfileId === profile.id" class="gate-spinner" :size="13" aria-hidden="true" />
        {{ t('native.profiles.deleteConfirm') }}
      </button>
    </span>
  </div>
</template>

<style scoped>
.gate-profile {
  display: flex;
  align-items: stretch;
  gap: 6px;
}
.gate-profile-main {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
  border: 1px solid var(--gate-ink-border);
  border-radius: 10px;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font: inherit;
  text-align: left;
  transition: border-color var(--dur-fast) var(--ease-out);
}
.gate-profile-main:hover:not(:disabled) {
  border-color: var(--gate-ink-focus-border);
}
.gate-profile-main:disabled {
  opacity: 0.6;
  cursor: default;
}
.gate-hero {
  padding: 14px 16px;
  border-color: var(--gate-ink-border-strong);
  background: color-mix(in srgb, var(--gate-ink-text) 5%, transparent);
}
.gate-hero:hover:not(:disabled) {
  background: color-mix(in srgb, var(--gate-ink-text) 8%, transparent);
}
.gate-hero-cta {
  flex: none;
  font-size: 13px;
  font-weight: 600;
  color: var(--gate-ink-text);
}
.gate-profile-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--gate-ink-muted);
  flex: none;
}
.gate-profile-dot.active {
  background: var(--gate-ink-ok);
}
.gate-profile-text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.gate-profile-url {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
}
.gate-hero .gate-profile-url {
  font-size: 14.5px;
}
.gate-profile-tag {
  font-size: var(--text-2xs);
  font-weight: 400;
  font-style: normal;
  color: var(--gate-ink-muted);
  border: 1px solid var(--gate-ink-border);
  border-radius: var(--radius-full);
  padding: 0 6px;
}
.gate-profile-meta {
  font-size: var(--text-2xs);
  color: var(--gate-ink-muted);
  font-family: ui-monospace, monospace;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.gate-profile-badge {
  flex: none;
  font-size: var(--text-2xs);
  color: var(--gate-ink-muted);
  border: 1px solid var(--gate-ink-border);
  border-radius: var(--radius-full);
  padding: 1px 8px;
}
.gate-profile-badge.active {
  border-color: transparent;
  background: var(--gate-ink-accent);
  color: var(--gate-ink-on-accent);
}
.gate-profile-cta {
  flex: none;
  font-size: var(--text-xs);
  color: var(--gate-ink-text-2);
}
.gate-profile-delete {
  flex: none;
  width: 40px;
  display: flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--gate-ink-border);
  border-radius: 10px;
  background: transparent;
  color: var(--gate-ink-muted);
  cursor: pointer;
  transition: color var(--dur-fast) var(--ease-out), border-color var(--dur-fast) var(--ease-out);
}
.gate-profile-delete:hover:not(:disabled) {
  color: var(--gate-ink-danger);
  border-color: color-mix(in srgb, var(--gate-ink-danger) 45%, transparent);
}
.gate-profile-delete:disabled {
  opacity: 0.6;
  cursor: default;
}
/* The inline delete confirmation and the small ghost button are shared
   front-door visuals — they live in styles/gate.css with the deregister
   confirmation that uses the same anatomy. */
</style>
