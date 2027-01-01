import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import WorkflowCard from './WorkflowCard.vue'
import i18n from '../i18n'
import { getWorkflowStatus, type WorkflowSnapshot } from '../api/workflow'

// The workflow card: the run's live observation surface. What matters is
// the poll contract (poll only while the tool call runs, one settled
// read), the node rows with their states, and the settled card's report
// from the persisted result — the snapshot is process-live and never
// survives a reload. The api module is mocked at the boundary; the
// session store stub gives the poll a fixed session id.
vi.mock('../api/workflow', () => ({ getWorkflowStatus: vi.fn() }))
const fetchStatus = vi.mocked(getWorkflowStatus)

vi.mock('../stores/sessions', () => ({
  useSessionStore: () => ({ activeId: 'sess-1' }),
}))

function snapshot(partial: Partial<WorkflowSnapshot> = {}): WorkflowSnapshot {
  return {
    run_id: 'wf-1',
    name: 'review sweep',
    state: 'running',
    nodes: [
      { id: 'survey', type: 'task', label: 'surveyor', state: 'settled' },
      { id: 'review', type: 'task', label: 'rev-a', state: 'running' },
      { id: 'check', type: 'command', label: 'make', state: 'pending' },
      { id: 'out', type: 'report', label: 'report', state: 'pending' },
    ],
    settled: 1,
    total: 4,
    ...partial,
  }
}

function mountCard(props: { name?: string; running?: boolean; result?: string } = {}) {
  return mount(WorkflowCard, {
    props: { name: props.name ?? '', running: props.running ?? false, result: props.result },
    global: { plugins: [i18n, createPinia()] },
  })
}

beforeEach(() => {
  fetchStatus.mockReset()
})

describe('WorkflowCard', () => {
  it('polls while the call runs and renders the node rows with states', async () => {
    fetchStatus.mockResolvedValue(snapshot())
    const w = mountCard({ running: true })
    await Promise.resolve()
    expect(fetchStatus).toHaveBeenCalledWith('sess-1')
    const rows = w.findAll('.workflow-node')
    expect(rows).toHaveLength(4)
    expect(rows[0].attributes('data-state')).toBe('settled')
    expect(rows[1].attributes('data-state')).toBe('running')
    expect(rows[0].text()).toContain('surveyor')
    // The header carries the graph name from the snapshot and the
    // settled/total counter.
    expect(w.find('.w-collapse-head').text()).toContain('review sweep')
    expect(w.find('.w-collapse-head').text()).toContain('1/4')
  })

  it('falls back to the args name and the running meta before any snapshot', async () => {
    fetchStatus.mockRejectedValue(new Error('404'))
    const w = mountCard({ name: 'tiny', running: true })
    await Promise.resolve()
    expect(w.find('.w-collapse-head').text()).toContain('tiny')
    expect(w.findAll('.workflow-node')).toHaveLength(0)
  })

  it('shows the report from the persisted result once settled (reload parity)', async () => {
    fetchStatus.mockResolvedValue(snapshot({ state: 'settled', settled: 4 }))
    const w = mountCard({ running: false, result: 'two findings, both verified' })
    await Promise.resolve()
    // One settled read for the node rows, then no polling.
    expect(fetchStatus).toHaveBeenCalledTimes(1)
    expect(w.find('.workflow-report').text()).toContain('two findings, both verified')
  })

  it('renders the failure text when the run failed', async () => {
    fetchStatus.mockResolvedValue(
      snapshot({ state: 'failed', nodes: [{ id: 'a', type: 'task', label: 'w', state: 'failed' }], error: 'task "a": boom' }),
    )
    const w = mountCard({ running: true })
    await Promise.resolve()
    expect(w.find('.workflow-error').text()).toContain('boom')
    expect(w.find('.workflow-node[data-state="failed"]').exists()).toBe(true)
  })
})
