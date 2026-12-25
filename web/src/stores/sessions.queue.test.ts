// Store surface for the server-queued input list (the editable steering
// list): snapshot refetch after a steer lands, optimistic reorder with the
// 409 race contract (S-B-0202 → silent refetch), per-id removal, and the
// run-terminal refetch wiring in the stream plane.
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  createRun: vi.fn(),
  streamRun: vi.fn(),
  cancelRun: vi.fn(),
  answerRun: vi.fn(),
  queueRunInput: vi.fn(),
  sessionQueue: vi.fn(),
  reorderSessionQueue: vi.fn(),
  deleteQueuedInput: vi.fn(),
  getGoal: vi.fn(),
  getSessionContext: vi.fn(),
}))
vi.mock('../api/client', () => ({
  ...api,
  // The transport core's error class, reconstructed so the store's
  // instanceof check runs against the mocked module's binding.
  ApiError: class ApiError extends Error {
    code?: string
    constructor(message: string, code?: string) {
      super(message)
      this.name = 'ApiError'
      this.code = code
    }
  },
}))

import * as apiClient from '../api/client'
import { useSessionStore } from './sessions'

type Handlers = Record<string, (...args: unknown[]) => void>

function storeWithRun() {
  const store = useSessionStore()
  store.seed(
    [{ id: 's1', title: 'S', updatedAt: '', loaded: true, workspace: '', workspaceName: '' }],
    { s1: [] },
  )
  store.status = { s1: 'running' }
  store.runId = { s1: 'run-1' }
  return store
}

beforeEach(() => {
  setActivePinia(createPinia())
  vi.clearAllMocks()
  api.streamRun.mockResolvedValue(undefined)
  api.cancelRun.mockResolvedValue(undefined)
  api.createRun.mockResolvedValue({ run_id: 'run-1', state: 'running', queue_position: 0 })
  api.getGoal.mockResolvedValue({ goal: null, running: false })
  api.getSessionContext.mockResolvedValue({})
  api.queueRunInput.mockResolvedValue({ ok: true, queued: 1 })
  api.sessionQueue.mockResolvedValue([])
})

describe('session queue snapshot', () => {
  it('refetches the snapshot when a steer POST lands', async () => {
    api.sessionQueue.mockResolvedValue([{ id: 4, text: 'faster' }])
    const store = storeWithRun()
    store.steer('faster')
    expect(api.queueRunInput).toHaveBeenCalledWith('run-1', 'faster')
    await vi.waitFor(() => expect(store.activeQueue).toEqual([{ id: 4, text: 'faster' }]))
    expect(api.sessionQueue).toHaveBeenCalledWith('s1')
  })

  it('keeps the last snapshot when the refetch fails', async () => {
    // Persistent mocks (not Once): the busy-session poll watcher also calls
    // sessionQueue, so call-order-sensitive stubs would race it.
    api.sessionQueue.mockResolvedValue([{ id: 1, text: 'held' }])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    expect(store.activeQueue).toEqual([{ id: 1, text: 'held' }])
    api.sessionQueue.mockRejectedValue(new Error('offline'))
    await store.refreshQueue('s1')
    expect(store.activeQueue).toEqual([{ id: 1, text: 'held' }])
    expect(store.activeError).toBe('')
  })
})

