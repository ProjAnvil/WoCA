import { nextTick, ref, type Ref } from 'vue'

/** Inline styles for one fixed-position popover card. */
export type PopoverStyle = Record<string, string>

/** A single anchored popover: the card element plus its computed style. */
export interface PopoverAnchor {
  style: Ref<PopoverStyle>
  card: Ref<HTMLElement | null>
  /** Resolves the `.ctl-wrap` chip wrapper an event fired from. */
  anchorOf(e: Event): HTMLElement | null
  /** Measures the wrap and positions the card fixed above it. */
  place(wrap: HTMLElement | null): Promise<void>
}

// Popovers anchor fixed above their chip (WDropdown idiom): the chip row is
// a scroll container, and a scroll container clips absolutely positioned
// children — including popovers opening above it. The chip is measured when
// its popover opens (chips cannot move while one is open: the shared
// backdrop covers the row), and the rendered width re-clamps the left edge
// so nothing crosses the viewport (12px guard both sides).
export function usePopoverAnchoring(): PopoverAnchor {
  const style = ref<PopoverStyle>({})
  const card = ref<HTMLElement | null>(null)

  function anchorOf(e: Event): HTMLElement | null {
    return (e.currentTarget as HTMLElement | null)?.closest('.ctl-wrap') ?? null
  }

  async function place(wrap: HTMLElement | null): Promise<void> {
    if (!wrap) return
    const r = wrap.getBoundingClientRect()
    const left = Math.max(12, Math.min(r.left, window.innerWidth - 12))
    style.value = {
      position: 'fixed',
      left: `${left}px`,
      bottom: `${window.innerHeight - r.top + 6}px`,
    }
    await nextTick()
    const w = card.value?.offsetWidth ?? 0
    if (w && left + w > window.innerWidth - 12) {
      style.value = { ...style.value, left: `${Math.max(12, window.innerWidth - w - 12)}px` }
    }
  }

  return { style, card, anchorOf, place }
}
