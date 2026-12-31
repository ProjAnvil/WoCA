import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import i18n from '../i18n'
import ChatItemView from './ChatItemView.vue'
import { useSettingsStore } from '../stores/settings'
import { useServerSettingsStore } from '../stores/serverSettings'
import { messagesToItems } from '../lib/transcript'
import { createItemMutations } from '../stores/sessions/items'
import type { ChatItem, TranscriptMessage } from '../types'
import { getWorkspaceFile } from '../api/workspace'

// The AppWrite branch mounts AppCard, whose fetch rides the workspace api —
// mocked here so the card tests stay hermetic (other items never touch it).
vi.mock('../api/workspace', () => ({ getWorkspaceFile: vi.fn() }))
const fetchFile = vi.mocked(getWorkspaceFile)

function mountItem(item: ChatItem) {
  return mount(ChatItemView, {
    props: { item },
    global: { plugins: [i18n, createPinia()] },
  })
}

const user = (fresh?: boolean): ChatItem =>
  ({ id: 'u1', kind: 'user', content: 'hi', ...(fresh ? { fresh } : {}) }) as ChatItem

describe('user message entrance marking', () => {
  it('marks fresh live-pushed user bubbles', () => {
    const w = mountItem(user(true))
    expect(w.get('.message').classes()).toContain('message--new')
  })
  it('does not mark history-loaded user bubbles', () => {
    const w = mountItem(user())
    expect(w.get('.message').classes()).not.toContain('message--new')
  })
})

const assistant = (content = '**hi** _world_'): ChatItem =>
  ({ id: 'a1', kind: 'assistant', content, streaming: false }) as ChatItem

function mountAssistant(content?: string) {
  return mountItem(assistant(content))
}

function stubClipboard() {
  const write = vi.fn().mockResolvedValue(undefined)
  Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true })
  return write
}

describe('bubble copy split button', () => {
  it('main button copies the markdown source', async () => {
    const write = stubClipboard()
    const w = mountAssistant()
    await w.get('.bubble-action.copy-main').trigger('click')
    expect(write).toHaveBeenCalledWith('**hi** _world_')
  })

  it('dropdown plain-text item copies stripped text', async () => {
    const write = stubClipboard()
    const w = mountAssistant()
    try {
      await w.get('.bubble-action.copy-side').trigger('click') // toggle opens on the span
      // the menu is teleported to body — query it from document (the wrapper can't see it)
      const items = Array.from(document.body.querySelectorAll('[role="menuitem"]'))
      expect(items).toHaveLength(2)
      items[1].dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await w.vm.$nextTick()
      expect(write).toHaveBeenCalledWith('hi world')
    } finally {
      w.unmount()
    }
  })

  it('pins the action bar while the menu is open', async () => {
    const w = mountAssistant()
    expect(w.get('.bubble-actions').classes()).not.toContain('is-menu-open')
    await w.get('.bubble-action.copy-side').trigger('click')
    expect(w.get('.bubble-actions').classes()).toContain('is-menu-open')
  })

  it('hides the action bar while still streaming', () => {
    const w = mountItem({ id: 'a1', kind: 'assistant', content: 'partial', streaming: true } as ChatItem)
    expect(w.find('.bubble-actions').exists()).toBe(false)
  })
})

describe('reasoning card meta', () => {
  const reasoning = (over: Record<string, unknown>): ChatItem =>
    ({ id: 'r1', kind: 'reasoning', content: 'think', streaming: false, ...over }) as ChatItem

  it('ticks live seconds while the thinking segment streams', () => {
    const w = mountItem(reasoning({ streaming: true, startedAt: Date.now() }))
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.thinkingSeconds', { count: 0 }))
    w.unmount()
  })

  it('shows the total once known', () => {
    const w = mountItem(reasoning({ durationMs: 3000 }))
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.thoughtFor', { count: 3 }))
  })

  it('falls back to the char count for legacy blocks without durations', () => {
    const w = mountItem(reasoning({}))
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.charCount', { count: 5 }))
  })
})

describe('text bubble variants', () => {
  it('renders image attachments on user bubbles', () => {
    const w = mountItem({
      id: 'u1',
      kind: 'user',
      content: 'look',
      attachments: [
        { id: 'a', name: 'shot.png', mimeType: 'image/png', dataUrl: 'data:image/png;base64,x', base64: 'x' },
      ],
    } as ChatItem)
    const img = w.get('.msg-attachment-img')
    expect(img.attributes('alt')).toBe('shot.png')
    expect(img.attributes('src')).toBe('data:image/png;base64,x')
  })

  it('shows only the cursor for an empty streaming bubble', () => {
    const w = mountItem({ id: 'a1', kind: 'assistant', content: '', streaming: true } as ChatItem)
    expect(w.find('.markdown-body').exists()).toBe(false)
    expect(w.find('.cursor').exists()).toBe(true)
  })
})

