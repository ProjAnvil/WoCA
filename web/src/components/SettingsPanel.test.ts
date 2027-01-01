import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import i18n from '../i18n'

const api = vi.hoisted(() => ({
  getStatus: vi.fn(),
  getEdgeBridges: vi.fn(),
  logout: vi.fn(),
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
}))
vi.mock('../api/client', async (importOriginal) => {
  const orig = await importOriginal<typeof import('../api/client')>()
  return { ...orig, ...api }
})

import SettingsPanel from './SettingsPanel.vue'
import { useAuthStore } from '../stores/auth'
import { useServerSettingsStore } from '../stores/serverSettings'
import type { BridgeStatus } from '../api/client'
import type { AppSettings } from '../types'

function bridgeStatus(over: Partial<BridgeStatus> = {}): BridgeStatus {
  return {
    edition: 'bridge',
    auth: 'apikey',
    managed: true,
    cloud: {
      url: 'https://edge.example.com',
      url_source: 'env',
      token_source: 'env',
      token_set: true,
      enrolled: true,
      bridge_id: 'br_1',
      stale: false,
      spki_pinned: true,
      tunnel: { serving: true, served: 0 },
    },
    ...over,
  } as BridgeStatus
}

// The panel renders through WSheet's Teleport, so assertions query the
// document instead of the component wrapper.
let w: ReturnType<typeof mount> | null = null

function q(sel: string): HTMLElement | null {
  return document.querySelector(sel)
}

function all(sel: string): HTMLElement[] {
  return Array.from(document.querySelectorAll(sel))
}

function click(el: Element) {
  el.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
}

function mountPanel() {
  const pinia = createPinia()
  setActivePinia(pinia)
  // The panel renders a centered overlay (no Teleport); attaching to the
  // document keeps the DOM queries below valid.
  w = mount(SettingsPanel, { global: { plugins: [i18n, pinia] }, attachTo: document.body })
  return w
}

function navLabels(): string[] {
  return all('.settings-nav-item:not(.nav-logout)').map((el) => el.textContent?.trim() ?? '')
}

