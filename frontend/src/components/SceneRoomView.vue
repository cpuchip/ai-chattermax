<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { state, actions } from '../store'
import { api, type ApiError, type ChairSeat, type OpenBoard, type OpenItem, type Room, type SceneDefinition, type SceneLayer, type SceneLayerStatus, type ScenePlace, type SceneTableSummary, type TaskView } from '../api'
import { SceneCameraController, type SceneCameraState } from '../lib/sceneCamera'
import {
  defaultPortraitGrayRoomScene,
  defaultRoomScene,
  isDefaultGrayRoomScene,
  normalizeGrayRoomScene,
  resolveRenderedLayers,
  resolveVisibleFigures,
} from '../lib/sceneDefaults'
import QuestionCard from './QuestionCard.vue'
import SceneTableModal from './SceneTableModal.vue'
import TaskCard from './TaskCard.vue'

const props = defineProps<{
  room: Room
}>()

const emit = defineEmits<{
  (e: 'switch-chat'): void
}>()

const stageWrapRef = ref<HTMLElement | null>(null)
const camState = ref<SceneCameraState>({ x: 0, y: 0, scale: 1 })
let camCtrl: SceneCameraController | null = null
let stageRO: ResizeObserver | null = null

const brokenLayers = reactive<Record<string, boolean>>({})
const selectedPlace = ref<string>('')
const openTable = ref<{ id: string; label: string } | null>(null)
const placeStatusMsg = ref<string>('')
const STOP_FAILED_MSG = 'The agents are NOT stopped. Try again.'
const STOP_TOO_FAILED_MSG = 'Could not add your stop. Try again.'
const actionBusy = ref(false)
const workBusy = ref(false)
const workErr = ref('')
const chairErr = ref('')

// Phone essentials-first mode (<= 820px): opens to the plain essentials list
// first; the room picture opens on demand via "Show room" and closes via "Back to list".
const isPhoneLayout = ref(false)
const phoneShowRoom = ref(false)
let phoneMql: MediaQueryList | null = null

function updatePhoneLayout() {
  if (typeof window === 'undefined') {
    isPhoneLayout.value = false
    return
  }
  const narrow = typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 820px)').matches
    : window.innerWidth <= 820
  isPhoneLayout.value = narrow
}

const showViewport = computed(() => !isPhoneLayout.value || phoneShowRoom.value)
const showList = computed(() => !isPhoneLayout.value || !phoneShowRoom.value)

function togglePhoneRoom() {
  phoneShowRoom.value = !phoneShowRoom.value
  if (phoneShowRoom.value) {
    void nextTick(() => initCamera())
  }
}

function layerBoxStyle(layer: SceneLayer): Record<string, string | number> {
  const style: Record<string, string | number> = { zIndex: Math.round(layer.z) }
  if (
    typeof layer.x === 'number' &&
    typeof layer.y === 'number' &&
    typeof layer.w === 'number' &&
    typeof layer.h === 'number'
  ) {
    style.left = `${layer.x}px`
    style.top = `${layer.y}px`
    style.width = `${layer.w}px`
    style.height = `${layer.h}px`
    style.right = 'auto'
    style.bottom = 'auto'
  }
  return style
}

// Owner/admin scene editor modal state
const editorOpen = ref(false)
const editorJson = ref('')
const editorErr = ref('')
const editorBusy = ref(false)
const removeConfirmOpen = ref(false)

const sceneData = computed(() => state.roomScenes[props.room.id])
const stageViewport = ref<{ width: number; height: number }>({ width: 640, height: 360 })

const isGrayDefaultLayout = computed(() => {
  const saved = sceneData.value?.scene
  if (!saved) return true
  return isDefaultGrayRoomScene(saved)
})

const isPortraitGrayLayout = computed(() =>
  Boolean(
    isGrayDefaultLayout.value &&
    isPhoneLayout.value &&
    stageViewport.value.width <= stageViewport.value.height * 1.15,
  ),
)

const isCompactLandscapeGray = computed(() =>
  Boolean(isGrayDefaultLayout.value && !isPortraitGrayLayout.value && camState.value.scale < 0.3),
)

const activeAgentCount = computed(() =>
  props.room.peopleOnly ? 0 : here.value.filter((p) => p.kind === 'persona' && !p.paused).length,
)

const sceneDef = computed<SceneDefinition>(() => {
  const saved = sceneData.value?.scene
  if (!saved) {
    return isPortraitGrayLayout.value ? defaultPortraitGrayRoomScene(undefined, activeAgentCount.value) : defaultRoomScene()
  }
  if (!isGrayDefaultLayout.value) return saved
  const base = normalizeGrayRoomScene(saved)
  return isPortraitGrayLayout.value ? defaultPortraitGrayRoomScene(base, activeAgentCount.value) : base
})
const layerStatuses = computed<SceneLayerStatus[]>(() => sceneData.value?.layerStatuses ?? [])
const sceneTablesList = computed<SceneTableSummary[]>(() => sceneData.value?.tables ?? [])
const tableSummaryById = computed(() => {
  const m = new Map<string, SceneTableSummary>()
  for (const t of sceneTablesList.value) m.set(t.id, t)
  return m
})
const chairs = computed<ChairSeat[]>(() => sceneData.value?.chairs ?? [])
const here = computed(() => sceneData.value?.here ?? [])
const canEdit = computed(() => Boolean(sceneData.value?.canEdit))
const chairNotice = computed(() => chairErr.value || state.sceneChairNotice[props.room.id] || '')

const chairByName = computed(() => {
  const map = new Map<string, ChairSeat>()
  for (const c of chairs.value) map.set(c.chair, c)
  return map
})

const myChair = computed(() => {
  const meId = state.me?.id
  if (!meId) return null
  return chairs.value.find((c) => c.userId === meId) ?? null
})

// Private per-viewer chair board (only this person's waiting items,
// plus live room situation for the 10-second check). Uses the same cards/tasks
// pieces as WaitsForMeView with zero secondary list.
const expandedTaskId = ref('')
const foldedCardIds = reactive<Record<string, boolean>>({})
const loadedTasks = reactive<Record<string, TaskView>>({})
const taskErrors = reactive<Record<string, string>>({})
const taskLoading = reactive<Record<string, boolean>>({})

const chairBoard = computed<OpenBoard | null>(() => {
  const direct = state.sceneChairBoards[props.room.id]
  if (direct) return direct
  const ob = state.openBoard
  if (!ob) return null
  const rid = props.room.id
  const waitsForYou = ob.waitsForYou.filter((it) => it.roomId === rid)
  const stuck = ob.stuck.filter((it) => it.roomId === rid)
  const working = ob.working.filter((it) => it.roomId === rid)
  const finishedWeek = ob.finishedWeek.filter((it) => it.roomId === rid)
  return {
    serverId: props.room.serverId,
    waitingCount: waitsForYou.filter((it) => it.countsOnBadge !== false).length,
    waitsForYou,
    stuck,
    working,
    finishedWeek,
    generatedAt: ob.generatedAt,
  }
})

const waitsForYou = computed<OpenItem[]>(() => chairBoard.value?.waitsForYou ?? [])
const stuckItems = computed<OpenItem[]>(() => chairBoard.value?.stuck ?? [])
const workingItems = computed<OpenItem[]>(() => chairBoard.value?.working ?? [])
const myChairWaitingCount = computed(() => waitsForYou.value.filter((it) => !it.pendingUndo).length)
const firstWaitingCardId = computed(() => waitsForYou.value.find((it) => it.kind === 'card' && it.card && !foldedCardIds[it.id])?.id ?? '')

const phoneSummaryParts = computed(() => {
  const parts: Array<{ key: string; targetId: string; label: string; kind: 'wait' | 'stuck' | 'working' }> = []
  if (myChairWaitingCount.value > 0) {
    parts.push({
      key: 'wait',
      targetId: 'scene-sec-waits',
      label: myChairWaitingCount.value === 1 ? '1 waits for you' : `${myChairWaitingCount.value} wait for you`,
      kind: 'wait',
    })
  }
  if (stuckItems.value.length > 0) {
    parts.push({
      key: 'stuck',
      targetId: 'scene-sit-stuck',
      label: `${stuckItems.value.length} stuck`,
      kind: 'stuck',
    })
  }
  if (workingItems.value.length > 0) {
    parts.push({
      key: 'working',
      targetId: 'scene-sit-working',
      label: `${workingItems.value.length} being worked on`,
      kind: 'working',
    })
  }
  return parts
})

