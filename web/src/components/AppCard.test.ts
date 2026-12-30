import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import AppCard from './AppCard.vue'
import i18n from '../i18n'
import { ApiError } from '../api/transport'
import type { WorkspaceFile } from '../types'
import { getWorkspaceFile } from '../api/workspace'

// The app card: what matters is the isolation contract and the terminal
// error states — the frame mounts only when the card is open, carries
// sandbox="allow-scripts" (never allow-same-origin) and no-referrer, and
// loads its document from the policy-header endpoint (never srcdoc, never
// the host DOM). The api module is mocked at the boundary.
vi.mock('../api/workspace', () => ({ getWorkspaceFile: vi.fn() }))
const fetchFile = vi.mocked(getWorkspaceFile)

const appHtml = '<html><head><title>demo</title></head><body><h1>hello</h1></body></html>'

function fileNode(content = appHtml): WorkspaceFile {
  return { name: 'demo.html', path: '.woca/apps/demo.html', kind: 'file', content }
}

function mountCard(props: { slug?: string; running?: boolean } = {}) {
  return mount(AppCard, {
    props: { slug: props.slug ?? 'demo', title: 'Demo app', running: props.running ?? false },
    global: { plugins: [i18n, createPinia()] },
  })
}

beforeEach(() => {
  fetchFile.mockReset()
})

describe('AppCard', () => {
  it('shows the live skeleton while the tool is running and never fetches', () => {
    const w = mountCard({ running: true })
    expect(fetchFile).not.toHaveBeenCalled()
    expect(w.find('.app-skeleton').exists()).toBe(true)
    expect(w.find('.w-collapse-live').exists()).toBe(true)
  })

  it('fetches eagerly when the result has arrived, mounts the frame on expand', async () => {
    fetchFile.mockResolvedValue(fileNode())
    const w = mountCard()
    await Promise.resolve()
    expect(fetchFile).toHaveBeenCalledWith('.woca/apps/demo.html', '')
    // A done card mounts collapsed (the reloaded posture) — the state fetch
    // is eager, but the frame (and the app's scripts) wait for the expand.
    expect(w.find('iframe.app-frame').exists()).toBe(false)
    await w.find('.w-collapse-head').trigger('click')
    const frame = w.find('iframe.app-frame')
    expect(frame.exists()).toBe(true)
    expect(frame.attributes('sandbox')).toBe('allow-scripts')
    expect(frame.attributes('referrerpolicy')).toBe('no-referrer')
    // The document comes from the policy-header endpoint, not srcdoc: the
    // app's bytes never ride the host page's attribute surface at all.
    expect(frame.attributes('src')).toBe('/api/workspace/app?path=.woca%2Fapps%2Fdemo.html')
    expect(frame.attributes('srcdoc')).toBeUndefined()
  })

  it('maps the coded read failures to terminal copy', async () => {
    const cases: Array<[string, string]> = [
      ['S-B-0301', i18n.global.t('chat.app.missing')],
      ['S-B-0302', i18n.global.t('chat.app.tooLarge')],
      ['S-B-0303', i18n.global.t('chat.app.unreadable')],
    ]
    for (const [code, copy] of cases) {
      fetchFile.mockRejectedValue(new ApiError('read failed', code))
      const w = mountCard()
      await flushPromises()
      const alert = w.find('.app-error')
      expect(alert.exists()).toBe(true)
      expect(alert.text()).toBe(copy)
      // Terminal: no frame ever mounts for a failed read.
      expect(w.find('iframe').exists()).toBe(false)
    }
  })

  it('falls back to the generic failure copy on uncoded errors', async () => {
    fetchFile.mockRejectedValue(new Error('network down'))
    const w = mountCard()
    await flushPromises()
    expect(w.find('.app-error').text()).toBe(i18n.global.t('chat.app.loadFailed'))
  })

  it('applies height reports from its own frame only, clamped', async () => {
    fetchFile.mockResolvedValue(fileNode())
    const w = mountCard()
    await w.find('.w-collapse-head').trigger('click')
    await Promise.resolve()
    const frame = w.find('iframe.app-frame').element as HTMLIFrameElement
    const frameWindow = {} as Window
    Object.defineProperty(frame, 'contentWindow', { value: frameWindow })

    const report = (height: number, source: unknown = frameWindow) =>
      new MessageEvent('message', {
        data: { type: 'woca-app-height', height },
        // MessageEvent cannot carry a real Window for `source`; the validator
        // only compares identity, so any object works.
        source: source as Window,
      })

    window.dispatchEvent(report(450))
    await Promise.resolve()
    expect((w.find('iframe.app-frame').element as HTMLIFrameElement).style.height).toBe('450px')

    // A foreign source never moves the height — sender identity is the
    // only authentication on the wire (postMessage's source is
    // browser-set and unforgeable).
    window.dispatchEvent(report(500, {}))
    await Promise.resolve()
    expect((w.find('iframe.app-frame').element as HTMLIFrameElement).style.height).toBe('450px')

    // Absurd reports clamp to the hard ceiling (min(70vh, 640)); drift
    // under the hysteresis window is ignored.
    window.dispatchEvent(report(99999))
    await Promise.resolve()
    const h = Number(
      ((w.find('iframe.app-frame').element as HTMLIFrameElement).style.height || '').replace('px', ''),
    )
    expect(h).toBeLessThanOrEqual(640)
    window.dispatchEvent(report(452))
    await Promise.resolve()
    expect((w.find('iframe.app-frame').element as HTMLIFrameElement).style.height).toBe('450px')
  })

  it('keeps the frame lazy while collapsed: fetched, never run', async () => {
    fetchFile.mockResolvedValue(fileNode())
    const w = mountCard()
    await flushPromises()
    expect(fetchFile).toHaveBeenCalled()
    expect(w.find('iframe').exists()).toBe(false)
  })

  it('renders the model title as the card heading', () => {
    const w = mountCard()
    expect(w.find('.w-collapse-title').text()).toBe('Demo app')
  })

  it('shows the content size in the meta once resolved', async () => {
    fetchFile.mockResolvedValue(fileNode())
    const w = mountCard()
    await flushPromises()
    expect(w.get('.w-collapse-meta').text()).toContain('KiB')
  })
})
