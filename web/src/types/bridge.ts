// Bridge-domain shared types: the bridge product surface — deployment
// status, cloud access, the edge access-point inventory, identity, and
// the admin views. These mirror the Go server's JSON.

// --- status ---

export interface TunnelStatus {
  serving: boolean
  served: number
}

export interface CloudAccessStatus {
  url: string
  url_source: string
  token_source: string
  token_set: boolean
  enrolled: boolean
  bridge_id?: string
  last_version?: string
  last_pull?: string
  stale: boolean
  spki_pin?: string
  spki_pinned: boolean
  tunnel: TunnelStatus
}

export interface BridgeStatus {
  edition: string
  /** Auth posture: "local" (loopback trust) or "apikey". */
  auth?: string
  /** Cloud-channel snapshot; absent on editions without the channel. */
  cloud?: CloudAccessStatus
  managed: boolean
}

// --- edge access point (scenario ④: browser bridge switching) ---

export interface EdgeBridge {
  bridge_id: string
  created_at: number
  last_seen: number
  live: boolean
}

// --- identity / admin views ---

export interface Me {
  user_id: string
  remark: string
  role: string
}

export interface BridgeSession {
  key_prefix: string
  remark: string
  role: string
  created_at: number
  last_seen: number
  expires_at: number
}

export interface AuditRow {
  at: number
  actor: string
  action: string
  detail: string
}

// --- remote profiles (access-point switching: saved remote origins in
// the bridge's settings DB) ---

export interface WebProfile {
  id: string
  url: string
  label?: string
  added_at: number
}