function jumpToListSection(targetId: string) {
  if (typeof document === 'undefined') return
  const el = document.getElementById(targetId)
  if (el && typeof el.scrollIntoView === 'function') {
    el.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
}

function displayTask(item: OpenItem): TaskView | undefined {
  return state.tasks[props.room.id]?.find((t) => t.id === item.id) ?? loadedTasks[item.id]
}

async function toggleTask(item: OpenItem) {
  if (item.kind !== 'task') return
  if (expandedTaskId.value === item.id) {
    expandedTaskId.value = ''
    return
  }
  expandedTaskId.value = item.id
  void nextTick(() => {
    const panel = document.querySelector<HTMLElement>(`[data-inline-task="${item.id}"]`)
    if (panel && typeof panel.scrollIntoView === 'function') {
      panel.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
    }
  })
  taskLoading[item.id] = true
  taskErrors[item.id] = ''
  try {
    loadedTasks[item.id] = await api.getTask(item.id)
    void nextTick(() => {
      const panel = document.querySelector<HTMLElement>(`[data-inline-task="${item.id}"]`)
      if (panel && typeof panel.scrollIntoView === 'function') {
        panel.scrollIntoView({ behavior: 'smooth', block: 'nearest' })
      }
    })
  } catch (e) {
    taskErrors[item.id] = (e as Error).message || 'Could not load task.'
  } finally {
    taskLoading[item.id] = false
  }
}

function onChairUpdated() {
  void actions.loadRoomSceneChair(props.room.id)
  void actions.loadMeOpen()
}

function onTaskJumpSource(item: OpenItem, messageId: string) {
  void actions.openOpenItem({ ...item, sourceMessageId: messageId })
}

// Bottom single-line channel tail + inline composer (uses the same actions.send path).
const chatDraft = ref(state.drafts[props.room.id] ?? '')
const replyTarget = computed(() =>
  state.replyTarget && state.replyTarget.channel === props.room.id ? state.replyTarget : null,
)
const unsentMessages = computed(() =>
  (state.messages[props.room.id] ?? []).filter((m) => Boolean(m && !m.deletedAt && state.unsentIds[m.id])),
)
watch(
  () => props.room.id,
  (id) => {
    chatDraft.value = state.drafts[id] ?? ''
    expandedTaskId.value = ''
  },
)
watch(
  () => [state.composerSyncSeq, state.drafts[props.room.id] ?? ''] as const,
  ([, draft]) => {
    if (chatDraft.value !== draft) chatDraft.value = draft
  },
)
watch(chatDraft, (val) => {
  const id = props.room.id
  if ((state.drafts[id] ?? '') === val) return
  if (val) state.drafts[id] = val
  else delete state.drafts[id]
})

const lastChannelMessage = computed(() => {
  const list = state.messages[props.room.id] ?? []
  for (let i = list.length - 1; i >= 0; i -= 1) {
    const m = list[i]
    if (m && !m.deletedAt && !state.unsentIds[m.id]) return m
  }
  return null
})

const lastMessageSnippet = computed(() => {
  const m = lastChannelMessage.value
  if (!m) return ''
  const raw = (m.humanBody || m.body || '').replace(/\s+/g, ' ').trim()
  if (raw) return raw
  if (m.attachments?.length) return m.attachments.length === 1 ? `[${m.attachments[0].name || 'attachment'}]` : `[${m.attachments.length} attachments]`
  return '(empty message)'
})

function ageShort(iso?: string): string {
  if (!iso) return ''
  const ms = Math.max(0, Date.now() - Date.parse(iso))
  if (!Number.isFinite(ms)) return ''
  const mins = Math.floor(ms / 60000)
  if (mins < 1) return 'now'
  if (mins < 60) return `${mins}m`
  const hrs = Math.floor(mins / 60)
  if (hrs < 48) return `${hrs}h`
  return `${Math.floor(hrs / 24)}d`
}

function submitRoomChat() {
  const txt = chatDraft.value.trim()
  if (!txt || !state.me || !state.connected) return
  if (state.currentRoomId !== props.room.id) state.currentRoomId = props.room.id
  if (state.currentDMId) state.currentDMId = ''
  actions.send(txt)
  chatDraft.value = ''
  delete state.drafts[props.room.id]
}

// Own-stops state matching RoomView rules exactly.
const roomStops = computed(() => props.room.stops ?? [])
const isWorkingStopped = computed(() => Boolean(props.room.workingPaused))
const myStop = computed(() => {
  const meId = state.me?.id
  if (!meId) return null
  return roomStops.value.find((s) => s.userId === meId) ?? null
})
const isRoomAdmin = computed(() => {
  if (canEdit.value) return true
  const meId = state.me?.id
  if (!meId) return false
  const sv = actions.currentServer()
  if (sv && sv.ownerUserId === meId) return true
  const reg = state.registry.find((m) => m.userId === meId)
  return reg?.role === 'owner' || reg?.role === 'admin'
})
const canLiftOrphanStop = computed(() =>
  Boolean(isWorkingStopped.value && !myStop.value && roomStops.value.length === 0 && props.room.workingPausedOrphan && isRoomAdmin.value),
)
const canResumeAgents = computed(() => Boolean(myStop.value || canLiftOrphanStop.value))
const canPressStop = computed(() => Boolean(state.me && !myStop.value && !canLiftOrphanStop.value))
const stopActionLabel = computed(() => {
  if (myStop.value || canLiftOrphanStop.value) return 'Stopped'
  if (isWorkingStopped.value) return 'Stop too'
  return 'Stop agents'
})
const resumeActionLabel = computed(() => {
  if (myStop.value && (roomStops.value.length > 1 || props.room.workingPausedOrphan)) return 'Lift my stop'
  return 'Resume agents'
})
const stopBannerText = computed(() => {
  if (!isWorkingStopped.value) return ''
  if (roomStops.value.length === 1) return `Agents stopped by ${roomStops.value[0].name}`
  if (roomStops.value.length > 1) return `Agents stopped by ${roomStops.value.map((s) => s.name).join(', ')}`
  return 'Agents stopped'
})

// Stop only ever stops: repeated taps on Stop can never resume agents.
async function stopAgents() {
  if (!state.me || workBusy.value || !canPressStop.value) return
  workBusy.value = true
  workErr.value = ''
  try {
    await actions.updateRoomWork(props.room.id, { workingPaused: true })
    workErr.value = ''
    chairErr.value = ''
  } catch {
    workErr.value = isWorkingStopped.value ? STOP_TOO_FAILED_MSG : STOP_FAILED_MSG
  } finally {
    workBusy.value = false
  }
}

async function resumeAgents() {
  if (!state.me || workBusy.value || !canResumeAgents.value) return
  workBusy.value = true
  workErr.value = ''
  try {
    await actions.updateRoomWork(props.room.id, { workingPaused: false })
    workErr.value = ''
    chairErr.value = ''
  } catch (err) {
    workErr.value = (err as Error).message || 'Could not resume agents'
  } finally {
    workBusy.value = false
  }
}

watch(myStop, (s) => {
  if (s && (workErr.value === STOP_FAILED_MSG || workErr.value === STOP_TOO_FAILED_MSG)) {
    workErr.value = ''
  }
})

watch(
  () => state.connected,
  (isConnected) => {
    if (!isConnected) return
    workErr.value = ''
    chairErr.value = ''
    editorErr.value = ''
  },
)

const layerStatusByName = computed(() => {
  const m = new Map<string, SceneLayerStatus>()
  for (const s of layerStatuses.value) m.set(s.name.toLowerCase(), s)
  return m
})

const brokenSet = computed(() => {
  const s = new Set<string>()
  for (const [k, v] of Object.entries(brokenLayers)) {
    if (v) s.add(k)
  }
  return s
})

const visibleFigures = computed(() => {
  if (props.room.peopleOnly) return []
  return resolveVisibleFigures(
    sceneDef.value.places,
    here.value.filter((p) => !p.paused),
    layerStatusByName.value,
    brokenSet.value,
    sceneDef.value.width,
    sceneDef.value.height,
  )
})

const connectedFigureLayers = computed(() => {
  const s = new Set<string>()
  for (const fig of visibleFigures.value) {
    if (fig.layerName) s.add(fig.layerName.toLowerCase())
  }
  return s
})

const renderedLayers = computed(() => {
  const base = resolveRenderedLayers(sceneDef.value, layerStatuses.value, brokenSet.value, connectedFigureLayers.value)
  let fullMissingIdx = 0
  return base.map((item) => {
    const hasBox =
      typeof item.layer.x === 'number' &&
      typeof item.layer.y === 'number' &&
      typeof item.layer.w === 'number' &&
      typeof item.layer.h === 'number'
    const missingSlot = !item.showImage && !hasBox ? fullMissingIdx++ : 0
    return { ...item, missingSlot }
  })
})

const nonFigurePlaces = computed(() =>
  [...sceneDef.value.places]
    .filter((p) => p.kind !== 'figure')
    .sort((a, b) => a.z - b.z),
)

const chairPlaces = computed(() =>
  sceneDef.value.places
    .filter((p) => p.kind === 'chair')
    .sort((a, b) => a.name.localeCompare(b.name)),
)

const tableAndLandmarkPlaces = computed(() =>
  sceneDef.value.places.filter((p) => p.kind !== 'chair' && p.kind !== 'figure'),
)

function tableSubtitle(p: ScenePlace): string {
  if (p.open === false) return 'Not in use yet'
  const parts: string[] = []
  if (p.name === 'table-building') {
    if (stuckItems.value.length > 0) parts.push(`${stuckItems.value.length} stuck`)
    if (workingItems.value.length > 0) parts.push(`${workingItems.value.length} working`)
  }
  const s = tableSummaryById.value.get(p.name)
  if (s) {
    if (s.itemCount > 0) parts.push(`${s.itemCount} ${s.itemCount === 1 ? 'item' : 'items'}`)
    if (s.noteCount > 0) parts.push(`${s.noteCount} ${s.noteCount === 1 ? 'note' : 'notes'}`)
    if (s.faintCount > 0) parts.push(`${s.faintCount} faint`)
  }
  return parts.length > 0 ? parts.join(' · ') : 'Open'
}

const connectedPeople = computed(() => here.value.filter((p) => p.kind === 'human'))
const connectedAgents = computed(() =>
  props.room.peopleOnly ? [] : here.value.filter((p) => p.kind === 'persona' && !p.paused),
)

function onLayerImgError(name: string) {
  brokenLayers[name] = true
}

watch(
  () => [props.room.id, sceneData.value?.updatedAt, layerStatuses.value.map((l) => `${l.name}:${l.url ?? ''}`).join('|')],
  () => {
    for (const k of Object.keys(brokenLayers)) delete brokenLayers[k]
  },
)

function stageSize() {
  const el = stageWrapRef.value
  if (!el) return { width: 640, height: 360 }
  const rect = el.getBoundingClientRect()
  const rawW = rect.width || el.clientWidth || 640
  const rawH = rect.height || el.clientHeight || 360
  return {
    width: Math.max(240, rawW),
    height: Math.max(40, rawH),
  }
}

let userAdjustedCamera = false
let keyboardFreezeActive = false
let pendingSceneResize = false

function isTextFieldFocused(): boolean {
  if (typeof document === 'undefined') return false
  const el = document.activeElement as HTMLElement | null
  if (!el) return false
  const tag = el.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || Boolean(el.isContentEditable)
}

function isPhoneKeyboardShrink(nextSz: { width: number; height: number }): boolean {
  return Boolean(
    isPhoneLayout.value &&
    isTextFieldFocused() &&
    Math.abs(nextSz.width - stageViewport.value.width) <= 2 &&
    nextSz.height < stageViewport.value.height,
  )
}

function applyViewportResize(sz: { width: number; height: number }) {
  keyboardFreezeActive = false
  stageViewport.value = sz
  const refit = isGrayDefaultLayout.value ? !userAdjustedCamera : !isPhoneLayout.value
  if (pendingSceneResize) {
    pendingSceneResize = false
    camCtrl?.setSceneSize(sceneDef.value.width, sceneDef.value.height)
  }
  camCtrl?.setViewportSize(sz, refit)
}

let focusOutTimer: ReturnType<typeof setTimeout> | null = null

function clearFocusOutTimer() {
  if (focusOutTimer !== null) {
    clearTimeout(focusOutTimer)
    focusOutTimer = null
  }
}

function onWindowFocusOut() {
  clearFocusOutTimer()
  focusOutTimer = setTimeout(() => {
    focusOutTimer = null
    if (isTextFieldFocused() || !stageWrapRef.value) return
    applyViewportResize(stageSize())
  }, 80)
}

function attachStageObserver() {
  stageRO?.disconnect()
  stageRO = null
  if (typeof ResizeObserver !== 'undefined' && stageWrapRef.value) {
    stageRO = new ResizeObserver(() => {
      const sz = stageSize()
      if (isPhoneKeyboardShrink(sz)) {
        keyboardFreezeActive = true
        return
      }
      applyViewportResize(sz)
    })
    stageRO.observe(stageWrapRef.value)
  }
}

function initCamera() {
  camCtrl?.destroy()
  camCtrl = null
  if (!stageWrapRef.value) return
  userAdjustedCamera = false
  keyboardFreezeActive = false
  pendingSceneResize = false
  const sz = stageSize()
  stageViewport.value = sz
  const w = sceneDef.value.width
  const h = sceneDef.value.height
  camCtrl = new SceneCameraController(
    w,
    h,
    sz,
    (next) => {
      camState.value = next
    },
    isGrayDefaultLayout.value && isPhoneLayout.value ? { paddingPx: 6 } : {},
  )
  // On narrow phones, painted and custom rooms keep the centered focus framing
  // while the default gray room opens fitted to the full room.
  if (isPhoneLayout.value && !isGrayDefaultLayout.value) {
    camCtrl.focusRect({ x: w * 0.38, y: h * 0.34, w: w * 0.24, h: h * 0.32 })
  }
  attachStageObserver()
}

onMounted(() => {
  updatePhoneLayout()
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    phoneMql = window.matchMedia('(max-width: 820px)')
    phoneMql.addEventListener?.('change', updatePhoneLayout)
  }
  if (typeof window !== 'undefined') {
    window.addEventListener('pointerup', onStagePointerUp)
    window.addEventListener('pointercancel', onStagePointerUp)
    window.addEventListener('focusout', onWindowFocusOut)
  }
  if (showViewport.value) {
    initCamera()
  }
  void actions.loadRoomScene(props.room.id)
})

