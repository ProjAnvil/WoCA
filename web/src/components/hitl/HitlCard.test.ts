// Characterization tests for HitlCard (UIUX audit P0-1): the ask-card form
// (option picking and free text), the permission trio (allow once / allow
// for session / deny), the args-body helpers (capArgs / estimateLines /
// safeJsonArgs) as observed through the rendered card, the timed-out state,
// and the store interaction of a session grant (same-rule-key sibling
// folding). They freeze the CURRENT behavior as a safety net for the
// upcoming card split — assert what is, not what should be.
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  answerRun: vi.fn(),
  listGrants: vi.fn(),
  revokeGrant: vi.fn(),
}))
vi.mock('../../api/client', () => ({ ...api }))

import i18n from '../../i18n'
import HitlCard from './HitlCard.vue'
import { useSessionStore } from '../../stores/sessions'
import type { InterruptCardData } from '../../types'

// A single-ask permission card (the same forward-compat shape the stack
// tests use): NS-keyed, one ask, and a session rule key per call.
function permCard(id: string, ns: string, over: Record<string, unknown> = {}): InterruptCardData {
  return {
    id,
    ns,
    kind: 'permission',
    timedOut: false,
    payload: {
      tool_name: 'Bash',
      tool_args: { command: `git ${id}` },
      reason: 'run',
      is_read_only: false,
      asks: [
        {
          call_id: id,
          tool_name: 'Bash',
          tool_args: { command: `git ${id}` },
          reason: 'run',
          origin: 'main',
          session_rule_key: `bash:git ${id}*`,
          ...over,
        },
      ],
    },
  }
}

function askCard(id: string, questions: unknown[], ns = ''): InterruptCardData {
  return { id, ns, kind: 'ask', timedOut: false, payload: { questions } }
}

// Mounts one card while the store holds the full parked list — the card's
// answer clicks go through store.answerCards, which needs runId + cards.
function mountCard(card: InterruptCardData, parked: InterruptCardData[] = [card]) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const store = useSessionStore()
  store.seed(
    [{ id: 'session-1', title: 'S', updatedAt: '', loaded: true, workspace: '', workspaceName: '' }],
    { 'session-1': [] },
  )
  store.interrupt['session-1'] = parked
  store.runId['session-1'] = 'run-1'
  const w = mount(HitlCard, { props: { card, now: Date.now() }, global: { plugins: [i18n, pinia] } })
  return { w, store }
}

const flush = async (w: { vm: { $nextTick: () => Promise<void> } }) => {
  await Promise.resolve()
  await Promise.resolve()
  await w.vm.$nextTick()
}

type BtnWrapper = {
  text(): string
  attributes(name: string): string | undefined
  trigger(event: string): Promise<void>
}

// Finds an action button by its localized label (the ask-card pair has no
// testids; the permission trio does but this keeps one lookup style).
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

