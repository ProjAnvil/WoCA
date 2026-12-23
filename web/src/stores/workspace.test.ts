// The workspace store's lazy tree contract: load() fetches only the root
// listing; loadChildren() drives the drill-down state machine — children
// undefined = not loaded (fetch), [] = loaded and empty (no refetch), a
// failed fetch leaves undefined so a re-expand retries.
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getWorkspaceChildren: vi.fn(),
  getWorkspaceFile: vi.fn(),
  getWorkspaceChanges: vi.fn(),
  undoWorkspace: vi.fn(),
}))
vi.mock('../api/client', () => ({ ...api }))

import { useWorkspaceStore } from './workspace'
import type { WorkspaceFile } from '../types'

const dir = (name: string, path: string, children?: WorkspaceFile[]): WorkspaceFile => ({
  name,
  path,
  kind: 'dir',
  ...(children !== undefined ? { children } : {}),
})
const file = (name: string, path: string): WorkspaceFile => ({ name, path, kind: 'file' })

function rootListing(children: WorkspaceFile[]) {
  api.getWorkspaceChildren.mockImplementation(async (_ws: string | undefined, path: string) => {
    if (path === '') return dir('proj', 'proj', children)
    if (path === 'sub') return dir('sub', 'sub', [file('a.txt', 'sub/a.txt')])
    if (path === 'empty') return dir('empty', 'empty', [])
    throw new Error('unexpected path')
  })
}

beforeEach(() => {
  setActivePinia(createPinia())
  vi.clearAllMocks()
})

describe('workspace store lazy tree', () => {
  it('load() fetches only the root listing, not the full tree', async () => {
    rootListing([dir('sub', 'sub'), file('readme.md', 'readme.md')])
    const ws = useWorkspaceStore()
    await ws.load('/proj')
    expect(api.getWorkspaceChildren).toHaveBeenCalledWith('/proj', '')
    expect(ws.tree?.name).toBe('proj')
    // The shallow child directory carries no children key (not loaded).
    expect(ws.tree?.children?.[0].children).toBeUndefined()
  })

  it('loadChildren() fetches a directory once; [] means loaded-empty and never refetches', async () => {
    rootListing([dir('sub', 'sub'), dir('empty', 'empty')])
    const ws = useWorkspaceStore()
    await ws.load('/proj')
    expect(api.getWorkspaceChildren).toHaveBeenCalledTimes(1) // root listing

    const sub = ws.tree!.children![0]
    await ws.loadChildren(sub)
    expect(sub.children).toEqual([file('a.txt', 'sub/a.txt')])
    await ws.loadChildren(sub) // second call: children set, no fetch
    expect(api.getWorkspaceChildren).toHaveBeenCalledTimes(2)

    const empty = ws.tree!.children![1]
    await ws.loadChildren(empty)
    expect(empty.children).toEqual([])
    expect(api.getWorkspaceChildren).toHaveBeenCalledTimes(3)
    await ws.loadChildren(empty) // loaded-empty is a terminal state
    expect(api.getWorkspaceChildren).toHaveBeenCalledTimes(3)
  })

  it('a failed listing leaves children undefined so a re-expand retries', async () => {
    let failSubOnce = true
    api.getWorkspaceChildren.mockImplementation(async (_ws: string | undefined, path: string) => {
      if (path === '') return dir('proj', 'proj', [dir('sub', 'sub')])
      if (path === 'sub') {
        if (failSubOnce) {
          failSubOnce = false
          throw new Error('boom')
        }
        return dir('sub', 'sub', [file('a.txt', 'sub/a.txt')])
      }
      throw new Error('unexpected path')
    })
    const ws = useWorkspaceStore()
    await ws.load('/proj')

    const sub = ws.tree!.children![0]
    await ws.loadChildren(sub)
    expect(sub.children).toBeUndefined()
    await ws.loadChildren(sub) // retry succeeds
    expect(sub.children).toEqual([file('a.txt', 'sub/a.txt')])
  })

  it('in-flight listings are visible through childLoading and deduped', async () => {
    let releaseSub: (() => void) | undefined
    api.getWorkspaceChildren.mockImplementation(
      (_ws: string | undefined, path: string) => {
        if (path === '') return Promise.resolve(dir('proj', 'proj', [dir('sub', 'sub')]))
        if (path === 'sub')
          return new Promise<WorkspaceFile>((resolve) => {
            releaseSub = () => resolve(dir('sub', 'sub', []))
          })
        throw new Error('unexpected path')
      },
    )
    const ws = useWorkspaceStore()
    await ws.load('/proj')
    const sub = ws.tree!.children![0]

    const first = ws.loadChildren(sub)
    const second = ws.loadChildren(sub)
    expect(ws.childLoading(sub)).toBe(true)
    releaseSub!()
    await Promise.all([first, second])
    expect(ws.childLoading(sub)).toBe(false)
    // Two concurrent calls, one fetch (the in-flight guard dedupes).
    const calls = api.getWorkspaceChildren.mock.calls.filter((c) => c[1] === 'sub')
    expect(calls.length).toBe(1)
  })
})
