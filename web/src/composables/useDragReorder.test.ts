import { describe, expect, it, vi } from 'vitest'
import { useDragReorder } from './useDragReorder'

// happy-dom has no DragEvent constructor; the composable only reads
// dataTransfer defensively and calls preventDefault, so a cancelable plain
// Event stands in for the real thing.
function dragEvent(type: string): DragEvent {
  return new Event(type, { cancelable: true }) as DragEvent
}

describe('useDragReorder', () => {
  it('reports the move on drop and resets the drag state', () => {
    const onMove = vi.fn()
    const d = useDragReorder(onMove)
    d.dragStart(0, dragEvent('dragstart'))
    expect(d.draggingIndex.value).toBe(0)
    d.dragOver(2, dragEvent('dragover'))
    expect(d.overIndex.value).toBe(2)
    d.drop(2, dragEvent('drop'))
    expect(onMove).toHaveBeenCalledWith(0, 2)
    expect(d.draggingIndex.value).toBe(-1)
    expect(d.overIndex.value).toBe(-1)
  })

  it('ignores drops without a prior dragstart (foreign drags)', () => {
    const onMove = vi.fn()
    const d = useDragReorder(onMove)
    d.dragOver(1, dragEvent('dragover'))
    d.drop(1, dragEvent('drop'))
    expect(onMove).not.toHaveBeenCalled()
  })

  it('same-index drops and dragEnd are no-ops that clear the state', () => {
    const onMove = vi.fn()
    const d = useDragReorder(onMove)
    d.dragStart(1, dragEvent('dragstart'))
    d.drop(1, dragEvent('drop'))
    expect(onMove).not.toHaveBeenCalled()
    d.dragStart(1, dragEvent('dragstart'))
    d.dragEnd()
    expect(d.draggingIndex.value).toBe(-1)
    expect(d.overIndex.value).toBe(-1)
  })
})
