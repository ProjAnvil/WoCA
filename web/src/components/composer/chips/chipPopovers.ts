import { computed, inject, provide, ref, type ComputedRef, type InjectionKey, type Ref } from 'vue'
import type { PopoverAnchor } from '../../../composables/usePopoverAnchoring'

/** Which chip popover is open ('' = none). Shared so that opening one chip's
 * popover closes the others — the toolbar shows one at a time. */
export type CtlPop = '' | 'mode' | 'thinking' | 'quota' | 'model'

/** The chip row's shared popover state. Owned by the ComposerChips shell and
 * injected by every chip: which popover is open, the pinned context popover
 * (the shared backdrop closes it), and the hover-driven context visibility
 * (the toolbar's overflow mask must drop while it is open). */
export interface ChipPopovers {
  pop: Ref<CtlPop>
  ctxPinned: Ref<boolean>
  ctxHover: Ref<boolean>
  ctxOpen: ComputedRef<boolean>
  /** Toggles one chip popover closed/open; on open, re-anchors it against
   * its chip (the caller passes its usePopoverAnchoring handle). */
  toggle(which: CtlPop, e?: Event, anchor?: PopoverAnchor): void
  /** Closes everything the shared backdrop covers. */
  closeAll(): void
}

const CHIP_POPOVERS: InjectionKey<ChipPopovers> = Symbol('chip-popovers')

/** Creates and provides the shared popover state — the ComposerChips shell only. */
export function useChipPopoversHost(): ChipPopovers {
  const pop = ref<CtlPop>('')
  const ctxPinned = ref(false)
  const ctxHover = ref(false)
  const ctxOpen = computed(() => ctxPinned.value || ctxHover.value)

  function toggle(which: CtlPop, e?: Event, anchor?: PopoverAnchor): void {
    const closing = pop.value === which
    pop.value = closing ? '' : which
    if (!closing && e && anchor) void anchor.place(anchor.anchorOf(e))
  }

  function closeAll(): void {
    pop.value = ''
    ctxPinned.value = false
  }

  const chips: ChipPopovers = { pop, ctxPinned, ctxHover, ctxOpen, toggle, closeAll }
  provide(CHIP_POPOVERS, chips)
  return chips
}

/** Injects the shared popover state — chips render inside ComposerChips. */
export function useChipPopovers(): ChipPopovers {
  const chips = inject(CHIP_POPOVERS)
  if (!chips) throw new Error('useChipPopovers must be used inside ComposerChips')
  return chips
}