describe('ask card form', () => {
  it('renders each question: given or fallback header, radio vs checkbox options, descriptions', () => {
    const questions = [
      {
        header: 'Deploy target',
        question: 'Where should the build land?',
        options: [
          { label: 'staging', description: 'safe preview' },
          { label: 'production', description: 'go live' },
        ],
      },
      { question: 'Pick extras', multi_select: true, options: [{ label: 'cache' }, { label: 'verbose' }] },
    ]
    const { w } = mountCard(askCard('ask-1', questions))
    const blocks = w.findAll('.question-block')
    expect(blocks).toHaveLength(2)
    expect(blocks[0].get('.question-header').text()).toBe('Deploy target')
    // A missing header degrades to the localized "Question n".
    expect(blocks[1].get('.question-header').text()).toBe(i18n.global.t('chat.questionN', { index: 2 }))
    expect(blocks[0].get('.question-text').text()).toBe('Where should the build land?')
    // Single-select renders radios, multi-select checkboxes, namespaced per question.
    const radios = blocks[0].findAll('input')
    expect(radios.map((r) => r.attributes('type'))).toEqual(['radio', 'radio'])
    expect(radios[0].attributes('name')).toBe('hask-1-q0')
    const boxes = blocks[1].findAll('input')
    expect(boxes.map((b) => b.attributes('type'))).toEqual(['checkbox', 'checkbox'])
    expect(boxes[1].attributes('name')).toBe('hask-1-q1')
    // Option labels and descriptions both render.
    expect(blocks[0].text()).toContain('safe preview')
    expect(blocks[1].text()).toContain('verbose')
  })

  it('single-select replaces the choice; multi-select toggles members independently', async () => {
    const questions = [
      { question: 'one', options: [{ label: 'a' }, { label: 'b' }] },
      { question: 'two', multi_select: true, options: [{ label: 'x' }, { label: 'y' }] },
    ]
    const { w } = mountCard(askCard('ask-1', questions))
    const [r0, r1] = w.findAll('.question-block')[0].findAll('input')
    const [c0, c1] = w.findAll('.question-block')[1].findAll('input')
    await r0.trigger('change')
    expect(isChecked(r0)).toBe(true)
    await r1.trigger('change')
    // Radio semantics: the latest pick wins, the earlier one is released.
    expect(isChecked(r0)).toBe(false)
    expect(isChecked(r1)).toBe(true)
    // Checkboxes accumulate and deselect individually.
    await c0.trigger('change')
    await c1.trigger('change')
    expect(isChecked(c0)).toBe(true)
    expect(isChecked(c1)).toBe(true)
    await c0.trigger('change')
    expect(isChecked(c0)).toBe(false)
    expect(isChecked(c1)).toBe(true)
  })

  it('a free-text question renders a field and submits the typed string', async () => {
    const { w } = mountCard(askCard('ask-1', [{ header: 'Color', question: 'Favorite color?' }]))
    const field = w.get('input.field')
    expect(field.attributes('placeholder')).toBe(i18n.global.t('chat.answerPlaceholder'))
    await field.setValue('teal')
    expect((field.element as HTMLInputElement).value).toBe('teal')
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await flush(w)
    // Flat legacy ask card: the answer key is the card id, one answer line.
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'ask-1', value: { answers: ['teal'] } }],
    })
  })

  it('submit maps each question to its comma-joined selection; unanswered ones become empty strings', async () => {
    const questions = [
      { question: 'q1', multi_select: true, options: [{ label: 'alpha' }, { label: 'beta' }] },
      { question: 'q2', options: [{ label: 'gamma' }] },
    ]
    const { w } = mountCard(askCard('ask-1', questions))
    const boxes = w.findAll('.question-block')[0].findAll('input')
    await boxes[0].trigger('change')
    await boxes[1].trigger('change')
    // q2 stays unanswered on purpose.
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'ask-1', value: { answers: ['alpha, beta', ''] } }],
    })
  })

  it('cancel answers with an empty list (the per-card cancel ruling)', async () => {
    const { w } = mountCard(askCard('ask-1', [{ question: 'q', options: [{ label: 'a' }] }]))
    await actionBtn(w, i18n.global.t('chat.requestCancelled')).trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'ask-1', value: { answers: [] } }],
    })
  })

  it('disables both ask actions while an answer is in flight, re-enables after it lands', async () => {
    let release!: () => void
    api.answerRun.mockReturnValueOnce(new Promise<void>((r) => (release = r)))
    const { w } = mountCard(askCard('ask-1', [{ question: 'q', options: [{ label: 'a' }] }]))
    await actionBtn(w, i18n.global.t('chat.submit')).trigger('click')
    expect(actionBtn(w, i18n.global.t('chat.submit')).attributes('disabled')).toBeDefined()
    expect(actionBtn(w, i18n.global.t('chat.requestCancelled')).attributes('disabled')).toBeDefined()
    release()
    // The resolved answer flows back through the pinia-wrapped action —
    // waitFor (store-test precedent) rides out the extra promise hops.
    await vi.waitFor(() => {
      expect(actionBtn(w, i18n.global.t('chat.submit')).attributes('disabled')).toBeUndefined()
    })
  })

  it('a single-ask envelope takes its questions from the ask, not the flat payload', () => {
    const card: InterruptCardData = {
      id: 'env-1',
      ns: '',
      kind: 'ask',
      timedOut: false,
      payload: {
        questions: [{ question: 'flat question?' }],
        asks: [
          {
            call_id: 'call-99',
            tool_name: 'AskUserQuestion',
            origin: 'main',
            questions: [{ header: 'Via ask', question: 'envelope question?' }],
          },
        ],
      },
    }
    const { w } = mountCard(card)
    expect(w.text()).toContain('envelope question?')
    expect(w.text()).not.toContain('flat question?')
  })
})

