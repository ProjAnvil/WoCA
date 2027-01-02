<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ChevronRight, Folder, Hand, Loader2, MessageSquare, Plus, Star, Trash2 } from 'lucide-vue-next'
import { useSessionStore } from '../stores/sessions'
import { useActivityStore } from '../stores/activity'
import { useConfirmStore } from '../stores/confirm'
import { useToastStore } from '../stores/toast'
import { useUiStore } from '../stores/ui'
import { fuzzyScore } from '../lib/fuzzy'
import type { Session } from '../types'

// Sessions grouped by workspace with per-group drawers (collapse/expand).
// The status of each session shows on its row: spinner = running, hand =
// awaiting your decision.
const { t } = useI18n()
const toast = useToastStore()
const store = useSessionStore()
const activity = useActivityStore()
const confirmDialog = useConfirmStore()
const ui = useUiStore()

// Hosts that need the list to close on selection pass a callback (the
// tablet rail's flyout); the component stays band-agnostic — no media
// sniffing, the ≤640 drawer keeps its own sidebarOpen path.
const props = defineProps<{
  onSelectExtra?: () => void
}>()

// Picking a session closes the ≤640px drawer so the chat is visible again.
// No width sniffing: sidebarOpen is only ever true on drawer shells (the
// hamburger that sets it is media-scoped), so on wide shells the close is a
// permanent no-op.
function selectSession(s: Session) {
  void store.setActive(s.id)
  if (ui.sidebarOpen) ui.closeSidebar()
  props.onSelectExtra?.()
}

