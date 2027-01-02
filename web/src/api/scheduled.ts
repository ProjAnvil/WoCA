// The scheduled-tasks panel's REST surface (design 2026-12-06): the global
// durable task CRUD. S-B-0501 means "no settings database in this deployment
// form" — render unavailable, never an empty panel.
import i18n from '../i18n'
import type {
  CreateScheduledTaskInput,
  ScheduledTask,
  UpdateScheduledTaskInput,
} from '../types'
import { postJSON, request } from './transport'

// Wire types shared across modules live in ../types; re-exported here so
// facade consumers keep one import path (see client.ts for the rule).
export type { CreateScheduledTaskInput, UpdateScheduledTaskInput } from '../types'

/** GET /api/scheduled — every task, oldest first. */
export function getScheduledTasks(): Promise<{ tasks: ScheduledTask[]; server_time: string }> {
  return request('/api/scheduled', undefined, i18n.global.t('api.loadScheduledFailed'))
}

/** POST /api/scheduled. */
export function createScheduledTask(input: CreateScheduledTaskInput): Promise<{ task: ScheduledTask }> {
  return postJSON('/api/scheduled', input, i18n.global.t('api.createScheduledFailed'))
}

/** PATCH /api/scheduled/{id} — schedule edits and the enable toggle. */
export function updateScheduledTask(id: string, input: UpdateScheduledTaskInput): Promise<{ task: ScheduledTask }> {
  return request(
    `/api/scheduled/${encodeURIComponent(id)}`,
    { method: 'PATCH', body: JSON.stringify(input) },
    i18n.global.t('api.updateScheduledFailed'),
  )
}

/** DELETE /api/scheduled/{id}. */
export function deleteScheduledTask(id: string): Promise<void> {
  return request(
    `/api/scheduled/${encodeURIComponent(id)}`,
    { method: 'DELETE' },
    i18n.global.t('api.deleteScheduledFailed'),
  )
}
