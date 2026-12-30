import { describe, expect, it, vi, beforeEach } from 'vitest'
import { watchDirectory } from './fsWatch'

// The directory watch: the helper must hand the stream's auth posture to
// fetch-event-source, forward dir-changed (and only dir-changed) to the
// caller, and stop quietly on a refused open — the watch is an enhancement
// surface, so a terminal failure means "no more automatic refresh", never
// an error surface of its own.
vi.mock('@microsoft/fetch-event-source', () => ({
  fetchEventSource: vi.fn(),
}))

import { fetchEventSource } from '@microsoft/fetch-event-source'
const fes = vi.mocked(fetchEventSource)

type Hooks = {
  onopen: (resp: Response) => Promise<void>
  onmessage: (ev: { event: string; data?: string }) => void
  onerror: (err: unknown) => void
}

function capturedHooks(): Hooks {
  const call = fes.mock.calls.at(-1)
  if (!call) throw new Error('fetchEventSource was not called')
  return call[1] as unknown as Hooks
}

beforeEach(() => {
  fes.mockReset()
  fes.mockResolvedValue(undefined)
})

describe('watchDirectory', () => {
  it('targets the watch endpoint with the encoded path', () => {
    watchDirectory('/ws/.woca/apps', () => {})
    expect(fes.mock.calls[0][0]).toBe('/api/filesystem/watch?path=%2Fws%2F.woca%2Fapps')
  })

  it('forwards dir-changed only; ready and keepalives are ignored', () => {
    const onDirChanged = vi.fn()
    watchDirectory('/ws/.woca/apps', onDirChanged)
    const h = capturedHooks()
    h.onmessage({ event: 'ready', data: '{"path":".woca/apps"}' })
    h.onmessage({ event: 'keepalive' })
    expect(onDirChanged).not.toHaveBeenCalled()
    h.onmessage({ event: 'dir-changed', data: '{"path":".woca/apps"}' })
    expect(onDirChanged).toHaveBeenCalledTimes(1)
  })

  it('a refused open is terminal: the promise rejects and never retries', async () => {
    watchDirectory('/ws/.woca/apps', () => {})
    const h = capturedHooks()
    await expect(
      h.onopen(new Response('no', { status: 403, headers: { 'content-type': 'text/plain' } })),
    ).rejects.toThrow()
    // fetchEventSource treats a throw from onopen as fatal — the helper
    // surfaces that by rejecting the outer promise (which it swallows).
    expect(fes).toHaveBeenCalledTimes(1)
  })

  it('a stream error is terminal: onerror throws instead of retrying', async () => {
    watchDirectory('/ws/.woca/apps', () => {})
    const h = capturedHooks()
    expect(() => h.onerror(new Error('dropped'))).toThrow()
  })

  it('stop aborts the controller', () => {
    const w = watchDirectory('/ws/.woca/apps', () => {})
    const signal = fes.mock.calls[0][1]?.signal
    expect(signal?.aborted).toBe(false)
    w.stop()
    expect(signal?.aborted).toBe(true)
    w.stop() // idempotent
  })
})
