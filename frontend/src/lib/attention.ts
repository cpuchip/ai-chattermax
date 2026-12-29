// Attention and visibility checks for marking mention alerts read:
// a call only counts as seen when the tab is visible, the window has focus,
// the user interacted within the last 60 seconds, and the message is not
// covered by a thread panel, drawer, sheet, picture viewer, or dialog.

export const IDLE_ATTENTION_MS = 60_000

let lastActivityAt = Date.now()
let hooked = false
const wakeListeners = new Set<() => void>()
const loseListeners = new Set<() => void>()

function emitWake() {
  for (const fn of wakeListeners) fn()
}

function emitLose() {
  for (const fn of loseListeners) fn()
}

function onActivity() {
  const wasIdle = Date.now() - lastActivityAt >= IDLE_ATTENTION_MS
  lastActivityAt = Date.now()
  if (wasIdle) emitWake()
}

function onFocus() {
  lastActivityAt = Date.now()
  emitWake()
}

function onBlur() {
  emitLose()
}

function onVisibilityChange() {
  if (typeof document !== 'undefined' && document.hidden) {
    emitLose()
  } else {
    lastActivityAt = Date.now()
    emitWake()
  }
}

export function ensureAttentionListeners(): void {
  if (hooked || typeof window === 'undefined') return
  hooked = true
  lastActivityAt = Date.now()
  const opts: AddEventListenerOptions = { capture: true, passive: true }
  // Listen for real user input only (not synthetic 'scroll' events fired by
  // programmatic auto-scroll when a new message arrives while the user is away).
  window.addEventListener('pointerdown', onActivity, opts)
  window.addEventListener('pointermove', onActivity, opts)
  window.addEventListener('mousedown', onActivity, opts)
  window.addEventListener('mousemove', onActivity, opts)
  window.addEventListener('touchstart', onActivity, opts)
  window.addEventListener('touchmove', onActivity, opts)
  window.addEventListener('keydown', onActivity, opts)
  window.addEventListener('wheel', onActivity, opts)
  window.addEventListener('focus', onFocus)
  window.addEventListener('blur', onBlur)
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibilityChange)
  }
}

export function subscribeAttention(onWake: () => void, onLose?: () => void): () => void {
  ensureAttentionListeners()
  wakeListeners.add(onWake)
  if (onLose) loseListeners.add(onLose)
  return () => {
    wakeListeners.delete(onWake)
    if (onLose) loseListeners.delete(onLose)
  }
}

export function isUserAttending(): boolean {
  ensureAttentionListeners()
  if (typeof document !== 'undefined') {
    if (document.hidden) return false
    if (typeof document.hasFocus === 'function' && !document.hasFocus()) return false
  }
  return Date.now() - lastActivityAt < IDLE_ATTENTION_MS
}

// Check that the middle of the visible slice of el inside containerRect is not
// covered by an overlay (thread panel, mobile drawer, sheet, dialog, etc.).
export function isElementUncovered(el: HTMLElement, containerRect: DOMRect): boolean {
  const eRect = el.getBoundingClientRect()
  const visTop = Math.max(eRect.top, containerRect.top + 8)
  const visBottom = Math.min(eRect.bottom, containerRect.bottom - 8)
  const visLeft = Math.max(eRect.left, containerRect.left + 4)
  const visRight = Math.min(eRect.right, containerRect.right - 4)
  if (visBottom <= visTop || visRight <= visLeft) return false
  if (typeof document === 'undefined' || typeof document.elementFromPoint !== 'function') {
    return true
  }
  const cx = (visLeft + visRight) / 2
  const cy = (visTop + visBottom) / 2
  const topEl = document.elementFromPoint(cx, cy)
  return Boolean(topEl && (topEl === el || el.contains(topEl)))
}

export function resetAttentionForTest(nowMs = Date.now()): void {
  lastActivityAt = nowMs
}
