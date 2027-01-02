<script setup lang="ts">
// The connect wizard's shell: it owns the page machine (goto/backTo and
// the page order), the connection/profile/enrollment state, and the
// capability probes. Each wizard page is a child under src/native/connect/
// that receives state as props and emits semantic intents upward — no page
// navigates on its own.
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getNativeBridge,
  type EmbeddedCloudStatus,
  type EnrollEmbeddedInput,
  type EnrollResult,
  type ProfileSummary,
} from './bridge'
import InkWaveBackground from '../components/InkWaveBackground.vue'
import { validateEnterpriseOrigin } from './origin'
import ModeCardPage from './connect/ModeCardPage.vue'
import RemoteWayPage from './connect/RemoteWayPage.vue'
import CredentialsForm from './connect/CredentialsForm.vue'
import BridgePicker from './connect/BridgePicker.vue'
import EnrollForm from './connect/EnrollForm.vue'
import SignInForm from './connect/SignInForm.vue'
import { profileLabel } from './connect/profile'

const props = defineProps<{
  serverUrl?: string
  authorizationRequired?: boolean
  /** Entry ① (wails only): the embedded bridge's base URL. */
  embeddedUrl?: string
  connect: (input: ConnectionInput) => Promise<unknown>
  /** One-tap resume of a saved profile along its stored session. */
  resume?: (id: number) => Promise<unknown>
  /** Embedded-bridge enrollment (the three-field registration page). */
  enroll?: (input: EnrollEmbeddedInput) => Promise<EnrollResult>
  /** Deregister the embedded bridge (back to local mode). */
  deregister?: () => Promise<EnrollResult>
}>()

const emit = defineEmits<{ 'connect-embedded': [] }>()

const { t } = useI18n()

/* ------------------------------ page machine ------------------------------ *
 * The wizard (login-journey spec): every page answers exactly one question.
 *   P0 mode        — local or remote (plus the returning-user hero)
 *   P1 remote way  — private cloud or direct bridge
 *   P2A/P2B forms  — URL + key (per flavor)
 *   P3 bridges     — pick one when the edge fronts several
 *   P4 enrollment  — machine-plane registration (three fields)
 *   P5 local login — single key for an enrolled embedded bridge
 * Forward moves rise; going back is a plain fade (asymmetric on purpose). */
type Page = 'p0' | 'p1' | 'p2a' | 'p2b' | 'p3' | 'p4' | 'p5'
const page = ref<Page>('p0')
const navForward = ref(true)
function goto(next: Page, back = false) {
  if (next === page.value) return
  navForward.value = !back
  page.value = next
}
function backTo(target: Page) {
  goto(target, true)
}

const serverUrl = ref(props.serverUrl ?? '')
const apiKey = ref('')
const validation = ref('')
const error = ref('')
const pending = ref(false)
// Bridge selection (P3): the edge fronts several bridges.
const bridges = ref<EdgeBridge[]>([])

// Saved connections (the login history): profiles with a live session rise
// to the P0 hero card (one-tap resume); expired ones stay in the list and
// prefill the matching form page. The listing is optional surface on older
// binaries — absence is not an error.
const native = getNativeBridge()
const profiles = ref<ProfileSummary[]>([])
const pendingProfileId = ref<number | null>(null)
const deletingProfileId = ref<number | null>(null)
const confirmingDeleteId = ref<number | null>(null)
const profileNote = ref('')
const credentialsForm = ref<InstanceType<typeof CredentialsForm> | null>(null)

const heroProfile = computed(() => profiles.value.find((p) => p.session_state === 'active') ?? null)
const listedProfiles = computed(() => profiles.value.filter((p) => p.session_state !== 'active'))

// The embedded bridge's enrollment state (optional surface — absent on
// dev builds and older binaries). Drives the local-mode card's shape: the
// zero-input local entry, the registration link, or the enrolled badge
// with its sign-in/deregister actions.
const cloud = ref<EmbeddedCloudStatus | null>(null)

// Enrollment form (three fields: edge URL + one-time token + API key).
const enrollUrl = ref('')
const enrollToken = ref('')
const enrollKey = ref('')
const enrollValidation = ref('')
const enrollError = ref('')
const enrollPending = ref(false)

// Registered sign-in (single field) + deregister's two-step confirm.
const loginKey = ref('')
const loginError = ref('')
const loginPending = ref(false)
const confirmingDeregister = ref(false)
const deregisterPending = ref(false)
const deregisterNote = ref('')

