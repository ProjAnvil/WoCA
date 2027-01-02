<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Gauge } from 'lucide-vue-next'
import { useAgentStore } from '../../../stores/agent'
import { usePopoverAnchoring } from '../../../composables/usePopoverAnchoring'
import { useChipPopovers } from './chipPopovers'

// The quota chip: remaining usage windows through /api/quota. An
// unavailable quota (the store's quotaNone flag — derived from the
// underlying quota state, not from comparing the rendered label) shows the
// same "Not enabled" placeholder as the context chip instead of a bare dash.
const { t } = useI18n()
const agent = useAgentStore()

const { pop } = useChipPopovers()
const anchor = usePopoverAnchoring()
const { style, card } = anchor

const quotaNone = computed(() => agent.quotaNone)
const quotaLabel = computed(() => (quotaNone.value ? t('chat.quotaNotConfigured') : agent.quotaShort))

// Refresh the quota once before expanding the chip's popover.
function openQuota(e: Event) {
  if (pop.value === 'quota') {
    pop.value = ''
    return
  }
  pop.value = 'quota'
  void anchor.place(anchor.anchorOf(e))
  void agent.refreshQuota()
}
</script>

<template>
  <div class="ctl-wrap">
    <button
      class="ctl-chip"
      :class="{ open: pop === 'quota' }"
      :title="quotaNone ? t('chat.viewQuota') : agent.quotaShort"
      :aria-expanded="pop === 'quota'"
      @click="openQuota($event)"
    >
      <Gauge :size="13" />
      <span>{{ agent.quotaLoading ? t('chat.querying') : quotaLabel }}</span>
    </button>
    <div v-if="pop === 'quota'" ref="card" class="ctl-pop quota-pop" :style="style">
      <div class="ctl-pop-header">
        {{ t('chat.quota') }}
        <button class="ctl-refresh" type="button" @click="agent.refreshQuota()">{{ t('common.refresh') }}</button>
      </div>
      <div class="quota-body">{{ agent.quotaError || agent.quotaText }}</div>
    </div>
  </div>
</template>
