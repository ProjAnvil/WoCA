// Characterization tests for InterruptModal (UIUX audit P0-1): the legacy
// single-card render face — its visibility rule (only pure legacy pauses;
// multi-card and NS-keyed pauses belong to the HitlStack), the ask form
// (selected / toggleOption / onFreeText / submitAnswers / skip), the
// selection reset when a new interrupt arrives, and the permission
// approve/deny pair. Frozen as-is as a safety net for the upcoming split.
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  answerRun: vi.fn(),
  listGrants: vi.fn(),
  revokeGrant: vi.fn(),
}))
vi.mock('../api/client', () => ({ ...api }))

import i18n from '../i18n'
import InterruptModal from './InterruptModal.vue'
import { useSessionStore } from '../stores/sessions'
import type { InterruptCardData } from '../types'

const askCard = (questions: unknown[]): InterruptCardData =>
  ({ id: '', ns: '', kind: 'ask', payload: { questions } })

// Seeds the store with a parked pause (the modal reads activeInterrupt) and
// a live run id so answers POST instead of the demo-mode local clear.
function mountModal(cards: InterruptCardData[] | null) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const store = useSessionStore()
  store.seed(
    [{ id: 'session-1', title: 'S', updatedAt: '', loaded: true, workspace: '', workspaceName: '' }],
    { 'session-1': [] },
  )
  store.interrupt['session-1'] = cards
  store.runId['session-1'] = 'run-1'
  const w = mount(InterruptModal, { global: { plugins: [i18n, pinia] } })
  return { w, store }
}

// Flushes the async answerInterrupt chain plus the overlay's leave
// transition (no real CSS in happy-dom, so it resolves after a frame).
const settle = async (w: { vm: { $nextTick: () => Promise<void> } }) => {
  await Promise.resolve()
  await Promise.resolve()
  await w.vm.$nextTick()
  await new Promise((r) => setTimeout(r, 30))
  await w.vm.$nextTick()
}

type BtnWrapper = {
  text(): string
  attributes(name: string): string | undefined
  trigger(event: string): Promise<void>
}

// Finds an action button by its localized label (the modal has no testids).
const actionBtn = (w: { findAll(sel: string): BtnWrapper[] }, label: string) => {
  const btn = w.findAll('.interrupt-actions button').find((b) => b.text() === label)
  expect(btn, `missing action button "${label}"`).toBeTruthy()
  return btn as BtnWrapper
}

const isChecked = (i: { element: Element }) => (i.element as HTMLInputElement).checked

beforeEach(() => {
  vi.clearAllMocks()
  api.answerRun.mockReset().mockResolvedValue(undefined)
  api.listGrants.mockReset().mockResolvedValue({ grants: [] })
})

describe('modal visibility (the legacy slot)', () => {
  it('stays hidden without a pure legacy single-card pause', () => {
    const none = mountModal(null)
    expect(none.w.find('.overlay').exists()).toBe(false)
    // NS-keyed cards are stack territory, not modal territory.
    const nsKeyed = mountModal([
      {
        id: 'call-aaaa',
        ns: 'approval:se1',
        kind: 'permission',
        payload: { tool_name: 'Bash', tool_args: {}, reason: '', is_read_only: false },
      },
    ])
    expect(nsKeyed.w.find('.overlay').exists()).toBe(false)
    // So are multi-card pauses (even legacy-shaped ones).
    const multi = mountModal([askCard([{ question: 'a' }]), askCard([{ question: 'b' }])])
    expect(multi.w.find('.overlay').exists()).toBe(false)
  })
})

describe('ask form rendering', () => {
  it('renders the input title, question headers (with fallback), radio/checkbox options and free-text fields', () => {
    const questions = [
      {
        header: 'Deploy',
        question: 'Ship where?',
        options: [
          { label: 'staging', description: 'safe' },
          { label: 'prod' },
        ],
      },
      { question: 'Notes?' },
      { question: 'Extras?', multi_select: true, options: [{ label: 'cache' }, { label: 'verbose' }] },
    ]
    const { w } = mountModal([askCard(questions)])
    expect(w.get('.card-title').text()).toBe(i18n.global.t('chat.inputTitle'))
    const blocks = w.findAll('.question-block')
    expect(blocks).toHaveLength(3)
    expect(blocks[0].get('.question-header').text()).toBe('Deploy')
    expect(blocks[1].get('.question-header').text()).toBe(i18n.global.t('chat.questionN', { index: 2 }))
    const radios = blocks[0].findAll('input')
    expect(radios.map((r) => r.attributes('type'))).toEqual(['radio', 'radio'])
    expect(radios[0].attributes('name')).toBe('q0')
    expect(blocks[2].findAll('input').map((b) => b.attributes('type'))).toEqual(['checkbox', 'checkbox'])
    // A question without options renders the free-text field.
    const field = blocks[1].get('input.field')
    expect(field.attributes('placeholder')).toBe(i18n.global.t('chat.answerPlaceholder'))
    // ask-kind pauses show exactly the skip/submit pair.
    expect(w.findAll('.interrupt-actions button')).toHaveLength(2)
  })

  it('single-select replaces the choice; multi-select toggles members independently', async () => {
    const questions = [
      { question: 'one', options: [{ label: 'a' }, { label: 'b' }] },
      { question: 'two', multi_select: true, options: [{ label: 'x' }, { label: 'y' }] },
    ]
    const { w } = mountModal([askCard(questions)])
    const [r0, r1] = w.findAll('.question-block')[0].findAll('input')
    const [c0, c1] = w.findAll('.question-block')[1].findAll('input')
    await r0.trigger('change')
    expect(isChecked(r0)).toBe(true)
    await r1.trigger('change')
    expect(isChecked(r0)).toBe(false)
    expect(isChecked(r1)).toBe(true)
    await c0.trigger('change')
    await c1.trigger('change')
    expect(isChecked(c0)).toBe(true)
    expect(isChecked(c1)).toBe(true)
    await c0.trigger('change')
    expect(isChecked(c0)).toBe(false)
    expect(isChecked(c1)).toBe(true)
  })
})