describe('debug copy action', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  function stubClipboard() {
    const write = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true })
    return write
  }

  it('copies the log-retrieval context when the observability log is on', async () => {
    const write = stubClipboard()
    const w = mountItem({
      id: 'a1',
      kind: 'assistant',
      content: 'hi',
      streaming: false,
      ts: 1_760_000_000_000,
      srcRun: 'run-9',
    } as ChatItem)
    const server = useServerSettingsStore()
    server.debugLog = true
    await w.vm.$nextTick()

    await w.get('.bubble-action.debug').trigger('click')
    const copied = write.mock.calls[0][0] as string
    expect(copied).toContain('## woca debug context')
    expect(copied).toContain('- run: run-9')
    // logDir is a read-only computed from the server snapshot; with no
    // server configured it falls back to the default log location.
    expect(copied).toContain('~/.woca/logs/woca.log')
  })

  it('hides the debug button when the observability log is off', async () => {
    mountItem({ id: 'a1', kind: 'assistant', content: 'hi', streaming: false } as ChatItem)
    const server = useServerSettingsStore()
    server.debugLog = false
    const w = mountItem({ id: 'a2', kind: 'assistant', content: 'hi', streaming: false } as ChatItem)
    expect(w.find('.bubble-action.debug').exists()).toBe(false)
  })
})

describe('collapsible cards', () => {
  const openCard = async (w: ReturnType<typeof mountItem>) => {
    await w.get('.w-collapse-head').trigger('click')
  }

  it('tool call: running hint without a result, input+output once merged', async () => {
    // Cards start collapsed (autoCollapseTools default); open to inspect.
    const call = {
      id: 't1',
      kind: 'tool_call',
      toolCallId: 'tc1',
      name: 'Bash',
      args: { cmd: 'ls' },
    } as ChatItem
    const w = mountItem(call)
    expect(w.get('.stream-card').text()).toContain('Bash')
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.running'))
    expect(w.find('.tool-args').exists()).toBe(false)
    await openCard(w)
    expect(w.get('.tool-args').text()).toContain('"cmd"')
    expect(w.get('.stream-card').text()).not.toContain(i18n.global.t('chat.output'))

    const w2 = mountItem({ ...call, result: 'ok-output' } as ChatItem)
    await openCard(w2)
    expect(w2.get('.tool-output').text()).toContain('ok-output')
  })

  it('orphan tool result renders a standalone card', async () => {
    const w = mountItem({ id: 'r9', kind: 'tool_result', toolCallId: 'tcX', content: 'orphan' } as ChatItem)
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.toolOutput'))
    await openCard(w)
    expect(w.get('.tool-output').text()).toContain('orphan')
  })

  it('tool status: terminal icons are labeled for screen readers (collapsed state)', () => {
    const ok = mountItem({
      id: 't2', kind: 'tool_call', toolCallId: 'tc2', name: 'Read', args: {}, result: 'file',
    } as ChatItem)
    const okIcon = ok.get('.tool-status-ok')
    expect(okIcon.attributes('role')).toBe('img')
    expect(okIcon.attributes('aria-label')).toBe(i18n.global.t('chat.toolStatusOk'))
    expect(okIcon.attributes('aria-hidden')).toBeUndefined()

    const err = mountItem({
      id: 't3', kind: 'tool_call', toolCallId: 'tc3', name: 'Bash', args: {}, result: 'Error: exit 1',
    } as ChatItem)
    const errIcon = err.get('.tool-status-err')
    expect(errIcon.attributes('role')).toBe('img')
    expect(errIcon.attributes('aria-label')).toBe(i18n.global.t('chat.toolStatusErr'))
    expect(errIcon.attributes('aria-hidden')).toBeUndefined()
  })

  it('tool failure detection survives leading whitespace in the result', () => {
    const w = mountItem({
      id: 't4', kind: 'tool_call', toolCallId: 'tc4', name: 'Bash', args: {}, result: '\n  Error: boom',
    } as ChatItem)
    expect(w.find('.tool-status-err').exists()).toBe(true)
    expect(w.find('.tool-status-ok').exists()).toBe(false)
  })

  it('reasoning: live block stays open and collapses when done', async () => {
    const w = mountItem({ id: 'r1', kind: 'reasoning', content: 'deep', streaming: true } as ChatItem)
    expect(w.get('.reasoning-body').text()).toContain('deep')
    expect(w.find('.reasoning-cursor').exists()).toBe(true)

    await w.setProps({
      item: { id: 'r1', kind: 'reasoning', content: 'deep', streaming: false } as ChatItem,
    })
    expect(w.find('[inert]').exists()).toBe(true)
  })

  it('goal note: open while looping, collapses on the unified reply', async () => {
    const w = mountItem({ id: 'g1', kind: 'goal_note', content: 'cycle 1', streaming: true } as ChatItem)
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.goalLoopLive'))
    await w.setProps({
      item: { id: 'g1', kind: 'goal_note', content: 'cycle 1', streaming: false } as ChatItem,
    })
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.goalLoopDone'))
    expect(w.find('[inert]').exists()).toBe(true)
  })
})

