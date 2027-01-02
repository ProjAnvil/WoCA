// Per-section draft machinery for the server-settings form: the key↔draft
// accessor bindings, each section's dirty snapshot, and the cross-refresh
// preservation that keeps unsaved user edits from being silently reverted
// by a landing response. Extracted from stores/serverSettings.ts (which
// keeps only its data wiring); factory-shaped after the stores/sessions/
// createX(deps) precedent.
import { ref, type Ref } from 'vue'

// Every settings draft is a primitive (string, number or boolean).
export type DraftValue = string | number | boolean

// How the machine reads and writes one settings key: get returns the live
// form draft, set writes it (each key keeps its own coercion).
export interface DraftAccessor {
  get: () => DraftValue
  set: (v: DraftValue) => void
}

export interface SectionDraftsOptions<K extends string> {
  // Which settings keys each panel section owns. Empty arrays are
  // instant-apply sections (client-side only, nothing to persist).
  sections: Record<K, readonly string[]>
  // Key↔draft wiring: every key of every non-empty section must be bound.
  accessors: Record<string, DraftAccessor>
}

/*
 * createSectionDrafts owns the draft lifecycle around a refresh cycle:
 *
 *   const baseline = drafts.captureDispatchBaseline()      // at dispatch
 *   ...await the fresh data, write it into the draft refs...
 *   const preserve = guarded ? drafts.captureRefreshPreservation(baseline) : {}
 *   drafts.snapshotSections()
 *   drafts.applyDrafts(preserve)
 *
 * Dirty tracking compares the live drafts against the snapshot, and the
 * preservation captures the user's unsaved work (dirty sections plus
 * no-snapshot drift) before the refresh clobbers the drafts so it can be
 * re-applied after.
 */
export function createSectionDrafts<K extends string>(options: SectionDraftsOptions<K>) {
  const { sections, accessors } = options
  const sectionIds = Object.keys(sections) as K[]

  function draftValue(key: string): DraftValue {
    return accessors[key]?.get() ?? ''
  }

  // Re-apply captured draft values; unknown keys are dropped silently (a
  // capture only ever holds registered keys — the read side guards the same).
  function applyDrafts(values: Record<string, DraftValue>) {
    for (const [key, v] of Object.entries(values)) accessors[key]?.set(v)
  }

  // The drafts of the given keys, as a dispatch-time baseline.
  function captureBaseline(keys: readonly string[]): Record<string, DraftValue> {
    const out: Record<string, DraftValue> = {}
    for (const key of keys) out[key] = draftValue(key)
    return out
  }

  // The keys whose draft moved past a dispatch-time baseline — the
  // mid-flight edits a request payload never carried.
  function captureDrift(
    keys: readonly string[],
    baseline: Record<string, DraftValue>,
  ): Record<string, DraftValue> {
    const out: Record<string, DraftValue> = {}
    for (const key of keys) {
      const v = draftValue(key)
      if (!Object.is(v, baseline[key])) out[key] = v
    }
    return out
  }

  // loadServer records each section's grouped draft values; sectionDirty
  // compares the live drafts against the snapshot. Before the first load
  // there is nothing to be dirty against. A ref on purpose: component
  // computeds read sectionDirty, and a reload whose draft values all land
  // identical still swaps the snapshot — that ref write retriggers them.
  const sectionSnapshots = ref<Partial<Record<K, Record<string, DraftValue>>>>({})

  function snapshotSections() {
    const snap: Partial<Record<K, Record<string, DraftValue>>> = {}
    for (const id of sectionIds) {
      const keys = sections[id]
      if (!keys.length) continue // instant sections carry no drafts
      const values: Record<string, DraftValue> = {}
      for (const key of keys) values[key] = draftValue(key)
      snap[id] = values
    }
    sectionSnapshots.value = snap
  }

  function sectionDirty(id: K): boolean {
    const snap = sectionSnapshots.value[id]
    if (!snap) return false
    return sections[id].some((key) => !Object.is(draftValue(key), snap[key]))
  }

  // Drafts of every dirty section except `except` — the section whose save
  // is about to trigger a reload (its own drafts are handled separately,
  // see the store's saveSection mid-flight pass). Omitting `except`
  // captures every dirty section. Dirty sections are captured wholesale:
  // one edited key makes the whole section's drafts authoritative.
  function captureUnsavedDrafts(except?: K): Record<string, DraftValue> {
    const out: Record<string, DraftValue> = {}
    for (const id of sectionIds) {
      if (id === except || !sectionDirty(id)) continue
      for (const key of sections[id]) out[key] = draftValue(key)
    }
    return out
  }

  // Dispatch-time baseline of every section draft. On a first load there
  // is no snapshot yet, so edits made during the fetch can only be
  // detected against the drafts as this call received them.
  function captureDispatchBaseline(): Record<string, DraftValue> {
    const out: Record<string, DraftValue> = {}
    for (const id of sectionIds) {
      for (const key of sections[id]) out[key] = draftValue(key)
    }
    return out
  }

  // The draft values to re-apply after a refresh lands, given the dispatch
  // baseline: every section dirty against the current snapshot (edits from
  // before or DURING the fetch) plus, for sections with no snapshot yet,
  // drift past the dispatch baseline. Re-applied after the caller
  // refreshes the drafts and re-snapshots, differing sections correctly
  // end dirty; untouched sections take the server's truth verbatim.
  function captureRefreshPreservation(
    dispatchBaseline: Record<string, DraftValue>,
  ): Record<string, DraftValue> {
    const preserve: Record<string, DraftValue> = {}
    Object.assign(preserve, captureUnsavedDrafts())
    for (const id of sectionIds) {
      if (sectionSnapshots.value[id]) continue // covered by the capture above
      for (const key of sections[id]) {
        const v = draftValue(key)
        if (!Object.is(v, dispatchBaseline[key])) preserve[key] = v
      }
    }
    return preserve
  }

  return {
    draftValue,
    applyDrafts,
    captureBaseline,
    captureDrift,
    captureUnsavedDrafts,
    captureDispatchBaseline,
    captureRefreshPreservation,
    snapshotSections,
    sectionDirty,
  }
}

// --- accessor-table binding helpers ---
// One-line bindings for the store's key↔draft table. Each helper keeps
// the coercion its keys used in the original handwritten table: the
// String/Number/Boolean casts, or a verbatim assign for the
// literal-union drafts.

export function textDraft(r: Ref<string>): DraftAccessor {
  return { get: () => r.value, set: (v) => (r.value = String(v)) }
}

export function numberDraft(r: Ref<number>): DraftAccessor {
  return { get: () => r.value, set: (v) => (r.value = Number(v)) }
}

export function booleanDraft(r: Ref<boolean>): DraftAccessor {
  return { get: () => r.value, set: (v) => (r.value = Boolean(v)) }
}

// Literal-union drafts (types narrower than DraftValue): the incoming
// value is stored verbatim — runtime-identical to the old `v as T` casts.
export function unionDraft<R extends DraftValue>(r: Ref<R>): DraftAccessor {
  return { get: () => r.value, set: (v) => (r.value = v as R) }
}

// A key inside a per-provider record (the base-URL / API-key maps the
// store keeps so switching providers never loses typed values). Reads
// through the ref each time: a refresh replaces the whole record.
export function recordTextDraft<K extends string>(
  r: Ref<Record<K, string>>,
  key: K,
): DraftAccessor {
  return { get: () => r.value[key], set: (v) => (r.value[key] = String(v)) }
}
