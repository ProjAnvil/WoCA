<script setup lang="ts">
import { toErrorMessage } from '../../lib/errors'
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import WButton from '../ui/WButton.vue'
import { CloudUpload, KeyRound, Loader2, Unplug } from 'lucide-vue-next'
import {
  getCloudAccess,
  resetCloudAccess,
  updateCloudAccess,
  type CloudAccessStatus,
} from '../../api/client'
import { useConfirmStore } from '../../stores/confirm'

// The bridge's cloud-access section (product design §6.5): bridge-local
// infrastructure configuration — the edge URL, the one-time enrollment
// token, and the registration state. Deliberately editable where the
// managed domains are read-only: this layer belongs to the bridge, not
// the config plane (§3.3's two-layer separation).
const { t } = useI18n()
const confirmDialog = useConfirmStore()

const st = ref<CloudAccessStatus | null>(null)
const url = ref('')
const token = ref('')
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const note = ref('')
const resetting = ref(false)

async function reload() {
  loading.value = true
  error.value = ''
  try {
    st.value = await getCloudAccess()
    url.value = st.value.url
    if (st.value.url_source === 'env') note.value = t('settings.cloud.envPinned')
  } catch (e) {
    error.value = toErrorMessage(e)
  } finally {
    loading.value = false
  }
}

onMounted(reload)

async function save() {
  if (saving.value) return
  saving.value = true
  error.value = ''
  note.value = ''
  try {
    st.value = await updateCloudAccess(url.value.trim(), token.value.trim())
    url.value = st.value.url
    token.value = ''
    note.value = t('settings.cloud.saved')
  } catch (e) {
    error.value = toErrorMessage(e)
  } finally {
    saving.value = false
  }
}

// Deregister: wipe the local machine identity. Server-side revocation
// stays the administrator's action (console), this only clears this
// bridge.
async function deregister() {
  if (resetting.value) return
  const ok = await confirmDialog.ask({
    title: t('settings.cloud.resetTitle'),
    body: t('settings.cloud.resetConfirm'),
    confirmLabel: t('settings.cloud.resetAction'),
    cancelLabel: t('common.cancel'),
    tone: 'danger',
  })
  if (!ok) return
  resetting.value = true
  error.value = ''
  try {
    st.value = await resetCloudAccess()
    url.value = ''
    token.value = ''
    note.value = t('settings.cloud.resetDone')
  } catch (e) {
    error.value = toErrorMessage(e)
  } finally {
    resetting.value = false
  }
}
</script>

<template>
  <section class="cloud-section">
    <div v-if="loading" class="cloud-loading"><Loader2 class="spin" :size="15" /></div>
    <template v-else-if="st">
      <div class="cloud-grid">
        <label>
          {{ t('settings.cloud.edgeUrl') }}
          <input
            v-model="url"
            data-testid="cloud-url"
            type="url"
            :placeholder="t('settings.cloud.edgeUrlPlaceholder')"
            :disabled="st.url_source === 'env'"
            spellcheck="false"
          />
        </label>
        <label>
          {{ t('settings.cloud.enrollToken') }}
          <input
            v-model="token"
            data-testid="cloud-token"
            type="password"
            autocomplete="off"
            :placeholder="st.token_set ? t('settings.cloud.tokenConsumed') : t('settings.cloud.tokenPlaceholder')"
          />
        </label>
      </div>
      <p v-if="st.url_source === 'env'" class="cloud-hint">{{ t('settings.cloud.envPinned') }}</p>
      <p v-else class="cloud-hint">{{ t('settings.cloud.urlHint') }}</p>
      <p v-if="st.token_set && st.token_source === 'env'" class="cloud-hint">
        {{ t('settings.cloud.tokenEnvPinned') }}
      </p>

      <div class="cloud-actions">
        <WButton
          variant="primary"
          data-testid="cloud-save"
          :loading="saving"
          @click="save"
        >
          {{ t('settings.cloud.save') }}
        </WButton>
        <WButton
          v-if="st.enrolled"
          variant="secondary"
          class="danger-outline"
          :icon="Unplug"
          data-testid="cloud-reset"
          :disabled="resetting"
          @click="deregister"
        >
          {{ t('settings.cloud.reset') }}
        </WButton>
      </div>

      <dl class="cloud-state">
        <dt>{{ t('settings.cloud.state') }}</dt>
        <dd>
          <span class="lamp" :class="{ ok: st.enrolled && !st.stale, warn: st.enrolled && st.stale }" />
          {{
            !st.enrolled
              ? t('settings.cloud.stateUnregistered')
              : st.stale
                ? t('settings.cloud.stateStale')
                : t('settings.cloud.stateRegistered')
          }}
        </dd>
        <template v-if="st.enrolled">
          <dt>{{ t('settings.cloud.bridgeId') }}</dt>
          <dd>{{ st.bridge_id }}</dd>
          <dt>{{ t('settings.cloud.configVersion') }}</dt>
          <dd>{{ st.last_version || '—' }}</dd>
          <dt>{{ t('settings.cloud.lastSync') }}</dt>
          <dd>{{ st.last_pull || '—' }}</dd>
          <dt>{{ t('settings.cloud.spki') }}</dt>
          <dd>
            {{
              st.spki_pin
                ? `${st.spki_pin.slice(0, 16)}…`
                : t('common.no')
            }}
          </dd>
          <dt>{{ t('settings.cloud.tunnel') }}</dt>
          <dd>
            {{
              st.tunnel.serving
                ? t('settings.cloud.tunnelServing', { n: st.tunnel.served })
                : t('settings.cloud.tunnelOff')
            }}
          </dd>
        </template>
      </dl>
    </template>
    <p v-if="error" class="cloud-error" role="alert">{{ error }}</p>
    <p v-if="note" class="cloud-note">{{ note }}</p>
  </section>
</template>

<style scoped>
.cloud-section {
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.cloud-loading {
  display: flex;
  justify-content: center;
  padding: 12px;
  color: var(--muted);
}
.cloud-grid {
  display: grid;
  gap: 10px;
}
.cloud-grid label {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: var(--text-xs);
}
.cloud-grid input {
  padding: 8px 10px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  background: var(--bg);
  color: inherit;
  font: inherit;
}
.cloud-grid input:disabled {
  opacity: 0.55;
}
.cloud-hint {
  margin: 0;
  font-size: var(--text-2xs);
  color: var(--muted);
}
.cloud-actions {
  display: flex;
  gap: 8px;
}
.cloud-state {
  display: grid;
  grid-template-columns: 110px 1fr;
  gap: 4px 10px;
  margin: 0;
  padding: 10px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  font-size: var(--text-xs);
}
.cloud-state dt {
  opacity: 0.65;
}
.cloud-state dd {
  margin: 0;
  display: flex;
  align-items: center;
  gap: 6px;
  font-family: ui-monospace, monospace;
  overflow-wrap: anywhere;
}
.lamp {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--muted);
  flex: none;
}
.lamp.ok {
  background: var(--ok);
}
.lamp.warn {
  background: var(--warn);
}
.cloud-error {
  margin: 0;
  color: var(--danger);
  font-size: var(--text-xs);
}
.cloud-note {
  margin: 0;
  color: var(--ok);
  font-size: var(--text-xs);
}
/* Deregister stays an outlined danger (WButton's danger variant is filled):
   the destructive tier reads by outline + danger text, keeping the row calm. */
.danger-outline {
  border-color: color-mix(in srgb, var(--danger) 45%, var(--border));
  color: var(--danger-text);
}
</style>
