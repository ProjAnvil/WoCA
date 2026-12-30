import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import AppsSection from './AppsSection.vue'
import i18n from '../i18n'
import type { Settings } from '../types'

// The interactive-apps section. The contract that matters: the switch pins
// BOTH values (the operator's off switch is the point of the key — unlike
// the code-index pin-on), and the size field speaks KiB on the wire's bytes.
function base(): Settings {
  return {
    apps_enabled: true,
    apps_max_bytes: 262144,
  } as Settings
}

function mountWith(over: Partial<Settings> = {}) {
  const s: Settings = { ...base(), ...over }
  const drafts: Record<string, string> = {}
  const saves: Array<Record<string, unknown>> = []
  const w = mount(AppsSection, {
    global: {
      plugins: [i18n],
      provide: {
        cfg: {
          s,
          d: (f: string) => drafts[f],
          v: (f: string) => drafts[f] ?? '',
          setDraft: (f: string, v: string) => {
            drafts[f] = v
          },
          save: async (extra?: Record<string, unknown>) => {
            saves.push(extra ?? {})
          },
          saving: false,
          savedFlash: '',
          error: '',
          api: async () => new Response('{}', { status: 200 }),
        },
      },
    },
  })
  return { w, drafts }
}

describe('AppsSection', () => {
  it('renders the enabled switch on and the KiB field at the loaded value', () => {
    const { w } = mountWith()
    const sw = w.find('button[role="switch"]')
    expect(sw.attributes('aria-checked')).toBe('true')
    const field = w.find('input[type="number"]')
    expect((field.element as HTMLInputElement).value).toBe('256')
  })

  it('turning the switch off drafts a managed false', async () => {
    const { w, drafts } = mountWith()
    await w.find('button[role="switch"]').trigger('click')
    expect(drafts['apps_enabled']).toBe('false')
  })

  it('editing the size drafts bytes from the KiB field', async () => {
    const { w, drafts } = mountWith()
    const field = w.find('input[type="number"]')
    await field.setValue('512')
    expect(drafts['apps_max_bytes']).toBe(String(512 * 1024))
  })

  it('out-of-range sizes never draft', async () => {
    const { w, drafts } = mountWith()
    const field = w.find('input[type="number"]')
    await field.setValue('8') // below the 64 KiB floor
    expect(drafts['apps_max_bytes']).toBeUndefined()
    await field.setValue('9999') // above the 2048 KiB ceiling
    expect(drafts['apps_max_bytes']).toBeUndefined()
  })

  it('hides the size field when the capability is off', () => {
    const { w } = mountWith({ apps_enabled: false })
    expect(w.find('input[type="number"]').exists()).toBe(false)
  })
})
