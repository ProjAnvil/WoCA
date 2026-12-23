// SSE event contract — mirrors the Event* constants in
// internal/server/ssevents.go. ci/check-sse-contract.sh fails CI when the
// two drift apart, so keep the name list below in exact sync and quote only
// event names with single quotes in this file.
import type { ActivityKind, Goal } from '../types'

export const SSE_EVENT_TYPES = [
  'delta',
  'reasoning',
  'compaction',
  'goal_note',
  'tool_call',
  'tool_result',
  'interrupt',
  'interrupt_resolved',
  'timeout',
  'goal',
  'run_queued',
  'queue_position',
  'run_started',
  'resync',
  'auth_revoked',
  'done',
  'error',
  'session_state',
  'session_created',
  'wake_capped',
  'activity_changed',
] as const

export type SSEEventType = (typeof SSE_EVENT_TYPES)[number]

/** delta / reasoning / goal_note — streamed text chunk. */
export interface TextPayload {
  text?: string
}

/** compaction — the conversation was summarized ahead of a model request;
 * the token estimates around it. */
export interface CompactionPayload {
  before?: number
  after?: number
}

export interface ToolCallPayload {
  id: string
  name: string
  args: Record<string, unknown>
}

export interface ToolResultPayload {
  tool_call_id: string
  content: string
}

/** payload is the parked request value; its shape depends on kind. Cards
 * always carries every pending card of the pause (kind "multi" marks a
 * several-card pause with no single top-level payload). */
export interface InterruptPayload {
  kind: string
  payload?: unknown
  cards?: InterruptCardWire[]
}

/** One pending card of an interrupt event (mirror of the server's shape). */
export interface InterruptCardWire {
  id: string
  ns?: string
  kind: string
  payload: unknown
}

export interface InterruptResolvedPayload {
  kind?: string
}

/** Parked-interrupt TTL fired server-side; the terminal done event follows. */
export interface TimeoutPayload {
  kind?: string
  reason?: string
}

export interface GoalPayload {
  goal: Goal | null
  running: boolean
}

/** run_queued / queue_position — admission-gate queue position. */
export interface QueuePositionPayload {
  position?: number
}

/** Replay gap or ledger failure — refetch a full snapshot. */
export interface ResyncPayload {
  reason?: string
}

export interface AuthRevokedPayload {
  code?: string
}

/** done — cancelled runs carry their typed stop cause (stopmark.go's
 * wire-stable cause strings); a clean completion carries neither field. */
export interface DonePayload {
  cancelled?: boolean
  reason?: string
}

export interface ErrorPayload {
  message?: string
}

/** Global stream (GET /api/events): one session's run state. */
export interface SessionStatePayload {
  session_id: string
  status: string
  run_id?: string
}

/** run_started — auto/trigger are present only on wake-driver runs. */
export interface RunStartedPayload {
  auto?: boolean
  trigger?: string
}

/** Global stream: the session hit its auto-wake chain budget; queued items
 * wait for the next user run. */
export interface WakeCappedPayload {
  session: string
  queued: number
}

/** session_created — a session appeared outside this tab (A2A side-agent
 * delegation): the full summary, so the drawer inserts it without a
 * refetch. origin "a2a" marks the badge. */
export interface SessionCreatedPayload {
  id: string
  title: string
  updated_at: string
  message_count: number
  workspace: string
  workspace_name: string
  origin?: string
  run_status?: string
  run_id?: string
}

/** Global stream: signal-only — which session's activity changed and which
 * slice (ActivityKind). Carries no content: clients refetch the snapshot
 * through the authorized REST route. The kind union lives in ../types so
 * this file keeps only event names in single quotes (CI drift check). */
export interface ActivityChangedPayload {
  kind: ActivityKind
  session_id: string
}

export interface SSEEventPayloadMap {
  delta: TextPayload
  reasoning: TextPayload
  compaction: CompactionPayload
  goal_note: TextPayload
  tool_call: ToolCallPayload
  tool_result: ToolResultPayload
  interrupt: InterruptPayload
  interrupt_resolved: InterruptResolvedPayload
  timeout: TimeoutPayload
  goal: GoalPayload
  run_queued: QueuePositionPayload
  queue_position: QueuePositionPayload
  run_started: RunStartedPayload
  resync: ResyncPayload
  auth_revoked: AuthRevokedPayload
  done: DonePayload
  error: ErrorPayload
  session_state: SessionStatePayload
  session_created: SessionCreatedPayload
  wake_capped: WakeCappedPayload
  activity_changed: ActivityChangedPayload
}

export type SSEEventPayload<T extends SSEEventType> = SSEEventPayloadMap[T]
