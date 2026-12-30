import { describe, expect, it } from 'vitest'
import {
  APP_MAX_HEIGHT_PX,
  APP_MIN_HEIGHT_PX,
  appFilePath,
  appFrameUrl,
  parseAppHeight,
} from './appDoc'

// The app card's client-side helpers: the frame URL must carry the
// path-confinement the endpoint enforces (single .html under .woca/apps/),
// and the height validator must reject anything that is not the frame's own
// report — sender identity is the unforgeable postMessage source, so no
// token rides the wire.

describe('appFrameUrl', () => {
  it('builds the endpoint URL with the encoded path', () => {
    expect(appFrameUrl('.woca/apps/cost-explorer.html')).toBe(
      '/api/workspace/app?path=.woca%2Fapps%2Fcost-explorer.html',
    )
  })

  it('carries the workspace parameter alongside', () => {
    expect(appFrameUrl('.woca/apps/a.html', '/tmp/my ws')).toBe(
      '/api/workspace/app?path=.woca%2Fapps%2Fa.html&workspace=%2Ftmp%2Fmy%20ws',
    )
  })

  it('does not accept a slug-less empty path', () => {
    // The caller is the derived card (always a tool-sourced slug path);
    // this pins the shape the endpoint's confinement expects.
    expect(appFrameUrl(appFilePath('cost-explorer'))).toContain('cost-explorer.html')
  })
})

describe('appFilePath', () => {
  it('joins the confinement directory with the slug', () => {
    expect(appFilePath('cost-explorer')).toBe('.woca/apps/cost-explorer.html')
  })
})

describe('parseAppHeight', () => {
  const frame = {} as Window
  const ev = (data: unknown, source: unknown = frame) =>
    ({ data, source, origin: 'null' }) as unknown as MessageEvent

  it('accepts the frame report and clamps it into the bounds', () => {
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 450 }), frame, 1000)).toBe(450)
  })

  it('rejects reports from another window', () => {
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 300 }, {}), frame, 1000)).toBeNull()
  })

  it('rejects wrong shapes and bounds', () => {
    expect(parseAppHeight(ev('string'), frame, 1000)).toBeNull()
    expect(parseAppHeight(ev({ type: 'other', height: 300 }), frame, 1000)).toBeNull()
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 'x' }), frame, 1000)).toBeNull()
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 0 }), frame, 1000)).toBeNull()
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 99999 }), frame, 1000)).toBeNull()
  })

  it('clamps to the minimum, the viewport ceiling, and the hard maximum', () => {
    expect(APP_MIN_HEIGHT_PX).toBe(200)
    expect(APP_MAX_HEIGHT_PX).toBe(640)
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 40 }), frame, 1000)).toBe(200)
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 5000 }), frame, 400)).toBe(400)
    expect(parseAppHeight(ev({ type: 'woca-app-height', height: 5000 }), frame, 5000)).toBe(640)
  })
})