describe('reorderQueue', () => {
  it('applies the drop optimistically, then adopts the response snapshot', async () => {
    api.sessionQueue.mockResolvedValue([
      { id: 1, text: 'a' },
      { id: 2, text: 'b' },
      { id: 3, text: 'c' },
    ])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    api.reorderSessionQueue.mockResolvedValue([
      { id: 2, text: 'b' },
      { id: 3, text: 'c' },
      { id: 1, text: 'a' },
    ])
    void store.reorderQueue([2, 3, 1])
    // Optimistic: the row follows the cursor before the POST resolves.
    expect(store.activeQueue.map((q) => q.id)).toEqual([2, 3, 1])
    expect(api.reorderSessionQueue).toHaveBeenCalledWith('s1', [2, 3, 1])
    await vi.waitFor(() => expect(store.activeQueue.map((q) => q.text)).toEqual(['b', 'c', 'a']))
  })

  it('a 409 (S-B-0202) silently refetches the authoritative order', async () => {
    api.sessionQueue.mockResolvedValue([
      { id: 1, text: 'a' },
      { id: 2, text: 'b' },
    ])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    // The raced drain consumed item 1 server-side; the snapshot says so.
    api.sessionQueue.mockResolvedValue([{ id: 2, text: 'b' }])
    api.reorderSessionQueue.mockRejectedValue(new apiClient.ApiError('queued inputs changed', 'S-B-0202'))
    void store.reorderQueue([1, 2])
    await vi.waitFor(() => expect(store.activeQueue.map((q) => q.id)).toEqual([2]))
    // Never wedged, never an error surface: the documented race contract.
    expect(store.activeError).toBe('')
  })

  it('other failures surface on the error channel and refetch', async () => {
    api.sessionQueue.mockResolvedValue([{ id: 1, text: 'a' }])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    api.sessionQueue.mockResolvedValue([{ id: 1, text: 'a' }])
    api.reorderSessionQueue.mockRejectedValue(new Error('boom'))
    void store.reorderQueue([1])
    await vi.waitFor(() => expect(store.activeError).toContain('boom'))
    expect(store.activeQueue.map((q) => q.id)).toEqual([1])
  })
})

describe('removeQueuedInput', () => {
  it('removes optimistically and adopts the response snapshot', async () => {
    api.sessionQueue.mockResolvedValue([
      { id: 1, text: 'a' },
      { id: 2, text: 'b' },
    ])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    api.deleteQueuedInput.mockResolvedValue([{ id: 2, text: 'b' }])
    void store.removeQueuedInput(1)
    expect(store.activeQueue.map((q) => q.id)).toEqual([2])
    await vi.waitFor(() => expect(api.deleteQueuedInput).toHaveBeenCalledWith('s1', 1))
    expect(store.activeQueue.map((q) => q.id)).toEqual([2])
  })

  it('a failed delete (404 = drained/foreign) re-reads the truth', async () => {
    api.sessionQueue.mockResolvedValue([
      { id: 1, text: 'a' },
      { id: 2, text: 'b' },
    ])
    const store = storeWithRun()
    await store.refreshQueue('s1')
    api.deleteQueuedInput.mockRejectedValue(new apiClient.ApiError('no such queued input', 'S-B-0104'))
    void store.removeQueuedInput(1)
    // Optimistic removal first, then the refetch restores both rows.
    await vi.waitFor(() => expect(store.activeQueue.map((q) => q.id)).toEqual([1, 2]))
    expect(store.activeError).toBe('')
  })
})

describe('terminal events refetch the queue', () => {
  let handlers: Handlers

  beforeEach(() => {
    handlers = {}
    api.streamRun.mockImplementation((_rid: string, h: Handlers) => {
      Object.assign(handlers, h)
      return new Promise<void>(() => {})
    })
  })

  it('the stream done handler re-reads the snapshot', async () => {
    const store = storeWithRun()
    store.status = { s1: 'idle' }
    const sent = store.send('go')
    await vi.waitFor(() => expect(handlers.onDone).toBeTruthy())
    api.sessionQueue.mockClear()
    api.sessionQueue.mockResolvedValue([{ id: 9, text: 'survived the run' }])
    handlers.onDone(false, undefined)
    await vi.waitFor(() => {
      expect(api.sessionQueue).toHaveBeenCalledWith('s1')
      expect(store.activeQueue).toEqual([{ id: 9, text: 'survived the run' }])
    })
    void sent
  })

  it('the stream error handler re-reads the snapshot', async () => {
    const store = storeWithRun()
    store.status = { s1: 'idle' }
    const sent = store.send('go')
    await vi.waitFor(() => expect(handlers.onError).toBeTruthy())
    api.sessionQueue.mockClear()
    api.sessionQueue.mockResolvedValue([])
    handlers.onError('model down')
    await vi.waitFor(() => expect(api.sessionQueue).toHaveBeenCalledWith('s1'))
    void sent
  })
})
