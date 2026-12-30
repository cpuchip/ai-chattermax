<script setup lang="ts">
import { ref, computed, watch, nextTick, onMounted, onUnmounted } from 'vue'
import { state, actions } from '../store'
import { makeIdempotencyKey, type PictureNote } from '../api'

const pic = computed(() => state.activePicture)
const notes = computed<PictureNote[]>(() => {
  const id = pic.value?.attachment.id
  return id ? (state.pictureNotes[id] ?? []) : []
})
const removed = computed(() => Boolean(pic.value?.attachment.removedAt))

const overlayRef = ref<HTMLElement | null>(null)
const viewportRef = ref<HTMLElement | null>(null)
const topbarRef = ref<HTMLElement | null>(null)
const imgRef = ref<HTMLImageElement | null>(null)
const noteInputRef = ref<HTMLTextAreaElement | null>(null)
const sheetRef = ref<HTMLElement | null>(null)

const draftSpot = ref<{ xPct: number; yPct: number } | null>(null)
const draftBody = ref('')
const posting = ref(false)
const postError = ref('')
let noteAttemptKey = ''
const selectedNoteId = ref(pic.value?.selectNoteId || '')
const hideNumbers = ref(false)
const confirmDiscard = ref(false)
const pendingDiscardAction = ref<'close-overlay' | 'cancel-draft' | 'open-note'>('close-overlay')
const pendingOpenNoteId = ref('')

// Layout & zoom/pan state
const vw = ref(typeof window !== 'undefined' ? window.innerWidth : 1280)
const vh = ref(typeof window !== 'undefined' ? window.innerHeight : 800)
const kbOffset = ref(0)
const stageBoxW = ref(0)
const stageBoxH = ref(0)
const barH = ref(56)
const natW = ref(0)
const natH = ref(0)
const zoom = ref(1)
const panX = ref(0)
const panY = ref(0)
const isDragging = ref(false)

// Gesture tracking (drag & two-finger pinch never set a pin)
const activePointers = new Map<number, { x: number; y: number }>()
let downClientX = 0
let downClientY = 0
let startPanX = 0
let startPanY = 0
let prevPinchDist = 0
let prevPinchMidX = 0
let prevPinchMidY = 0
let gestureMoved = false
let suppressClickUntil = 0

// History state for mobile Back button closing only the picture overlay.
// Uses a random token per open so a page reload never collides with a prior entry,
// and pushes a second step on first typed character (real user activation) so
// Back 2 without a tap never leaves the chat.
let overlayToken = ''
let historyDepth = 0
let ignorePopCount = 0
let previouslyFocused: HTMLElement | null = null
let activeSubmitToken = 0