onUnmounted(() => {
  clearDragResetTimer()
  clearFocusOutTimer()
  activePointers.clear()
  lastPinchDist = 0
  dragMoved = false
  if (typeof window !== 'undefined') {
    window.removeEventListener('pointerup', onStagePointerUp)
    window.removeEventListener('pointercancel', onStagePointerUp)
    window.removeEventListener('focusout', onWindowFocusOut)
  }
  phoneMql?.removeEventListener?.('change', updatePhoneLayout)
  phoneMql = null
  stageRO?.disconnect()
  stageRO = null
  camCtrl?.destroy()
  camCtrl = null
})

watch(showViewport, (vis) => {
  if (vis) {
    void nextTick(() => initCamera())
  } else {
    clearDragResetTimer()
    activePointers.clear()
    lastPinchDist = 0
    dragMoved = false
    stageRO?.disconnect()
    stageRO = null
    camCtrl?.destroy()
    camCtrl = null
  }
})

watch(
  () => [props.room.id, sceneDef.value.width, sceneDef.value.height] as const,
  ([, w, h], [prevId]) => {
    if (prevId && prevId !== props.room.id) {
      clearDragResetTimer()
      activePointers.clear()
      lastPinchDist = 0
      dragMoved = false
      userAdjustedCamera = false
      keyboardFreezeActive = false
      pendingSceneResize = false
      selectedPlace.value = ''
      openTable.value = null
      placeStatusMsg.value = ''
      chairErr.value = ''
      workErr.value = ''
      removeConfirmOpen.value = false
      void actions.loadRoomScene(props.room.id)
    }
    if (keyboardFreezeActive && isPhoneLayout.value && isTextFieldFocused()) {
      pendingSceneResize = true
    } else {
      pendingSceneResize = false
      camCtrl?.setSceneSize(w, h)
    }
  },
)