onMounted(async () => {
  if (!native?.Profiles) return
  try {
    profiles.value = (await native.Profiles()) ?? []
  } catch {
    // The form below is the fallback path; a failed listing must not
    // block connecting.
  }
})

// The enrollment probe rides the same mount as the profile listing (both
// optional surfaces; absence is not an error).
onMounted(async () => {
  if (!native?.EmbeddedCloudStatus || !props.embeddedUrl) return
  try {
    cloud.value = (await native.EmbeddedCloudStatus()) ?? null
  } catch {
    // Unavailable → the unenrolled card shape; the flow surfaces errors.
  }
})

// A direct link (https://edge/?bridge=<id>) skips the wizard and lands on
// the private-cloud form with the bridge pinned up front.
onMounted(() => {
  const raw = (props.serverUrl ?? '').trim()
  if (raw.includes('?')) {
    serverUrl.value = raw
    goto('p2a')
  }
})

async function useProfile(p: ProfileSummary) {
  if (pendingProfileId.value !== null || deletingProfileId.value !== null) return
  if (p.session_state === 'active') {
    if (!props.resume) return
    pendingProfileId.value = p.id
    error.value = ''
    try {
      await props.resume(p.id)
    } catch {
      error.value = t('native.connectionError')
    } finally {
      pendingProfileId.value = null
    }
    return
  }
  // Expired or signed out: prefill the matching form page (a stored
  // bridge_id means it came through an edge → the private-cloud page) and
  // focus the key.
  serverUrl.value = p.server_url
  validation.value = ''
  error.value = ''
  goto(p.bridge_id ? 'p2a' : 'p2b')
  await nextTick()
  credentialsForm.value?.focusApiKey()
}

function armDelete(p: ProfileSummary) {
  confirmingDeleteId.value = p.id
  profileNote.value = ''
}

function cancelDelete() {
  confirmingDeleteId.value = null
}

async function doDelete(p: ProfileSummary) {
  if (deletingProfileId.value !== null) return
  deletingProfileId.value = p.id
  profileNote.value = ''
  try {
    const out = await native?.DeleteProfile?.(p.id)
    profiles.value = profiles.value.filter((x) => x.id !== p.id)
    confirmingDeleteId.value = null
    // A failed server-side revocation never blocks the local deletion —
    // report the residual session so the user can chase it, no fallback
    // promises.
    if (out?.had_session && !out.revoked) {
      profileNote.value = t('native.profiles.revokeFailed', { label: profileLabel(p) })
    }
  } catch {
    profileNote.value = t('native.connectionError')
  } finally {
    deletingProfileId.value = null
  }
}

watch(
  () => props.serverUrl,
  (value) => {
    serverUrl.value = value ?? ''
  },
)
watch(page, () => {
  // Page transitions clear only their own page's errors — a class-token
  // enrollment failure (e.g. a rejected key routing to sign-in) carries
  // its message across the move.
  if (page.value !== 'p4') enrollValidation.value = ''
  if (page.value !== 'p5') loginError.value = ''
  if (page.value !== 'p3') error.value = ''
})

async function useEmbedded() {
  error.value = ''
  pending.value = true
  try {
    emit('connect-embedded')
  } finally {
    pending.value = false
  }
}

// —— Embedded-bridge registration (machine plane + user login in one
// guided flow). Failures are class tokens; all terminal — the flow never
// downgrades to "enroll anyway".

function openEnroll() {
  enrollError.value = ''
  enrollValidation.value = ''
  goto('p4')
}

function openEnrollLogin() {
  loginError.value = ''
  goto('p5')
}

async function submitEnroll() {
  if (enrollPending.value) return
  enrollValidation.value = ''
  enrollError.value = ''
  const url = enrollUrl.value.trim()
  const token = enrollToken.value.trim()
  const key = enrollKey.value.trim()
  if (!url || !token || !key) {
    enrollValidation.value = t('native.enroll.invalidInput')
    return
  }
  if (!token.startsWith('woca_enroll_')) {
    enrollValidation.value = t('native.enroll.invalidToken')
    return
  }
  const origin = validateEnterpriseOrigin(url)
  if (!origin) {
    enrollValidation.value = t('native.invalidOrigin')
    return
  }
  if (!props.enroll) {
    enrollError.value = t('native.enroll.errUnavailable')
    return
  }
  enrollPending.value = true
  try {
    const res = await props.enroll({ edge_url: origin, enrollment_token: token, api_key: key })
    if (!res.error) {
      // Ready state applied upstream; the view unmounts.
      enrollToken.value = ''
      enrollKey.value = ''
      return
    }
    if (res.error === 'user_key') {
      // The machine IS enrolled — route to the single-key sign-in and say
      // what failed (the two planes reported separately, no rollback).
      cloud.value = { available: true, enrolled: true, bridge_id: res.bridge_id, edge_url: origin }
      loginError.value = t('native.enroll.errKey')
      loginKey.value = key
      enrollToken.value = ''
      enrollKey.value = ''
      goto('p5')
      return
    }
    const keyMap: Record<string, string> = {
      edge_unreachable: 'native.enroll.errEdge',
      enroll_token: 'native.enroll.errToken',
      bridge_write: 'native.enroll.errWrite',
      bridge_restart: 'native.enroll.errFlip',
    }
    enrollError.value = t(keyMap[res.error] ?? 'native.enroll.errUnavailable')
  } catch {
    enrollError.value = t('native.connectionError')
  } finally {
    enrollPending.value = false
  }
}