function makeHistoryToken(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

function pushHistoryStep(step: 1 | 2) {
  try {
    window.history.pushState(
      { ...(window.history.state ?? {}), cmPictureOverlay: overlayToken, cmPictureStep: step },
      '',
    )
    historyDepth = step
  } catch { /* ignore history restrictions */ }
}

function popHistorySteps(steps: number) {
  if (steps <= 0) return
  const n = Math.min(steps, historyDepth)
  if (n <= 0) return
  historyDepth -= n
  ignorePopCount += 1
  try {
    window.history.go(-n)
  } catch {
    ignorePopCount = Math.max(0, ignorePopCount - 1)
  }
}

const isPhone = computed(() => vw.value < 768)
const hasUnsavedDraft = computed(() => Boolean(draftSpot.value && draftBody.value.trim().length > 0))

const selectedNoteIndex = computed(() => {
  if (!selectedNoteId.value) return -1
  return notes.value.findIndex((n) => n.id === selectedNoteId.value)
})
const selectedNote = computed<PictureNote | null>(() => {
  const idx = selectedNoteIndex.value
  return idx >= 0 ? notes.value[idx] : null
})

const effNatW = computed(() => natW.value || pic.value?.attachment.width || 0)
const effNatH = computed(() => natH.value || pic.value?.attachment.height || 0)

const maxZoom = computed(() => {
  const longest = Math.max(effNatW.value, effNatH.value)
  if (longest > 0 && longest <= 128) return 8
  return 5
})

// Fit scale: as large as fits in the available stage, never cut off, never blown up past own pixels
const fitDims = computed(() => {
  const nw = effNatW.value
  const nh = effNatH.value
  const pad = isPhone.value ? 16 : 32
  const availW = Math.max(64, (stageBoxW.value || vw.value) - pad)
  const availH = Math.max(64, (stageBoxH.value || Math.max(200, vh.value - barH.value)) - pad)
  if (nw <= 0 || nh <= 0) {
    return { ready: false, baseW: 0, baseH: 0, fitScale: 1 }
  }
  const fitScale = Math.min(1, availW / nw, availH / nh)
  return {
    ready: true,
    baseW: Math.max(1, Math.round(nw * fitScale * 100) / 100),
    baseH: Math.max(1, Math.round(nh * fitScale * 100) / 100),
    fitScale,
  }
})

const dispW = computed(() => (fitDims.value.ready ? fitDims.value.baseW * zoom.value : 0))
const dispH = computed(() => (fitDims.value.ready ? fitDims.value.baseH * zoom.value : 0))
const isZoomedOrPanned = computed(() => Math.abs(zoom.value - 1) > 0.01 || Math.abs(panX.value) > 1 || Math.abs(panY.value) > 1)
const zoomLabel = computed(() => `${Math.round(zoom.value * 100)}%`)

const stageStyle = computed<Record<string, string>>(() => {
  const s: Record<string, string> = {
    transform: `translate3d(${panX.value}px, ${panY.value}px, 0)`,
  }
  if (fitDims.value.ready) {
    s.width = `${dispW.value}px`
    s.height = `${dispH.value}px`
  }
  return s
})

// Anchor coordinates in viewport space for desktop floating popovers
const activeAnchorSpot = computed<{ xPct: number; yPct: number } | null>(() => {
  if (draftSpot.value) return draftSpot.value
  if (!hideNumbers.value && selectedNote.value) {
    return { xPct: selectedNote.value.xPct, yPct: selectedNote.value.yPct }
  }
  return null
})

const desktopPopoverStyle = computed((): Record<string, string> => {
  if (isPhone.value || !activeAnchorSpot.value) return {}
  // Depend reactively on zoom, pan, viewport dimensions, and natural dimensions
  const _z = zoom.value
  const _px = panX.value
  const _py = panY.value
  const _w = vw.value
  const _h = vh.value
  const _nw = effNatW.value
  const _nh = effNatH.value
  void (_z + _px + _py + _nw + _nh)

  const spot = activeAnchorSpot.value
  let ax = _w / 2
  let ay = _h / 2

  const vp = viewportRef.value
  if (vp && fitDims.value.ready) {
    const vpRect = vp.getBoundingClientRect()
    const w = dispW.value
    const h = dispH.value
    const left = vpRect.left + (vpRect.width - w) / 2 + _px
    const top = vpRect.top + (vpRect.height - h) / 2 + _py
    ax = left + (spot.xPct / 100) * w
    ay = top + (spot.yPct / 100) * h
  } else if (imgRef.value) {
    const rect = imgRef.value.getBoundingClientRect()
    if (rect.width > 0 && rect.height > 0) {
      ax = rect.left + (spot.xPct / 100) * rect.width
      ay = rect.top + (spot.yPct / 100) * rect.height
    }
  }

  const popW = Math.min(320, Math.max(240, _w - 24))
  const popH = draftSpot.value ? 210 : 196
  const gap = 22
  const pad = 12
  const minTop = barH.value + 10
  const maxTop = Math.max(minTop, _h - popH - pad)

  let left: number
  let top = Math.min(maxTop, Math.max(minTop, ay - 36))
  if (ax + gap + popW <= _w - pad) {
    left = ax + gap
  } else if (ax - gap - popW >= pad) {
    left = ax - gap - popW
  } else {
    left = Math.min(_w - popW - pad, Math.max(pad, ax - popW / 2))
    // Keep pin uncovered vertically if squeezed horizontally
    if (ay + gap + popH <= _h - pad) {
      top = ay + gap
    } else if (ay - gap - popH >= minTop) {
      top = ay - gap - popH
    }
  }

  return {
    left: `${Math.round(left)}px`,
    top: `${Math.round(top)}px`,
    width: `${Math.round(popW)}px`,
  }
})

function clampPct(v: number): number {
  return Math.round(Math.min(100, Math.max(0, v)) * 10) / 10
}

function clampPan(nextX: number, nextY: number, z = zoom.value): { x: number; y: number } {
  const vpW = stageBoxW.value || vw.value
  const vpH = stageBoxH.value || Math.max(200, vh.value - barH.value)
  const w = fitDims.value.ready ? fitDims.value.baseW * z : vpW
  const h = fitDims.value.ready ? fitDims.value.baseH * z : vpH
  // Allow enough vertical pan on phone to lift any spot above the bottom sheet and virtual keyboard
  let extraPhoneY = 0
  if (isPhone.value && (draftSpot.value || selectedNote.value)) {
    const sheetH = sheetRef.value?.getBoundingClientRect().height || 210
    extraPhoneY = Math.max(Math.round(vpH * 0.45), kbOffset.value + sheetH + Math.round(h * 0.5) + 32)
  }
  const maxX = Math.max(0, (w - vpW) / 2 + (z > 1 ? 48 : 0))
  const maxY = Math.max(extraPhoneY, (h - vpH) / 2 + (z > 1 ? 48 : 0))
  return {
    x: Math.min(maxX, Math.max(-maxX, nextX)),
    y: Math.min(maxY, Math.max(-maxY, nextY)),
  }
}

function measureViewport() {
  if (typeof window === 'undefined') return
  vw.value = window.innerWidth
  const vvp = window.visualViewport
  vh.value = vvp ? Math.round(vvp.height) : window.innerHeight
  kbOffset.value = vvp ? Math.max(0, Math.round(window.innerHeight - vvp.height - vvp.offsetTop)) : 0
  if (topbarRef.value) {
    const r = topbarRef.value.getBoundingClientRect()
    if (r.height > 0) barH.value = Math.round(r.height)
  }
  if (viewportRef.value) {
    const r = viewportRef.value.getBoundingClientRect()
    if (r.width > 0) stageBoxW.value = r.width
    if (r.height > 0) stageBoxH.value = r.height
  }
}

function activePhoneSpot(): { xPct: number; yPct: number } | null {
  if (draftSpot.value) return draftSpot.value
  if (selectedNote.value) return { xPct: selectedNote.value.xPct, yPct: selectedNote.value.yPct }
  return null
}

function onViewportMetricsChange() {
  measureViewport()
  const spot = activePhoneSpot()
  if (spot) ensureSpotVisibleOnPhone(spot)
}

function clearPointerState() {
  activePointers.clear()
  gestureMoved = false
  isDragging.value = false
  prevPinchDist = 0
  suppressClickUntil = 0
}

function onWindowBlur() {
  clearPointerState()
}

function onVisibilityChange() {
  if (typeof document !== 'undefined' && document.hidden) {
    clearPointerState()
  }
}

function resetView() {
  zoom.value = 1
  panX.value = 0
  panY.value = 0
}

function setZoomAround(nextZoom: number, pivotClientX?: number, pivotClientY?: number) {
  const clamped = Math.round(Math.min(maxZoom.value, Math.max(1, nextZoom)) * 1000) / 1000
  if (clamped <= 1.001) {
    resetView()
    return
  }
  const prevZoom = zoom.value
  const vp = viewportRef.value
  if (vp && typeof pivotClientX === 'number' && typeof pivotClientY === 'number') {
    const r = vp.getBoundingClientRect()
    const cx = pivotClientX - (r.left + r.width / 2)
    const cy = pivotClientY - (r.top + r.height / 2)
    const ratio = clamped / prevZoom
    const nx = cx - (cx - panX.value) * ratio
    const ny = cy - (cy - panY.value) * ratio
    zoom.value = clamped
    const c = clampPan(nx, ny, clamped)
    panX.value = c.x
    panY.value = c.y
  } else {
    const ratio = clamped / prevZoom
    zoom.value = clamped
    const c = clampPan(panX.value * ratio, panY.value * ratio, clamped)
    panX.value = c.x
    panY.value = c.y
  }
}

function zoomIn() {
  setZoomAround(zoom.value * 1.35)
}

function zoomOut() {
  setZoomAround(zoom.value / 1.35)
}

function onWheel(e: WheelEvent) {
  if (!pic.value || removed.value) return
  const target = e.target as HTMLElement | null
  if (target?.closest('.cm-pic-popover, .cm-pic-sheet, .cm-pic-confirm')) return
  e.preventDefault()
  const factor = e.deltaY < 0 ? 1.18 : 1 / 1.18
  setZoomAround(zoom.value * factor, e.clientX, e.clientY)
}

function onImageLoad(e: Event) {
  const img = e.target as HTMLImageElement | null
  if (!img) return
  if (img.naturalWidth > 0 && img.naturalHeight > 0) {
    natW.value = img.naturalWidth
    natH.value = img.naturalHeight
  }
  onViewportMetricsChange()
}

function ensureSpotVisibleOnPhone(spot: { xPct: number; yPct: number }) {
  if (!isPhone.value) return
  nextTick(() => {
    measureViewport()
    const vp = viewportRef.value
    if (!vp || !fitDims.value.ready) return
    const vpRect = vp.getBoundingClientRect()
    const sheetH = sheetRef.value?.getBoundingClientRect().height || 210
    const vvpTop = typeof window !== 'undefined' && window.visualViewport ? window.visualViewport.offsetTop : 0
    const visibleBottom = vvpTop + vh.value
    const measuredTop = sheetRef.value ? sheetRef.value.getBoundingClientRect().top : 0
    const sheetTop = measuredTop > 0 ? Math.min(measuredTop, visibleBottom - sheetH) : (visibleBottom - sheetH)
    const safeBottom = sheetTop - 24
    const safeTop = Math.max(barH.value + 20, vvpTop + 20)
    const h = dispH.value
    const imgTop = vpRect.top + (vpRect.height - h) / 2 + panY.value
    const spotY = imgTop + (spot.yPct / 100) * h
    if (safeBottom < safeTop) {
      const targetY = Math.max(barH.value + 12, Math.round((barH.value + sheetTop) / 2))
      const c = clampPan(panX.value, panY.value + (targetY - spotY))
      panX.value = c.x
      panY.value = c.y
    } else if (spotY > safeBottom) {
      const shift = spotY - safeBottom
      const c = clampPan(panX.value, panY.value - shift)
      panX.value = c.x
      panY.value = c.y
    } else if (spotY < safeTop) {
      const shift = safeTop - spotY
      const c = clampPan(panX.value, panY.value + shift)
      panX.value = c.x
      panY.value = c.y
    }
  })
}

function onViewportPointerDown(e: PointerEvent) {
  if (!pic.value || removed.value) return
  const target = e.target as HTMLElement | null
  if (target?.closest('.cm-pic-pin, .cm-pic-popover, .cm-pic-sheet, .cm-pic-confirm')) return
  if (e.pointerType === 'mouse' && e.button !== 0) return

  activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY })

  if (activePointers.size === 1) {
    downClientX = e.clientX
    downClientY = e.clientY
    startPanX = panX.value
    startPanY = panY.value
    gestureMoved = false
    isDragging.value = false
    suppressClickUntil = 0
  } else if (activePointers.size === 2) {
    for (const pid of activePointers.keys()) {
      try {
        viewportRef.value?.setPointerCapture?.(pid)
      } catch { /* ignore capture errors in synthetic events */ }
    }
    const pts = Array.from(activePointers.values())
    prevPinchDist = Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y)
    prevPinchMidX = (pts[0].x + pts[1].x) / 2
    prevPinchMidY = (pts[0].y + pts[1].y) / 2
    gestureMoved = true
    isDragging.value = true
    suppressClickUntil = Date.now() + 450
  }
}

