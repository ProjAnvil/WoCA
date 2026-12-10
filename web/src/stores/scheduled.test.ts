import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import i18n from '../i18n'
import { ApiError } from '../api/transport'
import { useScheduledStore } from './scheduled'

// Hoisted api mock: the store imports the client facade, so the module-level
// fns must exist before the import evaluates.
const api = vi.hoisted(() => ({
  getScheduledTasks: vi.fn(),
  createScheduledTask: vi.fn(),
  updateScheduledTask: vi.fn(),
  deleteScheduledTask: vi.fn(),
}))

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  ...api,
}))

import type { ScheduledTask } from '../types'

function task(over: Partial<ScheduledTask> = {}): ScheduledTask {
  return {
    id: 'scht-1', session_id: 'sess-1', name: 'nightly', prompt: 'run checks',
    spec: '0 2 * * *', due_at: '', enabled: true,
    next_fire_at: '2026-12-07T02:00:00Z', last_fired_at: '', created_at: '2026-12-06T09:00:00Z',
    ...over,
  }
}

function apiError(code?: string) {
  return new ApiError('boom', code)
}

describe('scheduled store', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  it('loads tasks into ready state', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    const store = useScheduledStore()
    store.openPanel()
    await vi.waitFor(() => expect(store.status).toBe('ready'))
    expect(store.panelOpen).toBe(true)
    expect(store.items).toHaveLength(1)
  })

  it('maps S-B-0501 to unavailable, and never retries automatically', async () => {
    api.getScheduledTasks.mockRejectedValue(apiError('S-B-0501'))
    const store = useScheduledStore()
    store.openPanel()
    await vi.waitFor(() => expect(store.status).toBe('unavailable'))
    await store.load()
    expect(api.getScheduledTasks).toHaveBeenCalledTimes(1)
  })

  it('surfaces load errors and recovers on retry', async () => {
    api.getScheduledTasks.mockRejectedValueOnce(new Error('boom'))
    const store = useScheduledStore()
    await store.load()
    expect(store.status).toBe('error')
    expect(store.error).toBe('boom')
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    await store.load()
    expect(store.status).toBe('ready')
    expect(store.items).toEqual([])
  })

  it('re-reads server truth after create/update/remove', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [], server_time: 'now' })
    api.createScheduledTask.mockResolvedValue({ task: task() })
    api.updateScheduledTask.mockResolvedValue({ task: task({ enabled: false }) })
    api.deleteScheduledTask.mockResolvedValue(undefined)
    const store = useScheduledStore()

    expect(await store.create({ session_id: 'sess-1', prompt: 'p', spec: '* * * * *' })).toBe(true)
    expect(api.getScheduledTasks).toHaveBeenCalledTimes(1)
    expect(await store.update('scht-1', { enabled: false })).toBe(true)
    expect(await store.remove('scht-1')).toBe(true)
    expect(api.deleteScheduledTask).toHaveBeenCalledWith('scht-1')
  })

  it('keeps the failing row visible with an action error', async () => {
    api.getScheduledTasks.mockResolvedValue({ tasks: [task()], server_time: 'now' })
    api.updateScheduledTask.mockRejectedValue(new Error('conflict'))
    const store = useScheduledStore()
    await store.load()
    expect(await store.update('scht-1', { enabled: false })).toBe(false)
    expect(store.actionError).toBe('conflict')
    expect(store.items).toHaveLength(1)
    expect(store.busyId).toBe('')
  })
})
