import { ref } from 'vue'

/**
 * Ask-form selection state, shared by the HITL card stack (HitlCard via
 * HitlAskForm) and the legacy InterruptModal: per question index, the
 * picked option labels — or the free-text answer as a single-member array.
 * Both faces submit the same comma-joined body, so the mapping lives here
 * once instead of drifting between the two renderers.
 */
export function useAskAnswers() {
  const selected = ref<Record<number, string[]>>({})

  /** Radio semantics replace the pick; checkboxes toggle members independently. */
  function toggleOption(qi: number, label: string, multi: boolean) {
    const cur = selected.value[qi] ?? []
    if (multi) {
      selected.value[qi] = cur.includes(label) ? cur.filter((l) => l !== label) : [...cur, label]
    } else {
      selected.value[qi] = [label]
    }
  }

  /** A free-text field holds one answer line (the typed string in [0]). */
  function onFreeText(qi: number, e: Event) {
    selected.value[qi] = [(e.target as HTMLInputElement).value]
  }

  /** The submit body: one comma-joined line per question; unanswered ones are empty strings. */
  function answersOf(questionCount: number): string[] {
    return Array.from({ length: questionCount }, (_, i) => (selected.value[i] ?? []).join(', '))
  }

  /** Clears the pending picks (a fresh interrupt starts unanswered). */
  function reset() {
    selected.value = {}
  }

  return { selected, toggleOption, onFreeText, answersOf, reset }
}