function onViewportPointerMove(e: PointerEvent) {
  if (!activePointers.has(e.pointerId)) return
  if (e.pointerType === 'mouse' && e.buttons === 0) {
    onViewportPointerCancel(e)
    return
  }
  activePointers.set(e.pointerId, { x: e.clientX, y: e.clientY })

  if (activePointers.size >= 2) {
    const pts = Array.from(activePointers.values())
    const dist = Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y)
    const midX = (pts[0].x + pts[1].x) / 2
    const midY = (pts[0].y + pts[1].y) / 2
    if (prevPinchDist > 4 && dist > 4) {
      const nextZ = zoom.value * (dist / prevPinchDist)
      setZoomAround(nextZ, midX, midY)
      const c = clampPan(panX.value + (midX - prevPinchMidX), panY.value + (midY - prevPinchMidY))
      panX.value = c.x
      panY.value = c.y
    }
    prevPinchDist = dist
    prevPinchMidX = midX
    prevPinchMidY = midY
    gestureMoved = true
    suppressClickUntil = Date.now() + 450
    return
  }

  const dx = e.clientX - downClientX
  const dy = e.clientY - downClientY
  if (!gestureMoved && Math.hypot(dx, dy) > 6) {
    gestureMoved = true
    isDragging.value = true
    try {
      viewportRef.value?.setPointerCapture?.(e.pointerId)
    } catch { /* ignore */ }
  }
  if (gestureMoved) {
    if (zoom.value > 1.001 || (isPhone.value && (draftSpot.value || selectedNote.value))) {
      const c = clampPan(startPanX + dx, startPanY + dy)
      panX.value = c.x
      panY.value = c.y
    }
    suppressClickUntil = Date.now() + 350
  }
}

function onViewportPointerUp(e: PointerEvent) {
  if (!activePointers.has(e.pointerId)) return
  activePointers.delete(e.pointerId)
  try {
    viewportRef.value?.releasePointerCapture?.(e.pointerId)
  } catch { /* ignore */ }

  if (activePointers.size === 1) {
    // Transitioning from 2-finger pinch back to 1 finger: re-anchor without triggering tap
    const rem = Array.from(activePointers.values())[0]
    downClientX = rem.x
    downClientY = rem.y
    startPanX = panX.value
    startPanY = panY.value
    prevPinchDist = 0
    suppressClickUntil = Date.now() + 400
  } else if (activePointers.size === 0) {
    if (gestureMoved) {
      suppressClickUntil = Date.now() + 350
    }
    isDragging.value = false
    prevPinchDist = 0
  }
}

function onViewportPointerCancel(e: PointerEvent) {
  if (!activePointers.has(e.pointerId)) return
  activePointers.delete(e.pointerId)
  try {
    viewportRef.value?.releasePointerCapture?.(e.pointerId)
  } catch { /* ignore */ }
  if (activePointers.size === 0) {
    gestureMoved = false
    isDragging.value = false
    prevPinchDist = 0
    suppressClickUntil = 0
  } else if (activePointers.size === 1) {
    const rem = Array.from(activePointers.values())[0]
    downClientX = rem.x
    downClientY = rem.y
    startPanX = panX.value
    startPanY = panY.value
    prevPinchDist = 0
  }
}

function onImageClick(e: MouseEvent) {
  if (!pic.value || removed.value) return
  if (gestureMoved || Date.now() < suppressClickUntil) {
    gestureMoved = false
    return
  }
  const img = e.currentTarget as HTMLImageElement | null
  if (!img) return
  const rect = img.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return
  const xPct = clampPct(((e.clientX - rect.left) / rect.width) * 100)
  const yPct = clampPct(((e.clientY - rect.top) / rect.height) * 100)
  selectedNoteId.value = ''
  draftSpot.value = { xPct, yPct }
  noteAttemptKey = makeIdempotencyKey()
  postError.value = ''
  confirmDiscard.value = false
  ensureSpotVisibleOnPhone(draftSpot.value)
  nextTick(() => noteInputRef.value?.focus())
}