describe('notice card content routing', () => {
  const notice = (content: string): ChatItem => ({ id: 'n1', kind: 'notice', content }) as ChatItem

  async function openNotice(w: ReturnType<typeof mountItem>) {
    await w.get('.w-collapse-head').trigger('click')
  }

  it('renders a persisted parked_ttl stop as the timeout copy, not the raw tag', async () => {
    const w = mountItem(notice('<run-stopped run="run-9" reason="parked_ttl"/>'))
    await openNotice(w)
    const text = w.get('.tool-output').text()
    expect(text).toContain(i18n.global.t('chat.runTimedOut'))
    expect(text).not.toContain('run-stopped')
  })

  it('renders a persisted user_stop stop as the stopped copy', async () => {
    const w = mountItem(notice('<run-stopped run="run-9" reason="user_stop"/>'))
    await openNotice(w)
    const text = w.get('.tool-output').text()
    expect(text).toContain(i18n.global.t('chat.generationStopped'))
    expect(text).not.toContain('run-stopped')
  })

  it('renders a persisted server_stop stop as the service-stopped copy', async () => {
    const w = mountItem(notice('<run-stopped run="run-9" reason="server_stop"/>'))
    await openNotice(w)
    const text = w.get('.tool-output').text()
    expect(text).toContain(i18n.global.t('chat.runServerStopped'))
    expect(text).not.toContain('run-stopped')
  })

  it('renders a persisted lease_lost stop as the lease-lost copy', async () => {
    const w = mountItem(notice('<run-stopped run="run-9" reason="lease_lost"/>'))
    await openNotice(w)
    const text = w.get('.tool-output').text()
    expect(text).toContain(i18n.global.t('chat.runLeaseLost'))
    expect(text).not.toContain('run-stopped')
  })

  it('renders an unknown persisted cause as the user-stop copy, never raw', async () => {
    const w = mountItem(notice('<run-stopped run="run-9" reason="garbled"/>'))
    await openNotice(w)
    const text = w.get('.tool-output').text()
    expect(text).toContain(i18n.global.t('chat.generationStopped'))
    expect(text).not.toContain('garbled')
  })

  it('treats a malformed stop tag as a user stop', async () => {
    const w = mountItem(notice('<run-stopped/>'))
    await openNotice(w)
    expect(w.get('.tool-output').text()).toContain(i18n.global.t('chat.generationStopped'))
  })

  it('keeps rendering other notices raw', async () => {
    const raw = '<queued-user-input>\ntyped while busy\n</queued-user-input>'
    const w = mountItem(notice(raw))
    await openNotice(w)
    expect(w.get('.tool-output').text()).toContain(raw)
  })

  it('titles the live compaction notice as compacted context and shows the localized copy', async () => {
    const w = mountItem(notice('<context-compacted before="1200" after="300"/>'))
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.compactNotice'))
    await openNotice(w)
    const body = w.get('.tool-output').text()
    expect(body).toBe(
      i18n.global.t('chat.compactedLive', { before: '1k', after: '300' }),
    )
    expect(body).not.toContain('context-compacted')
  })

  it('titles a compaction summary as compacted context and shows the summary body', async () => {
    const w = mountItem(notice('<summary of earlier conversation>\nThe user asked about the build.'))
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.compactNotice'))
    await openNotice(w)
    const body = w.get('.tool-output').text()
    expect(body).toContain('The user asked about the build.')
    expect(body).not.toContain('summary of earlier conversation')
  })
})

