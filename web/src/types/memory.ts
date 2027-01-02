// Memory-domain shared types (mirror /api/memory).

// --- memory (mirror /api/memory) ---

export interface MemoryItem {
  id: string
  layer: string
  type: string
  summary: string
  content: string
  source: string
  tags: string[] | null
  score?: number
  updated_at: number
}

export interface MemoryStats {
  total: number
  layers: Record<string, number>
}

export interface MemoryListResponse {
  engine: string
  items: MemoryItem[]
  total: number
}

export interface MemoryStatsResponse {
  engine: string
  stats: MemoryStats | null
  workspace?: string
}

export interface CJKDictStatus {
  available: boolean
  source: string // file | embedded | none
  variant: string
  dir: string
  bytes: number
}

export interface DictStatusResponse {
  engine: string
  dict: CJKDictStatus | null
}

export interface RememberResponse {
  id: string
  dropped?: boolean
}