// Collapsed groups (default: expanded); switching the active session's
// workspace re-expands that group.
const collapsed = ref(new Set<string>())
function isOpen(key: string): boolean {
  return !collapsed.value.has(key)
}
function toggle(key: string) {
  const next = new Set(collapsed.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  collapsed.value = next
}

// Switching workspaces keeps the new active group open.
watch(
  () => store.activeWorkspaceKey,
  (key) => collapsed.value.delete(key),
)

// ---------------- search / pinned / empty sessions ----------------

const query = ref('')

// A session that never sent anything still carries a default title; the
// same spellings the send path rewrites (stores/sessions) identify them.
function isEmptySession(s: Session): boolean {
  return !s.title || s.title === 'New session' || s.title === '\u65B0\u4F1A\u8BDD' || s.title === t('sessions.newSession')
}

// Pinned sessions float to the top of their group; the rest keep the
// store's newest-first order. Pinned-ness is a local preference (ui store).
function ordered(visible: Session[]): Session[] {
  return [...visible].sort((a, b) => Number(ui.isPinned(b.id)) - Number(ui.isPinned(a.id)))
}

// Search filters by fuzzy match on the title; while searching, empty
// sessions participate too and every group opens.
function matches(s: Session): boolean {
  if (!query.value.trim()) return true
  return fuzzyScore(query.value, s.title || t('sidebar.newSession')) !== null
}

const visibleGroups = computed(() =>
  store.workspaceGroups
    .map((g) => ({ ...g, sessions: g.sessions.filter(matches) }))
    .filter((g) => query.value.trim() ? g.sessions.length > 0 : true),
)

// Empty sessions fold into the tray only once they are stale: the ACTIVE
// one and the group's 3 most recent sessions always stay in the main list,
// so a fresh "New chat" never vanishes the moment a second one is created.
// Everything older and empty is the noise the tray exists for.
const EMPTY_KEEP = 3
function foldIndex(g: { sessions: Session[] }, x: Session): number {
  const i = g.sessions.indexOf(x)
  return i < 0 ? Number.MAX_SAFE_INTEGER : i
}
function nonEmpty(g: { sessions: Session[] }): Session[] {
  return ordered(
    g.sessions.filter(
      (x, i) => !isEmptySession(x) || x.id === store.activeId || i < EMPTY_KEEP,
    ),
  )
}
function empties(g: { sessions: Session[] }): Session[] {
  return g.sessions.filter(
    (x, i) => isEmptySession(x) && x.id !== store.activeId && i >= EMPTY_KEEP,
  )
}

// Empty-session tray: collapsed by default (the rows are noise), with a
// batch cleanup behind the shared destructive confirm.
const emptyOpen = ref(new Set<string>())
function emptyTrayOpen(key: string): boolean {
  return emptyOpen.value.has(key)
}
function toggleEmptyTray(key: string) {
  const next = new Set(emptyOpen.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  emptyOpen.value = next
}
async function clearEmpties(key: string, list: Session[]) {
  if (!list.length) return
  const ok = await confirmDialog.ask({
    title: t('sidebar.clearEmptyTitle'),
    body: t('sidebar.clearEmptyBody', { count: list.length }),
    confirmLabel: t('sidebar.clearEmptyAction'),
    cancelLabel: t('common.cancel'),
    tone: 'danger',
  })
  if (!ok) return
  for (const s of list) {
    try {
      await store.deleteSession(s.id)
    } catch (e) {
      toast.error(e)
      return
    }
  }
  toast.success(t('sidebar.clearedEmpty', { count: list.length }))
}

function shortTime(iso: string): string {
  if (!iso) return t('sidebar.justNow')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const now = new Date()
  const diff = now.getTime() - d.getTime()
  const min = Math.floor(diff / 60000)
  if (min < 1) return t('sidebar.justNow')
  if (min < 60) return t('sidebar.minutesAgo', { min })
  const hr = Math.floor(min / 60)
  if (hr < 24) return t('sidebar.hoursAgo', { hr })
  return t('sidebar.daysAgo', { days: Math.floor(hr / 24) })
}

// Deleting a session removes its transcript server-side; a live run refuses
// (removeSession throws — surfaced via toast). D2: before the destructive
// confirm, list what is still running in the TARGET session (fetched on
// demand when not cached); afterwards, surface the server's teardown report.
async function removeSession(s: Session) {
  const title = s.title || t('sidebar.newSession')
  // Counts null = unknown (activity API unavailable in this deployment, or
  // the read failed — the error itself lives in that session's activity
  // state); the confirm then omits the counts line rather than blocking.
  const counts = await activity.runningCountsFor(s.id)
  let body = t('sidebar.deleteSessionConfirm', { title })
  if (counts && (counts.shells > 0 || counts.tasks > 0 || counts.crons > 0)) {
    body +=
      ' ' +
      t('sidebar.deleteSessionRunning', {
        shells: counts.shells,
        tasks: counts.tasks,
        crons: counts.crons,
      })
  }
  const ok = await confirmDialog.ask({
    title: t('sidebar.deleteSession'),
    body,
    confirmLabel: t('common.delete'),
    cancelLabel: t('common.cancel'),
    tone: 'danger',
  })
  if (!ok) return
  try {
    const report = await store.deleteSession(s.id)
    if (
      report &&
      (report.shells_killed > 0 || report.tasks_stopped > 0 || report.crons_deleted > 0)
    ) {
      toast.success(
        t('sidebar.deleteSessionReport', {
          shells: report.shells_killed,
          tasks: report.tasks_stopped,
          crons: report.crons_deleted,
        }),
      )
    }
  } catch (e) {
    toast.error(e)
  }
}
</script>

<template>
  <div class="ws-groups">
    <div class="session-search">
      <input
        v-model="query"
        class="session-search-input"
        type="search"
        :placeholder="t('sidebar.searchSessions')"
        :aria-label="t('sidebar.searchSessions')"
      />
    </div>
    <div v-for="g in visibleGroups" :key="g.key" class="ws-group">
      <div class="ws-group-head">
        <button class="ws-group-toggle" :aria-expanded="isOpen(g.key)" @click="toggle(g.key)">
          <ChevronRight :size="13" class="chevron" :class="{ open: isOpen(g.key) }" />
          <Folder :size="14" class="ws-folder-icon" />
          <span class="ws-group-name" :title="g.path || g.name">{{ g.name }}</span>
          <span class="ws-group-count">{{ g.sessions.length }}</span>
        </button>
        <button
          class="icon-btn ws-new-btn"
          :title="t('sidebar.newSessionHere')"
          :aria-label="t('sidebar.newSessionHere')"
          @click="store.createSession({ path: g.path, name: g.name })"
        >
          <Plus :size="14" />
        </button>
      </div>

      <Transition name="fade">
        <div v-if="isOpen(g.key)" class="ws-sessions">
        <div
          v-for="s in (query.trim() ? ordered(g.sessions) : nonEmpty(g))"
          :key="s.id"
          class="session-row"
          :class="{ active: s.id === store.activeId, awaiting: store.runStateOf(s.id) === 'awaiting' }"
          :aria-current="s.id === store.activeId ? 'true' : undefined"
        >
          <button
            class="session-item"
            :class="{ active: s.id === store.activeId }"
            :aria-current="s.id === store.activeId ? 'true' : undefined"
            data-testid="session-item"
            :data-sid="s.id"
            @click="selectSession(s)"
          >
            <Loader2
              v-if="store.runStateOf(s.id) === 'running'"
              :size="15"
              class="session-icon spinning"
              :title="t('sidebar.running')"
            />
            <Hand
              v-else-if="store.runStateOf(s.id) === 'awaiting'"
              :size="15"
              class="session-icon awaiting"
              :title="t('sidebar.awaitingDecision')"
            />
            <MessageSquare v-else :size="15" class="session-icon" />
            <span v-if="s.origin === 'a2a'" class="session-a2a-badge" :title="t('sidebar.a2aBadgeTitle')">{{
              t('sidebar.a2aBadge')
            }}</span>
            <span class="session-title">{{ s.title }}</span>
            <span class="session-time">{{ shortTime(s.updatedAt) }}</span>
          </button>
          <button
            class="session-pin"
            type="button"
            :class="{ pinned: ui.isPinned(s.id) }"
            :title="ui.isPinned(s.id) ? t('sidebar.unpinSession') : t('sidebar.pinSession')"
            :aria-label="ui.isPinned(s.id) ? t('sidebar.unpinSession') : t('sidebar.pinSession')"
            @click="ui.togglePin(s.id)"
          >
            <Star :size="12" aria-hidden="true" />
          </button>
          <button
            class="session-del"
            type="button"
            :title="t('sidebar.deleteSession')"
            :aria-label="t('sidebar.deleteSession')"
            @click="removeSession(s)"
          >
            <Trash2 :size="12" aria-hidden="true" />
          </button>
          </div>
        <!-- Never-sent sessions folded into a tray: the rows are noise in a
             long-lived workspace; search still reaches inside the tray. -->
        <div v-if="!query.trim() && empties(g).length" class="empty-tray">
          <button class="empty-tray-head" type="button" :aria-expanded="emptyTrayOpen(g.key)" @click="toggleEmptyTray(g.key)">
            <ChevronRight :size="12" class="chevron" :class="{ open: emptyTrayOpen(g.key) }" />
            <span>{{ t('sidebar.emptySessions', { count: empties(g).length }) }}</span>
          </button>
          <button
            v-if="emptyTrayOpen(g.key)"
            class="empty-tray-clear"
            type="button"
            @click="clearEmpties(g.key, empties(g))"
          >
            {{ t('sidebar.clearEmptyAction') }}
          </button>
          <template v-if="emptyTrayOpen(g.key)">
            <div v-for="s in empties(g)" :key="s.id" class="session-row">
              <button class="session-item" :data-sid="s.id" @click="selectSession(s)">
                <MessageSquare :size="15" class="session-icon" />
                <span class="session-title">{{ s.title || t('sidebar.newSession') }}</span>
                <span class="session-time">{{ shortTime(s.updatedAt) }}</span>
              </button>
              <button
                class="session-del"
                type="button"
                :title="t('sidebar.deleteSession')"
                :aria-label="t('sidebar.deleteSession')"
                @click="removeSession(s)"
              >
                <Trash2 :size="12" aria-hidden="true" />
              </button>
            </div>
          </template>
        </div>
        </div>
      </Transition>
    </div>
  </div>
</template>

<style scoped>
/* Search field above the groups. */
.session-search {
  padding: 2px 10px 8px;
}
.session-search-input {
  width: 100%;
  height: 26px;
  padding: 0 8px;
  font-size: var(--text-xs);
  color: var(--text);
  background: var(--surface-2);
  border: 1px solid var(--border);
  border-radius: var(--radius-sm);
}
.session-search-input:focus {
  outline: none;
  border-color: var(--focus);
}
.session-search-input::placeholder {
  color: var(--muted);
}

/* Pin affordance rides beside delete; pinned rows carry a filled star. */
.session-pin {
  flex: 0 0 auto;
  display: grid;
  place-items: center;
  width: 22px;
  height: 22px;
  border-radius: var(--radius-sm);
  color: var(--muted);
  opacity: 0;
  transition: opacity 0.12s ease, color 0.12s ease;
}
.session-pin:hover {
  color: var(--text);
}
.session-pin.pinned {
  opacity: 1;
  color: var(--w-amber-500);
}
.session-row:hover .session-pin,
.session-row:focus-within .session-pin {
  opacity: 0.55;
}
.session-row:hover .session-pin.pinned,
.session-row:focus-within .session-pin.pinned {
  opacity: 1;
}
@media (pointer: coarse) {
  .session-pin {
    opacity: 0.55;
  }
  .session-pin.pinned {
    opacity: 1;
  }
}

/* Empty-session tray. */
.empty-tray {
  margin: 2px 6px 4px 22px;
}
.empty-tray-head {
  display: flex;
  align-items: center;
  gap: 5px;
  width: 100%;
  padding: 3px 4px;
  font-size: var(--text-2xs);
  color: var(--muted);
  text-align: left;
}
.empty-tray-head:hover {
  color: var(--text-2);
}
.empty-tray-head .chevron {
  transition: transform 0.12s ease;
}
.empty-tray-head .chevron.open {
  transform: rotate(90deg);
}
.empty-tray-clear {
  margin: 2px 0 4px;
  padding: 2px 8px;
  font-size: var(--text-2xs);
  color: var(--danger);
  border: 1px solid var(--border);
  border-radius: var(--radius-full);
}
.empty-tray-clear:hover {
  background: color-mix(in srgb, var(--danger) 10%, transparent);
}

/* Touch-target fixes (w320 audit) layered over the shared row styles in
   styles/layout.css (owned by another workstream — scoped selectors here
   win the cascade without touching that file). */
/* The shared rule sizes the delete affordance at 22px; 24px is the minimum
   reliable hit target. */
.session-del {
  width: 24px;
  height: 24px;
}
/* Hover-only reveal leaves keyboard users a hidden target: surface it as
   soon as anything inside the row takes focus, and keep it fully visible
   while it is the focused element. */
.session-row:focus-within .session-del {
  opacity: 0.55;
}
.session-del:focus-visible {
  opacity: 1;
}
</style>