function onBackdropClick(e: MouseEvent) {
  if (gestureMoved || Date.now() < suppressClickUntil) {
    gestureMoved = false
    return
  }
  if (e.target !== viewportRef.value) return
  if (selectedNoteId.value) {
    selectedNoteId.value = ''
    return
  }
  if (draftSpot.value) {
    requestCancelDraft()
    return
  }
  requestCloseOverlay()
}

function openNote(note: PictureNote) {
  if (hasUnsavedDraft.value) {
    pendingDiscardAction.value = 'open-note'
    pendingOpenNoteId.value = note.id
    confirmDiscard.value = true
    return
  }
  draftSpot.value = null
  draftBody.value = ''
  postError.value = ''
  hideNumbers.value = false
  selectedNoteId.value = note.id
  ensureSpotVisibleOnPhone({ xPct: note.xPct, yPct: note.yPct })
}

function stepNote(delta: number) {
  if (!notes.value.length) return
  hideNumbers.value = false
  const cur = selectedNoteIndex.value
  const nextIdx = cur < 0
    ? (delta > 0 ? 0 : notes.value.length - 1)
    : (cur + delta + notes.value.length) % notes.value.length
  openNote(notes.value[nextIdx])
}

function toggleHideNumbers() {
  hideNumbers.value = !hideNumbers.value
  if (hideNumbers.value) {
    selectedNoteId.value = ''
  }
}

function clearDraftNow() {
  activeSubmitToken += 1
  posting.value = false
  draftSpot.value = null
  draftBody.value = ''
  noteAttemptKey = ''
  postError.value = ''
  confirmDiscard.value = false
  pendingOpenNoteId.value = ''
  if (zoom.value <= 1.001) {
    panX.value = 0
    panY.value = 0
  }
}

function requestCancelDraft() {
  if (hasUnsavedDraft.value) {
    pendingDiscardAction.value = 'cancel-draft'
    pendingOpenNoteId.value = ''
    confirmDiscard.value = true
    return
  }
  clearDraftNow()
}

function closeOverlayNow() {
  clearPointerState()
  if (historyDepth > 0) {
    popHistorySteps(historyDepth)
  }
  clearDraftNow()
  selectedNoteId.value = ''
  hideNumbers.value = false
  resetView()
  actions.closePicture()
}

function requestCloseOverlay() {
  if (hasUnsavedDraft.value) {
    pendingDiscardAction.value = 'close-overlay'
    pendingOpenNoteId.value = ''
    confirmDiscard.value = true
    return
  }
  closeOverlayNow()
}

function confirmDiscardYes() {
  const act = pendingDiscardAction.value
  const targetNoteId = pendingOpenNoteId.value
  pendingOpenNoteId.value = ''
  confirmDiscard.value = false
  if (act === 'close-overlay') {
    closeOverlayNow()
  } else if (act === 'open-note' && targetNoteId) {
    clearDraftNow()
    hideNumbers.value = false
    selectedNoteId.value = targetNoteId
    const target = notes.value.find((n) => n.id === targetNoteId)
    if (target) ensureSpotVisibleOnPhone({ xPct: target.xPct, yPct: target.yPct })
  } else {
    clearDraftNow()
  }
}

function confirmDiscardNo() {
  confirmDiscard.value = false
  pendingOpenNoteId.value = ''
  // Real button tap: restore the draft-guard history step(s) if Back popped them
  if (pic.value && hasUnsavedDraft.value) {
    if (historyDepth < 1) pushHistoryStep(1)
    if (historyDepth < 2) pushHistoryStep(2)
  }
  nextTick(() => noteInputRef.value?.focus())
}

async function submitNote() {
  if (!pic.value || !draftSpot.value || posting.value || removed.value) return
  const body = draftBody.value.trim()
  if (!body) return
  const sentRoomId = pic.value.roomId
  const sentAttId = pic.value.attachment.id
  const sentX = draftSpot.value.xPct
  const sentY = draftSpot.value.yPct
  const myToken = ++activeSubmitToken
  if (!noteAttemptKey) noteAttemptKey = makeIdempotencyKey()
  const idemKey = noteAttemptKey
  posting.value = true
  postError.value = ''
  try {
    const created = await actions.addPictureNote(
      sentRoomId,
      sentAttId,
      sentX,
      sentY,
      body,
      idemKey,
    )
    const sameDraftStillOpen =
      activeSubmitToken === myToken &&
      pic.value?.roomId === sentRoomId &&
      pic.value?.attachment.id === sentAttId &&
      draftSpot.value?.xPct === sentX &&
      draftSpot.value?.yPct === sentY &&
      draftBody.value.trim() === body
    if (!sameDraftStillOpen) return
    hideNumbers.value = false
    draftSpot.value = null
    draftBody.value = ''
    noteAttemptKey = ''
    confirmDiscard.value = false
    pendingOpenNoteId.value = ''
    selectedNoteId.value = created.id
    ensureSpotVisibleOnPhone({ xPct: created.xPct, yPct: created.yPct })
  } catch (e: unknown) {
    if (activeSubmitToken === myToken && pic.value?.attachment.id === sentAttId && draftSpot.value?.xPct === sentX && draftSpot.value?.yPct === sentY) {
      postError.value = e instanceof Error ? e.message : 'Could not save note.'
    }
  } finally {
    if (activeSubmitToken === myToken) {
      posting.value = false
    }
  }
}

function formatNoteTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  try {
    return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
  } catch {
    return ''
  }
}

function onNoteKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    requestCancelDraft()
    return
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    void submitNote()
  }
}

function getOverlayFocusables(root: HTMLElement): HTMLElement[] {
  const nodes = Array.from(
    root.querySelectorAll<HTMLElement>(
      'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])',
    ),
  )
  return nodes.filter((el) => {
    if (el.getAttribute('aria-hidden') === 'true') return false
    if (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function') {
      const st = window.getComputedStyle(el)
      if (st.display === 'none' || st.visibility === 'hidden') return false
    }
    return true
  })
}

