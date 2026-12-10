// The scheduled-tasks panel: data-state machine (loading / unavailable /
// empty / table), the create dialog's validation and submit paths, the
// toggle, and delete behind the confirm dialog (cancel → no request).
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import i18n from '../i18n'
import { ApiError } from '../api/transport'
import ScheduledPanel from './ScheduledPanel.vue'
import { useScheduledStore } from '../stores/scheduled'
import { useConfirmStore } from '../stores/confirm'
import { useSessionStore } from '../stores/sessions'
import type { ScheduledTask } from '../types'

const api = vi.hoisted(() => ({
  getScheduledTasks: vi.fn(),
  createScheduledTask: vi.fn(),
  updateScheduledTask: vi.fn(),
  deleteScheduledTask: vi.fn(),
}))
vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  ...api,
}))

const task = (over: Partial<ScheduledTask> = {}): ScheduledTask => ({
  id: 'scht-1', session_id: 'sess-1', name: 'nightly', prompt: 'run checks',
  spec: '0 2 * * *', due_at: '', enabled: true,
  next_fire_at: '2026-12-07T02:00:00Z', last_fired_at: '2026-12-06T02:00:00Z',
  created_at: '2026-12-06T09:00:00Z',
  ...over,
})

let scheduled: ReturnType<typeof useScheduledStore>
let confirm: ReturnType<typeof useConfirmStore>

async function mountPanel() {
  scheduled = useScheduledStore()
  confirm = useConfirmStore()
  const sessions = useSessionStore()
  sessions.sessions.push({
    id: 'sess-1', title: 'work session', updatedAt: '', loaded: false,
    workspace: '/tmp/w', workspaceName: 'w',
  })
  scheduled.openPanel()
  // Mount against the ACTIVE pinia (set in beforeEach) so the component and
  // the test share store instances — the ScheduledTab test's pattern.
  const w = mount(ScheduledPanel, { global: { plugins: [i18n] } })
  await vi.waitFor(() => expect(scheduled.status).not.toBe('loading'))
  return w
}

describe('ScheduledPanel', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  it('renders the table with schedule, fires and paused state', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    const w = await mountPanel()
    expect(w.text()).toContain('nightly')
    expect(w.text()).toContain('0 2 * * *')
    expect(w.text()).not.toContain('scheduled.paused')
    const paused = task({ enabled: false, id: 'scht-2', name: 'old' })
    api.getScheduledTasks.mockResolvedValue({ tasks: [task(), paused], server_time: 'now' })
    await scheduled.load()
    await vi.waitFor(() => expect(w.text()).toContain('old'))
    expect(w.text()).toContain(i18n.global.t('scheduled.paused'))
  })

  it('renders unavailable (501) instead of an empty panel', async () => {
    api.getScheduledTasks.mockRejectedValue(new ApiError('no', 'S-B-0501'))
    const w = await mountPanel()
    await vi.waitFor(() => expect(scheduled.status).toBe('unavailable'))
    expect(w.text()).toContain(i18n.global.t('scheduled.unavailable'))
  })

  it('renders the empty state', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    const w = await mountPanel()
    await vi.waitFor(() => expect(w.text()).toContain(i18n.global.t('scheduled.empty')))
  })

  it('creates a task through the dialog', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    api.createScheduledTask.mockResolvedValue({ task: task() })
    const w = await mountPanel()
    await w.find('[data-testid="scheduled-new"]').trigger('click')
    await w.find('[data-testid="scheduled-prompt"]').setValue('check the build')
    await w.find('[data-testid="scheduled-cron"]').setValue('*/10 * * * *')
    await w.find('[data-testid="scheduled-save"]').trigger('submit')
    await vi.waitFor(() =>
      expect(api.createScheduledTask).toHaveBeenCalledWith({
        session_id: 'sess-1', name: '', prompt: 'check the build', spec: '*/10 * * * *',
      }))
    await vi.waitFor(() => expect(w.find('.task-dialog').exists()).toBe(false))
  })

  it('blocks submit on a missing prompt or cron', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    const w = await mountPanel()
    await w.find('[data-testid="scheduled-new"]').trigger('click')
    await w.find('[data-testid="scheduled-save"]').trigger('submit')
    expect(api.createScheduledTask).not.toHaveBeenCalled()
    expect(w.find('[role="alert"]').text()).toBeTruthy()
    await w.find('[data-testid="scheduled-prompt"]').setValue('p')
    await w.find('[data-testid="scheduled-save"]').trigger('submit')
    expect(api.createScheduledTask).not.toHaveBeenCalled()
  })

  it('switches to one-shot mode with a due time', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    api.createScheduledTask.mockResolvedValue({ task: task() })
    const w = await mountPanel()
    await w.find('[data-testid="scheduled-new"]').trigger('click')
    await w.find('input[type="radio"][value="once"]').setValue(true)
    await w.find('[data-testid="scheduled-prompt"]').setValue('once prompt')
    await w.find('[data-testid="scheduled-due"]').setValue('2026-12-07T09:30')
    await w.find('[data-testid="scheduled-save"]').trigger('submit')
    await vi.waitFor(() => expect(api.createScheduledTask).toHaveBeenCalled())
    const call = api.createScheduledTask.mock.calls[0][0] as { due_at?: string }
    expect(call.due_at).toBe(new Date('2026-12-07T09:30').toISOString())
  })

  it('toggles a task', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    api.updateScheduledTask.mockResolvedValue({ task: task({ enabled: false }) })
    const w = await mountPanel()
    await w.find('tbody tr .icon-btn').trigger('click')
    await vi.waitFor(() => expect(api.updateScheduledTask).toHaveBeenCalledWith('scht-1', { enabled: false }))
  })

  it('deletes behind the confirm dialog; cancel sends nothing', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    api.deleteScheduledTask.mockResolvedValue(undefined)
    const w = await mountPanel()
    const del = w.findAll('tbody .icon-btn.danger')[0]
    await del.trigger('click')
    await vi.waitFor(() => expect(confirm.req).toBeTruthy())
    confirm.settle(false)
    await vi.waitFor(() => expect(api.deleteScheduledTask).not.toHaveBeenCalled())
    await del.trigger('click')
    await vi.waitFor(() => expect(confirm.req).toBeTruthy())
    confirm.settle(true)
    await vi.waitFor(() => expect(api.deleteScheduledTask).toHaveBeenCalledWith('scht-1'))
  })

  it('shows the inline action error', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    api.updateScheduledTask.mockRejectedValue(new Error('conflict'))
    const w = await mountPanel()
    await w.find('tbody tr .icon-btn').trigger('click')
    await vi.waitFor(() => expect(w.text()).toContain('conflict'))
  })
})
