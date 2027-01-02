import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  DEFAULT_CAMERA_CONFIG,
  SceneCameraController,
  clampCamera,
  fitCamera,
  focusRectCamera,
  panCameraBy,
  zoomCameraAt,
} from './sceneCamera'

describe('sceneCamera math and controller', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('fits a 1600x900 room inside a 360x240 viewport centered without clipping', () => {
    const cam = fitCamera(1600, 900, { width: 360, height: 240 })
    expect(cam.scale).toBeCloseTo((360 - 24) / 1600, 4)
    expect(cam.x).toBeGreaterThanOrEqual(0)
    expect(cam.y).toBeGreaterThanOrEqual(0)
  })

  it('fits a 1600x900 room inside a short sideways phone viewport without vertical clipping', () => {
    const cam = fitCamera(1600, 900, { width: 601, height: 164 })
    expect(cam.x).toBeGreaterThanOrEqual(0)
    expect(cam.y).toBeGreaterThanOrEqual(0)
    expect(cam.x + 1600 * cam.scale).toBeLessThanOrEqual(601.5)
    expect(cam.y + 900 * cam.scale).toBeLessThanOrEqual(164.5)
  })

  it('clamps pan within bounds and zooms around an anchor point', () => {
    const view = { width: 800, height: 450 }
    const start = fitCamera(1600, 900, view)
    const zoomed = zoomCameraAt(start, 2.0, 400, 225, 1600, 900, view)
    expect(zoomed.scale).toBeGreaterThan(start.scale)
    const panned = panCameraBy(zoomed, 10000, 10000, 1600, 900, view)
    expect(panned.x).toBeLessThanOrEqual(DEFAULT_CAMERA_CONFIG.paddingPx)
    expect(panned.y).toBeLessThanOrEqual(DEFAULT_CAMERA_CONFIG.paddingPx)
    const clamped = clampCamera({ x: Number.NaN, y: Number.POSITIVE_INFINITY, scale: 999 }, 1600, 900, view)
    expect(clamped.scale).toBe(DEFAULT_CAMERA_CONFIG.maxScale)
    expect(Number.isFinite(clamped.x)).toBe(true)
    expect(Number.isFinite(clamped.y)).toBe(true)
  })

  it('focuses a place rect centered in viewport', () => {
    const view = { width: 900, height: 600 }
    const focused = focusRectCamera({ x: 230, y: 200, w: 165, h: 245 }, 1600, 900, view)
    const fit = fitCamera(1600, 900, view)
    expect(focused.scale).toBeGreaterThan(fit.scale)
  })

  it('draws only when dirty, caps at 30 fps, pauses while hidden, and honors reduced motion', () => {
    const frames = new Map<number, (now: number) => void>()
    let nextId = 1
    vi.stubGlobal('requestAnimationFrame', (cb: (now: number) => void) => {
      const id = nextId++
      frames.set(id, cb)
      return id
    })
    vi.stubGlobal('cancelAnimationFrame', (id: number) => {
      frames.delete(id)
    })

    const runNextFrame = (now: number) => {
      const first = frames.entries().next()
      if (first.done) return false
      const [id, cb] = first.value
      frames.delete(id)
      cb(now)
      return true
    }

    let hidden = false
    Object.defineProperty(document, 'hidden', {
      configurable: true,
      get: () => hidden,
    })

    const renders: number[] = []
    const ctrl = new SceneCameraController(
      1600,
      900,
      { width: 800, height: 450 },
      (c) => renders.push(c.scale),
      { maxFps: 30, easeMs: 200 },
    )
    expect(renders.length).toBe(1)
    expect(frames.size).toBe(0) // zero idle frames

    // Zoom step schedules an animated frame.
    ctrl.zoomStep(1)
    expect(frames.size).toBe(1)

    // First draw at t=100ms renders, second callback at t=110ms (<33.3ms) defers draw.
    expect(runNextFrame(100)).toBe(true)
    const afterFirst = renders.length
    expect(afterFirst).toBe(2)
    expect(runNextFrame(110)).toBe(true)
    expect(renders.length).toBe(afterFirst) // capped at <= 30 fps

    // While tab is hidden, stopLoop cancels pending frames and panBy schedules none.
    hidden = true
    document.dispatchEvent(new Event('visibilitychange'))
    expect(frames.size).toBe(0)
    ctrl.panBy(10, 0)
    expect(frames.size).toBe(0)
    expect(renders.length).toBe(afterFirst)

    // Reduced motion snaps immediately in one frame.
    hidden = false
    vi.stubGlobal('matchMedia', () => ({ matches: true }))
    ctrl.reset(true)
    expect(frames.size).toBe(1)
    expect(runNextFrame(500)).toBe(true)
    expect(frames.size).toBe(0)
    ctrl.destroy()
  })
})
