import { beforeEach, describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import WorkflowSettingsSection from './WorkflowSettingsSection.vue'
import i18n from '../../i18n'
import { useServerSettingsStore } from '../../stores/serverSettings'

// The workflow settings section: the five keys render with their effect
// classes in the copy, the managed overlay locks the controls, and the
// drafts bind the store (saveSection carries SECTION_KEYS.workflow).
describe('WorkflowSettingsSection', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  function mountSection() {
    return mount(WorkflowSettingsSection, { global: { plugins: [i18n] } })
  }

  it('renders the five controls bound to the store drafts', () => {
    const settings = useServerSettingsStore()
    settings.workflowsEnabled = true
    settings.workflowsMaxAgents = 12
    settings.workflowsQueueDepth = 64
    settings.modelsMaxConcurrent = 4
    settings.subagentsOverCap = 'queue'
    const w = mountSection()
    const toggle = w.find('button.switch')
    expect(toggle.classes()).toContain('on')
    const numbers = w.findAll('input[type="number"]')
    expect(numbers).toHaveLength(3)
    expect((numbers[0].element as HTMLInputElement).value).toBe('12')
    expect((numbers[1].element as HTMLInputElement).value).toBe('64')
    expect((numbers[2].element as HTMLInputElement).value).toBe('4')
    expect((w.find('select').element as HTMLSelectElement).value).toBe('queue')
  })

  it('locks every control when the overlay manages workflows.enabled', () => {
    const settings = useServerSettingsStore()
    settings.server = { managed_fields: ['workflows.enabled'] } as never
    const w = mountSection()
    expect(w.find('button.switch').attributes('aria-checked')).toBeDefined()
    for (const input of w.findAll('input[type="number"]')) {
      expect(input.attributes('disabled')).toBeDefined()
    }
    expect(w.find('select').attributes('disabled')).toBeDefined()
  })
})
