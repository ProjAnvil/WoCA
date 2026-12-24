import { toErrorMessage } from '../lib/errors'
import { isTextPreviewable } from '../lib/files'
import { defineStore } from 'pinia'
import { ref } from 'vue'
import type { WorkspaceFile } from '../types'
import {
  getWorkspaceChildren,
  getWorkspaceFile,
  getWorkspaceChanges,
  undoWorkspace,
  type WorkspaceChange,
} from '../api/client'
import i18n from '../i18n'

// Known server preview rejections map to their i18n sentence; anything else
// (network failures, unexpected 500s) keeps the raw message so debugging
// information survives.
function previewErrorKey(raw: string): string {
  if (raw.includes('not previewable')) return i18n.global.t('workspace.previewUnsupported')
  if (raw.includes('too large')) return i18n.global.t('workspace.previewTooLarge')
  return raw
}

// Split-layout constants (px). The chat column keeps a usable minimum —
// bubbles, tool cards and the composer stay readable at 380px (mirrors the
// .main min-width in style.css); the left session sidebar is fixed at 280px.
export const CHAT_MIN_WIDTH = 380
const LEFT_SIDEBAR_WIDTH = 280
// The split handle is a flex sibling (7px wide, see .split-handle in
// style.css); its width must be budgeted too or the row overflows and the
// body becomes horizontally scrollable while dragging.
const SPLIT_HANDLE_WIDTH = 7
// The workspace panel hosts the file tree and the rendered file side by
// side; below this the two panes crowd each other unreadably.
const WORKSPACE_MIN_WIDTH = 420

function viewportWidth(): number {
  if (typeof window === 'undefined') return 0
  return document.documentElement.clientWidth || window.innerWidth
}

// Most the workspace panel may take: every pixel not needed to keep the
// chat at CHAT_MIN_WIDTH. Never negative.
function workspaceMaxWidth(): number {
  return Math.max(
    0,
    viewportWidth() - LEFT_SIDEBAR_WIDTH - SPLIT_HANDLE_WIDTH - CHAT_MIN_WIDTH,
  )
}

