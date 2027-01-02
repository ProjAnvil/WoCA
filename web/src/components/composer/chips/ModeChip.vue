<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ShieldCheck } from 'lucide-vue-next'
import { MODE_DESCRIPTIONS, MODE_LABELS, useAgentStore } from '../../../stores/agent'
import { useSessionStore } from '../../../stores/sessions'
import { useToastStore } from '../../../stores/toast'
import { usePopoverAnchoring } from '../../../composables/usePopoverAnchoring'
import type { PermissionMode } from '../../../types'
import { useChipPopovers } from './chipPopovers'

// The permission-mode chip: session-scoped mode switching (§4.2) through the
// agent store. Shares the row's popover state (one popover open at a time)
// and anchors its popover above itself.
const { t } = useI18n()
const store = useSessionStore()
const agent = useAgentStore()
const toast = useToastStore()

const { pop, toggle } = useChipPopovers()
const anchor = usePopoverAnchoring()
const { style, card } = anchor

// Polite announcement of mode switches (§4.2): no toast — switches are
// frequent; failures keep the existing toast.error path below.
const modeAnnouncement = ref('')

const modeList = Object.entries(MODE_LABELS) as [PermissionMode, string][]

async function pickMode(mode: PermissionMode) {
  try {
    // Session-scoped (§4.2): the switch applies to the active session's
    // policy only — the popover's note line says so.
    await agent.setMode(mode, store.activeId || undefined)
  } catch (e) {
    toast.error(e)
    return
  }
  modeAnnouncement.value = t('sessions.commands.permissionSwitched', {
    label: MODE_LABELS[mode] ?? mode,
    mode,
  })
  pop.value = ''
}
</script>

<template>
  <div class="ctl-wrap">
    <button
      class="ctl-chip"
      :class="{ open: pop === 'mode' }"
      :title="t('chat.switchModeTitle')"
      :aria-expanded="pop === 'mode'"
      data-testid="mode-chip"
      @click="toggle('mode', $event, anchor)"
    >
      <ShieldCheck :size="13" />
      <!-- Keyed label: the fade transition cross-fades mode switches (240ms). -->
      <Transition name="mode-fade" mode="out-in">
        <span :key="agent.modeLabel">{{ agent.modeLabel }}</span>
      </Transition>
    </button>
    <!-- Polite switch announcements live next to the chip they describe. -->
    <span class="sr-only" aria-live="polite">{{ modeAnnouncement }}</span>
    <div v-if="pop === 'mode'" ref="card" class="ctl-pop" :style="style">
      <div class="ctl-pop-header">{{ t('chat.permissionMode') }}</div>
      <div class="ctl-pop-note-line" data-testid="mode-session-note">{{ t('chat.modeSessionNote') }}</div>
      <button
        v-for="[m, label] in modeList"
        :key="m"
        class="ctl-opt"
        :class="{ active: agent.mode === m }"
        type="button"
        @click="pickMode(m)"
      >
        <span class="ctl-opt-name"
          >{{ label }}<span v-if="agent.mode === m" class="ctl-opt-session">{{ t('chat.modeSessionBadge') }}</span></span
        >
        <span class="ctl-opt-desc">{{ MODE_DESCRIPTIONS[m] }}</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
/* Session-scoped mode popover (§4.2): the note line under the header, the
   active option's "this session" suffix badge, and the 240ms label fade. */
.ctl-pop-note-line {
  padding: 2px 12px 8px;
  font-size: var(--text-xs);
  color: var(--muted);
}
.ctl-opt-session {
  margin-inline-start: 6px;
  padding: 1px 6px;
  border-radius: var(--radius-full);
  background: var(--brand-soft);
  color: var(--brand-text);
  font-size: var(--text-2xs);
}
.mode-fade-enter-active,
.mode-fade-leave-active {
  transition: opacity 240ms var(--ease-in-out);
}
.mode-fade-enter-from,
.mode-fade-leave-to {
  opacity: 0;
}
</style>
