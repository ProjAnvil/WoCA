import { ref } from 'vue'

/**
 * Native HTML5 drag-to-reorder state shared by the queue lists (no drag
 * library): tracks which row is being dragged and which row it currently
 * hovers, and reports the final move on drop. Rows opt in with
 * draggable="true" and bind the handlers per index; the visual affordances
 * (source dimming, drop-target highlight) key off draggingIndex/overIndex.
 */
export function useDragReorder(onMove: (from: number, to: number) => void) {
  const draggingIndex = ref(-1)
  const overIndex = ref(-1)

  function dragStart(index: number, e: DragEvent) {
    draggingIndex.value = index
    // Firefox refuses to start a drag without a dataTransfer payload.
    e.dataTransfer?.setData('text/plain', String(index))
    if (e.dataTransfer) e.dataTransfer.effectAllowed = 'move'
  }

  function dragEnd() {
    draggingIndex.value = -1
    overIndex.value = -1
  }

  function dragOver(index: number, e: DragEvent) {
    if (draggingIndex.value < 0) return
    // preventDefault on dragover is what makes the row a valid drop target.
    e.preventDefault()
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move'
    overIndex.value = index
  }

  function drop(index: number, e: DragEvent) {
    e.preventDefault()
    const from = draggingIndex.value
    dragEnd()
    if (from < 0 || from === index) return
    onMove(from, index)
  }

  return { draggingIndex, overIndex, dragStart, dragEnd, dragOver, drop }
}