async function submitEnrollLogin() {
  if (loginPending.value) return
  loginError.value = ''
  const key = loginKey.value.trim()
  const edge = cloud.value?.edge_url
  const bridgeId = cloud.value?.bridge_id
  if (!key || !edge) {
    loginError.value = t('native.enroll.invalidInput')
    return
  }
  loginPending.value = true
  try {
    await props.connect({ server_url: edge, api_key: key, bridge_id: bridgeId })
    loginKey.value = '' // succeeded — the view unmounts
  } catch {
    // A failed attempt keeps the key in the field (memory only, never
    // persisted) so a retry does not force the user to retype it.
    loginError.value = t('native.connectionError')
  } finally {
    loginPending.value = false
  }
}

async function doDeregister() {
  if (deregisterPending.value) return
  deregisterPending.value = true
  deregisterNote.value = ''
  try {
    const res = await props.deregister?.()
    if (!res) {
      deregisterNote.value = t('native.enroll.errUnavailable')
      return
    }
    if (res.error) {
      const keyMap: Record<string, string> = {
        bridge_write: 'native.enroll.errWrite',
        bridge_restart: 'native.enroll.errFlip',
      }
      deregisterNote.value = t(keyMap[res.error] ?? 'native.enroll.errUnavailable')
      return
    }
    // Success: back to the unenrolled landing page.
    confirmingDeregister.value = false
    cloud.value = { available: true, enrolled: false }
    goto('p0', true)
  } finally {
    deregisterPending.value = false
  }
}

async function submit() {
  validation.value = ''
  error.value = ''
  if (!serverUrl.value.trim() || !apiKey.value) {
    validation.value = t('native.invalidInput')
    return
  }
  // Direct link form (design §6.6 LIST alternative):
  // https://edge.example.com/?bridge=<id> pins the target up front —
  // strip the query before origin validation (which rejects queries).
  let directBridge = ''
  const raw = serverUrl.value.trim()
  const qm = raw.indexOf('?')
  if (qm >= 0) {
    const m = /(?:^|&)(?:bridge|bridge_id)=([^&\s]+)/.exec(raw.slice(qm + 1))
    // Only a bridge-pinning query is stripped and honored; any other
    // query stays and fails origin validation (unknown query = reject).
    if (m) {
      directBridge = decodeURIComponent(m[1])
      serverUrl.value = raw.slice(0, qm)
    }
  }
  const origin = validateEnterpriseOrigin(serverUrl.value)
  if (!origin) {
    validation.value = t('native.invalidOrigin')
    return
  }
  pending.value = true
  keepKey = false
  try {
    serverUrl.value = origin
    if (directBridge) {
      await doConnect(directBridge)
      apiKey.value = '' // succeeded — the view unmounts; clear for symmetry
      return
    }
    // P2A semantics: an edge may front several bridges — ask for the
    // pre-auth inventory and let the user pick. Unavailable inventories
    // (older binaries, non-native) fall through to a plain connect; a
    // single bridge needs no choice (the edge auto-routes).
    if (page.value === 'p2a') {
      const native = getNativeBridge()
      if (native?.EdgeBridges) {
        try {
          const list = await native.EdgeBridges(origin)
          if (list.length === 0) {
            error.value = t('native.noBridges')
            return
          }
          if (list.length > 1) {
            bridges.value = list
            goto('p3')
            keepKey = true // the pick needs it; pickBridge clears it
            return
          }
        } catch {
          // Inventory unreachable: let the connection attempt surface
          // the real error.
        }
      }
    }
    await doConnect()
    apiKey.value = '' // succeeded — the view unmounts; clear for symmetry
  } catch {
    // A failed attempt keeps the key in the field (memory only, never
    // persisted) so a retry does not force the user to retype it.
    error.value = t('native.connectionError')
  } finally {
    pending.value = false
  }
}

