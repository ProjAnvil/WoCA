// Workspace-domain shared types: the file-tree preview model. These mirror
// the Go server's JSON.

// --- workspace (markdown preview) ---

export type FileKind = 'dir' | 'file'

export interface WorkspaceFile {
  name: string
  path: string
  kind: FileKind
  children?: WorkspaceFile[]
  content?: string
}

// --- pending changes (mirror /api/workspace/changes) ---

/** One pending (undoable) workspace change with its unified diff. */
export interface WorkspaceChange {
  path: string
  added: number
  removed: number
  created: boolean
  deleted: boolean
  binary: boolean
  diff: string
}

// --- folder browser (bridge fsb surface: /api/filesystem/list) ---

export interface FsEntry {
  name: string
  path: string
  mtime: number
  writable: boolean
}

export interface FsListing {
  path: string
  parent: string
  dirs: FsEntry[]
  roots: string[]
}
