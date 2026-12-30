// The inline app card's client-side document helpers. The frame's document
// comes from GET /api/workspace/app, which ships the app's bytes as text/html
// under a server-controlled Content-Security-Policy header with the height
// bootstrap appended (workspaceapi.go) — the policy cannot be displaced by
// adversarial markup the way an injected <meta> could. This module carries
// the client half: the frame URL and the height-report validator.

/** Height-report bounds (product spec §3.3.2): reports outside [1, 20000]
 *  px are ignored — a hostile or broken app never affects layout outside
 *  its card. */
export const APP_MAX_REPORTED_PX = 20000
export const APP_MIN_HEIGHT_PX = 200
export const APP_MAX_HEIGHT_PX = 640
export const APP_INITIAL_HEIGHT_PX = 320

/** Height hysteresis (design spec): reports within 8px of the current
 *  height do not retrigger the transition. */
export const APP_HEIGHT_EPSILON_PX = 8

/** The chat-card app directory (the AppWrite tool's confinement contract).
 *  The directory — not any single file — is the watch granularity: the
 *  server's change stream reports directory-wide bursts without file
 *  detail. */
export const APP_DIR = '.woca/apps'

/** The workspace-relative path of one app file. */
export function appFilePath(slug: string): string {
  return `${APP_DIR}/${slug}.html`
}

/** The frame document URL: the app endpoint that serves the file under the
 *  server-controlled policy. The workspace parameter matches the file
 *  endpoint's (the request-resolved workspace root). */
export function appFrameUrl(path: string, workspace?: string): string {
  const ws = workspace ? `&workspace=${encodeURIComponent(workspace)}` : ''
  return `/api/workspace/app?path=${encodeURIComponent(path)}${ws}`
}

/** The height-message validator: a report is accepted only from the frame's
 *  own window, with a finite height inside the report bounds. Sender
 *  identity is the postMessage source — the browser-set window reference no
 *  frame can forge — so no token rides the wire. Returns the clamped height,
 *  or null when the message is rejected. maxVhPx is the host's
 *  viewport-derived ceiling. */
export function parseAppHeight(
  ev: MessageEvent,
  frameWindow: Window | null,
  maxVhPx: number,
): number | null {
  if (!frameWindow || ev.source !== frameWindow) return null
  const data = ev.data as { type?: unknown; height?: unknown } | null
  if (typeof data !== 'object' || data === null) return null
  if (data.type !== 'woca-app-height') return null
  const h = Number(data.height)
  if (!Number.isFinite(h) || h < 1 || h > APP_MAX_REPORTED_PX) return null
  return Math.round(Math.min(Math.max(h, APP_MIN_HEIGHT_PX), Math.min(maxVhPx, APP_MAX_HEIGHT_PX)))
}