// keepKey marks the selection-step transition: the API key must survive
// until the user picks the target bridge (pickBridge clears it).
let keepKey = false

async function doConnect(bridgeId?: string) {
  const input: ConnectionInput = { server_url: serverUrl.value, api_key: apiKey.value }
  if (bridgeId) input.bridge_id = bridgeId
  await props.connect(input)
}

async function pickBridge(id: string) {
  pending.value = true
  try {
    await doConnect(id)
    apiKey.value = '' // succeeded — the view unmounts; clear for symmetry
  } catch {
    // Failed pick keeps the key in memory (never persisted) so a retry or
    // another bridge does not force the user to retype it.
    error.value = t('native.connectionError')
  } finally {
    pending.value = false
  }
}

function backToForm() {
  goto('p2a', true)
  bridges.value = []
  error.value = ''
}
</script>

<template>
  <main class="native-gate">
    <InkWaveBackground ink />

    <section class="gate-card">
      <Transition :name="navForward ? 'wiz-fwd' : 'wiz-back'" mode="out-in">
        <div :key="page" class="wiz-page">

          <!-- ════════ P0 · mode choice (the landing page) ════════ -->
          <ModeCardPage
            v-if="page === 'p0'"
            :authorization-required="authorizationRequired"
            :error="error"
            :hero-profile="heroProfile"
            :listed-profiles="listedProfiles"
            :pending-profile-id="pendingProfileId"
            :deleting-profile-id="deletingProfileId"
            :confirming-delete-id="confirmingDeleteId"
            :profile-note="profileNote"
            :embedded-url="embeddedUrl"
            :cloud="cloud"
            :deregister-note="deregisterNote"
            @open-remote="goto('p1')"
            @use-embedded="useEmbedded"
            @open-sign-in="openEnrollLogin"
            @use-profile="useProfile"
            @arm-delete="armDelete"
            @cancel-delete="cancelDelete"
            @confirm-delete="doDelete"
          />

          <!-- ════════ P1 · remote way ════════ -->
          <RemoteWayPage
            v-else-if="page === 'p1'"
            :embedded-url="embeddedUrl"
            :cloud="cloud"
            :confirming-deregister="confirmingDeregister"
            :deregister-pending="deregisterPending"
            @back="backTo('p0')"
            @open-private="goto('p2a')"
            @open-direct="goto('p2b')"
            @open-enroll="openEnroll"
            @arm-deregister="confirmingDeregister = true"
            @cancel-deregister="confirmingDeregister = false"
            @confirm-deregister="doDeregister"
          />

          <!-- ════════ P2A / P2B · credential forms ════════ -->
          <CredentialsForm
            v-else-if="page === 'p2a' || page === 'p2b'"
            ref="credentialsForm"
            :flavor="page === 'p2b' ? 'direct' : 'private'"
            v-model:server-url="serverUrl"
            v-model:api-key="apiKey"
            :validation="validation"
            :error="error"
            :pending="pending"
            @submit="submit"
            @back="backTo('p1')"
          />

          <!-- ════════ P3 · bridge selection ════════ -->
          <BridgePicker
            v-else-if="page === 'p3'"
            :bridges="bridges"
            :error="error"
            @back="backToForm"
            @pick="pickBridge"
          />

          <!-- ════════ P4 · enrollment (machine plane) ════════ -->
          <EnrollForm
            v-else-if="page === 'p4'"
            v-model:url="enrollUrl"
            v-model:token="enrollToken"
            v-model:api-key="enrollKey"
            :validation="enrollValidation"
            :error="enrollError"
            :pending="enrollPending"
            @submit="submitEnroll"
            @back="backTo('p0')"
          />

          <!-- ════════ P5 · local sign-in (user plane) ════════ -->
          <SignInForm
            v-else
            v-model:api-key="loginKey"
            :edge-url="cloud?.edge_url ?? ''"
            :error="loginError"
            :pending="loginPending"
            @submit="submitEnrollLogin"
            @back="backTo('p0')"
          />

        </div>
      </Transition>
    </section>
  </main>
</template>

<style scoped>
/* Ink connect wizard — theme-invariant values from the --gate-ink-* group
   (tokens.css): the front door stays dark in either workspace theme. The
   shared front-door visuals live in styles/gate.css; each page's private
   structure is scoped in its component under ./connect/. */
.wiz-page {
  display: block;
}
</style>