export const useWorkspaceStore = defineStore('workspace', () => {
  // Populated from GET /api/workspace; the standalone demo app sets it
  // directly with mock data instead.
  const tree = ref<WorkspaceFile | null>(null)
  // The root the loaded tree belongs to. The fetch is on demand (opening
  // the panel): a root change while the panel is closed only moves `root`
  // — the next open compares against this and loads. null = never loaded.
  const loadedRoot = ref<string | null>(null)
  // The workspace path the tree was loaded for ('' = the server's startup
  // directory). Session switches reload the tree for the new workspace and
  // file previews resolve against the same root.
  const root = ref('')

  /** Whether the right-hand file browser sidebar is open. */
  const panelOpen = ref(false)
  /** Workspace panel width in px; bound to the CSS var --ws-w. */
  const width = ref(0)
  /** True while the split handle is being dragged (disables the open/close transition). */
  const dragging = ref(false)
  /** The file currently shown in the preview pane (null = tree view). */
  const preview = ref<WorkspaceFile | null>(null)
  const previewLoading = ref(false)
  const previewError = ref('')

  // Demo mode (standalone demo app): files without inline content are not
  // fetched from a backend.
  const demo = ref(false)
  function setDemo(v: boolean) {
    demo.value = v
  }

  const treeLoading = ref(false)

  async function load(workspace?: string) {
    if (workspace !== undefined) root.value = workspace
    treeLoading.value = true
    try {
      // The lazy contract: only the root listing arrives here. Directories
      // fetch their children on first expand (loadChildren) — a workspace
      // of any size costs one small bounded request per view, never the
      // full recursive tree.
      tree.value = await getWorkspaceChildren(root.value || undefined, '')
      loadedRoot.value = root.value
    } catch {
      tree.value = null
    } finally {
      treeLoading.value = false
    }
  }

  /* --------------------------- lazy drill-down ---------------------------- */

  // Directories whose listing is in flight, by path. Vue tracks the Set by
  // replacement (new Set on every change) — TreeNode reads it for the
  // expand spinner.
  const loadingPaths = ref(new Set<string>())

  // loadChildren fetches one directory's children on first expand. The
  // children key is the state machine: undefined = not loaded (fetch),
  // [] = loaded and empty, array = loaded. A failure leaves it undefined,
  // so collapsing and expanding again retries.
  async function loadChildren(node: WorkspaceFile) {
    if (node.kind !== 'dir' || node.children !== undefined) return
    if (loadingPaths.value.has(node.path)) return
    loadingPaths.value = new Set(loadingPaths.value).add(node.path)
    try {
      const listing = await getWorkspaceChildren(root.value || undefined, node.path)
      node.children = listing.children ?? []
    } catch {
      // Leave children undefined: the next expand retries. The chevron is
      // the retry surface — an error toast per failed directory in a
      // large tree would spam.
    } finally {
      const next = new Set(loadingPaths.value)
      next.delete(node.path)
      loadingPaths.value = next
    }
  }

  /** Whether a directory's listing is in flight (the expand spinner). */
  function childLoading(node: WorkspaceFile): boolean {
    return loadingPaths.value.has(node.path)
  }

  function togglePanel() {
    if (panelOpen.value) closePanel()
    else openPanel()
  }

  // Opening defaults to the widest layout: the workspace takes everything
  // except the chat's minimum width, and the user can then drag narrower.
  function openPanel() {
    resizeTo(Infinity)
    panelOpen.value = true
    // The tree fetches on demand — opening the panel is the trigger. A
    // root change while the panel was closed reloads here; re-opening the
    // same root keeps the tree it has. Demo mode's injected mock stays.
    if (!demo.value && loadedRoot.value !== root.value) void load()
  }

  // Clamp a candidate panel width into [min, max]. The lower bound also
  // yields to the max on narrow viewports, where squeezing the chat below
  // its minimum is worse than a cramped workspace.
  function resizeTo(px: number) {
    const max = workspaceMaxWidth()
    const lo = Math.min(WORKSPACE_MIN_WIDTH, max)
    width.value = Math.min(Math.max(px, lo), max)
  }

  function closePanel() {
    panelOpen.value = false
  }

  // Files with inline content (markdown) preview instantly; other files are
  // fetched on demand from /api/workspace/file for code-highlighted preview.
  async function openPreview(file: WorkspaceFile) {
    if (file.kind !== 'file') return
    if (file.content != null) {
      preview.value = file
      previewError.value = ''
      return
    }
    if (demo.value) {
      preview.value = file
      previewError.value = i18n.global.t('workspace.demoNoContent')
      return
    }
    // Client-side gate on the coarse binary-extension mirror: known-binary
    // files never reach the server, so the pane shows guidance instead of a
    // round-tripped rejection (the server still makes the final call).
    if (!isTextPreviewable(file.name)) {
      preview.value = file
      previewError.value = i18n.global.t('workspace.previewUnsupported')
      return
    }
    previewLoading.value = true
    previewError.value = ''
    preview.value = { ...file, content: '' }
    try {
      const full = await getWorkspaceFile(file.path, root.value || undefined)
      preview.value = full
    } catch (e) {
      previewError.value = previewErrorKey(toErrorMessage(e))
      preview.value = null
    } finally {
      previewLoading.value = false
    }
  }

  function closePreview() {
    preview.value = null
    previewError.value = ''
  }

  /* --------------------------- Changes review plane ------------------------ */

  // The right panel's tab: the file tree or the pending-changes review.
  const tab = ref<'files' | 'changes'>('files')
  function openChangesTab() {
    tab.value = 'changes'
    if (!panelOpen.value) openPanel()
    void refreshChanges()
  }

  const changes = ref<WorkspaceChange[]>([])
  const changesLoading = ref(false)
  const changesError = ref('')
  const undoSteps = ref(0)

  async function refreshChanges() {
    if (demo.value) return
    changesLoading.value = true
    changesError.value = ''
    try {
      const resp = await getWorkspaceChanges(root.value || undefined)
      changes.value = resp.files
      undoSteps.value = resp.undo_steps
    } catch (e) {
      changesError.value = toErrorMessage(e)
    } finally {
      changesLoading.value = false
    }
  }

  /** Checkpoint rollback: one path (to before first touch) or everything. */
  async function undo(path?: string) {
    try {
      await undoWorkspace({ workspace: root.value || undefined, path })
      await refreshChanges()
      await load()
    } catch (e) {
      changesError.value = toErrorMessage(e)
    }
  }

  /* ------------------- parked inline review comments (2-2) ---------------- */

  // Comments collected on diff lines; they ride the NEXT run's prompt as
  // file:line context (server-side buildPrompt) and clear once consumed.
  const pendingComments = ref<Array<{ file: string; line: number; text: string }>>([])

  function addComment(file: string, line: number, text: string) {
    const trimmed = text.trim()
    if (!trimmed) return
    pendingComments.value = [...pendingComments.value, { file, line, text: trimmed }]
  }

  function removeComment(file: string, line: number) {
    pendingComments.value = pendingComments.value.filter((c) => !(c.file === file && c.line === line))
  }

  function takeComments() {
    const out = pendingComments.value
    pendingComments.value = []
    return out
  }

  return {
    tree,
    treeLoading,
    root,
    panelOpen,
    width,
    dragging,
    preview,
    previewLoading,
    previewError,
    load,
    loadChildren,
    childLoading,
    togglePanel,
    openPanel,
    closePanel,
    resizeTo,
    openPreview,
    closePreview,
    setDemo,
    tab,
    openChangesTab,
    changes,
    changesLoading,
    changesError,
    undoSteps,
    refreshChanges,
    undo,
    pendingComments,
    addComment,
    removeComment,
    takeComments,
  }
})
