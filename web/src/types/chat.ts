// Chat-domain shared types: conversation items, attachments, run lifecycle,
// the transcript wire shape, and the runtime agent controls shown at the
// chat input. These mirror the Go server's JSON.

// A conversation is a flat, ordered list of items produced by the agent.
export type ChatItem =
  | {
      id: string
      kind: 'user'
      content: string
      attachments?: Attachment[]
      /** Set on live sends (this process) — drives the msg-send entrance. */
      fresh?: boolean
    }
  | {
      id: string
      kind: 'assistant'
      content: string
      streaming: boolean
      /** Unix ms when the bubble first appeared (debug copy button). */
      ts?: number
      /** Backend run that produced this bubble (debug copy button). */
      srcRun?: string
    }
  | {
      id: string
      kind: 'reasoning'
      content: string
      /** True while the model is still streaming this thinking segment. */
      streaming: boolean
      /** Unix ms when the segment started (elapsed/duration labels). */
      startedAt?: number
      /** Total thinking time, set when the segment closes. */
      durationMs?: number
    }
  | {
      id: string
      kind: 'goal_note'
      content: string
      /** True while the goal loop is still appending to this block. */
      streaming: boolean
    }
  | {
      id: string
      kind: 'notice'
      content: string
    }
  | {
      id: string
      kind: 'tool_call'
      toolCallId: string
      name: string
      args: Record<string, unknown>
      /** Tool output merged onto the call's card once it arrives. */
      result?: string
    }
  | { id: string; kind: 'tool_result'; toolCallId: string; content: string }

/** An image attached to a prompt (paste or file picker). */
export interface Attachment {
  id: string
  name: string
  mimeType: string
  /** `data:image/png;base64,…` — used directly in <img :src>. */
  dataUrl: string
  /** Bare base64 payload sent to the run API. */
  base64: string
}

/** One autocomplete entry (skill or subagent) with its description. */
export interface CompletionEntry {
  name: string
  description: string
}

export type RunStatus = 'idle' | 'queued' | 'running' | 'awaiting' | 'done' | 'error'

/** POST /api/runs response — state is 'queued' when another run holds the session gate. */
export interface CreateRunResponse {
  run_id: string
  session_id: string
  state: 'queued' | 'running'
  queue_position: number
}

/** One pending input in a session's queue snapshot: the stable id the
 * reorder/remove actions address, and the text the item carries. */
export interface SessionQueueItem {
  id: number
  text: string
}

// --- transcript (the Go server's messages.Message JSON shape) ---

export interface TranscriptMessage {
  role: string
  content?: string
  tool_calls?: Array<{ id?: string; name: string; args?: Record<string, unknown> }>
  tool_call_id?: string
  /** Multimodal content blocks ({type:"image", mime_type, base64} etc.). */
  content_blocks?: Array<{
    type?: string
    mime_type?: string
    base64?: string
    text?: string
    /** ReasoningBlock text (thinking / reasoning_content). */
    reasoning?: string
  }>
}

// --- runtime agent controls (mirror /api/agent and /api/quota) ---

export type PermissionMode = 'default' | 'acceptEdits' | 'bypassPermissions' | 'readOnly' | 'plan'
export type ThinkingLevel = 'off' | 'low' | 'medium' | 'high'

/** Live agent state shown next to the chat input. */
export interface AgentState {
  provider: string
  model: string
  permission_mode: PermissionMode
  plan_mode: boolean
  thinking: {
    level: ThinkingLevel
    budget: number
    /** False when the current model has no thinking mode (chip disabled). */
    supported: boolean
    /** Levels the provider template allows, e.g. ['low','medium','high']. */
    levels: ThinkingLevel[]
    /** How the provider maps levels onto its knob (hint shown in the drawer). */
    note?: string
  }
}
