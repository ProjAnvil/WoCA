// fsWatch.ts — the workspace directory-change stream for the app card's
// live refresh. The server watches a directory by polling its children's
// name+mtime signature (fsb.Watch) and emits `dir-changed` over SSE with no
// per-file detail, so a consumer learns "something under this directory
// changed" and re-reads what it cares about. This rides the same auth and
// transport posture as the run-events streams (fetch-event-source with the
// bridge/native credentials, never a bare EventSource).
import { fetchEventSource } from '@microsoft/fetch-event-source'
import { streamTarget } from './transport'

export interface DirWatch {
  /** Stops the stream; safe to call repeatedly. */
  stop: () => void
}

/**
 * Watches one workspace directory for changes. onDirChanged fires once per
 * debounced burst. Failure is terminal and silent: the stream is an
 * enhancement surface (an unavailable watch just means no automatic
 * refresh — a later expand re-reads anyway), so the callback simply never
 * fires again after a refused connection or mid-stream error.
 */
export function watchDirectory(dir: string, onDirChanged: () => void): DirWatch {
  const { base, bridge, auth } = streamTarget()
  const ctrl = new AbortController()
  const headers: Record<string, string> = {}
  if (bridge) headers['X-Woca-Bridge'] = bridge
  if (auth) headers.Authorization = `${auth.scheme} ${auth.token}`
  void fetchEventSource(
    `${base}/api/filesystem/watch?path=${encodeURIComponent(dir)}`,
    {
      openWhenHidden: true,
      headers,
      signal: ctrl.signal,
      async onopen(resp) {
        const ct = resp.headers.get('content-type') ?? ''
        if (!resp.ok || !ct.includes('text/event-stream')) {
          // Unavailable or jailed for this form: terminal, no retries.
          throw new FatalWatchError('watch refused')
        }
      },
      onmessage(ev) {
        if (ev.event === 'dir-changed') onDirChanged()
      },
      onerror() {
        // Same terminal posture as a refused open: stop quietly.
        throw new FatalWatchError('watch failed')
      },
    },
  ).catch(() => {
    ctrl.abort()
  })
  return {
    stop: () => ctrl.abort(),
  }
}

/** Throwing this from the fetch-event-source hooks makes the client give up
 *  instead of its default reconnect loop — the watch has no retry policy
 *  by design. */
class FatalWatchError extends Error {}
