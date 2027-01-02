<script setup lang="ts">
import { computed, ref } from 'vue'
import { useFocusTrap } from '../../composables/useFocusTrap'

// Non-modal dialog shell for the app's `.overlay` panels (UIUX P1-10): the
// dialog semantics WModal gives modals — role="dialog", Tab containment,
// focus return to the trigger — rendered as the panel's own root element.
// Deliberately NOT modal machinery: no Teleport, no backdrop wrapper, no
// initial focus move, no Esc consumption, no body scroll lock (those are
// interaction increments to be approved separately). Everything the panel
// binds (class, aria-label, @click.self …) falls through onto the root, so
// the panel's DOM shape and style selectors keep hitting as before.
defineOptions({ inheritAttrs: false })

const props = withDefaults(
  defineProps<{
    /** Root element tag — each panel keeps its original root (div/section). */
    tag?: string
    /** While true the Tab trap is engaged and focus return is armed. */
    active?: boolean
  }>(),
  { tag: 'div', active: true },
)

const panel = ref<HTMLElement | null>(null)
useFocusTrap(panel, computed(() => props.active), {
  tabOnly: true,
  autofocus: false,
  lockScroll: false,
})
// Template: v-bind="$attrs" sits before role/aria-modal so the shell's
// dialog semantics always win; everything else (class, aria-label,
// @click.self …) lands on the rendered root exactly as the panel bound it.
</script>

<template>
  <component :is="tag" ref="panel" v-bind="$attrs" role="dialog" aria-modal="false">
    <slot />
  </component>
</template>
