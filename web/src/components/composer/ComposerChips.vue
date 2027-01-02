<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useAgentStore } from '../../stores/agent'
import ContextChip from './chips/ContextChip.vue'
import ModeChip from './chips/ModeChip.vue'
import ModelChip from './chips/ModelChip.vue'
import QuotaChip from './chips/QuotaChip.vue'
import ThinkingChip from './chips/ThinkingChip.vue'
import { useChipPopoversHost } from './chips/chipPopovers'

// The composer's chip toolbar shell: permission mode / model / thinking
// level / context usage (with the cost-transparency popover) / quota. Each
// chip is its own component under ./chips and toggles its own popover
// through the shared popover state below; state lives in the stores so ⌘K
// and the composer stay in sync.
const agent = useAgentStore()
const { pop, ctxPinned, ctxOpen, closeAll } = useChipPopoversHost()

/* ------------------------- single-line scroll row -------------------------- */

// Audit 07: the toolbar must be one horizontal scroll row (wrapped chips
// stacked over the transcript on narrow shells). The fade mask only makes
// sense when the row actually overflows, so .scrollable is toggled here —
// chip labels are reactive (mode/model/quota/context), so every wrap is
// observed, not just the toolbar's own box.
const toolbarEl = ref<HTMLElement | null>(null)
const scrollable = ref(false)
let chipsRO: ResizeObserver | undefined

function syncScrollable() {
  const el = toolbarEl.value
  scrollable.value = !!el && el.scrollWidth - el.clientWidth > 1
}

onMounted(() => {
  if (typeof ResizeObserver !== 'undefined') {
    chipsRO = new ResizeObserver(syncScrollable)
    if (toolbarEl.value) {
      chipsRO.observe(toolbarEl.value)
      for (const el of toolbarEl.value.querySelectorAll<HTMLElement>('.ctl-wrap')) chipsRO.observe(el)
    }
  }
  syncScrollable()
  void agent.load()
  void agent.refreshQuota()
})

onBeforeUnmount(() => chipsRO?.disconnect())
</script>

<template>
  <!-- Chat-input toolbar: permission mode / thinking level / remaining quota.
       The overflow fade mask is dropped while any popover is open: masks
       paint fixed-position descendants too, and the popovers anchor fixed
       above their chip (usePopoverAnchoring). -->
  <div
    ref="toolbarEl"
    class="input-toolbar"
    :class="{ scrollable: scrollable && !pop && !ctxOpen }"
  >
    <ModeChip />
    <ModelChip />
    <ThinkingChip />
    <ContextChip />
    <QuotaChip />

    <!-- Clicking outside any popover (chips or pinned context) closes it -->
    <div v-if="pop || ctxPinned" class="ctl-backdrop" @click="closeAll()"></div>
  </div>
</template>