function onDocKeydown(e: KeyboardEvent) {
  if (!pic.value) return

  if (e.key === 'Tab') {
    const root = confirmDiscard.value
      ? overlayRef.value?.querySelector<HTMLElement>('.cm-pic-confirm')
      : overlayRef.value
    if (!root) return
    const focusables = getOverlayFocusables(root)
    if (!focusables.length) {
      e.preventDefault()
      root.focus()
      return
    }
    const first = focusables[0]
    const last = focusables[focusables.length - 1]
    const active = document.activeElement as HTMLElement | null
    if (e.shiftKey) {
      if (!active || !root.contains(active) || active === first) {
        e.preventDefault()
        last.focus()
      }
    } else {
      if (!active || !root.contains(active) || active === last) {
        e.preventDefault()
        first.focus()
      }
    }
    return
  }

  if (confirmDiscard.value) {
    if (e.key === 'Escape') {
      e.preventDefault()
      confirmDiscardNo()
    }
    return
  }
  const tag = (e.target as HTMLElement | null)?.tagName || ''
  const typing = tag === 'TEXTAREA' || tag === 'INPUT'

  if (e.key === 'Escape') {
    e.preventDefault()
    if (draftSpot.value) {
      requestCancelDraft()
    } else if (selectedNoteId.value) {
      selectedNoteId.value = ''
    } else {
      requestCloseOverlay()
    }
    return
  }
  if (typing || e.ctrlKey || e.metaKey || e.altKey) return
  if (e.key === '+' || e.key === '=') {
    e.preventDefault()
    zoomIn()
  } else if (e.key === '-' || e.key === '_') {
    e.preventDefault()
    zoomOut()
  } else if (e.key === '0') {
    e.preventDefault()
    resetView()
  } else if (e.key === 'ArrowRight' && notes.value.length > 0) {
    e.preventDefault()
    stepNote(1)
  } else if (e.key === 'ArrowLeft' && notes.value.length > 0) {
    e.preventDefault()
    stepNote(-1)
  }
}

function onPopState() {
  if (ignorePopCount > 0) {
    ignorePopCount -= 1
    return
  }
  if (!pic.value) return
  const st = window.history.state as { cmPictureOverlay?: string; cmPictureStep?: number } | null
  if (st?.cmPictureOverlay === overlayToken) {
    // Stepped from draft guard (step 2) back to overlay entry (step 1)
    if (st.cmPictureStep === 1 && historyDepth > 1) {
      historyDepth = 1
      if (hasUnsavedDraft.value) {
        pendingDiscardAction.value = 'close-overlay'
        pendingOpenNoteId.value = ''
        confirmDiscard.value = true
      }
    }
    return
  }
  if (historyDepth <= 0) return
  historyDepth = 0
  if (hasUnsavedDraft.value) {
    // Back 2 with nothing tapped: stay on the chat entry and keep asking (never pushState without a tap)
    pendingDiscardAction.value = 'close-overlay'
    pendingOpenNoteId.value = ''
    confirmDiscard.value = true
    return
  }
  closeOverlayNow()
}

async function jumpToMessage(messageId: string) {
  const roomId = pic.value?.roomId || state.currentRoomId
  closeOverlayNow()
  if (roomId && messageId) {
    await actions.jumpToMessage(roomId, false, messageId)
  }
  nextTick(() => {
    const el = document.querySelector(`[data-msg-id="${CSS.escape(messageId)}"]`) as HTMLElement | null
    if (!el) return
    el.scrollIntoView({ behavior: 'smooth', block: 'center' })
    el.classList.add('cm-flash')
    setTimeout(() => el.classList.remove('cm-flash'), 1200)
  })
}

watch(
  () => Boolean(pic.value),
  (open, wasOpen) => {
    if (open && !wasOpen) {
      previouslyFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null
      overlayToken = makeHistoryToken()
      historyDepth = 0
      pushHistoryStep(1)
      nextTick(() => {
        measureViewport()
        if (overlayRef.value && !overlayRef.value.contains(document.activeElement)) {
          overlayRef.value.focus({ preventScroll: true })
        }
        if (selectedNote.value) {
          ensureSpotVisibleOnPhone({ xPct: selectedNote.value.xPct, yPct: selectedNote.value.yPct })
        }
      })
    } else if (!open && wasOpen) {
      clearPointerState()
      if (historyDepth > 0) {
        popHistorySteps(historyDepth)
      }
      const prev = previouslyFocused
      previouslyFocused = null
      nextTick(() => {
        if (prev && prev.isConnected) {
          try { prev.focus({ preventScroll: true }) } catch { /* ignore */ }
        }
      })
    }
  },
  { immediate: true },
)

watch(hasUnsavedDraft, (has, had) => {
  if (!pic.value) return
  if (has && !had) {
    // First non-empty character typed (real user activation): push draft-guard step 2
    if (historyDepth === 1) {
      pushHistoryStep(2)
    }
  } else if (!has && had) {
    // Draft cleared, cancelled, or posted: remove draft-guard step 2 while keeping overlay step 1
    if (historyDepth === 2) {
      popHistorySteps(1)
    }
  }
})

watch(confirmDiscard, (open) => {
  if (!open) return
  nextTick(() => {
    const keepBtn = overlayRef.value?.querySelector<HTMLElement>('[data-action="keep-note"]')
    keepBtn?.focus({ preventScroll: true })
  })
})

watch(
  () => [pic.value?.attachment.id, pic.value?.selectNoteId] as const,
  ([attId, sel], [prevAttId]) => {
    if (attId !== prevAttId) {
      clearPointerState()
      activeSubmitToken += 1
      posting.value = false
      draftSpot.value = null
      draftBody.value = ''
      postError.value = ''
      confirmDiscard.value = false
      pendingOpenNoteId.value = ''
      hideNumbers.value = false
      natW.value = pic.value?.attachment.width || 0
      natH.value = pic.value?.attachment.height || 0
      resetView()
    }
    selectedNoteId.value = sel || ''
    nextTick(() => onViewportMetricsChange())
  },
)

watch(selectedNote, (note, prev) => {
  if (note) {
    ensureSpotVisibleOnPhone({ xPct: note.xPct, yPct: note.yPct })
  } else if (prev && !draftSpot.value && zoom.value <= 1.001) {
    panX.value = 0
    panY.value = 0
  }
})

watch(removed, (isRemoved) => {
  if (isRemoved) {
    clearDraftNow()
  }
})

let resizeObs: ResizeObserver | null = null

onMounted(() => {
  // Scrub any stale overlay marker left in history.state from a page reload while a picture was open
  if (!pic.value && typeof window !== 'undefined' && window.history.state?.cmPictureOverlay) {
    const { cmPictureOverlay: _o, cmPictureStep: _s, ...rest } = window.history.state
    try {
      window.history.replaceState(rest, '')
    } catch { /* ignore */ }
  }
  measureViewport()
  document.addEventListener('keydown', onDocKeydown)
  document.addEventListener('visibilitychange', onVisibilityChange)
  window.addEventListener('resize', onViewportMetricsChange)
  window.addEventListener('popstate', onPopState)
  window.addEventListener('blur', onWindowBlur)
  window.visualViewport?.addEventListener('resize', onViewportMetricsChange)
  window.visualViewport?.addEventListener('scroll', onViewportMetricsChange)
  if (typeof ResizeObserver !== 'undefined') {
    resizeObs = new ResizeObserver(() => onViewportMetricsChange())
    if (viewportRef.value) resizeObs.observe(viewportRef.value)
  }
})

watch(viewportRef, (el) => {
  if (!resizeObs) return
  resizeObs.disconnect()
  if (el) {
    resizeObs.observe(el)
    measureViewport()
  }
})