describe('permission card actions', () => {
  it('allow-once posts an allow decision for the card ask', async () => {
    const { w } = mountCard(permCard('call-aaaa', 'approval:se1'))
    await flush(w)
    await w.get('[data-testid="hitl-allow-call-aaaa"]').trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'approval:se1', value: { decisions: { 'call-aaaa': { outcome: 'allow' } } } }],
    })
  })

  it('allow-for-session posts the session grant; the card previews the rule key line and full-args tooltip', async () => {
    const { w } = mountCard(
      permCard('call-aaaa', 'approval:se1', { tool_args: { command: 'git push --force origin main' } }),
    )
    await flush(w)
    const key = w.get('[data-testid="hitl-rule-key-call-aaaa"]')
    expect(key.text()).toContain('bash:git call-aaaa*')
    // The wildcard pattern alone hides the command; the tooltip spells out
    // the full args a session grant would allowlist.
    expect(key.attributes('title')).toContain('git push --force origin main')
    await w.get('[data-testid="hitl-grant-session-call-aaaa"]').trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'approval:se1', value: { decisions: { 'call-aaaa': { outcome: 'allow', grant: 'session' } } } }],
    })
  })

  it('deny posts a deny decision; the aria-label names origin and tool', async () => {
    const { w } = mountCard(permCard('call-aaaa', 'approval:se1'))
    await flush(w)
    const deny = w.get('[data-testid="hitl-deny-call-aaaa"]')
    expect(deny.attributes('aria-label')).toBe(`${i18n.global.t('chat.denyRequest')} · main · Bash`)
    await deny.trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'approval:se1', value: { decisions: { 'call-aaaa': { outcome: 'deny' } } } }],
    })
  })

  it('a legacy flat card (no asks) answers with the approve flag and offers no session grant', async () => {
    const card: InterruptCardData = {
      id: 'call-bbbb',
      ns: 'subagent:researcher-ad33:se2',
      kind: 'permission',
      payload: {
        subagent: 'researcher',
        tool_name: 'WebFetch',
        tool_args: { url: 'https://example.com' },
        reason: 'docs',
        is_read_only: true,
      },
    }
    const { w } = mountCard(card)
    await flush(w)
    expect(w.find('[data-testid="hitl-grant-session-call-bbbb"]').exists()).toBe(false)
    expect(w.find('[data-testid="hitl-rule-key-call-bbbb"]').exists()).toBe(false)
    await w.get('[data-testid="hitl-deny-call-bbbb"]').trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'subagent:researcher-ad33:se2', value: { approve: false } }],
    })
  })
})

describe('args body: capArgs / estimateLines / safeJsonArgs', () => {
  it('caps args past 2048 chars with an ellipsis (payload safety)', () => {
    const { w } = mountCard(permCard('call-aaaa', 'approval:se1', { args_summary: 'a'.repeat(3000) }))
    const pre = w.get('pre.hitl-tool-args')
    expect(pre.text()).toBe('a'.repeat(2048) + '…')
    // Long args still start collapsed.
    expect(pre.classes()).toContain('is-collapsed')
  })

  it('shows the expand toggle only past 8 estimated wrapped lines (28 chars per line)', () => {
    // 224 chars = exactly 8 wrapped lines of 28: at the cap, no toggle.
    const at = mountCard(permCard('call-aaaa', 'approval:se1', { args_summary: 'x'.repeat(224) }))
    expect(at.w.find('[data-testid="hitl-args-toggle-call-aaaa"]').exists()).toBe(false)
    // One more char crosses to 9 estimated lines: the toggle appears.
    const over = mountCard(permCard('call-bbbb', 'approval:se2', { args_summary: 'x'.repeat(225) }))
    expect(over.w.find('[data-testid="hitl-args-toggle-call-bbbb"]').exists()).toBe(true)
  })

  it('counts explicit newlines too: nine short lines overflow, eight do not', () => {
    const lines = (n: number) => Array.from({ length: n }, (_, i) => `l${i}`).join('\n')
    const nine = mountCard(permCard('call-aaaa', 'approval:se1', { args_summary: lines(9) }))
    expect(nine.w.find('[data-testid="hitl-args-toggle-call-aaaa"]').exists()).toBe(true)
    const eight = mountCard(permCard('call-bbbb', 'approval:se2', { args_summary: lines(8) }))
    expect(eight.w.find('[data-testid="hitl-args-toggle-call-bbbb"]').exists()).toBe(false)
  })

  it('the toggle expands and re-collapses: aria-expanded, label and pre class flip', async () => {
    const { w } = mountCard(permCard('call-aaaa', 'approval:se1', { args_summary: 'y'.repeat(400) }))
    const toggle = w.get('[data-testid="hitl-args-toggle-call-aaaa"]')
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(toggle.text()).toBe(i18n.global.t('chat.expandArgs'))
    expect(w.get('pre.hitl-tool-args').classes()).toContain('is-collapsed')
    await toggle.trigger('click')
    expect(w.get('[data-testid="hitl-args-toggle-call-aaaa"]').attributes('aria-expanded')).toBe('true')
    expect(w.get('[data-testid="hitl-args-toggle-call-aaaa"]').text()).toBe(i18n.global.t('chat.collapseArgs'))
    expect(w.get('pre.hitl-tool-args').classes()).not.toContain('is-collapsed')
    await w.get('[data-testid="hitl-args-toggle-call-aaaa"]').trigger('click')
    expect(w.get('pre.hitl-tool-args').classes()).toContain('is-collapsed')
  })

  it('serializes tool_args as pretty JSON; missing args render {}, unserializable args render no body', () => {
    // No args_summary: the body is safeJsonArgs(tool_args), 2-space indented.
    const { w } = mountCard(permCard('call-aaaa', 'approval:se1', { tool_args: { command: 'git status' } }))
    expect(w.get('pre.hitl-tool-args').text()).toBe(JSON.stringify({ command: 'git status' }, null, 2))
    // No tool_args at all: the ?? {} fallback renders an empty JSON object.
    const bare: InterruptCardData = {
      id: 'call-dddd',
      ns: '',
      kind: 'permission',
      timedOut: false,
      payload: { tool_name: 'Bash', reason: 'run', is_read_only: true },
    }
    const bareMount = mountCard(bare)
    expect(bareMount.w.get('pre.hitl-tool-args').text()).toBe('{}')
    // JSON.stringify throws on BigInt: safeJsonArgs returns '' and the
    // v-if="argsText" guard renders no args body at all.
    const bad: InterruptCardData = {
      id: 'call-cccc',
      ns: '',
      kind: 'permission',
      timedOut: false,
      payload: { tool_name: 'Bash', reason: 'run', is_read_only: false, tool_args: { n: 1n } },
    }
    const badMount = mountCard(bad)
    expect(badMount.w.find('pre.hitl-tool-args').exists()).toBe(false)
  })
})

