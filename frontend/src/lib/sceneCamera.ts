// Dedicated pan, zoom, clamp, fit, and focus controller for room scenes.
// Draws only when dirty or moving, caps updates at 30 fps, pauses while the
// tab is hidden, and honors prefers-reduced-motion.

export interface SceneCameraState {
  x: number
  y: number
  scale: number
}

export interface SceneViewportSize {
  width: number
  height: number
}

export interface SceneRect {
  x: number
  y: number
  w: number
  h: number
}

export interface SceneCameraConfig {
  minScale: number
  maxScale: number
  maxFps: number
  easeMs: number
  paddingPx: number
}

export const DEFAULT_CAMERA_CONFIG: SceneCameraConfig = {
  minScale: 0.1,
  maxScale: 3.0,
  maxFps: 30,
  easeMs: 220,
  paddingPx: 12,
}

export function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') {
    return false
  }
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

export function fitCamera(
  sceneW: number,
  sceneH: number,
  view: SceneViewportSize,
  cfg: SceneCameraConfig = DEFAULT_CAMERA_CONFIG,
): SceneCameraState {
  if (sceneW <= 0 || sceneH <= 0 || view.width <= 0 || view.height <= 0) {
    return { x: 0, y: 0, scale: 1 }
  }
  const availW = Math.max(1, view.width - cfg.paddingPx * 2)
  const availH = Math.max(1, view.height - cfg.paddingPx * 2)
  const rawScale = Math.min(availW / sceneW, availH / sceneH)
  const minFit = Math.min(cfg.minScale, rawScale)
  const scale = Math.max(0.05, Math.min(cfg.maxScale, Math.max(minFit, rawScale)))
  const x = (view.width - sceneW * scale) / 2
  const y = (view.height - sceneH * scale) / 2
  return { x, y, scale }
}

export function clampCamera(
  cam: SceneCameraState,
  sceneW: number,
  sceneH: number,
  view: SceneViewportSize,
  cfg: SceneCameraConfig = DEFAULT_CAMERA_CONFIG,
): SceneCameraState {
  if (sceneW <= 0 || sceneH <= 0 || view.width <= 0 || view.height <= 0) {
    return { x: 0, y: 0, scale: 1 }
  }
  const fit = fitCamera(sceneW, sceneH, view, cfg)
  const minScale = Math.min(cfg.minScale, fit.scale)
  const scale = Math.max(minScale, Math.min(cfg.maxScale, Number.isFinite(cam.scale) ? cam.scale : fit.scale))
  const scaledW = sceneW * scale
  const scaledH = sceneH * scale

  let x = Number.isFinite(cam.x) ? cam.x : fit.x
  let y = Number.isFinite(cam.y) ? cam.y : fit.y

  if (scaledW <= view.width) {
    x = (view.width - scaledW) / 2
  } else {
    const minX = view.width - scaledW - cfg.paddingPx
    const maxX = cfg.paddingPx
    x = Math.max(minX, Math.min(maxX, x))
  }

  if (scaledH <= view.height) {
    y = (view.height - scaledH) / 2
  } else {
    const minY = view.height - scaledH - cfg.paddingPx
    const maxY = cfg.paddingPx
    y = Math.max(minY, Math.min(maxY, y))
  }

  return { x, y, scale }
}

export function panCameraBy(
  cam: SceneCameraState,
  dx: number,
  dy: number,
  sceneW: number,
  sceneH: number,
  view: SceneViewportSize,
  cfg: SceneCameraConfig = DEFAULT_CAMERA_CONFIG,
): SceneCameraState {
  return clampCamera(
    { x: cam.x + dx, y: cam.y + dy, scale: cam.scale },
    sceneW,
    sceneH,
    view,
    cfg,
  )
}

export function zoomCameraAt(
  cam: SceneCameraState,
  factor: number,
  anchorX: number,
  anchorY: number,
  sceneW: number,
  sceneH: number,
  view: SceneViewportSize,
  cfg: SceneCameraConfig = DEFAULT_CAMERA_CONFIG,
): SceneCameraState {
  if (!Number.isFinite(factor) || factor <= 0) return cam
  const fit = fitCamera(sceneW, sceneH, view, cfg)
  const minScale = Math.min(cfg.minScale, fit.scale)
  const nextScale = Math.max(minScale, Math.min(cfg.maxScale, cam.scale * factor))
  const worldX = (anchorX - cam.x) / cam.scale
  const worldY = (anchorY - cam.y) / cam.scale
  const nextX = anchorX - worldX * nextScale
  const nextY = anchorY - worldY * nextScale
  return clampCamera({ x: nextX, y: nextY, scale: nextScale }, sceneW, sceneH, view, cfg)
}

export function focusRectCamera(
  rect: SceneRect,
  sceneW: number,
  sceneH: number,
  view: SceneViewportSize,
  cfg: SceneCameraConfig = DEFAULT_CAMERA_CONFIG,
): SceneCameraState {
  if (rect.w <= 0 || rect.h <= 0 || view.width <= 0 || view.height <= 0) {
    return fitCamera(sceneW, sceneH, view, cfg)
  }
  const targetScale = Math.min(
    (view.width * 0.55) / rect.w,
    (view.height * 0.55) / rect.h,
    cfg.maxScale,
  )
  const fit = fitCamera(sceneW, sceneH, view, cfg)
  const scale = Math.max(fit.scale, Math.min(cfg.maxScale, targetScale))
  const cx = rect.x + rect.w / 2
  const cy = rect.y + rect.h / 2
  const x = view.width / 2 - cx * scale
  const y = view.height / 2 - cy * scale
  return clampCamera({ x, y, scale }, sceneW, sceneH, view, cfg)
}

