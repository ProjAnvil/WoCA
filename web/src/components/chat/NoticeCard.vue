<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Bell } from 'lucide-vue-next'
import type { ChatItem } from '../../types'
import {
  compactSummaryBody,
  COMPACT_SUMMARY_MARKER,
  isCompactedNotice,
  isRunStoppedNotice,
  parseCompacted,
  parseRunStopped,
  stopNoticeKey,
} from '../../lib/transcript'
import { fmtTokens } from '../../lib/format'
import WCollapseCard from '../ui/WCollapseCard.vue'

// A harness notification (background completion / scheduled task / queued
// input / persisted run stop / compaction): compact dim system notice —
// collapsed monospace card, no avatar, never a user bubble. One of the
// kind cards ChatItemView dispatches to.
type NoticeItem = Extract<ChatItem, { kind: 'notice' }>

const props = defineProps<{ item: NoticeItem }>()
const { t } = useI18n()

const noticeContent = computed(() => props.item.content)
// A compaction reads under its own title. Three carriers share it: the live
// notice the auto path's compaction event reports, the manual /compact
// report (streamed as a machine-tag delta, persisted as the command turn's
// AI message — both routed to a notice; the card renders the localized
// copy) and the persisted summary (the System message messagesToItems maps
// to a notice; the summary body is its text).
const compactedLive = computed(() => isCompactedNotice(noticeContent.value))
const compactNotice = computed(() => noticeContent.value.startsWith(COMPACT_SUMMARY_MARKER))
const noticeTitle = computed(() =>
  compactNotice.value || compactedLive.value ? t('chat.compactNotice') : t('chat.notice'),
)
// Persisted stop tags (<run-stopped …/>) route to localized copy instead of
// the raw machine tag, keyed by the typed stop cause: an approval-wait
// timeout (parked_ttl) reads as a timeout, a lifecycle abort (server_stop)
// and a lost run lease (lease_lost) as their own copies, and anything else —
// malformed or unknown reason included — as a plain stop (stopNoticeKey, the
// same routing the live done event's notice uses). Every other notice keeps
// rendering its raw content.
const noticeBody = computed(() => {
  const content = noticeContent.value
  if (compactNotice.value) {
    return compactSummaryBody(content)
  }
  if (compactedLive.value) {
    const { before, after } = parseCompacted(content)
    return t('chat.compactedLive', { before: fmtTokens(before), after: fmtTokens(after) })
  }
  if (isRunStoppedNotice(content)) {
    return t(stopNoticeKey(parseRunStopped(content).reason))
  }
  return content
})
// Notices are static (harness-injected, never streamed): start collapsed.
const noticeOpen = ref(false)
</script>

<template>
  <WCollapseCard class="stream-card" :title="noticeTitle" :open="noticeOpen" @update:open="noticeOpen = $event">
    <template #icon><Bell :size="13" /></template>
    <template v-if="noticeOpen">
      <pre class="tool-output">{{ noticeBody }}</pre>
    </template>
  </WCollapseCard>
</template>