describe('inline app card (AppWrite)', () => {
  const appCall = (result?: string): ChatItem =>
    ({
      id: 'a1',
      kind: 'tool_call',
      toolCallId: 'ac1',
      name: 'AppWrite',
      args: { title: 'Cost Explorer', slug: 'cost-explorer', html: '<html></html>' },
      ...(result !== undefined ? { result } : {}),
    }) as ChatItem

  it('renders the app card instead of the generic tool card, with the args title', async () => {
    fetchFile.mockReset()
    const w = mountItem(appCall('Wrote app "Cost Explorer" (15 bytes) to .woca/apps/cost-explorer.html'))
    expect(w.findComponent({ name: 'AppCard' }).exists()).toBe(true)
    expect(w.find('.tool-args').exists()).toBe(false)
    expect(w.get('.w-collapse-title').text()).toBe('Cost Explorer')
    // Done cards start collapsed (the reloaded posture); the fetch is eager
    // but the frame never mounts until the expand.
    await Promise.resolve()
    expect(fetchFile).toHaveBeenCalled()
    expect(w.find('iframe').exists()).toBe(false)
  })

  it('a running AppWrite shows the live app card, never the tool-input card', () => {
    fetchFile.mockReset()
    const w = mountItem(appCall())
    expect(w.findComponent({ name: 'AppCard' }).exists()).toBe(true)
    expect(w.get('.stream-card').text()).not.toContain(i18n.global.t('chat.input'))
    expect(w.find('.w-collapse-live').exists()).toBe(true)
  })

  it('other tool names keep the generic card (the branch is name-scoped)', () => {
    const w = mountItem({
      id: 't9', kind: 'tool_call', toolCallId: 'tc9', name: 'Write',
      args: { file_path: 'x.go' }, result: 'Wrote 1 bytes to x.go',
    } as ChatItem)
    expect(w.findComponent({ name: 'AppCard' }).exists()).toBe(false)
    expect(w.get('.stream-card').text()).toContain('Write')
  })

  it('a failed AppWrite falls back to the generic tool card (no app exists)', async () => {
    fetchFile.mockReset()
    const w = mountItem(appCall('Error: slug must be 1-64 characters of a-z, 0-9, -'))
    expect(w.findComponent({ name: 'AppCard' }).exists()).toBe(false)
    expect(w.get('.stream-card').text()).toContain('AppWrite')
    await Promise.resolve()
    // Nothing fetches: the app-shaped missing-copy must never describe a
    // validation rejection.
    expect(fetchFile).not.toHaveBeenCalled()
  })
})

