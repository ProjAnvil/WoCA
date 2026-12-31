import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import i18n from '../../i18n'

import OutputStyleSection from './OutputStyleSection.vue'
import { useServerSettingsStore } from '../../stores/serverSettings'
import type { AppSettings } from '../../types'

function baseServer(over: Partial<AppSettings> = {}): AppSettings {
  return {
    managed_fields: [],
    msg_plane_available: false,
    output_styles: ['default', 'concise', 'explanatory', 'learning'],
    ...over,
  } as AppSettings
}

function mountSection(pinia: ReturnType<typeof createPinia>) {
  return mount(OutputStyleSection, {
    global: { plugins: [i18n, pinia] },
  })
}

describe('OutputStyleSection', () => {
  beforeEach(() => {
    i18n.global.locale.value = 'en'
    setActivePinia(createPinia())
  })

  it('renders one radio per registered style with the stored one checked', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer({ output_style: 'concise' })
    settings.outputStyle = 'concise'
    const w = mountSection(pinia)
    const radios = w.findAll('input[type="radio"]')
    expect(radios.map((r) => (r.element as HTMLInputElement).value)).toEqual([
      'default',
      'concise',
      'explanatory',
      'learning',
    ])
    expect(radios.map((r) => (r.element as HTMLInputElement).checked)).toEqual([
      false,
      true,
      false,
      false,
    ])
    // The concise label and its answer-first hint surface the style's contract.
    expect(w.text()).toContain('Concise')
    expect(w.text()).toContain('no preamble, no closing summary')
  })

  it('drafts a picked style into the store (the dirty flag is store-level, covered in serverSettings.test.ts)', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer()
    settings.outputStyle = 'default'
    const w = mountSection(pinia)
    await w.findAll('input[type="radio"]')[2].setValue()
    expect(settings.outputStyle).toBe('explanatory')
  })

  it('renders the served vocabulary, not a web-side copy (engine drift guard)', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    // A style added engine-side rides GET /api/settings' output_styles;
    // the radio list must follow it instead of a hardcoded web array.
    settings.server = baseServer({ output_styles: ['default', 'concise', 'terse'] })
    settings.outputStyles = ['default', 'concise', 'terse']
    const w = mountSection(pinia)
    const radios = w.findAll('input[type="radio"]')
    expect(radios.map((r) => (r.element as HTMLInputElement).value)).toEqual([
      'default',
      'concise',
      'terse',
    ])
    // A style with no locale entry falls back to its raw name as the label —
    // never the raw i18n key — and renders no hint line.
    expect(w.text()).toContain('terse')
    expect(w.text()).not.toContain('settings.outputStyle.style.terse')
    expect(w.text()).not.toContain('settings.outputStyle.styleHint.terse')
  })

  it('locks the radios when the key rides the managed overlay', () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const settings = useServerSettingsStore()
    settings.server = baseServer({ managed_fields: ['output-style'] })
    const w = mountSection(pinia)
    for (const r of w.findAll('input[type="radio"]')) {
      expect((r.element as HTMLInputElement).disabled).toBe(true)
    }
  })
})
