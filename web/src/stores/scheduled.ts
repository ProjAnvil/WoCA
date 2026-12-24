// Durable scheduled tasks (design 2026-12-06): the panel's store. Follows
// the activity-store posture — re-read server truth after every action, no
// optimistic state; S-B-0501 renders as "unavailable", never an empty panel.
import { defineStore } from 'pinia'
import { ref } from 'vue'
import {
  createScheduledTask,
  deleteScheduledTask,
  getScheduledTasks,
  updateScheduledTask,
  type CreateScheduledTaskInput,
  type UpdateScheduledTaskInput,
} from '../api/client'
import { ApiError } from '../api/transport'
import { toErrorMessage } from '../lib/errors'
import type { ScheduledTask } from '../types'

export type ScheduledStatus = 'loading' | 'ready' | 'unavailable' | 'error'

export const useScheduledStore = defineStore('scheduled', () => {
  const panelOpen = ref(false)
  const items = ref<ScheduledTask[]>()
  const serverTime = ref('')
  const status = ref<ScheduledStatus>('loading')
  const error = ref('')
  /** The id whose action is in flight (one row-level action at a time). */
  const busyId = ref('')
  const actionError = ref('')

  function openPanel() {
    panelOpen.value = true
    void load()
  }

  // Palette/session-menu path: open the drawer AND its create dialog in one
  // step. The panel watches this flag — dialog state itself stays local.
  const createRequested = ref(0)
  function requestCreate() {
    panelOpen.value = true
    void load()
    createRequested.value++
  }
  // The panel consumes the signal on mount (its watcher runs immediate) and
  // clears it, so a later plain openPanel never re-opens the dialog.
  function consumeCreateRequest() {
    createRequested.value = 0
  }
  function closePanel() {
    panelOpen.value = false
  }

  async function load(): Promise<void> {
    if (status.value === 'unavailable') return
    if (!items.value) status.value = 'loading'
    try {
      const out = await getScheduledTasks()
      items.value = out.tasks
      serverTime.value = out.server_time
      status.value = 'ready'
      error.value = ''
    } catch (e) {
      if (e instanceof ApiError && e.code === 'S-B-0501') {
        status.value = 'unavailable'
        return
      }
      status.value = 'error'
      error.value = toErrorMessage(e)
    }
  }

  /** Runs one row-level action, then re-reads the server truth. */
  async function runAction(fn: () => Promise<unknown>, id: string): Promise<boolean> {
    busyId.value = id
    actionError.value = ''
    try {
      await fn()
      await load()
      return true
    } catch (e) {
      actionError.value = toErrorMessage(e)
      return false
    } finally {
      busyId.value = ''
    }
  }

  function create(input: CreateScheduledTaskInput) {
    return runAction(() => createScheduledTask(input), 'create')
  }
  function update(id: string, input: UpdateScheduledTaskInput) {
    return runAction(() => updateScheduledTask(id, input), id)
  }
  function remove(id: string) {
    return runAction(() => deleteScheduledTask(id), id)
  }

  function reset() {
    items.value = undefined
    serverTime.value = ''
    status.value = 'loading'
    error.value = ''
    actionError.value = ''
    busyId.value = ''
  }

  return {
    panelOpen, createRequested, items, serverTime, status, error, busyId, actionError,
    openPanel, requestCreate, consumeCreateRequest, closePanel, load, create, update, remove, reset,
  }
})