describe('inline task list card (TodoWrite)', () => {
  const todoArgs = {
    todos: [
      { content: 'scan the registry', status: 'completed' },
      { content: 'wire the panel', status: 'in_progress', active_form: 'wiring the panel' },
      { content: 'write the spec', status: 'pending' },
    ],
  }
  const todoResult = '[x] scan the registry\n[>] wiring the panel\n[ ] write the spec\n'

  const todoCall = (result?: string): ChatItem =>
    ({
      id: 'tw1',
      kind: 'tool_call',
      toolCallId: 'tcw1',
      name: 'TodoWrite',
      args: todoArgs,
      ...(result !== undefined ? { result } : {}),
    }) as ChatItem

  const openCard = async (w: ReturnType<typeof mountItem>) => {
    await w.get('.w-collapse-head').trigger('click')
  }

  it('derives the task card through both mapping layers (reload + live stream)', () => {
    // The reload layer: messagesToItems rebuilds the persisted transcript
    // (AI tool_calls + the tool result message).
    const msgs: TranscriptMessage[] = [
      { role: 'ai', content: '', tool_calls: [{ id: 'tw-r', name: 'TodoWrite', args: todoArgs }] },
      { role: 'tool', tool_call_id: 'tw-r', content: todoResult },
    ]
    const reloaded = messagesToItems(msgs).filter((i) => i.kind === 'tool_call')
    expect(reloaded).toHaveLength(1)

    // The live-stream layer: the sessions store's item mutations apply the
    // same SSE events a running turn delivers (tool_call, then tool_result).
    const state = {
      items: ref<Record<string, ChatItem[]>>({}),
      streamingId: ref<Record<string, string | null>>({}),
      reasoningId: ref<Record<string, string | null>>({}),
      goalNoteId: ref<Record<string, string | null>>({}),
      runId: ref<Record<string, string>>({}),
    }
    const live = createItemMutations(state)
    live.addToolCall('s1', { id: 'tw-s', name: 'TodoWrite', args: todoArgs })
    live.addToolResult('s1', { tool_call_id: 'tw-s', content: todoResult })
    const streamed = state.items.value['s1']
    expect(streamed).toHaveLength(1)

    // Both layers' items are the tool_call shape the card derives from —
    // the derivation is structural, so reload parity holds by construction.
    for (const item of [reloaded[0], streamed[0]]) {
      const w = mountItem(item)
      expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(true)
      expect(w.find('.tool-args').exists()).toBe(false)
    }
  })

  it('renders the checklist from the args (statuses, active_form lead, sr-only text)', async () => {
    const w = mountItem(todoCall(todoResult))
    expect(w.get('.w-collapse-title').text()).toBe(i18n.global.t('chat.todo.typeLabel'))
    // Settled meta counts the completed rows (the activity panel's rule).
    expect(w.get('.stream-card').text()).toContain(
      i18n.global.t('chat.todo.progress', { done: 1, total: 3 }),
    )
    await openCard(w)
    const rows = w.findAll('.todo-row')
    expect(rows).toHaveLength(3)
    expect(rows[0].text()).toContain('scan the registry')
    // in_progress leads with the present-tense label, not the content.
    expect(rows[1].text()).toContain('wiring the panel')
    expect(rows[1].text()).not.toContain('wire the panel')
    expect(rows[2].text()).toContain('write the spec')
    // Status words reach screen readers too (never color alone).
    for (const key of ['pending', 'in_progress', 'completed'] as const) {
      expect(w.text()).toContain(i18n.global.t(`chat.todo.status.${key}`))
    }
  })

  it('a running TodoWrite shows the live task card, never the tool-input card', () => {
    const w = mountItem(todoCall())
    expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(true)
    expect(w.get('.stream-card').text()).toContain(i18n.global.t('chat.running'))
    expect(w.get('.stream-card').text()).not.toContain(i18n.global.t('chat.input'))
    expect(w.find('.w-collapse-live').exists()).toBe(true)
    expect(w.find('.tool-status-running').exists()).toBe(true)
  })

  it('an emptied list renders the empty state (whole-replace clears it)', async () => {
    const w = mountItem({
      id: 'tw2',
      kind: 'tool_call',
      toolCallId: 'tcw2',
      name: 'TodoWrite',
      args: { todos: [] },
      result: '(no todos)',
    } as ChatItem)
    expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(true)
    await openCard(w)
    expect(w.get('.todo-empty').text()).toContain(i18n.global.t('chat.todo.empty'))
    expect(w.find('.todo-row').exists()).toBe(false)
  })

  it('a failed TodoWrite falls back to the generic tool card (no list landed)', async () => {
    const w = mountItem(todoCall('Error: unmarshaling tool arguments: invalid character'))
    expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(false)
    expect(w.get('.stream-card').text()).toContain('TodoWrite')
    await openCard(w)
    expect(w.find('.tool-args').exists()).toBe(true)
  })

  it('a merge TodoWrite falls back to the generic tool card (args are only a delta)', async () => {
    // merge:true updates matching entries and appends new ones (the store's
    // Merge), so untouched pre-existing items never appear in the args — a
    // checklist rendered from them would omit rows and undercount the
    // progress meta. The merged list is not reconstructible from the
    // structured args, and the result text must not be parsed, so the call
    // keeps the generic card (its result text shows the merged list).
    const w = mountItem({
      id: 'tw3',
      kind: 'tool_call',
      toolCallId: 'tcw3',
      name: 'TodoWrite',
      args: { merge: true, todos: [{ content: 'wire the panel', status: 'completed' }] },
      result: '[x] scan the registry\n[x] wire the panel\n[ ] write the spec\n',
    } as ChatItem)
    expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(false)
    await openCard(w)
    expect(w.get('.stream-card').text()).toContain('TodoWrite')
    expect(w.find('.tool-args').exists()).toBe(true)
  })

  it('other tool names keep the generic card (the branch is name-scoped)', () => {
    const w = mountItem({
      id: 't9', kind: 'tool_call', toolCallId: 'tc9', name: 'Write',
      args: { file_path: 'x.go' }, result: 'Wrote 1 bytes to x.go',
    } as ChatItem)
    expect(w.findComponent({ name: 'TodoCard' }).exists()).toBe(false)
    expect(w.get('.stream-card').text()).toContain('Write')
  })
})
