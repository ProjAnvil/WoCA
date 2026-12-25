import { describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import { useMessageQueue } from './useMessageQueue'

describe('useMessageQueue', () => {
  it('parks messages in order and flushes them all when the run goes idle', async () => {
    const busy = ref(true)
    const send = vi.fn().mockResolvedValue(undefined)
    const { queued, enqueue } = useMessageQueue(busy, send)

    enqueue('first', [])
    enqueue('second', [])
    expect(queued.value.map((q) => q.text)).toEqual(['first', 'second'])

    busy.value = false
    await vi.waitFor(() => expect(send).toHaveBeenCalledTimes(2))
    expect(send).toHaveBeenNthCalledWith(1, 'first', [], undefined)
    expect(send).toHaveBeenNthCalledWith(2, 'second', [], undefined)
    expect(queued.value).toEqual([])
  })

  it('flushes sequentially: the next send starts only after the previous resolves', async () => {
    const busy = ref(true)
    const order: string[] = []
    let resolveFirst: (() => void) | undefined
    const send = vi.fn((text: string) => {
      order.push(`start ${text}`)
      return text === 'one' ? new Promise<void>((r) => (resolveFirst = r)) : Promise.resolve()
    })
    const { enqueue } = useMessageQueue(busy, send)

    enqueue('one', [])
    enqueue('two', [])
    busy.value = false
    await vi.waitFor(() => expect(order).toEqual(['start one']))
    expect(send).toHaveBeenCalledTimes(1)
    resolveFirst!()
    order.push('resolved one')
    await vi.waitFor(() => expect(order).toEqual(['start one', 'resolved one', 'start two']))
  })

  it('takeForEditAt hands one message back and keeps the rest parked', () => {
    const busy = ref(true)
    const { queued, enqueue, takeForEditAt } = useMessageQueue(busy, vi.fn())
    enqueue('a', [])
    enqueue('b', [])
    enqueue('c', [])
    const q = takeForEditAt(1)
    expect(q).toMatchObject({ text: 'b' })
    expect(queued.value.map((x) => x.text)).toEqual(['a', 'c'])
    expect(takeForEditAt(9)).toBeNull()
  })

  it('cancelAt drops one parked message without flushing the others', async () => {
    const busy = ref(true)
    const send = vi.fn().mockResolvedValue(undefined)
    const { queued, enqueue, cancelAt } = useMessageQueue(busy, send)
    enqueue('keep', [])
    enqueue('gone', [])
    cancelAt(1)
    expect(queued.value.map((x) => x.text)).toEqual(['keep'])
    busy.value = false
    await vi.waitFor(() => expect(send).toHaveBeenCalledTimes(1))
    expect(send).toHaveBeenCalledWith('keep', [], undefined)
  })

  it('move reorders the parked list (drag-to-reorder)', () => {
    const busy = ref(true)
    const { queued, enqueue, move } = useMessageQueue(busy, vi.fn())
    enqueue('a', [])
    enqueue('b', [])
    enqueue('c', [])
    move(0, 2)
    expect(queued.value.map((x) => x.text)).toEqual(['b', 'c', 'a'])
    move(1, 0)
    expect(queued.value.map((x) => x.text)).toEqual(['c', 'b', 'a'])
  })

  it('does not flush when nothing is parked', () => {
    const send = vi.fn()
    const busy = ref(true)
    useMessageQueue(busy, send)
    busy.value = false
    expect(send).not.toHaveBeenCalled()
  })
})
