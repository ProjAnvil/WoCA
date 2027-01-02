// WPanelShell (UIUX P1-10): the non-modal dialog shell the `.overlay`
// panels render through. Frozen contract: dialog semantics land on the
// panel's own root element (fallthrough attrs keep working — class,
// aria-label, @click.self), Tab cycles inside the shell, focus is NOT
// moved on engage, Escape passes through, the page keeps scrolling, and
// focus returns to the trigger when the panel goes inactive.
import { flushPromises, mount } from '@vue/test-utils'
import { withModifiers } from 'vue'
import { afterEach, describe, expect, it, vi } from 'vitest'
import WPanelShell from './WPanelShell.vue'

let w: ReturnType<typeof mount> | null = null

function mountShell() {
  w = mount(WPanelShell, {
    attrs: { class: 'overlay', 'aria-label': 'Demo panel' },
    slots: {
      default:
        '<button id="ps-first" type="button">first</button><button id="ps-last" type="button">last</button>',
    },
    attachTo: document.body,
  })
  return w
}

afterEach(() => {
  w?.unmount()
  w = null
  document.body.innerHTML = ''
})

function key(target: Element, k: string, shift = false) {
  const event = new KeyboardEvent('keydown', {
    key: k,
    shiftKey: shift,
    bubbles: true,
    cancelable: true,
  })
  target.dispatchEvent(event)
  return event
}

describe('WPanelShell', () => {
  it('renders the panel root with dialog semantics and fallthrough attrs', () => {
    const shell = mountShell()
    const root = shell.element as HTMLElement
    expect(root.tagName).toBe('DIV')
    expect(root.className).toBe('overlay')
    expect(root.getAttribute('role')).toBe('dialog')
    expect(root.getAttribute('aria-modal')).toBe('false')
    expect(root.getAttribute('aria-label')).toBe('Demo panel')
  })

  it('renders the caller-supplied root tag (section)', () => {
    w = mount(WPanelShell, { props: { tag: 'section' }, slots: { default: '<p>hi</p>' } })
    expect(w.element.tagName).toBe('SECTION')
    expect(w.element.getAttribute('role')).toBe('dialog')
  })

  it('keeps Tab inside the shell without moving focus on engage', async () => {
    mountShell()
    await flushPromises()
    // No initial focus move: whatever held focus before keeps it.
    expect(document.activeElement).not.toBe(document.getElementById('ps-first'))

    const last = document.getElementById('ps-last')!
    last.focus()
    expect(document.activeElement).toBe(last)
    const event = key(last, 'Tab')
    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(document.getElementById('ps-first'))

    key(document.getElementById('ps-first')!, 'Tab', true)
    expect(document.activeElement).toBe(last)
  })

  it('consumes neither Escape nor the body scroll lock', async () => {
    mountShell()
    await flushPromises()
    const onWindowKeydown = vi.fn()
    window.addEventListener('keydown', onWindowKeydown)
    document.activeElement?.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    )
    expect(onWindowKeydown).toHaveBeenCalledTimes(1)
    window.removeEventListener('keydown', onWindowKeydown)
    expect(document.body.style.overflow).toBe('')
  })

  it('returns focus to the trigger when the panel goes inactive', async () => {
    const trigger = document.createElement('button')
    trigger.id = 'ps-trigger'
    trigger.type = 'button'
    document.body.append(trigger)
    trigger.focus()

    w = mount(WPanelShell, {
      slots: { default: '<button id="ps-inner" type="button">inner</button>' },
      attachTo: document.body,
    })
    await flushPromises()
    document.getElementById('ps-inner')!.focus()
    await w.setProps({ active: false })
    await flushPromises()
    expect(document.activeElement).toBe(trigger)
  })

  it('forwards click.self backdrop-close without adding the behavior itself', () => {
    let selfClicked = 0
    w = mount(WPanelShell, {
      attrs: { onClick: withModifiers(() => selfClicked++, ['self']) },
      slots: { default: '<div id="ps-child">child</div>' },
      attachTo: document.body,
    })
    ;(w.element as HTMLElement).dispatchEvent(new MouseEvent('click', { bubbles: true }))
    expect(selfClicked).toBe(1)
    document.getElementById('ps-child')!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    expect(selfClicked).toBe(1)
  })
})
