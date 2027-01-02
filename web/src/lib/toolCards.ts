// Pure tool-card classifiers for the chat stream's tool rendering: which
// specialized card a tool_call maps to (app / workflow / task list), and the
// tolerant args reads those cards derive their rows from. No Vue here —
// both mapping layers (live stream, transcript reload) produce the same
// tool_call shape, so the routing below is what makes reload parity
// structural.
import type { ChatItem, TodoItem } from '../types'

// Tool failures surface as result strings with a leading "Error:" (the
// executor's convention, e.g. registry.go "Error: %v"). Leading whitespace
// must not defeat the test (results can arrive indented).
export function isToolFailure(result: string | undefined): boolean {
  return /^error:/i.test(String(result).trimStart())
}

// The specialized cards are stricter than the tri-state icon above: a
// result that mentions "error:" anywhere — not only as the leading
// convention — falls back to the generic tool card, whose result text is
// the deliverable there.
function resultMentionsError(result: string | undefined): boolean {
  return /error:/i.test(String(result ?? ''))
}

// The AppWrite tool's card is the app itself, not the generic input/output
// card: metadata rides the structured args (title, slug), so the card
// derives everything from them — nothing is parsed from the result text. A
// FAILED call (result mentions "Error:") falls through to the generic tool
// card: no app file exists, and the app-shaped "no longer in the
// workspace" copy would misdescribe a validation rejection.
export function isAppCard(item: ChatItem): boolean {
  return item.kind === 'tool_call' && item.name === 'AppWrite' && !resultMentionsError(item.result)
}

// The WorkflowRun tool's card: the run's live observation surface — the
// graph's nodes with their states, polled from the session's workflow
// snapshot while the call runs. A FAILED call (result mentions "Error:")
// falls through to the generic tool card, same posture as the app card:
// the error text is the deliverable there.
export function isWorkflowCard(item: ChatItem): boolean {
  return (
    item.kind === 'tool_call' && item.name === 'WorkflowRun' && !resultMentionsError(item.result)
  )
}

// The TodoWrite tool's card is the session's task list at the call's
// position — Codex's update_plan card. The checklist rides the structured
// args (todos: content/status/active_form), nothing is parsed from the
// result text. By default TodoWrite replaces the list wholesale (the tool
// description's "send every item each time"), so each card is a snapshot
// of its own call. A merge call (merge:true) carries only a delta in its
// args — untouched pre-existing items never appear in them, so the args
// cannot reconstruct the merged list; those calls fall back to the generic
// tool card (whose result text shows the merged list), keeping the card's
// whole-list invariant true. A FAILED call falls back too: the list never
// landed, and a checklist would misdescribe a rejected write.
export function isTodoCard(item: ChatItem): boolean {
  return (
    item.kind === 'tool_call' &&
    item.name === 'TodoWrite' &&
    item.args.merge !== true &&
    !resultMentionsError(item.result)
  )
}

// The graph name rides the args as a JSON document; the session's workflow
// snapshot overrides it once live.
export function workflowGraphName(args: Record<string, unknown>): string {
  const raw = typeof args.graph === 'string' ? args.graph : ''
  if (!raw) return ''
  try {
    return (JSON.parse(raw) as { name?: string }).name ?? ''
  } catch {
    return ''
  }
}

// The wire-stable todo statuses (the web twin of tools.Todo's Status values
// in engine/tools/todo.go); anything else degrades to pending so a garbled
// arg never renders raw.
export const TODO_STATUSES: ReadonlySet<string> = new Set([
  'pending',
  'in_progress',
  'completed',
  'cancelled',
])

function isTodoStatus(value: unknown): value is TodoItem['status'] {
  return typeof value === 'string' && TODO_STATUSES.has(value)
}

// todoItemsOf normalizes the args' todos array into TodoItem rows — the
// same tolerant per-field reads the app card applies to its args (title,
// slug): non-objects drop out, unknown statuses degrade to pending, and
// only non-empty active_form strings pass through.
export function todoItemsOf(args: Record<string, unknown>): TodoItem[] {
  const raw = args.todos
  if (!Array.isArray(raw)) return []
  const out: TodoItem[] = []
  for (const entry of raw) {
    if (typeof entry !== 'object' || entry === null) continue
    const e = entry as Record<string, unknown>
    out.push({
      content: typeof e.content === 'string' ? e.content : '',
      status: isTodoStatus(e.status) ? e.status : 'pending',
      ...(typeof e.active_form === 'string' && e.active_form ? { active_form: e.active_form } : {}),
    })
  }
  return out
}
