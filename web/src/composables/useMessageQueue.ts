import { ref, watch, type Ref } from 'vue'
import type { Attachment } from '../types'

export interface QueuedMessage {
  text: string
  attachments: Attachment[]
  comments?: Array<{ file: string; line: number; text: string }>
}

/**
 * Next-message queueing (the Amp pattern): while a run is busy, sending
 * parks the message instead of locking the composer. The moment the run
 * goes idle the parked messages flush automatically, in list order and one
 * at a time (each send awaits the previous one's resolution, matching the
 * single-send flow); a flush failure is the caller's (send)'s error
 * surface — the text is already out of the queue, so the badge never lies
 * about what will happen next.
 *
 * An ordered list: sending again appends; the badge offers per-item edit
 * (restore into the composer), per-item cancel, and drag-to-reorder.
 */
export function useMessageQueue(
  busy: Ref<boolean>,
  send: (text: string, attachments: Attachment[], comments?: QueuedMessage['comments']) => unknown,
) {
  const queued = ref<QueuedMessage[]>([])

  function enqueue(text: string, attachments: Attachment[], comments?: QueuedMessage['comments']) {
    queued.value = [...queued.value, { text, attachments, comments }]
  }

  /** Drops one parked message (the badge's per-item cancel). */
  function cancelAt(index: number) {
    queued.value = queued.value.filter((_, i) => i !== index)
  }

  /** Moves a parked message (drag-to-reorder): a pure local array move. */
  function move(from: number, to: number) {
    const next = [...queued.value]
    const [moved] = next.splice(from, 1)
    if (moved === undefined) return
    next.splice(to, 0, moved)
    queued.value = next
  }

  /** Returns one parked message for restoring into the composer, or null. */
  function takeForEditAt(index: number): QueuedMessage | null {
    const q = queued.value[index]
    if (!q) return null
    queued.value = queued.value.filter((_, i) => i !== index)
    return q
  }

  watch(busy, (isBusy, wasBusy) => {
    if (wasBusy && !isBusy && queued.value.length) {
      const items = queued.value
      queued.value = []
      void flushInOrder(items)
    }
  })

  async function flushInOrder(items: QueuedMessage[]) {
    for (const q of items) {
      await Promise.resolve(send(q.text, q.attachments, q.comments))
    }
  }

  return { queued, enqueue, cancelAt, move, takeForEditAt }
}