// Pointer pan & 2-finger pinch zoom (routed through sceneCamera.ts).
type StagePointer = {
  x: number
  y: number
  startX: number
  startY: number
  onButton: boolean
  dragging: boolean
  pointerType: string
}
const activePointers = new Map<number, StagePointer>()
let lastPinchDist = 0
let dragMoved = false
let dragResetTimer: ReturnType<typeof setTimeout> | null = null

function clearDragResetTimer() {
  if (dragResetTimer !== null) {
    clearTimeout(dragResetTimer)
    dragResetTimer = null
  }
}

function onStagePointerDown(e: PointerEvent) {
  if (e.pointerType === 'mouse' && typeof e.button === 'number' && e.button !== 0) return
  const target = e.target as HTMLElement | null
  if (target?.closest('.cm-scene-picture-stop, .cm-scene-zoom-pill, .cm-scene-viewport-status')) return
  clearDragResetTimer()
  if (activePointers.size === 0) dragMoved = false
  const pid = e.pointerId ?? 0
  const onButton = Boolean(target?.closest('button'))
  activePointers.set(pid, {
    x: e.clientX,
    y: e.clientY,
    startX: e.clientX,
    startY: e.clientY,
    onButton,
    dragging: !onButton,
    pointerType: e.pointerType || '',
  })
  if (activePointers.size >= 2) {
    dragMoved = true
    for (const p of activePointers.values()) p.dragging = true
  }
  const ptrs = [...activePointers.values()]
  if (ptrs.length === 2) {
    lastPinchDist = Math.hypot(ptrs[1].x - ptrs[0].x, ptrs[1].y - ptrs[0].y)
  }
  if (!onButton) {
    try {
      (e.currentTarget as HTMLElement)?.setPointerCapture?.(e.pointerId)
    } catch { /* ignore */ }
  }
}

function onStagePointerMove(e: PointerEvent) {
  const pid = e.pointerId ?? 0
  const prev = activePointers.get(pid)
  if (!prev) return
  const next: StagePointer = {
    x: e.clientX,
    y: e.clientY,
    startX: prev.startX,
    startY: prev.startY,
    onButton: prev.onButton,
    dragging: prev.dragging,
    pointerType: e.pointerType || prev.pointerType,
  }
  const dx = next.x - prev.x
  const dy = next.y - prev.y
  const totalDist = Math.hypot(next.x - prev.startX, next.y - prev.startY)
  const buttonThreshold = next.pointerType === 'touch' ? 15 : 6
  const crossedThreshold = !prev.dragging && totalDist > buttonThreshold
  if (prev.onButton ? totalDist > buttonThreshold : (totalDist > 4 || Math.abs(dx) > 2 || Math.abs(dy) > 2)) {
    dragMoved = true
  }
  if (crossedThreshold) {
    next.dragging = true
    try {
      stageWrapRef.value?.setPointerCapture?.(e.pointerId)
    } catch { /* ignore */ }
  }
  activePointers.set(pid, next)
  if (!next.dragging || !camCtrl) return
  const ptrs = [...activePointers.values()]
  if (ptrs.length === 1) {
    userAdjustedCamera = true
    if (crossedThreshold) {
      camCtrl.panBy(next.x - prev.startX, next.y - prev.startY)
    } else {
      camCtrl.panBy(dx, dy)
    }
    return
  }
  if (ptrs.length === 2 && stageWrapRef.value) {
    const dist = Math.hypot(ptrs[1].x - ptrs[0].x, ptrs[1].y - ptrs[0].y)
    if (lastPinchDist > 4 && dist > 4) {
      userAdjustedCamera = true
      const rect = stageWrapRef.value.getBoundingClientRect()
      const midX = (ptrs[0].x + ptrs[1].x) / 2 - rect.left
      const midY = (ptrs[0].y + ptrs[1].y) / 2 - rect.top
      camCtrl.zoomAt(dist / lastPinchDist, midX, midY, false)
    }
    lastPinchDist = dist
  }
}

function onStagePointerUp(e: PointerEvent) {
  const pid = e.pointerId ?? 0
  if (!activePointers.has(pid)) return
  activePointers.delete(pid)
  if (activePointers.size < 2) lastPinchDist = 0
  if (activePointers.size === 0 && dragMoved) {
    clearDragResetTimer()
    dragResetTimer = setTimeout(() => {
      dragResetTimer = null
      if (activePointers.size === 0) dragMoved = false
    }, 50)
  }
}

function onStageWheel(e: WheelEvent) {
  if (!camCtrl || !stageWrapRef.value) return
  e.preventDefault()
  userAdjustedCamera = true
  const rect = stageWrapRef.value.getBoundingClientRect()
  const factor = e.deltaY < 0 ? 1.15 : 1 / 1.15
  camCtrl.zoomAt(factor, e.clientX - rect.left, e.clientY - rect.top, false)
}

function zoomIn() {
  userAdjustedCamera = true
  camCtrl?.zoomStep(1)
}

function zoomOut() {
  userAdjustedCamera = true
  camCtrl?.zoomStep(-1)
}

function resetView() {
  selectedPlace.value = ''
  userAdjustedCamera = false
  camCtrl?.reset(true)
}

function focusPlace(p: ScenePlace) {
  selectedPlace.value = p.name
  userAdjustedCamera = true
  camCtrl?.focusRect({ x: p.x, y: p.y, w: p.w, h: p.h })
  if (p.kind === 'table' && p.open === false) {
    openTable.value = null
    placeStatusMsg.value = `${p.label || p.name}: not in use yet.`
  } else if (p.kind === 'table') {
    placeStatusMsg.value = `${p.label || p.name}: open table.`
    openTable.value = { id: p.name, label: p.label || p.name }
  } else if (p.kind === 'window') {
    placeStatusMsg.value = `${p.label || p.name}: stars of finished tasks will appear here.`
  } else if (p.kind === 'door') {
    placeStatusMsg.value = `${p.label || p.name}: room entrance.`
  } else {
    placeStatusMsg.value = `${p.label || p.name} focused.`
  }
}

function closeTableModal() {
  openTable.value = null
}

function onStagePlaceTap(p: ScenePlace) {
  if (dragMoved) return
  focusPlace(p)
}

async function onStageChairTap(p: ScenePlace) {
  if (dragMoved) return
  await activateChair(p)
}

async function activateChair(p: ScenePlace) {
  if (actionBusy.value) return
  chairErr.value = ''
  const seat = chairByName.value.get(p.name)
  const meId = state.me?.id
  if (seat && meId && seat.userId === meId) {
    await standUp()
    return
  }
  if (seat && meId && seat.userId !== meId) {
    chairErr.value = `${p.label || p.name} is already taken by ${seat.name}.`
    selectedPlace.value = p.name
    return
  }
  actionBusy.value = true
  try {
    await actions.sitInChair(props.room.id, p.name)
    chairErr.value = ''
    if (workErr.value && workErr.value !== STOP_FAILED_MSG && workErr.value !== STOP_TOO_FAILED_MSG) workErr.value = ''
    selectedPlace.value = p.name
    placeStatusMsg.value = `Sitting in ${p.label || p.name}.`
  } catch (err) {
    const apiErr = err as ApiError
    chairErr.value = apiErr.message || 'Could not sit in that chair'
  } finally {
    actionBusy.value = false
  }
}

async function standUp() {
  if (actionBusy.value) return
  chairErr.value = ''
  actionBusy.value = true
  try {
    await actions.standUpFromChair(props.room.id)
    chairErr.value = ''
    if (workErr.value && workErr.value !== STOP_FAILED_MSG && workErr.value !== STOP_TOO_FAILED_MSG) workErr.value = ''
    placeStatusMsg.value = 'You stood up.'
  } catch (err) {
    chairErr.value = (err as Error).message || 'Could not stand up'
  } finally {
    actionBusy.value = false
  }
}

