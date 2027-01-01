// Server-backed settings: the /api/settings snapshot, the settings form's
// editable drafts, the managed-domain metadata, and the private-cloud
// model catalog. Split from the client-preferences store
// (stores/settings.ts) so each has one reason to change.
import { defineStore } from 'pinia'
import { computed, ref } from 'vue'
import {
  applyModel as applyModelPreset,
  getSettings,
  listModels,
  updateSettings,
  type ModelPreset,
} from '../api/client'
import i18n from '../i18n'
import { toErrorMessage } from '../lib/errors'
import type {
  AppSettings,
  AppSettingsUpdate,
  CheckpointBackend,
  MemoryBackend,
  ProviderName,
} from '../types'
import { useAgentStore } from './agent'
import { useSettingsStore } from './settings'
import { useToastStore } from './toast'

// --- per-section persistence (F2 · variant A) ---
// Which settings keys each panel section owns. Empty arrays are the
// instant-apply sections (client-side only, nothing to persist). The four
// explicit key groups the old full-patch save assembled are fully covered:
// the always-on base patch, the msg-plane keys (EE surface), the langfuse
// keys (personal form) and the typed-secret keys.
export type SectionId =
  | 'appearance'
  | 'preferences'
  | 'outputstyle'
  | 'provider'
  | 'storage'
  | 'memory'
  | 'codeindex'
  | 'msgplane'
  | 'langfuse'
  | 'sandbox'
  | 'workflow'

export const SECTION_KEYS: Record<SectionId, readonly string[]> = {
  appearance: [],
  preferences: [],
  outputstyle: ['output_style'],
  provider: [
    'provider',
    'model',
    'anthropic_base_url',
    'openai_base_url',
    'anthropic_api_key',
    'openai_api_key',
  ],
  storage: ['checkpoint_backend', 'memory_backend', 'postgres_url'],
  memory: [
    'memory_engine',
    'ladym_embedding',
    'ladym_embedding_model',
    'ladym_embedding_base_url',
    'ladym_embedding_api_key',
    'ladym_llm',
    'ladym_autoretain',
    'ladym_topk',
    'ladym_db_path',
    'ladym_system2',
    'ladym_system2_interval',
  ],
  codeindex: ['scv_idle_index', 'scv_idle_delay', 'scv_bin', 'scv_home'],
  msgplane: ['msg_plane_mode', 'msg_plane_nats_url', 'msg_plane_subject'],
  langfuse: [
    'langfuse_enabled',
    'langfuse_base_url',
    'langfuse_public_key',
    'langfuse_secret_key',
  ],
  sandbox: ['local_sandbox_enabled', 'local_sandbox_image'],
  workflow: [
    'workflows_enabled',
    'workflows_max_agents',
    'workflows_queue_depth',
    'models_max_concurrent',
    'subagents_over_cap',
  ],
}

// Secret keys ride the PUT only when the user typed a non-empty draft (an
// empty password input means "keep the stored key", never "clear it").
const SECRET_KEYS: ReadonlySet<string> = new Set([
  'anthropic_api_key',
  'openai_api_key',
  'postgres_url',
  'ladym_embedding_api_key',
  'langfuse_secret_key',
])

