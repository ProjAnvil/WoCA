// The A2A side-session arrival path: a session_created frame on the global
// SSE stream (fired when another workspace's agent delegates into THIS
// server) must insert the session into the drawer list live — full summary
// payload, no refetch — with dedupe against both the list and itself.
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  listSessions: vi.fn(),
  getSession: vi.fn(),
  getGoal: vi.fn(),
  getSessionContext: vi.fn(),
  createRun: vi.fn(),
  streamRun: vi.fn(),
  streamEvents: vi.fn(),
  abortRun: vi.fn(),
}))

vi.mock('../api/client', () => ({ ...api }))

import { useSessionStore } from './sessions'

type Handlers = Record<string, (...args: unknown[]) => void>

// Boot the store through init() with the global stream captured: the
// returned handler table is the live dispatch surface the test drives.
async function bootWithStream() {
  const handlers: Handlers = {}
  api.listSessions.mockReset().mockResolvedValue([
    {
      id: 'own-1',
      title: 'Own session',
      updated_at: new Date().toISOString(),
      message_count: 2,
      workspace: '/w/own',
      workspace_name: 'own',
    },
  ])
  api.getSession.mockReset().mockResolvedValue([])
  api.getGoal.mockReset().mockResolvedValue({ goal: null, running: false })
  api.getSessionContext.mockReset().mockResolvedValue({})
  api.streamRun.mockReset().mockReturnValue(new Promise<void>(() => {}))
  api.streamEvents.mockReset().mockImplementation((h: Handlers) => {
    Object.assign(handlers, h)
    return { close: () => {} }
  })
  setActivePinia(createPinia())
  const store = useSessionStore()
  await store.init()
  return { store, handlers }
}

const a2aPayload = (id: string) => ({
  id,
  title: 'workspace:peer: run the audit',
  updated_at: new Date().toISOString(),
  message_count: 0,
  workspace: '/w/target',
  workspace_name: 'target',
  origin: 'a2a',
})

beforeEach(() => {
  vi.restoreAllMocks()
})

describe('session_created insertion', () => {
  it('inserts the arrived session at the top with its origin', async () => {
    const { store, handlers } = await bootWithStream()
    expect(store.sessions).toHaveLength(1)

    handlers.onSessionCreated(a2aPayload('a2a-1'))

    expect(store.sessions).toHaveLength(2)
    const arrived = store.sessions[0]
    expect(arrived.id).toBe('a2a-1')
    expect(arrived.origin).toBe('a2a')
    expect(arrived.title).toBe('workspace:peer: run the audit')
    expect(arrived.workspace).toBe('/w/target')
    expect(arrived.workspaceName).toBe('target')
    expect(arrived.loaded).toBe(false)
  })

  it('is idempotent: the same frame twice inserts once', async () => {
    const { store, handlers } = await bootWithStream()
    handlers.onSessionCreated(a2aPayload('a2a-1'))
    handlers.onSessionCreated(a2aPayload('a2a-1'))
    expect(store.sessions.filter((s) => s.id === 'a2a-1')).toHaveLength(1)
  })

  it('does not disturb the user-created session', async () => {
    const { store, handlers } = await bootWithStream()
    handlers.onSessionCreated(a2aPayload('a2a-2'))
    expect(store.sessions.some((s) => s.id === 'own-1' && !s.origin)).toBe(true)
  })

  it('falls back to workspace basename and default title when the payload is sparse', async () => {
    const { store, handlers } = await bootWithStream()
    handlers.onSessionCreated({
      id: 'a2a-3',
      title: '',
      updated_at: new Date().toISOString(),
      message_count: 0,
      workspace: '/w/deep/nested',
    })
    const arrived = store.sessions[0]
    expect(arrived.id).toBe('a2a-3')
    expect(arrived.workspaceName).toBe('nested')
    expect(arrived.title).not.toBe('')
  })
})