describe('timed-out cards', () => {
  it('a timed-out permission card shows the timeout state instead of any action', () => {
    const card: InterruptCardData = { ...permCard('call-aaaa', 'approval:se1'), timedOut: true }
    const { w } = mountCard(card)
    expect(w.get('.hitl-card').classes()).toContain('is-timed-out')
    expect(w.get('.hitl-card-state').text()).toBe(i18n.global.t('chat.requestTimedOut'))
    // The whole action row is gone — no allow/deny/session to click.
    expect(w.find('.interrupt-actions').exists()).toBe(false)
    expect(w.find('[data-testid="hitl-allow-call-aaaa"]').exists()).toBe(false)
  })

  it('a timed-out ask card drops the submit/cancel pair too', () => {
    const card: InterruptCardData = {
      ...askCard('ask-1', [{ question: 'q', options: [{ label: 'a' }] }]),
      timedOut: true,
    }
    const { w } = mountCard(card)
    expect(w.find('.interrupt-actions').exists()).toBe(false)
    expect(w.get('.hitl-card-state').text()).toBe(i18n.global.t('chat.requestTimedOut'))
  })
})

describe('store interaction: session grants fold siblings', () => {
  it('a session-grant click optimistically drops same-rule-key sibling cards from the parked list', async () => {
    const mk = (id: string, ns: string, rule: string) =>
      permCard(id, ns, { session_rule_key: rule, tool_args: { command: `git ${id}` } })
    const granted = mk('call-aaaa', 'approval:se1', 'bash:git push*')
    const sibling = mk('call-bbbb', 'approval:se2', 'bash:git push*')
    const unrelated = mk('call-cccc', 'approval:se3', 'bash:git status*')
    const { w, store } = mountCard(granted, [granted, sibling, unrelated])
    await flush(w)
    await w.get('[data-testid="hitl-grant-session-call-aaaa"]').trigger('click')
    await flush(w)
    expect(api.answerRun).toHaveBeenCalledWith('run-1', {
      answers: [{ key: 'approval:se1', value: { decisions: { 'call-aaaa': { outcome: 'allow', grant: 'session' } } } }],
    })
    // The answered card AND the same-rule sibling are removed from the
    // parked list; only the unrelated card re-parks.
    expect(store.interrupt['session-1']?.map((c) => c.ns)).toEqual(['approval:se3'])
  })
})