onUnmounted(() => {
  clearPointerState()
  document.removeEventListener('keydown', onDocKeydown)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  window.removeEventListener('resize', onViewportMetricsChange)
  window.removeEventListener('popstate', onPopState)
  window.removeEventListener('blur', onWindowBlur)
  window.visualViewport?.removeEventListener('resize', onViewportMetricsChange)
  window.visualViewport?.removeEventListener('scroll', onViewportMetricsChange)
  resizeObs?.disconnect()
  resizeObs = null
  if (historyDepth > 0) {
    popHistorySteps(historyDepth)
  }
})
</script>

<template>
  <div
    v-if="pic"
    ref="overlayRef"
    class="cm-pic-overlay"
    role="dialog"
    aria-modal="true"
    tabindex="-1"
    :aria-label="pic.attachment.name || 'Picture'"
  >
    <header ref="topbarRef" class="cm-pic-bar">
      <div class="cm-pic-bar-top">
        <div class="cm-pic-title-wrap">
          <div class="cm-pic-title">{{ removed ? 'Picture' : (pic.attachment.name || 'Picture') }}</div>
          <div v-if="!removed && pic.sender" class="cm-pic-sub">Made by {{ pic.sender }}</div>
        </div>
        <div class="cm-pic-head-acts">
          <a
            v-if="!removed && pic.attachment.url"
            class="cm-pic-quiet"
            :href="pic.attachment.url"
            :download="pic.attachment.name || 'picture'"
            rel="noopener noreferrer"
          >Save</a>
          <button
            type="button"
            class="cm-pic-quiet cm-pic-close"
            aria-label="Close picture"
            @click="requestCloseOverlay"
          >✕</button>
        </div>
      </div>

      <div v-if="!removed" class="cm-pic-tools">
        <div class="cm-pic-zoom-group" role="group" aria-label="Zoom">
          <button
            type="button"
            class="cm-pic-quiet cm-pic-zoom-btn"
            aria-label="Zoom out"
            :disabled="zoom <= 1.001"
            @click="zoomOut"
          >−</button>
          <span class="cm-pic-zoom-readout" aria-live="polite">{{ zoomLabel }}</span>
          <button
            type="button"
            class="cm-pic-quiet cm-pic-zoom-btn"
            aria-label="Zoom in"
            :disabled="zoom >= maxZoom - 0.01"
            @click="zoomIn"
          >+</button>
          <button
            type="button"
            class="cm-pic-quiet"
            data-action="fit"
            aria-label="Fit picture to screen"
            :disabled="!isZoomedOrPanned"
            @click="resetView"
          >Fit</button>
        </div>

        <div class="cm-pic-note-tools">
          <button
            v-if="notes.length > 0"
            type="button"
            class="cm-pic-quiet"
            data-action="toggle-numbers"
            :aria-pressed="hideNumbers"
            @click="toggleHideNumbers"
          >{{ hideNumbers ? 'Show numbers' : 'Hide numbers' }}</button>
          <button
            v-if="notes.length > 0 && !selectedNote && !draftSpot"
            type="button"
            class="cm-pic-quiet"
            data-action="open-notes"
            @click="openNote(notes[0])"
          >Notes ({{ notes.length }})</button>
        </div>
      </div>
    </header>

    <div
      ref="viewportRef"
      class="cm-pic-viewport"
      :class="{ dragging: isDragging, zoomed: zoom > 1.001 }"
      @wheel="onWheel"
      @pointerdown="onViewportPointerDown"
      @pointermove="onViewportPointerMove"
      @pointerup="onViewportPointerUp"
      @pointercancel="onViewportPointerCancel"
      @lostpointercapture.self="onViewportPointerCancel"
      @click="onBackdropClick"
    >
      <div v-if="removed" class="cm-pic-removed">
        File removed
      </div>
      <div v-else class="cm-pic-stage" :style="stageStyle">
        <img
          ref="imgRef"
          class="cm-pic-img"
          :class="{ 'with-draft': !!draftSpot, sized: fitDims.ready }"
          :src="pic.attachment.url"
          :alt="pic.attachment.name || 'Channel picture'"
          draggable="false"
          @load="onImageLoad"
          @click="onImageClick"
        />
        <template v-if="!hideNumbers">
          <button
            v-for="n in notes"
            :key="n.id"
            type="button"
            class="cm-pic-pin"
            :class="{ active: selectedNoteId === n.id }"
            :style="{ left: `${n.xPct}%`, top: `${n.yPct}%` }"
            :aria-label="`Note ${n.spotNum} by ${n.authorName}`"
            :aria-expanded="selectedNoteId === n.id"
            :title="`${n.authorName}: ${n.body}`"
            @click.stop="openNote(n)"
          >{{ n.spotNum }}</button>
        </template>
        <span
          v-if="draftSpot"
          class="cm-pic-pin draft"
          :style="{ left: `${draftSpot.xPct}%`, top: `${draftSpot.yPct}%` }"
          aria-hidden="true"
        >+</span>
      </div>

      <p v-if="!removed && !draftSpot && !selectedNote && !isZoomedOrPanned" class="cm-pic-float-hint">
        Tap a spot to leave a note
      </p>

      <!-- Draft note composer: floating beside spot on desktop, bottom sheet on phone -->
      <form
        v-if="draftSpot && !removed"
        ref="sheetRef"
        class="cm-pic-note-form"
        :class="isPhone ? 'cm-pic-sheet' : 'cm-pic-popover'"
        :style="isPhone ? { bottom: `${kbOffset}px` } : desktopPopoverStyle"
        @click.stop
        @submit.prevent="submitNote"
      >
        <div class="cm-pic-card-head">
          <span class="cm-pic-card-title">New note at this spot</span>
          <button type="button" class="cm-pic-mini-close" aria-label="Cancel note" @click="requestCancelDraft">✕</button>
        </div>
        <textarea
          ref="noteInputRef"
          v-model="draftBody"
          class="cm-pic-note-input"
          rows="2"
          maxlength="1000"
          placeholder="Write a note… (also posts as a reply in chat)"
          @keydown="onNoteKeydown"
        />
        <div v-if="postError" class="cm-pic-err" role="alert">{{ postError }}</div>
        <div class="cm-pic-form-acts">
          <button type="button" class="cm-pic-quiet" :disabled="posting" @click="requestCancelDraft">Cancel</button>
          <button type="submit" class="cm-send cm-pic-submit" :disabled="posting || !draftBody.trim()">
            {{ posting ? 'Posting…' : 'Post note' }}
          </button>
        </div>
      </form>

      <!-- Selected note reader: floating beside pin on desktop, bottom sheet on phone -->
      <div
        v-else-if="selectedNote && !hideNumbers"
        ref="sheetRef"
        class="cm-pic-note-card"
        :class="isPhone ? 'cm-pic-sheet' : 'cm-pic-popover'"
        :style="isPhone ? { bottom: `${kbOffset}px` } : desktopPopoverStyle"
        role="region"
        :aria-label="`Note ${selectedNote.spotNum}`"
        @click.stop
      >
        <div class="cm-pic-note-meta">
          <span class="cm-pic-note-num">{{ selectedNote.spotNum }}</span>
          <span class="cm-pic-note-who">{{ selectedNote.authorName }}</span>
          <span v-if="formatNoteTime(selectedNote.createdAt)" class="cm-pic-note-time">{{ formatNoteTime(selectedNote.createdAt) }}</span>
          <button type="button" class="cm-pic-mini-close" aria-label="Close note" @click="selectedNoteId = ''">✕</button>
        </div>
        <div class="cm-pic-note-text">{{ selectedNote.body }}</div>
        <div class="cm-pic-note-foot">
          <div class="cm-pic-nav" v-if="notes.length > 1">
            <button
              type="button"
              class="cm-pic-quiet cm-pic-nav-btn"
              data-action="prev-note"
              aria-label="Previous note"
              @click="stepNote(-1)"
            >←</button>
            <span class="cm-pic-nav-count">{{ selectedNoteIndex + 1 }} / {{ notes.length }}</span>
            <button
              type="button"
              class="cm-pic-quiet cm-pic-nav-btn"
              data-action="next-note"
              aria-label="Next note"
              @click="stepNote(1)"
            >→</button>
          </div>
          <button
            v-if="selectedNote.messageId"
            type="button"
            class="cm-pic-jump"
            data-action="show-in-chat"
            @click="jumpToMessage(selectedNote.messageId)"
          >Show in the chat</button>
        </div>
      </div>

      <!-- Unsaved draft confirmation -->
      <div v-if="confirmDiscard" class="cm-pic-confirm-backdrop" @click.stop>
        <div class="cm-pic-confirm" role="alertdialog" aria-modal="true" aria-label="Discard unfinished note">
          <p class="cm-pic-confirm-title">Discard this unfinished note?</p>
          <p class="cm-pic-confirm-sub">You started writing a note at this spot and haven&rsquo;t posted it yet.</p>
          <div class="cm-pic-form-acts">
            <button type="button" class="cm-pic-quiet" data-action="keep-note" @click="confirmDiscardNo">Keep writing</button>
            <button type="button" class="cm-pic-quiet danger" data-action="discard-note" @click="confirmDiscardYes">Discard note</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cm-pic-overlay {
  position: fixed;
  inset: 0;
  outline: none;
  z-index: 80;
  display: flex;
  flex-direction: column;
  background: rgba(5, 9, 17, 0.94);
  color: var(--ship-text, #f1f5f9);
  overflow: hidden;
}
.cm-pic-bar {
  flex: none;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 10px 14px;
  border-bottom: 1px solid rgba(212, 168, 83, 0.24);
  background: rgba(8, 14, 26, 0.92);
  z-index: 4;
}
.cm-pic-bar-top {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  flex: 1 1 220px;
}
.cm-pic-title-wrap {
  flex: 1 1 auto;
  min-width: 0;
}
.cm-pic-title {
  font-weight: 700;
  font-size: 14px;
  color: var(--ship-text, #f1f5f9);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-pic-sub {
  font-size: 12px;
  color: var(--ship-text-muted, #94a3b8);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-pic-head-acts {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: none;
}
.cm-pic-tools {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  flex: 0 1 auto;
}
.cm-pic-zoom-group,
.cm-pic-note-tools {
  display: flex;
  align-items: center;
  gap: 6px;
}
.cm-pic-zoom-readout {
  min-width: 44px;
  text-align: center;
  font-size: 12px;
  font-weight: 600;
  font-variant-numeric: tabular-nums;
  color: var(--ship-text-muted, #cbd5e1);
}
.cm-pic-quiet {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 34px;
  padding: 4px 10px;
  border-radius: 8px;
  border: 1px solid rgba(148, 163, 184, 0.34);
  background: rgba(15, 23, 42, 0.72);
  color: var(--ship-text, #e2e8f0);
  font: inherit;
  font-size: 13px;
  font-weight: 600;
  text-decoration: none;
  cursor: pointer;
  white-space: nowrap;
}
.cm-pic-quiet:hover:not(:disabled) {
  border-color: rgba(212, 168, 83, 0.65);
  color: #ffffff;
  background: rgba(30, 41, 59, 0.9);
}
.cm-pic-quiet:focus-visible,
.cm-pic-pin:focus-visible,
.cm-pic-jump:focus-visible,
.cm-pic-mini-close:focus-visible {
  outline: 2px solid #f0c96b;
  outline-offset: 2px;
}
.cm-pic-quiet:disabled {
  opacity: 0.45;
  cursor: default;
}
.cm-pic-quiet[aria-pressed='true'] {
  border-color: rgba(212, 168, 83, 0.8);
  background: rgba(212, 168, 83, 0.2);
  color: var(--ship-gold-light, #f0c96b);
}
.cm-pic-quiet.danger {
  border-color: rgba(248, 113, 113, 0.55);
  color: #fecaca;
  background: rgba(127, 29, 29, 0.45);
}
.cm-pic-zoom-btn,
.cm-pic-close,
.cm-pic-nav-btn {
  min-width: 34px;
  padding: 0 8px;
}
.cm-pic-viewport {
  position: relative;
  flex: 1 1 auto;
  min-height: 0;
  width: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  overflow: hidden;
  touch-action: none;
  user-select: none;
}
.cm-pic-viewport.zoomed {
  cursor: grab;
}
.cm-pic-viewport.dragging {
  cursor: grabbing;
}
.cm-pic-removed {
  padding: 28px 20px;
  text-align: center;
  color: var(--ship-text-muted, #94a3b8);
  border: 1px dashed rgba(148, 163, 184, 0.35);
  border-radius: 12px;
}
.cm-pic-stage {
  position: relative;
  display: inline-block;
  flex: none;
  line-height: 0;
  will-change: transform;
}
.cm-pic-img {
  display: block;
  max-width: calc(100vw - 32px);
  max-height: calc(100vh - 110px);
  width: auto;
  height: auto;
  border-radius: 6px;
  cursor: crosshair;
  user-select: none;
  -webkit-user-drag: none;
  box-shadow: 0 12px 36px rgba(0, 0, 0, 0.55);
}
.cm-pic-img.sized {
  max-width: none;
  max-height: none;
  width: 100%;
  height: 100%;
}
.cm-pic-pin {
  position: absolute;
  transform: translate(-50%, -50%);
  width: 28px;
  height: 28px;
  border-radius: 999px;
  border: 2px solid #0b1220;
  background: var(--ship-gold, #d4a853);
  color: #0b1220;
  font-size: 13px;
  font-weight: 800;
  line-height: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  box-shadow: 0 2px 10px rgba(0, 0, 0, 0.65);
  padding: 0;
  z-index: 2;
}
.cm-pic-pin.active {
  background: var(--ship-teal-light, #5eead4);
  transform: translate(-50%, -50%) scale(1.18);
  z-index: 3;
}
.cm-pic-pin.draft {
  background: #38bdf8;
  color: #0b1220;
  pointer-events: none;
  z-index: 3;
}
.cm-pic-float-hint {
  position: absolute;
  bottom: 12px;
  left: 50%;
  transform: translateX(-50%);
  margin: 0;
  padding: 5px 12px;
  border-radius: 999px;
  background: rgba(8, 14, 26, 0.8);
  border: 1px solid rgba(148, 163, 184, 0.25);
  font-size: 12px;
  color: var(--ship-text-muted, #cbd5e1);
  pointer-events: none;
  white-space: nowrap;
}
.cm-pic-popover {
  position: fixed;
  z-index: 10;
  border-radius: 12px;
  background: rgba(13, 22, 38, 0.97);
  border: 1px solid rgba(212, 168, 83, 0.55);
  box-shadow: 0 16px 40px rgba(0, 0, 0, 0.65);
  padding: 12px;
}
.cm-pic-sheet {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 10;
  border-radius: 16px 16px 0 0;
  background: rgba(13, 22, 38, 0.98);
  border-top: 1px solid rgba(212, 168, 83, 0.55);
  box-shadow: 0 -10px 32px rgba(0, 0, 0, 0.65);
  padding: 12px 14px calc(14px + env(safe-area-inset-bottom, 0px));
}
.cm-pic-note-form,
.cm-pic-note-card {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.cm-pic-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.cm-pic-card-title {
  font-size: 13px;
  font-weight: 700;
  color: var(--ship-gold-light, #f0c96b);
}
.cm-pic-mini-close {
  margin-left: auto;
  width: 28px;
  height: 28px;
  border-radius: 6px;
  border: 1px solid rgba(148, 163, 184, 0.25);
  background: transparent;
  color: var(--ship-text-muted, #cbd5e1);
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 0;
}
.cm-pic-note-input {
  width: 100%;
  box-sizing: border-box;
  resize: vertical;
  min-height: 56px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid rgba(148, 163, 184, 0.38);
  background: rgba(6, 11, 22, 0.92);
  color: var(--ship-text, #f1f5f9);
  font: inherit;
  font-size: 16px;
}
.cm-pic-err {
  font-size: 12px;
  color: #fca5a5;
}
.cm-pic-form-acts {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
.cm-pic-submit {
  padding: 6px 14px;
  font-size: 13px;
  min-height: 36px;
}
.cm-pic-submit:disabled {
  opacity: 0.42;
  cursor: not-allowed;
  box-shadow: none;
  filter: grayscale(0.35);
  transform: none;
}
.cm-pic-note-meta {
  display: flex;
  align-items: center;
  gap: 8px;
}
.cm-pic-note-num {
  flex: none;
  width: 24px;
  height: 24px;
  border-radius: 999px;
  background: var(--ship-gold, #d4a853);
  color: #0b1220;
  font-size: 12px;
  font-weight: 800;
  display: flex;
  align-items: center;
  justify-content: center;
}
.cm-pic-note-who {
  font-size: 13px;
  font-weight: 700;
  color: var(--ship-text, #f1f5f9);
}
.cm-pic-note-time {
  font-size: 12px;
  color: var(--ship-text-muted, #94a3b8);
}
.cm-pic-note-text {
  font-size: 14px;
  line-height: 1.45;
  color: var(--ship-text, #e2e8f0);
  white-space: pre-wrap;
  word-break: break-word;
  max-height: 30vh;
  overflow-y: auto;
}
.cm-pic-note-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
}
.cm-pic-nav {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.cm-pic-nav-count {
  font-size: 12px;
  color: var(--ship-text-muted, #cbd5e1);
  font-variant-numeric: tabular-nums;
}
.cm-pic-jump {
  margin-left: auto;
  min-height: 34px;
  padding: 4px 10px;
  border-radius: 8px;
  border: 1px solid rgba(94, 234, 212, 0.45);
  background: rgba(20, 184, 166, 0.14);
  color: var(--ship-teal-light, #5eead4);
  font: inherit;
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}
.cm-pic-confirm-backdrop {
  position: fixed;
  inset: 0;
  z-index: 20;
  background: rgba(2, 6, 14, 0.68);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
}
.cm-pic-confirm {
  width: min(320px, 100%);
  background: rgba(13, 22, 38, 0.99);
  border: 1px solid rgba(212, 168, 83, 0.6);
  border-radius: 14px;
  padding: 16px;
  box-shadow: 0 18px 44px rgba(0, 0, 0, 0.72);
}
.cm-pic-confirm-title {
  margin: 0 0 6px;
  font-size: 15px;
  font-weight: 700;
  color: var(--ship-text, #f8fafc);
}
.cm-pic-confirm-sub {
  margin: 0 0 14px;
  font-size: 13px;
  color: var(--ship-text-muted, #cbd5e1);
}
@media (min-width: 768px) {
  .cm-pic-bar-top {
    display: contents;
  }
  .cm-pic-title-wrap {
    order: 1;
  }
  .cm-pic-tools {
    order: 2;
  }
  .cm-pic-head-acts {
    order: 3;
  }
}
@media (max-width: 767px) {
  .cm-pic-bar {
    padding: 6px 8px;
    gap: 4px;
  }
  .cm-pic-bar-top {
    flex: 1 0 100%;
  }
  .cm-pic-tools {
    width: 100%;
    flex-wrap: nowrap;
    justify-content: space-between;
    gap: 4px;
  }
  .cm-pic-zoom-group,
  .cm-pic-note-tools {
    gap: 4px;
  }
  .cm-pic-zoom-readout {
    min-width: 32px;
    font-size: 11px;
  }
  .cm-pic-quiet {
    min-height: 44px;
    padding: 4px 7px;
    font-size: 12px;
  }
  .cm-pic-zoom-btn,
  .cm-pic-close,
  .cm-pic-nav-btn {
    min-width: 44px;
    min-height: 44px;
  }
  .cm-pic-jump,
  .cm-pic-submit {
    min-height: 44px;
    padding: 6px 14px;
  }
  .cm-pic-mini-close {
    width: 44px;
    height: 44px;
  }
  .cm-pic-pin {
    width: 32px;
    height: 32px;
    font-size: 14px;
  }
  .cm-pic-pin::before {
    content: '';
    position: absolute;
    inset: -6px;
  }
}
</style>