export const useServerSettingsStore = defineStore('serverSettings', () => {
  // --- managed-settings metadata (product design §3.1) ---
  // Keys locked by the config plane; the matching fields render read-only
  // with a lock icon and a Managed banner.
  const managedFields = computed<string[]>(() => server.value?.managed_fields ?? [])
  const isManaged = (key: string) => managedFields.value.includes(key)
  const modelWhitelist = computed<string[]>(() =>
    (server.value?.model_whitelist ?? '')
      .split(',')
      .map((m) => m.trim())
      .filter(Boolean),
  )

  // --- model catalog (private-cloud form, product ruling: the bridge
  // pulls the operator-authored preset list; in the managed form this is
  // the ONLY selectable source — empty catalog means the deployment
  // offers no models and the composer must refuse to send) ---
  const models = ref<ModelPreset[]>([])
  const modelsLoaded = ref(false)
  const applyingModel = ref(false)

  async function ensureModels() {
    if (modelsLoaded.value) return
    try {
      models.value = await listModels()
    } catch {
      models.value = []
    } finally {
      modelsLoaded.value = true
    }
  }

  async function applyModel(id: string) {
    if (applyingModel.value) return
    applyingModel.value = true
    serverError.value = ''
    try {
      const out = await applyModelPreset(id)
      if (out.apply_error) serverError.value = out.apply_error
    } catch (e) {
      serverError.value = toErrorMessage(e)
    } finally {
      applyingModel.value = false
    }
  }

  const noModelsManaged = computed(
    () => managedFields.value.length > 0 && modelsLoaded.value && models.value.length === 0,
  )

  // --- server snapshot ---
  const server = ref<AppSettings | null>(null)
  const serverError = ref('')
  // Which section's save is in flight (double-submit guard): only that
  // section's button disables — never a pre-disable validation gate.
  const savingSection = ref<SectionId | null>(null)

  // Local editable copies for the form (password inputs stay empty unless
  // the user types a new value).
  const provider = ref<ProviderName>('anthropic')
  const serverModel = ref('')
  const baseURLs = ref<Record<ProviderName, string>>({
    anthropic: '',
    openai: '',
  })
  const apiKeys = ref<Record<ProviderName, string>>({
    anthropic: '',
    openai: '',
  })
  const checkpointBackend = ref<CheckpointBackend>('sqlite')
  const memoryBackend = ref<MemoryBackend>('sqlite')
  const postgresURL = ref('')
  const debugLog = ref(false)
  // Answer-presentation preset (server-persisted; applies after restart —
  // the section's save toast carries that, not a live swap). outputStyles
  // is the served vocabulary: the radio list renders from it, so an
  // engine-side style addition flows here without a web change (the
  // pre-load default matches the current registry only for first paint).
  const outputStyle = ref('default')
  const outputStyles = ref<string[]>(['default', 'concise', 'explanatory', 'learning'])
  const langfuseEnabled = ref(false)
  const langfuseBaseURL = ref('')
  const langfusePublicKey = ref('')
  const langfuseSecret = ref('')
  const msgPlaneMode = ref<'pg' | 'pg+nats'>('pg')
  const msgPlaneNATSURL = ref('')
  const msgPlaneSubject = ref('runs.dispatch')

  // ladyM factual-memory engine (live-applied server-side on save).
  const memoryEngine = ref<'ladym' | 'remote' | 'none'>('ladym')
  const ladymEmbedding = ref('inherit')
  const ladymEmbeddingModel = ref('')
  const ladymEmbeddingBaseURL = ref('')
  const ladymEmbeddingAPIKey = ref('')
  const ladymLLM = ref('inherit')
  const ladymAutoRetain = ref(true)
  const ladymTopK = ref(6)
  const ladymDBPath = ref('')
  const ladymSystem2 = ref(false)
  const ladymSystem2Interval = ref(300)

  // Idle SCV code indexing (live-applied server-side on save; the
  // read-only status block rides the same GET payload).
  const scvIdleIndex = ref(false)
  const scvIdleDelay = ref(15)
  const scvBin = ref('')
  const scvHome = ref('')

  // Local VM sandbox (next-run effect; capability block is read-only).
  const localSandboxEnabled = ref(false)
  const localSandboxImage = ref('')

  // Dynamic workflows and concurrency. The queue keys are live; the
  // enabled flag, the model gate, and over-cap are restart-class (the
  // server reports restart_required on save).
  const workflowsEnabled = ref(true)
  const workflowsMaxAgents = ref(8)
  const workflowsQueueDepth = ref(256)
  const modelsMaxConcurrent = ref(0)
  const subagentsOverCap = ref('reject')

  // Unified credential fields: one Base URL + one API Key input that target
  // the selected provider's stored fields (the user picks a provider, not a
  // per-provider form). Drafts are kept per provider so switching back and
  // forth does not lose typed values.
  //
  // Implicit security contract: an EMPTY key field means "unchanged", never
  // "clear". The password inputs always render empty (even when a key is
  // set — see apiKeySet), so saveSection only forwards non-empty secrets
  // and loadServer resets the drafts to ''. Turning an empty string into
  // an explicit clear would let a casual "save" destroy an encrypted key
  // the form never even displayed.
  const baseURL = computed({
    get: () => baseURLs.value[provider.value],
    set: (v: string) => (baseURLs.value[provider.value] = v),
  })
  const apiKey = computed({
    get: () => apiKeys.value[provider.value],
    set: (v: string) => (apiKeys.value[provider.value] = v),
  })
  const apiKeySet = computed(() => {
    switch (provider.value) {
      case 'openai':
        return Boolean(server.value?.openai_api_key_set)
      default:
        return Boolean(server.value?.anthropic_api_key_set)
    }
  })
  const ladymEmbeddingKeySet = computed(() => Boolean(server.value?.ladym_embedding_api_key_set))
  const langfuseConsoleManaged = computed(() => Boolean(server.value?.langfuse_console_managed))
  const msgPlaneAvailable = computed(() => Boolean(server.value?.msg_plane_available))
  const langfuseSecretSet = computed(() => Boolean(server.value?.langfuse_secret_key_set))

  // `preserveDrafts: false` (used by the store's own save paths) skips the
  // unsaved-draft preservation below — those callers run their own, more
  // precise preservation around the reload (the saving section's secrets
  // must reset to '' on refresh). Every other caller keeps the default:
  // user edits are never silently reverted by a landing response.
  async function loadServer(opts?: { preserveDrafts?: boolean }) {
    serverError.value = ''
    // Dispatch-time baseline of every section draft. On a first load there
    // is no snapshot yet, so edits made during the fetch can only be
    // detected against the drafts as this call received them.
    const baseline: Record<string, Prim> = {}
    for (const id of Object.keys(SECTION_KEYS) as SectionId[]) {
      for (const key of SECTION_KEYS[id]) baseline[key] = draftValue(key)
    }
    // The debugLog ref keeps the same dispatch baseline: the toggle is
    // instant-apply (toggleDebugLog PUTs then flips the ref), so a flip
    // landing while this fetch is in flight is an edit the stale response
    // would silently revert. It owns no section (no dirty flag exists for
    // it), so the guard lives here rather than in the section machinery —
    // and applies on every path: no caller re-applies this ref itself.
    const debugLogBaseline = debugLog.value
    try {
      const s = await getSettings()
      // Capture the user's unsaved work BEFORE the response overwrites the
      // drafts: every section dirty against the current snapshot (edits
      // from before or DURING the fetch) plus, for sections with no
      // snapshot yet, drift past the dispatch baseline. Re-applied after
      // the refresh, differing sections correctly end dirty; untouched
      // sections take the server's truth verbatim.
      const preserve: Record<string, Prim> = {}
      if (opts?.preserveDrafts !== false) {
        Object.assign(preserve, captureUnsavedDrafts())
        for (const id of Object.keys(SECTION_KEYS) as SectionId[]) {
          if (sectionSnapshots.value[id]) continue // covered by the capture
          for (const key of SECTION_KEYS[id]) {
            const v = draftValue(key)
            if (!Object.is(v, baseline[key])) preserve[key] = v
          }
        }
      }
      server.value = s
      provider.value = (s.provider as ProviderName) ?? 'anthropic'
      serverModel.value = s.model
      baseURLs.value = {
        anthropic: s.anthropic_base_url,
        openai: s.openai_base_url,
      }
      checkpointBackend.value = s.checkpoint_backend || 'sqlite'
      memoryBackend.value = s.memory_backend || 'sqlite'
      outputStyle.value = s.output_style || 'default'
      if (s.output_styles?.length) outputStyles.value = s.output_styles
      // Drift past the dispatch baseline is a mid-flight toggle — keep it;
      // otherwise the ref takes the server's truth verbatim.
      const debugLogDrifted = debugLog.value !== debugLogBaseline ? debugLog.value : null
      debugLog.value = Boolean(s.debug_log)
      if (debugLogDrifted !== null) debugLog.value = debugLogDrifted
      memoryEngine.value = s.memory_engine || 'ladym'
      ladymEmbedding.value = s.ladym_embedding || 'inherit'
      ladymEmbeddingModel.value = s.ladym_embedding_model ?? ''
      ladymEmbeddingBaseURL.value = s.ladym_embedding_base_url ?? ''
      ladymLLM.value = s.ladym_llm || 'inherit'
      ladymAutoRetain.value = s.ladym_autoretain !== false
      ladymTopK.value = s.ladym_topk || 6
      ladymDBPath.value = s.ladym_db_path ?? ''
      ladymSystem2.value = Boolean(s.ladym_system2)
      ladymSystem2Interval.value = s.ladym_system2_interval || 300
      scvIdleIndex.value = Boolean(s.scv_idle_index)
      scvIdleDelay.value = s.scv_idle_delay || 15
      scvBin.value = s.scv_bin ?? ''
      scvHome.value = s.scv_home ?? ''
      localSandboxEnabled.value = Boolean(s.local_sandbox_enabled)
      localSandboxImage.value = s.local_sandbox_image ?? ''
      workflowsEnabled.value = s.workflows_enabled !== false
      workflowsMaxAgents.value = s.workflows_max_agents || 8
      workflowsQueueDepth.value = s.workflows_queue_depth || 256
      modelsMaxConcurrent.value = s.models_max_concurrent || 0
      subagentsOverCap.value = s.subagents_over_cap || 'reject'
      ladymEmbeddingAPIKey.value = ''
      apiKeys.value = { anthropic: '', openai: '' }
      postgresURL.value = ''
      msgPlaneMode.value = s.msg_plane_mode || 'pg'
      msgPlaneNATSURL.value = s.msg_plane_nats_url ?? ''
      msgPlaneSubject.value = s.msg_plane_subject || 'runs.dispatch'
      langfuseEnabled.value = Boolean(s.langfuse_enabled)
      langfuseBaseURL.value = s.langfuse_base_url ?? ''
      langfusePublicKey.value = s.langfuse_public_key ?? ''
      langfuseSecret.value = ''
      snapshotSections()
      for (const [key, v] of Object.entries(preserve)) draftAccessors[key]?.set(v)
    } catch (e) {
      serverError.value = toErrorMessage(e)
    }
  }

  // --- per-section dirty tracking (spec OQ3) ---
  // Key↔draft wiring as one table: the dirty snapshot, the subset PUT and
  // the cross-section draft preservation all read and write through it.
  type Prim = string | number | boolean
  const draftAccessors: Record<string, { get: () => Prim; set: (v: Prim) => void }> = {
    provider: { get: () => provider.value, set: (v) => (provider.value = v as ProviderName) },
    model: { get: () => serverModel.value, set: (v) => (serverModel.value = String(v)) },
    anthropic_base_url: {
      get: () => baseURLs.value.anthropic,
      set: (v) => (baseURLs.value.anthropic = String(v)),
    },
    openai_base_url: {
      get: () => baseURLs.value.openai,
      set: (v) => (baseURLs.value.openai = String(v)),
    },
    anthropic_api_key: {
      get: () => apiKeys.value.anthropic,
      set: (v) => (apiKeys.value.anthropic = String(v)),
    },
    openai_api_key: {
      get: () => apiKeys.value.openai,
      set: (v) => (apiKeys.value.openai = String(v)),
    },
    checkpoint_backend: {
      get: () => checkpointBackend.value,
      set: (v) => (checkpointBackend.value = v as CheckpointBackend),
    },
    memory_backend: {
      get: () => memoryBackend.value,
      set: (v) => (memoryBackend.value = v as MemoryBackend),
    },
    postgres_url: { get: () => postgresURL.value, set: (v) => (postgresURL.value = String(v)) },
    output_style: { get: () => outputStyle.value, set: (v) => (outputStyle.value = String(v)) },
    memory_engine: {
      get: () => memoryEngine.value,
      set: (v) => (memoryEngine.value = v as 'ladym' | 'remote' | 'none'),
    },
    ladym_embedding: {
      get: () => ladymEmbedding.value,
      set: (v) => (ladymEmbedding.value = String(v)),
    },
    ladym_embedding_model: {
      get: () => ladymEmbeddingModel.value,
      set: (v) => (ladymEmbeddingModel.value = String(v)),
    },
    ladym_embedding_base_url: {
      get: () => ladymEmbeddingBaseURL.value,
      set: (v) => (ladymEmbeddingBaseURL.value = String(v)),
    },
    ladym_embedding_api_key: {
      get: () => ladymEmbeddingAPIKey.value,
      set: (v) => (ladymEmbeddingAPIKey.value = String(v)),
    },
    ladym_llm: { get: () => ladymLLM.value, set: (v) => (ladymLLM.value = String(v)) },
    ladym_autoretain: {
      get: () => ladymAutoRetain.value,
      set: (v) => (ladymAutoRetain.value = Boolean(v)),
    },
    ladym_topk: { get: () => ladymTopK.value, set: (v) => (ladymTopK.value = Number(v)) },
    ladym_db_path: { get: () => ladymDBPath.value, set: (v) => (ladymDBPath.value = String(v)) },
    ladym_system2: {
      get: () => ladymSystem2.value,
      set: (v) => (ladymSystem2.value = Boolean(v)),
    },
    ladym_system2_interval: {
      get: () => ladymSystem2Interval.value,
      set: (v) => (ladymSystem2Interval.value = Number(v)),
    },
    scv_idle_index: {
      get: () => scvIdleIndex.value,
      set: (v) => (scvIdleIndex.value = Boolean(v)),
    },
    scv_idle_delay: { get: () => scvIdleDelay.value, set: (v) => (scvIdleDelay.value = Number(v)) },
    scv_bin: { get: () => scvBin.value, set: (v) => (scvBin.value = String(v)) },
    scv_home: { get: () => scvHome.value, set: (v) => (scvHome.value = String(v)) },
    local_sandbox_enabled: {
      get: () => localSandboxEnabled.value,
      set: (v) => (localSandboxEnabled.value = Boolean(v)),
    },
    workflows_enabled: {
      get: () => workflowsEnabled.value,
      set: (v) => (workflowsEnabled.value = Boolean(v)),
    },
    workflows_max_agents: { get: () => workflowsMaxAgents.value, set: (v) => (workflowsMaxAgents.value = Number(v)) },
    workflows_queue_depth: { get: () => workflowsQueueDepth.value, set: (v) => (workflowsQueueDepth.value = Number(v)) },
    models_max_concurrent: { get: () => modelsMaxConcurrent.value, set: (v) => (modelsMaxConcurrent.value = Number(v)) },
    subagents_over_cap: { get: () => subagentsOverCap.value, set: (v) => (subagentsOverCap.value = String(v)) },
    local_sandbox_image: {
      get: () => localSandboxImage.value,
      set: (v) => (localSandboxImage.value = String(v)),
    },
    msg_plane_mode: {
      get: () => msgPlaneMode.value,
      set: (v) => (msgPlaneMode.value = v as 'pg' | 'pg+nats'),
    },
    msg_plane_nats_url: {
      get: () => msgPlaneNATSURL.value,
      set: (v) => (msgPlaneNATSURL.value = String(v)),
    },
    msg_plane_subject: {
      get: () => msgPlaneSubject.value,
      set: (v) => (msgPlaneSubject.value = String(v)),
    },
    langfuse_enabled: {
      get: () => langfuseEnabled.value,
      set: (v) => (langfuseEnabled.value = Boolean(v)),
    },
    langfuse_base_url: {
      get: () => langfuseBaseURL.value,
      set: (v) => (langfuseBaseURL.value = String(v)),
    },
    langfuse_public_key: {
      get: () => langfusePublicKey.value,
      set: (v) => (langfusePublicKey.value = String(v)),
    },
    langfuse_secret_key: {
      get: () => langfuseSecret.value,
      set: (v) => (langfuseSecret.value = String(v)),
    },
  }

  function draftValue(key: string): Prim {
    return draftAccessors[key]?.get() ?? ''
  }

  // loadServer records each section's grouped draft values; sectionDirty
  // compares the live drafts against the snapshot. Before the first load
  // there is nothing to be dirty against.
  const sectionSnapshots = ref<
    Partial<Record<SectionId, Record<string, string | number | boolean>>>
  >({})

  function snapshotSections() {
    const snap: Partial<Record<SectionId, Record<string, string | number | boolean>>> = {}
    for (const id of Object.keys(SECTION_KEYS) as SectionId[]) {
      const keys = SECTION_KEYS[id]
      if (!keys.length) continue // instant sections carry no drafts
      const values: Record<string, string | number | boolean> = {}
      for (const key of keys) values[key] = draftValue(key)
      snap[id] = values
    }
    sectionSnapshots.value = snap
  }

  function sectionDirty(id: SectionId): boolean {
    const snap = sectionSnapshots.value[id]
    if (!snap) return false
    return SECTION_KEYS[id].some((key) => !Object.is(draftValue(key), snap[key]))
  }

  // Drafts of every dirty section except `except` — the section whose save
  // is about to trigger a reload (its own drafts are handled separately,
  // see saveSection's mid-flight pass). Omitting `except` captures every
  // dirty section: the instant-apply paths own no section drafts of their
  // own, so they must preserve everything.
  function captureUnsavedDrafts(except?: SectionId): Record<string, Prim> {
    const out: Record<string, Prim> = {}
    for (const id of Object.keys(SECTION_KEYS) as SectionId[]) {
      if (id === except || !sectionDirty(id)) continue
      for (const key of SECTION_KEYS[id]) out[key] = draftValue(key)
    }
    return out
  }

  // An emptied numeric input yields ''/NaN, which the server would reject
  // with a 400 — fall back to the documented defaults.
  function patchValue(key: string, v: string | number | boolean): string | number | boolean {
    if (key === 'ladym_topk') {
      return typeof v === 'number' && Number.isFinite(v) && v >= 1 ? v : 6
    }
    if (key === 'ladym_system2_interval') {
      return typeof v === 'number' && Number.isFinite(v) && v >= 60 ? v : 300
    }
    return v
  }

  // Per-section save: same endpoint, subset PUT. The server treats absent
  // keys as unchanged, so only this section's keys ride the patch.
  async function saveSection(id: SectionId): Promise<void> {
    if (savingSection.value) return
    const keys = SECTION_KEYS[id]
    if (!keys.length) return // instant sections never hit the endpoint
    const patch: Record<string, string | number | boolean> = {}
    for (const key of keys) {
      // Edition-scoped keys ride only when their surface exists: the server
      // rejects them by PRESENCE on the other editions (the message plane
      // on personal forms, the Langfuse plugin on console-managed forms).
      if (key.startsWith('msg_plane_') && !msgPlaneAvailable.value) continue
      if (key.startsWith('langfuse_') && langfuseConsoleManaged.value) continue
      const v = draftValue(key)
      // Secrets: only send what the user actually typed. An empty draft
      // means "keep the stored key" — the server treats absent fields as
      // unchanged, and forwarding '' would wipe an encrypted key the form
      // never showed.
      if (SECRET_KEYS.has(key) && !v) continue
      patch[key] = patchValue(key, v)
    }
    // A fully gated-out subset (EE surface absent) has nothing to persist.
    if (!Object.keys(patch).length) return
    savingSection.value = id
    serverError.value = ''
    // Baseline of the saving section's drafts at dispatch time. Any draft
    // that has moved past this baseline when the request settles is a
    // mid-flight edit the payload never carried (the patch object was
    // already built).
    const sentDrafts: Record<string, Prim> = {}
    for (const key of keys) sentDrafts[key] = draftValue(key)
    const toast = useToastStore()
    try {
      const res = await updateSettings(patch as AppSettingsUpdate)
      // Results ride the app toast stack (role="status" + aria-live) —
      // the shared announcement channel, not a parallel mechanism.
      toast.success(
        res.restart_required
          ? i18n.global.t('settings.store.savedRestart')
          : res.apply_error
            ? i18n.global.t('settings.store.savedApplyError', { error: res.apply_error })
            : i18n.global.t('settings.store.saved'),
      )
      // The one pref↔server bridge: a saved server default model becomes
      // the preferred model (the provider section owns the `model` key).
      if (id === 'provider' && serverModel.value) {
        useSettingsStore().model = serverModel.value
      }
      // A subset save must not wipe unsaved drafts in OTHER sections: the
      // server still holds their pre-edit values, so capture each dirty
      // section's drafts and restore them after the reload (loadServer's
      // fresh snapshot then keeps those sections correctly dirty).
      const unsaved = captureUnsavedDrafts(id)
      // Edits made to THIS section while its own save was in flight never
      // rode the PUT, so the reload would silently revert them. Capture the
      // drift past the sent baseline and re-apply it after the reload;
      // against the fresh snapshot it correctly marks the section dirty
      // again. A section left alone mid-flight has no drift and settles
      // clean, exactly as before.
      const inFlightEdits: Record<string, Prim> = {}
      for (const key of keys) {
        const v = draftValue(key)
        if (!Object.is(v, sentDrafts[key])) inFlightEdits[key] = v
      }
      // Clobber-reload: this path's own captures (other sections + the
      // mid-flight drift, and the saving section's secret reset) must stay
      // authoritative — loadServer's generic preservation is opt-out here.
      await loadServer({ preserveDrafts: false })
      for (const [key, v] of Object.entries(unsaved)) draftAccessors[key]?.set(v)
      for (const [key, v] of Object.entries(inFlightEdits)) draftAccessors[key]?.set(v)
      // Provider/model changes may flip the thinking drawer's support state.
      if (id === 'provider') void useAgentStore().load()
    } catch (e) {
      serverError.value = toErrorMessage(e)
      toast.error(serverError.value)
    } finally {
      savingSection.value = null
    }
  }

  async function toggleDebugLog() {
    const next = !debugLog.value
    try {
      await updateSettings({ debug_log: next })
      debugLog.value = next
      // The instant apply must not wipe unsaved drafts in ANY section (same
      // preservation as a subset save). debug_log owns no section drafts, so
      // this captures everything dirty — explicitly, not by excluding a
      // section that merely happens to be empty today.
      const unsaved = captureUnsavedDrafts()
      // Clobber-reload: the capture above (taken after the PUT settled) is
      // the authoritative preservation for this path.
      await loadServer({ preserveDrafts: false })
      for (const [key, v] of Object.entries(unsaved)) draftAccessors[key]?.set(v)
    } catch (e) {
      serverError.value = toErrorMessage(e)
    }
  }

  return {
    managedFields,
    isManaged,
    modelWhitelist,
    models,
    modelsLoaded,
    applyingModel,
    noModelsManaged,
    ensureModels,
    applyModel,
    server,
    serverError,
    savingSection,
    provider,
    serverModel,
    baseURL,
    apiKey,
    apiKeySet,
    checkpointBackend,
    memoryBackend,
    postgresURL,
    debugLog,
    outputStyle,
    outputStyles,
    msgPlaneMode,
    msgPlaneNATSURL,
    msgPlaneSubject,
    langfuseEnabled,
    langfuseBaseURL,
    langfusePublicKey,
    langfuseSecret,
    langfuseConsoleManaged,
    langfuseSecretSet,
    msgPlaneAvailable,
    memoryEngine,
    ladymEmbedding,
    ladymEmbeddingModel,
    ladymEmbeddingBaseURL,
    ladymEmbeddingAPIKey,
    ladymEmbeddingKeySet,
    ladymLLM,
    ladymAutoRetain,
    ladymTopK,
    ladymDBPath,
    ladymSystem2,
    ladymSystem2Interval,
    scvIdleIndex,
    scvIdleDelay,
    scvBin,
    scvHome,
    scvIndexRuns: computed(() => server.value?.scv_index ?? []),
    localSandboxEnabled,
    workflowsEnabled,
    workflowsMaxAgents,
    workflowsQueueDepth,
    modelsMaxConcurrent,
    subagentsOverCap,
    localSandboxImage,
    localSandboxSupported: computed(() => Boolean(server.value?.local_sandbox_supported)),
    localSandboxReason: computed(() => server.value?.local_sandbox_reason ?? ''),
    localSandboxVersion: computed(() => server.value?.local_sandbox_version ?? ''),
    logDir: computed(() => server.value?.log_dir ?? ''),
    toggleDebugLog,
    loadServer,
    saveSection,
    sectionDirty,
  }
})