describe('ask answering', () => {
  it('a free-text answer submits the typed string and clears the pause', async () => {
    const { w, store } = mountModal([askCard([{ header: 'Color', question: 'Favorite?' }])])
    await w.get('input.field').setValue('teal')
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await settle(w)
    // Legacy ask body: a flat answers array (no per-card entries).
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { answers: ['teal'] })
    expect(store.interrupt['session-1']).toBeNull()
    expect(w.find('.overlay').exists()).toBe(false)
  })

  it('submit joins each question selection with ", "; unanswered ones become empty strings', async () => {
    const questions = [
      { question: 'q1', multi_select: true, options: [{ label: 'alpha' }, { label: 'beta' }] },
      { question: 'q2', options: [{ label: 'gamma' }] },
    ]
    const { w } = mountModal([askCard(questions)])
    const boxes = w.findAll('.question-block')[0].findAll('input')
    await boxes[0].trigger('change')
    await boxes[1].trigger('change')
    // q2 stays unanswered on purpose.
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await settle(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { answers: ['alpha, beta', ''] })
  })

  it('skip answers an empty list and clears the pause', async () => {
    const { w, store } = mountModal([askCard([{ question: 'q', options: [{ label: 'a' }] }])])
    await actionBtn(w, i18n.global.t('chat.skip')).trigger('click')
    await settle(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { answers: [] })
    expect(store.interrupt['session-1']).toBeNull()
    expect(w.find('.overlay').exists()).toBe(false)
  })

  it('a replaced interrupt resets the pending selections', async () => {
    const questions = [{ question: 'q', options: [{ label: 'a' }] }]
    const { w, store } = mountModal([askCard(questions)])
    await w.findAll('.question-block')[0].findAll('input')[0].trigger('change')
    // The server re-parks the same question shape as a fresh pause.
    store.interrupt['session-1'] = [askCard(questions)]
    await settle(w)
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await settle(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { answers: [''] })
  })

  it('a failed submit still dismisses the pause (the legacy path has no inline retry)', async () => {
    api.answerRun.mockRejectedValueOnce(new Error('boom'))
    const { w, store } = mountModal([askCard([{ header: 'Color', question: 'Favorite?' }])])
    await w.get('input.field').setValue('teal')
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await settle(w)
    // The store clears the interrupt in its catch block too, so the modal
    // closes and the error lands in the session error channel — unlike the
    // HitlCard path, which keeps its card parked for retry.
    expect(store.interrupt['session-1']).toBeNull()
    expect(store.activeError).toContain('boom')
    expect(w.find('.overlay').exists()).toBe(false)
  })
})

describe('legacy permission pause', () => {
  it('renders title, reason and raw args; deny/allow post the approve flag', async () => {
    const payload = { tool_name: 'Bash', tool_args: { command: 'git push' }, reason: 'pushing', is_read_only: false }
    const { w } = mountModal([{ id: '', ns: '', kind: 'permission', payload }])
    expect(w.get('.card-title').text()).toBe(i18n.global.t('chat.permissionTitle'))
    expect(w.get('.intr-reason').text()).toBe('pushing')
    // Raw JSON dump of the args (no truncation/collapse on this legacy face).
    expect(w.get('pre.tool-args').text()).toBe(JSON.stringify({ command: 'git push' }, null, 2))
    await actionBtn(w, i18n.global.t('chat.deny')).trigger('click')
    await settle(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { approve: false })

    const allow = mountModal([{ id: '', ns: '', kind: 'permission', payload }])
    await actionBtn(allow.w, i18n.global.t('chat.allow')).trigger('click')
    await settle(allow.w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', { approve: true })
  })
})