export class SceneCameraController {
  private current: SceneCameraState
  private target: SceneCameraState
  private sceneW: number
  private sceneH: number
  private view: SceneViewportSize
  private cfg: SceneCameraConfig
  private onRender: (cam: SceneCameraState) => void
  private rafId: number | null = null
  private rafToken = 0
  private lastDrawMs = 0
  private animStartMs = 0
  private animFrom: SceneCameraState | null = null
  private dirty = false
  private destroyed = false
  private hiddenHandler: (() => void) | null = null

  constructor(
    sceneW: number,
    sceneH: number,
    view: SceneViewportSize,
    onRender: (cam: SceneCameraState) => void,
    cfg: Partial<SceneCameraConfig> = {},
  ) {
    this.cfg = { ...DEFAULT_CAMERA_CONFIG, ...cfg }
    this.sceneW = sceneW
    this.sceneH = sceneH
    this.view = { ...view }
    this.onRender = onRender
    this.current = fitCamera(sceneW, sceneH, view, this.cfg)
    this.target = { ...this.current }
    this.onRender({ ...this.current })

    if (typeof document !== 'undefined') {
      this.hiddenHandler = () => {
        if (document.hidden) {
          this.stopLoop()
        } else if (this.dirty || this.animFrom) {
          this.scheduleFrame()
        }
      }
      document.addEventListener('visibilitychange', this.hiddenHandler)
    }
  }

  get state(): SceneCameraState {
    return { ...this.current }
  }

  setSceneSize(sceneW: number, sceneH: number) {
    this.sceneW = sceneW
    this.sceneH = sceneH
    this.reset(false)
  }

  setViewportSize(view: SceneViewportSize, refit = false) {
    this.view = { ...view }
    if (refit) {
      this.reset(false)
      return
    }
    this.current = clampCamera(this.current, this.sceneW, this.sceneH, this.view, this.cfg)
    this.target = clampCamera(this.target, this.sceneW, this.sceneH, this.view, this.cfg)
    this.markDirty()
  }

  reset(animate = true) {
    const next = fitCamera(this.sceneW, this.sceneH, this.view, this.cfg)
    this.moveTo(next, animate)
  }

  panBy(dx: number, dy: number) {
    this.animFrom = null
    this.current = panCameraBy(this.current, dx, dy, this.sceneW, this.sceneH, this.view, this.cfg)
    this.target = { ...this.current }
    this.markDirty()
  }

  zoomAt(factor: number, anchorX: number, anchorY: number, animate = false) {
    const base = this.animFrom ? this.target : this.current
    const next = zoomCameraAt(base, factor, anchorX, anchorY, this.sceneW, this.sceneH, this.view, this.cfg)
    this.moveTo(next, animate)
  }

  zoomStep(direction: 1 | -1) {
    const factor = direction > 0 ? 1.25 : 1 / 1.25
    this.zoomAt(factor, this.view.width / 2, this.view.height / 2, true)
  }

  focusRect(rect: SceneRect) {
    const next = focusRectCamera(rect, this.sceneW, this.sceneH, this.view, this.cfg)
    this.moveTo(next, true)
  }

  moveTo(next: SceneCameraState, animate = true) {
    const clamped = clampCamera(next, this.sceneW, this.sceneH, this.view, this.cfg)
    if (!animate || prefersReducedMotion() || this.cfg.easeMs <= 0) {
      this.animFrom = null
      this.current = clamped
      this.target = clamped
      this.markDirty()
      return
    }
    this.animFrom = { ...this.current }
    this.target = clamped
    this.animStartMs = typeof performance !== 'undefined' ? performance.now() : Date.now()
    this.markDirty()
  }

  destroy() {
    this.destroyed = true
    this.stopLoop()
    if (this.hiddenHandler && typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', this.hiddenHandler)
      this.hiddenHandler = null
    }
  }

  private markDirty() {
    this.dirty = true
    if (this.destroyed) return
    if (typeof document !== 'undefined' && document.hidden) return
    this.scheduleFrame()
  }

  private stopLoop() {
    this.rafToken++
    if (this.rafId !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(this.rafId)
    }
    this.rafId = null
  }

  private scheduleFrame() {
    if (this.rafId !== null || this.destroyed) return
    if (!this.dirty && !this.animFrom) return
    if (typeof requestAnimationFrame !== 'function') {
      this.step(typeof performance !== 'undefined' ? performance.now() : Date.now())
      return
    }
    const token = ++this.rafToken
    this.rafId = requestAnimationFrame((now) => {
      if (token !== this.rafToken) return
      this.rafId = null
      this.step(now)
    })
  }

  private step(now: number) {
    if (this.destroyed) return
    if (!this.dirty && !this.animFrom) return
    if (typeof document !== 'undefined' && document.hidden) {
      return
    }
    const minInterval = 1000 / Math.max(1, this.cfg.maxFps)
    if (this.lastDrawMs > 0 && now - this.lastDrawMs < minInterval - 0.5) {
      this.scheduleFrame()
      return
    }

    let keepGoing = false
    if (this.animFrom) {
      const t = Math.min(1, Math.max(0, (now - this.animStartMs) / this.cfg.easeMs))
      const eased = 1 - Math.pow(1 - t, 3)
      this.current = {
        x: this.animFrom.x + (this.target.x - this.animFrom.x) * eased,
        y: this.animFrom.y + (this.target.y - this.animFrom.y) * eased,
        scale: this.animFrom.scale + (this.target.scale - this.animFrom.scale) * eased,
      }
      if (t >= 1) {
        this.current = { ...this.target }
        this.animFrom = null
      } else {
        keepGoing = true
      }
    }

    this.dirty = false
    this.lastDrawMs = now
    this.onRender({ ...this.current })

    if (keepGoing || this.dirty) {
      this.scheduleFrame()
    }
  }
}
