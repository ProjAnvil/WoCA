import type { Ref } from 'vue'
import type { CardAnswerEntry, Interrupt, InterruptCardData, RunStatus } from '../../types'
import { asksOf, hitlCardKey } from '../../lib/hitl'
import { toErrorMessage } from '../../lib/errors'
import * as api from '../../api/client'

export interface HitlDeps {
  demo: Ref<boolean>
  activeId: Ref<string>
  runId: Ref<Record<string, string>>
  interrupt: Ref<Record<string, InterruptCardData[] | null>>
  status: Ref<Record<string, RunStatus>>
  error: Ref<Record<string, string>>
  // The legacy single-card view of the parked cards (the orchestrator's
  // activeInterrupt computed) — answerInterrupt answers through its shape.
  activeInterrupt: Ref<Interrupt | null>
}

/*
 * HITL plane: answering parked interrupt cards — the legacy scalar body
 * (answerInterrupt, kept for InterruptModal) and the list-form NS-keyed
 * answers (answerCards), including the session-grant sibling collapse that
 * mirrors the server's re-park rules.
 */
export function createHitlAnswers(deps: HitlDeps) {
  const { demo, activeId, runId, interrupt, status, error, activeInterrupt } = deps

  async function answerInterrupt(approve: boolean, answers?: string[]) {
    const sid = activeId.value
    const rid = runId.value[sid]
    const cards = interrupt.value[sid]
    if (!cards?.length) return
    const intr = activeInterrupt.value
    // Demo mode (no live run): just clear the interrupt.
    if (!rid || demo.value) {
      interrupt.value[sid] = null
      status.value[sid] = 'done'
      return
    }
    try {
      const body = intr?.kind === 'ask' ? { answers: answers ?? [] } : { approve }
      await api.answerRun(rid, body)
      interrupt.value[sid] = null
      status.value[sid] = 'running'
    } catch (e) {
      error.value[sid] = toErrorMessage(e)
      status.value[sid] = 'error'
      interrupt.value[sid] = null
    }
  }

  // answerCards answers a subset of the parked cards with the list-form body
  // {answers: [{key, value}]} (Task 8 contract): entries address cards by
  // their NS-keyed answer key; cards without an entry re-park server-side,
  // so the optimistic removal only drops what this call answered.
  async function answerCards(entries: CardAnswerEntry[]) {
    const sid = activeId.value
    const rid = runId.value[sid]
    const cards = interrupt.value[sid]
    if (!cards?.length || !entries.length) return
    if (!rid || demo.value) {
      interrupt.value[sid] = null
      status.value[sid] = 'done'
      return
    }
    try {
      await api.answerRun(rid, { answers: entries })
      const answered = new Set(entries.map((e) => e.key))
      // A session-grant entry collapses the server's same-rule-key siblings
      // (their ask decisions predate the grant): mirror that here so the
      // optimistic remainder matches what actually re-parks.
      const grantedKeys = new Set<string>()
      for (const e of entries) {
        const dec = (e.value as { decisions?: Record<string, { grant?: string }> })?.decisions ?? {}
        const card = cards.find((c) => hitlCardKey(c) === e.key)
        for (const a of asksOf(card ?? ({ payload: {} } as never))) {
          if (dec[a.call_id]?.grant === 'session' && a.session_rule_key) {
            grantedKeys.add(a.session_rule_key)
          }
        }
      }
      const rest = cards.filter((c) => {
        if (answered.has(hitlCardKey(c))) return false
        if (!grantedKeys.size) return true
        const asks = asksOf(c)
        return !(asks.length && asks.every((a) => a.session_rule_key && grantedKeys.has(a.session_rule_key)))
      })
      if (rest.length) {
        interrupt.value[sid] = rest
      } else {
        interrupt.value[sid] = null
        status.value[sid] = 'running'
      }
    } catch (e) {
      // The parked cards stay for retry; the failing card surfaces the
      // error inline (HitlCard) and the session error channel records it.
      error.value[sid] = toErrorMessage(e)
      throw e
    }
  }

  return { answerInterrupt, answerCards }
}

export type HitlAnswers = ReturnType<typeof createHitlAnswers>