describe('SettingsPanel', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'en'
    api.getStatus.mockReset().mockResolvedValue({ edition: 'personal', managed: false })
    api.getEdgeBridges.mockReset().mockResolvedValue(null)
    api.logout.mockReset().mockResolvedValue(undefined)
    api.getSettings.mockReset().mockResolvedValue({
      provider: 'anthropic',
      msg_plane_available: false,
    })
    api.updateSettings.mockReset().mockResolvedValue({ ok: true, restart_required: false })
  })
  afterEach(() => {
    w?.unmount()
    w = null
    document.body.innerHTML = ''
  })

  it('keeps the personal shape: no bridge sections, no logout', async () => {
    mountPanel()
    await flushPromises()
    const nav = navLabels()
    expect(nav.join('|')).not.toContain('Org config')
    expect(nav.join('|')).not.toContain('Access point')
    expect(nav.join('|')).not.toContain('Administration')
    expect(q('.nav-logout')).toBeNull()
  })

  it('labels the card close button (audit: icon-only, no accessible name)', async () => {
    mountPanel()
    await flushPromises()
    // The header X carried no aria-label — screen readers announced an
    // unnamed button in every settings section.
    const close = q('.card-head .w-icon-btn')
    expect(close).not.toBeNull()
    expect(close!.getAttribute('aria-label')).toBe(i18n.global.t('common.close'))
  })

  // The nav renders localized labels; mapping each id through the same
  // message catalog the template uses keeps the assertion id-exact without
  // pinning English copy in the test.
  function navLabelsFor(ids: string[]): string[] {
    return ids.map((id) => i18n.global.t(`settings.nav.${id}`))
  }

  it('renders the section nav as a real navigation list in the exact base order', async () => {
    mountPanel()
    await flushPromises()
    const nav = q('.settings-nav')
    expect(nav).not.toBeNull()
    // The responsive chip-row restyle keys off this element + its items.
    // Personal edition without the message plane: the base entries in
    // order — storage must be reachable and msgplane absent.
    const ids = [
      'appearance',
      'preferences',
      'outputstyle',
      'provider',
      'claudeenv',
      'plugins',
      'websearch',
      'storage',
      'memory',
      'codeindex',
      'workflow',
      'sandbox',
      'model',
      'stats',
    ]
    const items = all('.settings-nav .settings-nav-item:not(.nav-logout)')
    expect(items.length).toBe(ids.length)
    for (const item of items) {
      expect(item.tagName).toBe('BUTTON')
    }
    expect(navLabels()).toEqual(navLabelsFor(ids))
  })

  it('inserts msgplane exactly once between storage and memory when the plane is available', async () => {
    mountPanel()
    const serverSettings = useServerSettingsStore()
    serverSettings.server = { msg_plane_available: true } as AppSettings
    await flushPromises()
    // Enterprise posture: same base order with the message-plane entry
    // wedged between storage and memory — exactly once (a duplicate insert
    // would also duplicate the v-for :key).
    const ids = [
      'appearance',
      'preferences',
      'outputstyle',
      'provider',
      'claudeenv',
      'plugins',
      'websearch',
      'storage',
      'msgplane',
      'memory',
      'codeindex',
      'workflow',
      'sandbox',
      'model',
      'stats',
    ]
    expect(navLabels()).toEqual(navLabelsFor(ids))
  })

  // Switches the right pane to a section by nav id (the panel renders one
  // section at a time; the per-section save affordances live in the
  // sections' own headers).
  async function showSection(id: string) {
    const label = i18n.global.t(`settings.nav.${id}`)
    const entry = all('.settings-nav .settings-nav-item:not(.nav-logout)').find(
      (el) => el.textContent?.trim() === label,
    )
    expect(entry, `nav entry for ${id}`).toBeTruthy()
    click(entry!)
    await flushPromises()
  }

  it('drops the global save bar (per-section saves replace it)', async () => {
    mountPanel()
    await flushPromises()
    expect(q('.settings-footer')).toBeNull()
  })

  it('renders the provider save control disabled when clean, enabled when dirty', async () => {
    mountPanel()
    const serverSettings = useServerSettingsStore()
    await serverSettings.loadServer()
    await showSection('provider')

    const btn = q('[data-testid="section-save"]') as HTMLButtonElement | null
    expect(btn).not.toBeNull()
    expect(btn!.disabled).toBe(true)

    serverSettings.serverModel = 'glm-5'
    await flushPromises()
    expect(btn!.disabled).toBe(false)
  })

  it('clicking a dirty section save PUTs that section only', async () => {
    mountPanel()
    const serverSettings = useServerSettingsStore()
    await serverSettings.loadServer()
    await showSection('storage')
    serverSettings.checkpointBackend = 'postgres'
    await flushPromises()
    click(q('[data-testid="section-save"]')!)
    await flushPromises()
    expect(api.updateSettings).toHaveBeenCalledTimes(1)
    const patch = api.updateSettings.mock.calls[0][0] as Record<string, unknown>
    expect(Object.keys(patch).sort()).toEqual(
      ['checkpoint_backend', 'memory_backend'].sort(),
    )
  })

  it('instant sections show the applied-instantly badge and no save control', async () => {
    mountPanel()
    const serverSettings = useServerSettingsStore()
    await serverSettings.loadServer()

    await showSection('preferences')
    expect(q('.badge-instant')).not.toBeNull()
    expect(q('[data-testid="section-save"]')).toBeNull()

    await showSection('appearance')
    expect(q('.badge-instant')).not.toBeNull()
    expect(q('[data-testid="section-save"]')).toBeNull()
  })

  it('shows the bridge surfaces for an enrolled admin', async () => {
    api.getStatus.mockResolvedValue(bridgeStatus())
    api.getEdgeBridges.mockResolvedValue([{ bridge_id: 'br_1', created_at: 1, last_seen: 2, live: true }])

    mountPanel()
    const auth = useAuthStore()
    auth.me = { user_id: 'u1', remark: 'ops', role: 'admin' }
    await flushPromises()

    const nav = navLabels().join('|')
    expect(nav).toContain('Org config')
    expect(nav).toContain('Access point')
    expect(nav).toContain('Cloud access')
    expect(nav).toContain('Admin')
    // Identity + logout pinned bottom-left.
    expect(q('.nav-identity')?.textContent ?? '').toContain('ops')
    expect(q('.nav-logout')).not.toBeNull()
  })

  it('members get the interactive surfaces but not governance', async () => {
    api.getStatus.mockResolvedValue(bridgeStatus())
    mountPanel()
    const auth = useAuthStore()
    auth.me = { user_id: 'u2', remark: 'dev', role: 'member' }
    await flushPromises()

    const nav = navLabels().join('|')
    expect(nav).toContain('Org config')
    expect(nav).not.toContain('Cloud access')
    expect(nav).not.toContain('Admin')
    // Logout exists for any session-holding deployment.
    expect(q('.nav-logout')).not.toBeNull()
  })

  it('logout calls the API and reloads into the gate', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', {
      get href() {
        return 'http://localhost:3490/'
      },
      set href(_v: string) {
        /* navigation no-op */
      },
      reload,
    })
    api.getStatus.mockResolvedValue(bridgeStatus())
    mountPanel()
    await flushPromises()

    click(q('.nav-logout')!)
    await flushPromises()
    expect(api.logout).toHaveBeenCalledTimes(1)
    expect(reload).toHaveBeenCalledTimes(1)
    vi.unstubAllGlobals()
  })

  it('native mode: the identity action disconnects via the binding, not the web route', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', {
      get href() {
        return 'http://localhost:34115/'
      },
      set href(_v: string) {
        /* navigation no-op */
      },
      reload,
    })
    const logout = vi.fn().mockResolvedValue({ state: 'authorization_required' })
    ;(window as unknown as { go: unknown }).go = { main: { App: { Logout: logout } } }

    api.getStatus.mockResolvedValue(bridgeStatus())
    mountPanel()
    const auth = useAuthStore()
    // The core issues "tenant-admin" (not the legacy "admin") — the
    // governance gating and the localized role badge both accept it.
    auth.me = { user_id: 'u1', remark: 'ops', role: 'tenant-admin' }
    await flushPromises()

    expect(navLabels().join('|')).toContain('Admin')
    expect(q('.nav-identity')?.textContent ?? '').toContain('Admin')
    expect(q('.nav-logout')?.textContent ?? '').toContain('Disconnect')

    click(q('.nav-logout')!)
    await flushPromises()
    // The native binding revokes AND drops the stored session (the web
    // route alone would leave Bootstrap re-opening along it); the reload
    // then lands on the connect page.
    expect(logout).toHaveBeenCalledTimes(1)
    expect(api.logout).not.toHaveBeenCalled()
    expect(reload).toHaveBeenCalledTimes(1)

    delete (window as unknown as { go: unknown }).go
    vi.unstubAllGlobals()
  })

  it('native mode shows the connect entry and disconnects via the binding', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', {
      get href() {
        return 'http://localhost:34115/'
      },
      set href(_v: string) {
        /* navigation no-op */
      },
      reload,
    })
    const logout = vi.fn().mockResolvedValue({ state: 'authorization_required' })
    ;(window as unknown as { go: unknown }).go = { main: { App: { Logout: logout } } }

    api.getStatus.mockResolvedValue(bridgeStatus())
    mountPanel()
    await flushPromises()

    // The native-only entry appears alongside the bridge sections.
    const entry = all('.settings-nav-item').find((el) => el.textContent?.trim() === 'Connection')
    expect(entry).toBeTruthy()
    click(entry!)

    await flushPromises()
    click(q('[data-testid="native-disconnect"]')!)
    await flushPromises()
    expect(logout).toHaveBeenCalledTimes(1)
    expect(reload).toHaveBeenCalledTimes(1)

    delete (window as unknown as { go: unknown }).go
    vi.unstubAllGlobals()
  })
})
