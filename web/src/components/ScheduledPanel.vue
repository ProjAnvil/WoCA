<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { CalendarClock, Pencil, Plus, RefreshCw, Trash2, X } from 'lucide-vue-next'
import { useScheduledStore } from '../stores/scheduled'
import { useSessionStore } from '../stores/sessions'
import { useConfirmStore } from '../stores/confirm'
import WSkeleton from './ui/WSkeleton.vue'
import type { ScheduledTask } from '../types'

const { t, locale } = useI18n()
const scheduled = useScheduledStore()
const sessions = useSessionStore()
const confirmDialog = useConfirmStore()

const status = computed(() => scheduled.status)
const tasks = computed(() => scheduled.items ?? [])

// Session names for the target picker and the list column.
const sessionTitle = (id: string): string => {
  const s = sessions.sessions.find((x: { id: string; title?: string }) => x.id === id)
  return s ? s.title || id : id
}

function fmtTime(iso: string): string {
  if (!iso) return t('scheduled.noFire')
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return t('scheduled.noFire')
  return d.toLocaleString(locale.value === 'en' ? 'en' : 'zh-CN', {
    month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit',
  })
}

function specLabel(task: ScheduledTask): string {
  return task.spec === '@once' ? fmtTime(task.due_at) : task.spec
}

async function toggle(task: ScheduledTask) {
  await scheduled.update(task.id, { enabled: !task.enabled })
}

function askRemove(task: ScheduledTask) {
  confirmDialog.ask({
    title: t('scheduled.confirmDeleteTitle'),
    body: t('scheduled.confirmDeleteBody', { name: task.name || task.id, spec: specLabel(task) }),
    confirmLabel: t('scheduled.remove'),
    cancelLabel: t('common.cancel'),
    tone: 'danger',
  }).then((ok) => {
    if (ok) void scheduled.remove(task.id)
  })
}

// ---- create / edit dialog ----

const dialogOpen = ref(false)
const editingId = ref('')
const formError = ref('')
const saving = ref(false)

const form = reactive({
  name: '',
  sessionId: '',
  prompt: '',
  mode: 'cron' as 'cron' | 'once',
  cron: '',
  dueAt: '',
})

function openCreate() {
  editingId.value = ''
  formError.value = ''
  form.name = ''
  form.sessionId = sessions.activeId || sessions.sessions[0]?.id || ''
  form.prompt = ''
  form.mode = 'cron'
  form.cron = ''
  form.dueAt = ''
  dialogOpen.value = true
}

function openEdit(task: ScheduledTask) {
  editingId.value = task.id
  formError.value = ''
  form.name = task.name
  form.sessionId = task.session_id
  form.prompt = task.prompt
  form.mode = task.spec === '@once' ? 'once' : 'cron'
  form.cron = task.spec === '@once' ? '' : task.spec
  form.dueAt = toLocalInput(task.due_at)
  dialogOpen.value = true
}

