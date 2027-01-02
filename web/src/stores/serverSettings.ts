// Server-backed settings: the /api/settings snapshot, the settings form's
// editable drafts, the managed-domain metadata, and the private-cloud
// model catalog. Split from the client-preferences store
// (stores/settings.ts) so each has one reason to change. The per-section
// draft machinery (dirty snapshots + cross-refresh preservation) lives in
// ./serverSettings/sectionDrafts; this file keeps the data wiring.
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
import {
  booleanDraft,
  createSectionDrafts,
  numberDraft,
  recordTextDraft,
  textDraft,
  unionDraft,
  type DraftAccessor,
  type DraftValue,
} from './serverSettings/sectionDrafts'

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
    // Dispatch-time baseline of every section draft (see
    // captureRefreshPreservation for what it detects).
    const baseline = drafts.captureDispatchBaseline()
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
      const preserve: Record<string, DraftValue> = {}
      if (opts?.preserveDrafts !== false) {
        Object.assign(preserve, drafts.captureRefreshPreservation(baseline))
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
      drafts.snapshotSections()
      drafts.applyDrafts(preserve)
    } catch (e) {
      serverError.value = toErrorMessage(e)
    }
  }

  // --- per-section draft machinery (spec OQ3) ---
  // Key↔draft wiring as one table: the dirty snapshot, the subset PUT and
  // the cross-section draft preservation all read and write through it
  // (createSectionDrafts owns that machinery; this table is the data).
  // Each binding keeps its key's original coercion — String/Number/Boolean
  // casts, or a verbatim assign for the literal-union drafts.
  const draftAccessors: Record<string, DraftAccessor> = {
    provider: unionDraft(provider),
    model: textDraft(serverModel),
    anthropic_base_url: recordTextDraft(baseURLs, 'anthropic'),
    openai_base_url: recordTextDraft(baseURLs, 'openai'),
    anthropic_api_key: recordTextDraft(apiKeys, 'anthropic'),
    openai_api_key: recordTextDraft(apiKeys, 'openai'),
    checkpoint_backend: unionDraft(checkpointBackend),
    memory_backend: unionDraft(memoryBackend),
    postgres_url: textDraft(postgresURL),
    output_style: textDraft(outputStyle),
    memory_engine: unionDraft(memoryEngine),
    ladym_embedding: textDraft(ladymEmbedding),
    ladym_embedding_model: textDraft(ladymEmbeddingModel),
    ladym_embedding_base_url: textDraft(ladymEmbeddingBaseURL),
    ladym_embedding_api_key: textDraft(ladymEmbeddingAPIKey),
    ladym_llm: textDraft(ladymLLM),
    ladym_autoretain: booleanDraft(ladymAutoRetain),
    ladym_topk: numberDraft(ladymTopK),
    ladym_db_path: textDraft(ladymDBPath),
    ladym_system2: booleanDraft(ladymSystem2),
    ladym_system2_interval: numberDraft(ladymSystem2Interval),
    scv_idle_index: booleanDraft(scvIdleIndex),
    scv_idle_delay: numberDraft(scvIdleDelay),
    scv_bin: textDraft(scvBin),
    scv_home: textDraft(scvHome),
    local_sandbox_enabled: booleanDraft(localSandboxEnabled),
    local_sandbox_image: textDraft(localSandboxImage),
    workflows_enabled: booleanDraft(workflowsEnabled),
    workflows_max_agents: numberDraft(workflowsMaxAgents),
    workflows_queue_depth: numberDraft(workflowsQueueDepth),
    models_max_concurrent: numberDraft(modelsMaxConcurrent),
    subagents_over_cap: textDraft(subagentsOverCap),
    msg_plane_mode: unionDraft(msgPlaneMode),
    msg_plane_nats_url: textDraft(msgPlaneNATSURL),
    msg_plane_subject: textDraft(msgPlaneSubject),
    langfuse_enabled: booleanDraft(langfuseEnabled),
    langfuse_base_url: textDraft(langfuseBaseURL),
    langfuse_public_key: textDraft(langfusePublicKey),
    langfuse_secret_key: textDraft(langfuseSecret),
  }

  const drafts = createSectionDrafts({ sections: SECTION_KEYS, accessors: draftAccessors })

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
      const v = drafts.draftValue(key)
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
    const sentDrafts = drafts.captureBaseline(keys)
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
      const unsaved = drafts.captureUnsavedDrafts(id)
      // Edits made to THIS section while its own save was in flight never
      // rode the PUT, so the reload would silently revert them. Capture the
      // drift past the sent baseline and re-apply it after the reload;
      // against the fresh snapshot it correctly marks the section dirty
      // again. A section left alone mid-flight has no drift and settles
      // clean, exactly as before.
      const inFlightEdits = drafts.captureDrift(keys, sentDrafts)
      // Clobber-reload: this path's own captures (other sections + the
      // mid-flight drift, and the saving section's secret reset) must stay
      // authoritative — loadServer's generic preservation is opt-out here.
      await loadServer({ preserveDrafts: false })
      drafts.applyDrafts(unsaved)
      drafts.applyDrafts(inFlightEdits)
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
      const unsaved = drafts.captureUnsavedDrafts()
      // Clobber-reload: the capture above (taken after the PUT settled) is
      // the authoritative preservation for this path.
      await loadServer({ preserveDrafts: false })
      drafts.applyDrafts(unsaved)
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
    sectionDirty: drafts.sectionDirty,
  }
})