function chairLabel(chairName?: string): string {
  if (!chairName) return ''
  return sceneDef.value.places.find((p) => p.name === chairName)?.label || chairName
}

function chairButtonText(p: ScenePlace): string {
  const seat = chairByName.value.get(p.name)
  const label = p.label || p.name
  if (!seat) return `Sit in ${label}`
  if (state.me && seat.userId === state.me.id) {
    if (seat.state === 'reconnecting') return `${label}: You (reconnecting)`
    return `Stand up from ${label}`
  }
  if (seat.state === 'reconnecting') return `${label}: ${seat.name} (reconnecting)`
  if (seat.away) return `${label}: ${seat.name} (away)`
  return `${label}: ${seat.name}`
}

const removeSummary = computed(() => {
  const placesCount = sceneDef.value.places.length
  const layersCount = sceneDef.value.layers.length
  const paintedCount = sceneDef.value.layers.filter((l) => Boolean(l.file && l.file.trim())).length
  const seatedCount = chairs.value.length
  const totalNotes = sceneData.value?.tableTotals?.totalNotes ?? sceneTablesList.value.reduce((acc, t) => acc + t.noteCount, 0)
  const totalItems = sceneData.value?.tableTotals?.totalItems ?? sceneTablesList.value.reduce((acc, t) => acc + t.itemCount, 0)
  const placeWord = placesCount === 1 ? 'place' : 'places'
  const layerWord = layersCount === 1 ? 'layer' : 'layers'
  const noteWord = totalNotes === 1 ? 'note' : 'notes'
  const thingWord = totalItems === 1 ? 'thing' : 'things'
  return {
    placesText: `${placesCount} ${placeWord} (chairs, tables, and landmarks) in this layout will be deleted.`,
    layersText: `${layersCount} ${layerWord} (${paintedCount} painted) will be removed.`,
    tablesText: totalNotes > 0 || totalItems > 0
      ? `This also deletes ${totalNotes} ${noteWord} and ${totalItems} ${thingWord} on the tables, with their history.`
      : '',
    chairsText: seatedCount > 0
      ? `All chairs in this room will be cleared right away (${seatedCount} seated right now).`
      : 'All chairs in this room will be cleared.',
  }
})

function openEditor() {
  editorErr.value = ''
  removeConfirmOpen.value = false
  editorJson.value = JSON.stringify(sceneData.value?.scene ?? defaultRoomScene(), null, 2)
  editorOpen.value = true
  void actions.loadRoomScene(props.room.id)
}

function closeEditor() {
  removeConfirmOpen.value = false
  editorOpen.value = false
}

function requestRemoveScene() {
  if (editorBusy.value) return
  editorErr.value = ''
  removeConfirmOpen.value = true
}

function cancelRemoveScene() {
  if (editorBusy.value) return
  removeConfirmOpen.value = false
}

function loadDefaultInEditor() {
  editorErr.value = ''
  editorJson.value = JSON.stringify(defaultRoomScene(), null, 2)
}

async function saveEditor() {
  if (editorBusy.value) return
  editorErr.value = ''
  let parsed: SceneDefinition
  try {
    parsed = JSON.parse(editorJson.value) as SceneDefinition
  } catch {
    editorErr.value = 'Scene must be valid JSON.'
    return
  }
  editorBusy.value = true
  try {
    await actions.saveRoomScene(props.room.id, parsed)
    editorErr.value = ''
    chairErr.value = ''
    editorOpen.value = false
    placeStatusMsg.value = 'Room scene saved.'
  } catch (err) {
    editorErr.value = (err as Error).message || 'Could not save scene.'
  } finally {
    editorBusy.value = false
  }
}

async function confirmRemoveScene() {
  if (editorBusy.value) return
  editorBusy.value = true
  editorErr.value = ''
  try {
    await actions.deleteRoomScene(props.room.id)
    removeConfirmOpen.value = false
    editorOpen.value = false
  } catch (err) {
    editorErr.value = (err as Error).message || 'Could not remove scene.'
  } finally {
    editorBusy.value = false
  }
}

const stageTransform = computed(() =>
  `translate3d(${camState.value.x.toFixed(1)}px, ${camState.value.y.toFixed(1)}px, 0) scale(${camState.value.scale.toFixed(4)})`,
)
</script>