// datetime-local inputs want "YYYY-MM-DDTHH:mm" in the user's local zone.
function toLocalInput(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function fromLocalInput(local: string): string {
  if (!local) return ''
  const d = new Date(local)
  if (Number.isNaN(d.getTime())) return ''
  return d.toISOString()
}

async function submit() {
  formError.value = ''
  if (!form.sessionId) { formError.value = t('scheduled.dialog.session'); return }
  if (!form.prompt.trim()) { formError.value = t('scheduled.dialog.prompt'); return }
  if (form.mode === 'cron' && !form.cron.trim()) { formError.value = t('scheduled.dialog.cron'); return }
  if (form.mode === 'once' && !form.dueAt) { formError.value = t('scheduled.dialog.dueAt'); return }
  saving.value = true
  try {
    let ok: boolean
    if (editingId.value) {
      ok = await scheduled.update(editingId.value, {
        name: form.name,
        prompt: form.prompt,
        ...(form.mode === 'cron'
          ? { spec: form.cron }
          : { spec: '@once', due_at: fromLocalInput(form.dueAt) }),
      })
    } else {
      ok = await scheduled.create({
        session_id: form.sessionId,
        name: form.name,
        prompt: form.prompt,
        ...(form.mode === 'cron'
          ? { spec: form.cron }
          : { due_at: fromLocalInput(form.dueAt) }),
      })
    }
    if (ok) dialogOpen.value = false
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section class="panel scheduled-panel" role="dialog" aria-label="{{ t('scheduled.title') }}">
    <header class="panel-head">
      <div class="panel-title-block">
        <h2 class="panel-title">{{ t('scheduled.title') }}</h2>
        <p class="panel-subtitle">{{ t('scheduled.subtitle') }}</p>
      </div>
      <div class="panel-actions">
        <button class="icon-btn" data-testid="scheduled-refresh" :title="t('scheduled.refresh')" :aria-label="t('scheduled.refresh')" @click="scheduled.load()">
          <RefreshCw :size="16" />
        </button>
        <button class="btn btn-primary" data-testid="scheduled-new" @click="openCreate">
          <Plus :size="15" />
          <span>{{ t('scheduled.newTask') }}</span>
        </button>
        <button class="icon-btn" :title="t('common.close')" :aria-label="t('common.close')" @click="scheduled.closePanel()">
          <X :size="17" />
        </button>
      </div>
    </header>

    <div class="panel-body">
      <div v-if="status === 'loading'" role="status">
        <WSkeleton variant="paragraph" />
        <span class="sr-only">{{ t('common.loading') }}</span>
      </div>

      <div v-else-if="status === 'unavailable'" class="empty-state">
        <CalendarClock :size="28" />
        <p>{{ t('scheduled.unavailable') }}</p>
      </div>

      <div v-else-if="status === 'error'" class="empty-state">
        <p role="alert">{{ scheduled.error || t('scheduled.loadFailed') }}</p>
        <button class="btn" @click="scheduled.load()">{{ t('scheduled.retry') }}</button>
      </div>

      <div v-else-if="tasks.length === 0" class="empty-state">
        <CalendarClock :size="28" />
        <p>{{ t('scheduled.empty') }}</p>
        <p class="muted">{{ t('scheduled.emptyHint') }}</p>
      </div>

      <table v-else class="task-table">
        <thead>
          <tr>
            <th>{{ t('scheduled.column.name') }}</th>
            <th>{{ t('scheduled.column.session') }}</th>
            <th>{{ t('scheduled.column.schedule') }}</th>
            <th>{{ t('scheduled.column.next') }}</th>
            <th>{{ t('scheduled.column.last') }}</th>
            <th class="actions-col">{{ t('scheduled.column.actions') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="task in tasks" :key="task.id" :class="{ paused: !task.enabled }">
            <td class="name-cell">
              <span class="task-name">{{ task.name || task.id }}</span>
              <span v-if="!task.enabled" class="chip chip-warn">{{ t('scheduled.paused') }}</span>
            </td>
            <td class="session-cell" :title="task.session_id">{{ sessionTitle(task.session_id) }}</td>
            <td><code>{{ specLabel(task) }}</code></td>
            <td>{{ task.enabled ? fmtTime(task.next_fire_at) : t('scheduled.noFire') }}</td>
            <td>{{ fmtTime(task.last_fired_at) }}</td>
            <td class="actions-col">
              <button
                class="icon-btn"
                :title="task.enabled ? t('scheduled.disable') : t('scheduled.enable')"
                :aria-label="task.enabled ? t('scheduled.disable') : t('scheduled.enable')"
                :disabled="scheduled.busyId === task.id"
                @click="toggle(task)"
              >
                <span v-if="task.enabled" class="pause-bars" aria-hidden="true" />
                <span v-else class="play-triangle" aria-hidden="true" />
              </button>
              <button
                class="icon-btn"
                :title="t('scheduled.edit')"
                :aria-label="t('scheduled.edit')"
                :disabled="scheduled.busyId === task.id"
                @click="openEdit(task)"
              >
                <Pencil :size="15" />
              </button>
              <button
                class="icon-btn danger"
                :title="t('scheduled.remove')"
                :aria-label="t('scheduled.remove')"
                :disabled="scheduled.busyId === task.id"
                @click="askRemove(task)"
              >
                <Trash2 :size="15" />
              </button>
            </td>
          </tr>
        </tbody>
      </table>

      <p v-if="scheduled.actionError" class="action-error" role="alert">
        {{ t('scheduled.actionFailed', { message: scheduled.actionError }) }}
      </p>
    </div>

    <div v-if="dialogOpen" class="overlay" @click.self="dialogOpen = false">
      <div class="card task-dialog">
        <div class="card-head">
          <span class="card-title">
            {{ editingId ? t('scheduled.dialog.editTitle') : t('scheduled.dialog.createTitle') }}
          </span>
          <button class="icon-btn" :aria-label="t('common.close')" @click="dialogOpen = false"><X :size="16" /></button>
        </div>
        <form class="task-form" @submit.prevent="submit">
          <label class="field-label">
            {{ t('scheduled.dialog.name') }}
            <input v-model="form.name" class="field" type="text" :placeholder="t('scheduled.dialog.namePlaceholder')">
          </label>
          <label class="field-label">
            {{ t('scheduled.dialog.session') }}
            <select v-model="form.sessionId" class="field" data-testid="scheduled-session">
              <option v-for="s in sessions.sessions" :key="s.id" :value="s.id">
                {{ s.title || s.id }}{{ s.workspaceName ? ' — ' + s.workspaceName : '' }}
              </option>
            </select>
          </label>
          <label class="field-label">
            {{ t('scheduled.dialog.prompt') }}
            <textarea
              v-model="form.prompt"
              class="field"
              rows="3"
              :placeholder="t('scheduled.dialog.promptPlaceholder')"
              data-testid="scheduled-prompt"
            />
          </label>
          <fieldset class="mode-fieldset">
            <legend>{{ t('scheduled.dialog.mode') }}</legend>
            <label class="radio-label">
              <input v-model="form.mode" type="radio" value="cron">
              {{ t('scheduled.dialog.modeCron') }}
            </label>
            <label class="radio-label">
              <input v-model="form.mode" type="radio" value="once">
              {{ t('scheduled.dialog.modeOnce') }}
            </label>
          </fieldset>
          <template v-if="form.mode === 'cron'">
            <label class="field-label">
              {{ t('scheduled.dialog.cron') }}
              <input
                v-model="form.cron"
                class="field mono"
                type="text"
                :placeholder="t('scheduled.dialog.cronPlaceholder')"
                data-testid="scheduled-cron"
              >
            </label>
            <p class="muted hint">{{ t('scheduled.dialog.cronHint') }}</p>
          </template>
          <label v-else class="field-label">
            {{ t('scheduled.dialog.dueAt') }}
            <input v-model="form.dueAt" class="field" type="datetime-local" data-testid="scheduled-due">
          </label>
          <p v-if="editingId" class="muted hint">{{ t('scheduled.dialog.editing', { name: form.name || editingId }) }}</p>
          <p v-if="formError" class="action-error" role="alert">{{ formError }}</p>
          <div class="dialog-actions">
            <button type="button" class="btn" @click="dialogOpen = false">{{ t('scheduled.dialog.cancel') }}</button>
            <button type="submit" class="btn btn-primary" :disabled="saving" data-testid="scheduled-save">
              {{ editingId ? t('scheduled.dialog.save') : t('scheduled.dialog.create') }}
            </button>
          </div>
        </form>
      </div>
    </div>
  </section>
</template>

<style scoped>
.scheduled-panel { display: flex; flex-direction: column; }
.panel-subtitle { color: var(--muted); font-size: var(--text-xs); margin: 2px 0 0; }
.task-table { width: 100%; border-collapse: collapse; font-size: var(--text-sm); }
.task-table th {
  text-align: left; font-weight: 500; color: var(--muted);
  padding: var(--space-1) var(--space-2); border-bottom: 1px solid var(--border);
}
.task-table td { padding: var(--space-2); border-bottom: 1px solid var(--border); vertical-align: top; }
.task-table tr.paused td { opacity: 0.6; }
.name-cell { display: flex; align-items: center; gap: var(--space-2); }
.task-name { font-weight: 500; }
.session-cell { max-width: 14ch; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.actions-col { text-align: right; white-space: nowrap; }
.chip-warn { background: var(--warn-soft); color: var(--text); border-radius: var(--radius-full, 999px); padding: 0 6px; font-size: var(--text-xs); }
.pause-bars, .play-triangle { display: inline-block; width: 15px; height: 15px; }
.pause-bars {
  background:
    linear-gradient(var(--text), var(--text)) 4px 2px / 3px 11px no-repeat,
    linear-gradient(var(--text), var(--text)) 9px 2px / 3px 11px no-repeat;
}
.play-triangle {
  background: linear-gradient(135deg, transparent 3px, var(--text) 3px, var(--text) 8px, transparent 8px);
  clip-path: polygon(30% 15%, 85% 50%, 30% 85%);
}
.task-dialog { width: min(480px, calc(100vw - 48px)); }
.task-form { display: flex; flex-direction: column; gap: var(--space-3); padding: var(--space-4); }
.mode-fieldset { border: 1px solid var(--border); border-radius: var(--radius-md, 8px); padding: var(--space-2) var(--space-3); display: flex; gap: var(--space-4); }
.radio-label { display: flex; align-items: center; gap: var(--space-1); }
.hint { font-size: var(--text-xs); margin: 0; }
.dialog-actions { display: flex; justify-content: flex-end; gap: var(--space-2); }
.action-error { color: var(--danger); font-size: var(--text-sm); }
.mono { font-family: var(--font-mono, monospace); }
.empty-state { display: flex; flex-direction: column; align-items: center; gap: var(--space-2); padding: var(--space-8) 0; color: var(--muted); }
</style>
