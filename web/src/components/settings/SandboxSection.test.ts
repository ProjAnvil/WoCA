import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import i18n from '../../i18n'

import SandboxSection from './SandboxSection.vue'
import { useServerSettingsStore } from '../../stores/serverSettings'
import type { AppSettings } from '../../types'

function baseServer(over: Partial<AppSettings> = {}): AppSettings {
  return {
    managed_fields: [],
    msg_plane_available: false,
    local_sandbox_supported: true,
    local_sandbox_version: '1.8.0',
    ...over,
  } as AppSettings
}

function mountSection(pinia: ReturnType<typeof createPinia>) {
  return mount(SandboxSection, {
    global: { plugins: [i18n, pinia] },
  })
}

describe('SandboxSection', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'en'
    setActivePinia(createPinia())
  })

  it('renders an enabled switch on a supported machine', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer()
    const w = mountSection(pinia)
    const sw = w.find('button.switch')
    expect(sw.exists()).toBe(true)
    expect((sw.element as HTMLButtonElement).disabled).toBe(false)
    // The CLI version chip surfaces the probed capability.
    expect(w.text()).toContain('1.8.0')
    // Off means the image field stays hidden.
    expect(w.find('input[type="text"]').exists()).toBe(false)
  })

  it('disables the switch and shows the reason when unsupported', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer({
      local_sandbox_supported: false,
      local_sandbox_reason: 'the local sandbox requires Apple Silicon',
      local_sandbox_version: undefined,
    })
    settings.localSandboxEnabled = true
    const w = mountSection(pinia)
    const sw = w.find('button.switch')
    expect((sw.element as HTMLButtonElement).disabled).toBe(true)
    expect(w.text()).toContain('the local sandbox requires Apple Silicon')
  })

  it('reveals the image field when the sandbox is on and drafts it into the store', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer()
    settings.localSandboxEnabled = true
    const w = mountSection(pinia)
    const input = w.find('input[type="text"]')
    expect(input.exists()).toBe(true)
    await input.setValue('docker.io/library/alpine:3.21')
    expect(settings.localSandboxImage).toBe('docker.io/library/alpine:3.21')
  })

  it('locks the switch when the key rides the managed overlay', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer({ managed_fields: ['local-sandbox-enabled'] })
    const w = mountSection(pinia)
    const sw = w.find('button.switch')
    expect((sw.element as HTMLButtonElement).disabled).toBe(true)
  })
})