<template>
  <section class="cm-scene-shell" :class="{ 'is-phone-room-view': isPhoneLayout && !showList }" aria-label="Channel room view">
    <header class="cm-scene-bar" :class="{ 'is-phone': isPhoneLayout }">
      <template v-if="isPhoneLayout">
        <div class="cm-scene-bar-phone">
          <button
            type="button"
            class="cm-scene-btn"
            data-testid="scene-phone-toggle"
            @click="togglePhoneRoom"
          >{{ phoneShowRoom ? 'Back to list' : 'Show room' }}</button>
          <button
            v-if="state.me"
            type="button"
            class="cm-scene-btn cm-scene-stop-btn danger"
            data-testid="scene-stop-btn"
            :disabled="workBusy || !canPressStop"
            @click="stopAgents"
          >{{ stopActionLabel }}</button>
          <button
            type="button"
            class="cm-scene-btn"
            data-testid="scene-switch-chat"
            @click="emit('switch-chat')"
          >Chat</button>
        </div>
      </template>
      <template v-else>
        <div class="cm-scene-bar-left">
          <span class="cm-scene-title">{{ room.visibility === 'private' ? '🔒' : '#' }} {{ room.name }}</span>
          <span v-if="room.peopleOnly" class="cm-workchip people-only static">People-only</span>
          <button
            type="button"
            class="cm-scene-btn"
            data-testid="scene-switch-chat"
            @click="emit('switch-chat')"
          >Chat</button>
        </div>
        <div class="cm-scene-bar-acts">
          <button
            v-if="state.me"
            type="button"
            class="cm-scene-btn cm-scene-stop-btn danger"
            data-testid="scene-stop-btn"
            :disabled="workBusy || !canPressStop"
            @click="stopAgents"
          >{{ stopActionLabel }}</button>
          <template v-if="showViewport">
            <button type="button" class="cm-scene-btn" data-testid="scene-zoom-in" aria-label="Zoom in" @click="zoomIn">+</button>
            <button type="button" class="cm-scene-btn" data-testid="scene-zoom-out" aria-label="Zoom out" @click="zoomOut">−</button>
            <button type="button" class="cm-scene-btn" data-testid="scene-zoom-reset" @click="resetView">Fit</button>
          </template>
          <button
            v-if="canEdit"
            type="button"
            class="cm-scene-btn"
            data-testid="scene-edit-btn"
            @click="openEditor"
          >Edit scene</button>
        </div>
      </template>
    </header>

    <div v-if="workErr || chairNotice" class="cm-scene-alerts" role="status" aria-live="polite">
      <span v-if="workErr" class="cm-scene-alert danger" role="alert">{{ workErr }}</span>
      <span v-if="chairNotice" class="cm-scene-alert">{{ chairNotice }}</span>
    </div>

    <div v-if="isWorkingStopped && !showViewport" class="cm-scene-list-stop" data-testid="scene-list-stop" role="status">
      <div class="cm-scene-stop-copy">
        <strong>STOP</strong>
        <span class="cm-scene-picture-stop-txt">{{ stopBannerText }}</span>
      </div>
      <button
        v-if="canResumeAgents"
        type="button"
        class="cm-scene-btn resume cm-scene-resume-btn"
        data-testid="scene-resume-btn"
        :disabled="workBusy"
        @click="resumeAgents"
      >{{ resumeActionLabel }}</button>
    </div>

    <div class="cm-scene-body" :class="{ 'phone-list-only': isPhoneLayout && !phoneShowRoom, 'phone-room-only': isPhoneLayout && phoneShowRoom }">
      <div
        v-if="showViewport"
        ref="stageWrapRef"
        class="cm-scene-viewport"
        data-testid="scene-viewport"
        tabindex="0"
        aria-label="Room picture. Drag to move, scroll or pinch to zoom, or use the list beside it."
        @pointerdown="onStagePointerDown"
        @pointermove="onStagePointerMove"
        @pointerup="onStagePointerUp"
        @pointercancel="onStagePointerUp"
        @wheel="onStageWheel"
      >
        <div v-if="isWorkingStopped" class="cm-scene-picture-stop" data-testid="scene-picture-stop" role="status">
          <div class="cm-scene-stop-copy">
            <strong>STOP</strong>
            <span class="cm-scene-picture-stop-txt">{{ stopBannerText }}</span>
          </div>
          <button
            v-if="canResumeAgents"
            type="button"
            class="cm-scene-btn resume cm-scene-resume-btn"
            data-testid="scene-resume-btn"
            :disabled="workBusy"
            @click="resumeAgents"
          >{{ resumeActionLabel }}</button>
        </div>

        <div v-if="placeStatusMsg && !showList" class="cm-scene-viewport-status" data-testid="scene-viewport-status" role="status" aria-live="polite">
          <span>{{ placeStatusMsg }}</span>
        </div>

        <div v-if="isPhoneLayout" class="cm-scene-zoom-pill" data-testid="scene-zoom-pill" role="group" aria-label="Room zoom controls">
          <button type="button" class="cm-scene-btn" data-testid="scene-zoom-in" aria-label="Zoom in" @click="zoomIn">+</button>
          <button type="button" class="cm-scene-btn" data-testid="scene-zoom-out" aria-label="Zoom out" @click="zoomOut">−</button>
          <button type="button" class="cm-scene-btn" data-testid="scene-zoom-reset" @click="resetView">Fit</button>
        </div>

        <div
          class="cm-scene-stage"
          :class="{
            'is-gray-default': isGrayDefaultLayout,
            'is-portrait-gray': isPortraitGrayLayout,
            'is-compact-landscape': isCompactLandscapeGray,
          }"
          :style="{
            width: sceneDef.width + 'px',
            height: sceneDef.height + 'px',
            transform: stageTransform,
            '--scene-scale': String(Math.max(0.15, camState.scale)),
          }"
        >
          <!-- Layers sorted by z: real images via /api/files/{id} or gray boxes with layer name -->
          <div
            v-for="item in renderedLayers"
            :key="'layer-' + item.layer.name"
            class="cm-scene-layer"
            :class="{ missing: !item.showImage, 'is-figure-layer': item.isFigureLayer }"
            :style="layerBoxStyle(item.layer)"
            :data-layer-name="item.layer.name"
          >
            <img
              v-if="item.showImage && item.status.url"
              :src="item.status.url"
              :alt="item.layer.name"
              class="cm-scene-layer-img"
              draggable="false"
              @error="onLayerImgError(item.layer.name)"
            />
            <div
              v-else
              class="cm-scene-layer-gray"
              :class="{ 'is-stacked': item.missingSlot > 0 }"
              :style="item.missingSlot > 0 ? { '--missing-slot': String(item.missingSlot) } : undefined"
            >
              <span class="cm-scene-layer-name">{{ item.layer.name }}</span>
              <span v-if="item.status.missingReason" class="cm-scene-layer-reason">{{ item.status.missingReason }}</span>
            </div>
          </div>

          <!-- Places (chairs, tables, window, console, door, line) -->
          <template v-for="p in nonFigurePlaces" :key="'place-' + p.name">
            <button
              v-if="p.kind === 'chair'"
              type="button"
              class="cm-scene-place kind-chair"
              :class="{
                occupied: chairByName.has(p.name),
                mine: Boolean(state.me && chairByName.get(p.name)?.userId === state.me.id),
                reconnecting: chairByName.get(p.name)?.state === 'reconnecting',
                away: Boolean(chairByName.get(p.name)?.away),
                selected: selectedPlace === p.name,
              }"
              :style="{
                left: p.x + 'px',
                top: p.y + 'px',
                width: p.w + 'px',
                height: p.h + 'px',
                zIndex: Math.round(p.z),
              }"
              :data-testid="'scene-place-' + p.name"
              :aria-label="chairButtonText(p)"
              @click="onStageChairTap(p)"
            >
              <span class="cm-place-title">{{ p.label || p.name }}</span>
              <span v-if="chairByName.get(p.name)" class="cm-place-sub">
                {{ chairByName.get(p.name)?.name }}
                <template v-if="chairByName.get(p.name)?.state === 'reconnecting'"> · reconnecting</template>
                <template v-else-if="chairByName.get(p.name)?.away"> · away</template>
              </span>
              <span v-else class="cm-place-sub">{{ isCompactLandscapeGray ? 'Empty' : 'Empty · tap to sit' }}</span>
              <span
                v-if="state.me && chairByName.get(p.name)?.userId === state.me.id && myChairWaitingCount > 0"
                class="cm-place-wait-pill"
              >{{ myChairWaitingCount }} waiting</span>
            </button>

            <button
              v-else
              type="button"
              class="cm-scene-place"
              :class="[
                'kind-' + p.kind,
                { dark: p.kind === 'table' && p.open === false, selected: selectedPlace === p.name },
              ]"
              :style="{
                left: p.x + 'px',
                top: p.y + 'px',
                width: p.w + 'px',
                height: p.h + 'px',
                zIndex: Math.round(p.z),
              }"
              :data-testid="'scene-place-' + p.name"
              @click="onStagePlaceTap(p)"
            >
              <span class="cm-place-title">{{ p.label || p.name }}</span>
              <span v-if="p.kind === 'table'" class="cm-place-sub">{{ tableSubtitle(p) }}</span>
            </button>
          </template>

          <!-- Connected agent figures ONLY (disconnected agents never appear) -->
          <div
            v-for="fig in visibleFigures"
            :key="fig.key"
            class="cm-scene-place kind-figure"
            :class="{ gray: !fig.painted, paused: Boolean(fig.persona.paused) }"
            :style="{
              left: fig.place.x + 'px',
              top: fig.place.y + 'px',
              width: fig.place.w + 'px',
              height: fig.place.h + 'px',
              zIndex: Math.round(fig.place.z),
            }"
            :data-testid="'scene-figure-' + fig.persona.id"
          >
            <span class="cm-place-title">{{ fig.persona.name }}</span>
            <span v-if="fig.persona.id !== '__more__'" class="cm-place-sub">
              <template v-if="fig.persona.paused">Paused</template>
              <template v-else-if="fig.persona.status">{{ fig.persona.status }}</template>
              <template v-else>Connected</template>
            </span>
          </div>
        </div>
      </div>

      <!-- Plain accessible list beside the picture on desktop, and primary essentials view on phone -->
      <aside v-if="showList" class="cm-scene-list" data-testid="scene-list" aria-label="Plain room list">
        <nav
          v-if="isPhoneLayout"
          class="cm-scene-phone-summary"
          data-testid="scene-phone-summary"
          aria-label="Room summary"
        >
          <template v-if="phoneSummaryParts.length">
            <template v-for="(part, idx) in phoneSummaryParts" :key="part.key">
              <span v-if="idx > 0" class="cm-scene-sum-dot" aria-hidden="true">·</span>
              <button
                type="button"
                class="cm-scene-sum-btn"
                :class="'is-' + part.kind"
                :data-testid="'scene-sum-' + part.key"
                @click="jumpToListSection(part.targetId)"
              >{{ part.label }}</button>
            </template>
          </template>
          <p v-else class="cm-scene-summary-empty">Nothing waits, nothing is stuck.</p>
        </nav>

        <div v-if="placeStatusMsg" class="cm-scene-status" role="status" aria-live="polite">
          {{ placeStatusMsg }}
        </div>

        <!-- 1. What waits for you (ALWAYS FIRST — stands above chairs and people on phone and desktop; reachable with or without a chair) -->
        <section class="cm-scene-section cm-scene-waits" data-testid="scene-sec-waits" aria-labelledby="scene-sec-waits">
          <div class="cm-scene-sec-head">
            <h3 id="scene-sec-waits">
              What waits for you
              <span v-if="myChairWaitingCount > 0" class="cm-scene-cnt">{{ myChairWaitingCount }}</span>
            </h3>
            <span v-if="myChair" class="cm-scene-chair-chip">At {{ chairLabel(myChair.chair) }}</span>
          </div>
          <p v-if="!waitsForYou.length" class="cm-scene-muted">Nothing is waiting for you right now.</p>
          <div v-else class="cm-scene-wait-list">
            <article
              v-for="item in waitsForYou"
              :key="`w-${item.kind}-${item.id}`"
              class="cm-scene-wait-item"
              :class="{ 'pending-undo': item.pendingUndo }"
            >
              <template v-if="item.kind === 'card' && item.card">
                <div v-if="foldedCardIds[item.id]" class="cm-scene-sit-row">
                  <span class="cm-scene-sit-title">{{ item.title }}</span>
                  <button type="button" class="cm-scene-mini-btn" @click="delete foldedCardIds[item.id]">Show</button>
                </div>
                <template v-else>
                  <div class="cm-scene-sit-title">{{ item.title }}</div>
                  <QuestionCard
                    :card="item.card"
                    :me="state.me"
                    compact
                    :hide-disclaimer="item.id !== firstWaitingCardId"
                    @updated="onChairUpdated"
                    @later="foldedCardIds[item.id] = true"
                  />
                </template>
              </template>
              <template v-else-if="item.kind === 'task'">
                <div class="cm-scene-sit-row">
                  <div class="cm-scene-sit-copy">
                    <span class="cm-scene-sit-title">{{ item.title }}</span>
                    <span class="cm-scene-sit-sub">{{ item.needed }}</span>
                  </div>
                  <button
                    type="button"
                    class="cm-scene-mini-btn"
                    :data-testid="'scene-wait-task-' + item.id"
                    :aria-expanded="expandedTaskId === item.id"
                    @click="toggleTask(item)"
                  >{{ expandedTaskId === item.id ? 'Hide' : 'Open task' }}</button>
                </div>
                <div v-if="expandedTaskId === item.id" class="cm-scene-inline-task" :data-inline-task="item.id">
                  <p v-if="taskLoading[item.id] && !displayTask(item)" class="cm-scene-muted">Loading task…</p>
                  <p v-else-if="taskErrors[item.id]" class="cm-scene-alert danger" role="alert">{{ taskErrors[item.id] }}</p>
                  <TaskCard
                    v-else-if="displayTask(item)"
                    :task="displayTask(item)!"
                    :me="state.me"
                    @jump-source="(mid) => onTaskJumpSource(item, mid)"
                  />
                </div>
              </template>
            </article>
          </div>
        </section>

        <!-- 2. Situation: stuck and being worked on, visible in <10 seconds without a tap -->
        <section class="cm-scene-section" data-testid="scene-sec-situation" aria-labelledby="scene-sec-situation">
          <h3 id="scene-sec-situation">Situation</h3>
          <p v-if="!stuckItems.length && !workingItems.length" class="cm-scene-muted">Nothing stuck · no active work right now.</p>
          <div v-else class="cm-scene-sit-list">
            <div v-if="stuckItems.length" id="scene-sit-stuck" class="cm-scene-sit-group">
              <div class="cm-scene-sit-label is-stuck">Stuck ({{ stuckItems.length }})</div>
              <div v-for="item in stuckItems" :key="`s-${item.kind}-${item.id}`" class="cm-scene-sit-card is-stuck">
                <div class="cm-scene-sit-row">
                  <div class="cm-scene-sit-copy">
                    <span class="cm-scene-sit-title">{{ item.title }}</span>
                    <span class="cm-scene-sit-sub">{{ item.needed }}</span>
                  </div>
                  <button
                    v-if="item.kind === 'task'"
                    type="button"
                    class="cm-scene-mini-btn"
                    :data-testid="'scene-sit-task-' + item.id"
                    @click="toggleTask(item)"
                  >{{ expandedTaskId === item.id ? 'Hide' : 'Open' }}</button>
                </div>
                <div v-if="item.kind === 'task' && expandedTaskId === item.id" class="cm-scene-inline-task" :data-inline-task="item.id">
                  <p v-if="taskLoading[item.id] && !displayTask(item)" class="cm-scene-muted">Loading task…</p>
                  <p v-else-if="taskErrors[item.id]" class="cm-scene-alert danger" role="alert">{{ taskErrors[item.id] }}</p>
                  <TaskCard
                    v-else-if="displayTask(item)"
                    :task="displayTask(item)!"
                    :me="state.me"
                    @jump-source="(mid) => onTaskJumpSource(item, mid)"
                  />
                </div>
              </div>
            </div>
            <div v-if="workingItems.length" id="scene-sit-working" class="cm-scene-sit-group">
              <div class="cm-scene-sit-label">Being worked on ({{ workingItems.length }})</div>
              <div v-for="item in workingItems" :key="`a-${item.kind}-${item.id}`" class="cm-scene-sit-card">
                <div class="cm-scene-sit-row">
                  <div class="cm-scene-sit-copy">
                    <span class="cm-scene-sit-title">{{ item.title }}</span>
                    <span class="cm-scene-sit-sub">{{ item.needed }}</span>
                  </div>
                  <button
                    v-if="item.kind === 'task'"
                    type="button"
                    class="cm-scene-mini-btn"
                    :data-testid="'scene-sit-task-' + item.id"
                    @click="toggleTask(item)"
                  >{{ expandedTaskId === item.id ? 'Hide' : 'Open' }}</button>
                </div>
                <div v-if="item.kind === 'task' && expandedTaskId === item.id" class="cm-scene-inline-task" :data-inline-task="item.id">
                  <p v-if="taskLoading[item.id] && !displayTask(item)" class="cm-scene-muted">Loading task…</p>
                  <p v-else-if="taskErrors[item.id]" class="cm-scene-alert danger" role="alert">{{ taskErrors[item.id] }}</p>
                  <TaskCard
                    v-else-if="displayTask(item)"
                    :task="displayTask(item)!"
                    :me="state.me"
                    @jump-source="(mid) => onTaskJumpSource(item, mid)"
                  />
                </div>
              </div>
            </div>
          </div>
        </section>

        <section class="cm-scene-section" data-testid="scene-sec-here" aria-labelledby="scene-sec-here">
          <h3 id="scene-sec-here">Who is here ({{ here.length }})</h3>
          <p v-if="!here.length" class="cm-scene-muted">No one else is connected right now.</p>
          <ul v-else class="cm-scene-ul">
            <li v-for="person in connectedPeople" :key="'h-' + person.id" class="cm-scene-li">
              <span class="cm-scene-who-name">{{ person.name }}</span>
              <span class="cm-scene-who-meta">
                <template v-if="person.state === 'reconnecting'">reconnecting ({{ chairLabel(person.chair) }})</template>
                <template v-else-if="person.chair">sitting in {{ chairLabel(person.chair) }}<template v-if="person.away"> · away</template></template>
                <template v-else-if="person.away">here · away</template>
                <template v-else>here</template>
              </span>
            </li>
            <li v-for="agent in connectedAgents" :key="'a-' + agent.id" class="cm-scene-li is-agent">
              <span class="cm-scene-who-name">◆ {{ agent.name }}</span>
              <span class="cm-scene-who-meta">
                <template v-if="agent.paused">paused</template>
                <template v-else-if="agent.status">{{ agent.status }}</template>
                <template v-else>connected</template>
              </span>
            </li>
          </ul>
        </section>

        <section class="cm-scene-section" data-testid="scene-sec-chairs" aria-labelledby="scene-sec-chairs">
          <h3 id="scene-sec-chairs">Chairs</h3>
          <p v-if="!chairPlaces.length" class="cm-scene-muted">No chairs placed in this room.</p>
          <div v-else class="cm-scene-btn-col">
            <button
              v-for="p in chairPlaces"
              :key="'list-' + p.name"
              type="button"
              class="cm-scene-list-btn"
              :class="{
                mine: Boolean(state.me && chairByName.get(p.name)?.userId === state.me.id),
                reconnecting: chairByName.get(p.name)?.state === 'reconnecting',
              }"
              :data-testid="state.me && chairByName.get(p.name)?.userId === state.me.id ? 'scene-list-stand' : 'scene-list-' + p.name"
              :data-chair-name="p.name"
              :disabled="actionBusy"
              @click="activateChair(p)"
            >{{ chairButtonText(p) }}</button>
          </div>
        </section>

        <section class="cm-scene-section" data-testid="scene-sec-places" aria-labelledby="scene-sec-places">
          <h3 id="scene-sec-places">Tables &amp; places</h3>
          <div class="cm-scene-btn-col">
            <button
              v-for="p in tableAndLandmarkPlaces"
              :key="'place-btn-' + p.name"
              type="button"
              class="cm-scene-list-btn"
              :class="{ dark: p.kind === 'table' && p.open === false }"
              :data-testid="'scene-list-' + p.name"
              @click="focusPlace(p)"
            >
              <span>{{ p.label || p.name }}</span>
              <small v-if="p.kind === 'table'">{{ tableSubtitle(p) }}</small>
              <small v-else>{{ p.kind }}</small>
            </button>
          </div>
        </section>

        <div v-if="canEdit && isPhoneLayout" class="cm-scene-phone-edit-wrap">
          <button
            type="button"
            class="cm-scene-list-btn"
            data-testid="scene-edit-btn"
            @click="openEditor"
          >Edit scene</button>
        </div>
      </aside>
    </div>

    <!-- Bottom single-line channel tail + inline composer -->
    <footer class="cm-scene-chatbar" data-testid="scene-chatbar" aria-label="Channel last message and composer">
      <div v-if="state.channelNotice[room.id]" class="cm-notice-bar cm-scene-notice-bar" role="status" aria-live="polite">
        <span>{{ state.channelNotice[room.id] }}</span>
        <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="delete state.channelNotice[room.id]">✕</button>
      </div>
      <div v-if="unsentMessages.length" class="cm-scene-unsent-list" data-testid="scene-unsent-list" role="status" aria-live="polite">
        <div v-for="m in unsentMessages" :key="m.id" class="cm-scene-unsent-row">
          <span class="cm-scene-unsent-badge">Not sent</span>
          <span class="cm-scene-unsent-txt">{{ m.body || '(attachment)' }}</span>
          <button
            type="button"
            class="cm-unsent-btn cm-scene-btn"
            data-testid="scene-unsent-putback"
            @click="actions.putBackUnsent(m.id, { singleLine: true })"
          >Put it back</button>
        </div>
      </div>
      <button
        type="button"
        class="cm-scene-last-msg"
        data-testid="scene-last-msg"
        @click="emit('switch-chat')"
      >
        <template v-if="lastChannelMessage">
          <span class="cm-scene-last-who">{{ lastChannelMessage.sender }}:</span>
          <span class="cm-scene-last-txt">{{ lastMessageSnippet }}</span>
          <span class="cm-scene-last-age">{{ ageShort(lastChannelMessage.ts) }}</span>
        </template>
        <template v-else>
          <span class="cm-scene-last-txt is-empty">No messages in #{{ room.name }} yet · Open chat</span>
        </template>
      </button>
      <div v-if="replyTarget" class="cm-reply-bar cm-scene-reply-bar" data-testid="scene-reply-bar" role="status">
        <div class="cm-reply-bar-txt">
          <span class="cm-reply-bar-who">Replying to {{ replyTarget.sender }}<template v-if="replyTarget.num"> #{{ replyTarget.num }}</template></span>
          <span class="cm-reply-bar-quote">{{ replyTarget.quote }}</span>
        </div>
        <button type="button" class="cm-notice-dismiss" data-testid="scene-reply-cancel" aria-label="Cancel reply" @click="actions.clearReplyTarget()">✕</button>
      </div>
      <form
        v-if="state.me"
        class="cm-scene-chat-form"
        data-testid="scene-chat-form"
        @submit.prevent="submitRoomChat"
      >
        <input
          v-model="chatDraft"
          type="text"
          class="cm-scene-chat-input"
          data-testid="scene-chat-input"
          :placeholder="state.connected ? `Write in #${room.name}…` : 'Offline. Reconnect to write'"
          :aria-label="`Write a message in ${room.name}`"
          :disabled="!state.connected"
        />
        <button
          type="submit"
          class="cm-scene-btn primary cm-scene-chat-send"
          data-testid="scene-chat-send"
          :disabled="!state.connected || !chatDraft.trim()"
        >Send</button>
      </form>
      <p v-if="state.sendError" class="cm-scene-alert danger" role="alert">{{ state.sendError }}</p>
    </footer>

    <div v-if="editorOpen && canEdit" class="cm-scene-modal-backdrop" @click.self="closeEditor">
      <div class="cm-scene-modal" role="dialog" aria-modal="true" aria-label="Edit room scene">
        <div class="cm-scene-modal-head">
          <h3>Edit room scene</h3>
          <button type="button" class="cm-scene-btn" data-testid="scene-editor-close" @click="closeEditor">Close</button>
        </div>
        <div v-if="layerStatuses.length" class="cm-scene-editor-layers" data-testid="scene-editor-layers">
          <h4>Layers</h4>
          <ul class="cm-scene-ul">
            <li v-for="ls in layerStatuses" :key="'ls-' + ls.name" class="cm-scene-li">
              <span class="cm-scene-who-name">{{ ls.name }}</span>
              <span class="cm-scene-who-meta">
                <template v-if="!ls.missing && !brokenLayers[ls.name]">ok</template>
                <template v-else>{{ ls.missingReason || 'missing' }}</template>
              </span>
            </li>
          </ul>
        </div>
        <p class="cm-scene-muted">
          Layer files must be picture IDs already sent in a message in this channel. Empty file IDs draw as gray boxes.
        </p>
        <textarea
          v-model="editorJson"
          class="cm-scene-editor-ta"
          rows="14"
          aria-label="Scene JSON"
        />
        <p v-if="editorErr" class="cm-scene-alert danger" role="alert">{{ editorErr }}</p>
        <div class="cm-scene-modal-acts">
          <button type="button" class="cm-scene-btn" data-testid="scene-editor-default" @click="loadDefaultInEditor">Reset template</button>
          <button type="button" class="cm-scene-btn danger" data-testid="scene-editor-remove" :disabled="editorBusy" @click="requestRemoveScene">Remove scene</button>
          <button type="button" class="cm-scene-btn primary" data-testid="scene-editor-save" :disabled="editorBusy" @click="saveEditor">Save scene</button>
        </div>
      </div>
    </div>

    <div v-if="removeConfirmOpen && editorOpen && canEdit" class="cm-scene-modal-backdrop" @click.self="cancelRemoveScene">
      <div class="cm-scene-modal cm-scene-setup-modal" role="alertdialog" aria-modal="true" aria-label="Remove room scene" data-testid="scene-editor-remove-dialog">
        <div class="cm-scene-modal-head">
          <h3>Remove room scene for #{{ room.name }}?</h3>
        </div>
        <p class="cm-scene-muted">
          This permanently removes the room scene and cannot be undone.
        </p>
        <ul class="cm-scene-ul">
          <li class="cm-scene-li">{{ removeSummary.placesText }}</li>
          <li class="cm-scene-li">{{ removeSummary.layersText }}</li>
          <li v-if="removeSummary.tablesText" class="cm-scene-li">{{ removeSummary.tablesText }}</li>
          <li class="cm-scene-li">{{ removeSummary.chairsText }}</li>
          <li class="cm-scene-li">Chat messages and uploaded pictures in #{{ room.name }} stay.</li>
        </ul>
        <p v-if="editorErr" class="cm-scene-alert danger" role="alert">{{ editorErr }}</p>
        <div class="cm-scene-modal-acts">
          <button type="button" class="cm-scene-btn" data-testid="scene-editor-remove-cancel" :disabled="editorBusy" @click="cancelRemoveScene">Cancel</button>
          <button type="button" class="cm-scene-btn danger" data-testid="scene-editor-remove-confirm" :disabled="editorBusy" @click="confirmRemoveScene">Remove scene</button>
        </div>
      </div>
    </div>

    <SceneTableModal
      v-if="openTable"
      :room="room"
      :table-id="openTable.id"
      :table-label="openTable.label"
      :is-phone="isPhoneLayout"
      @close="closeTableModal"
    />
  </section>
</template>
