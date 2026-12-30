<script setup lang="ts">
// The Bridge: a room that draws the shared list alongside open cards and tasks
// waiting for you on this server. Every place in it has a job: the boards hold
// the cards, the chairs show who is being waited for, the characters show who
// owns what, and the big screen says how things stand.
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { api, type CardView, type Message, type OpenBoard, type Room, type TaskView } from '../api'
import { messageCallsMe, renderMarkdown } from '../lib/markdown'
import {
  BRIDGE_FETCH_TIMEOUT_MS,
  crewOf,
  includesName,
  isCalm,
  loadBridge,
  mergeBridgeWithOpen,
  sameName,
  syncBridgeDoor,
  UNREADABLE,
  waitersOf,
  type BridgeItem,
  type BridgeLevel,
  type BridgeList,
} from '../lib/bridge'
import { clearCardDraft, loadCardDraft, pruneCardDraftsByPrefix, saveCardDraft } from '../lib/drafts'
import { actions, state } from '../store'
import BridgeAnswerPanel from './BridgeAnswerPanel.vue'
import roomImg from '../assets/bridge/room.webp'
import leftWork from '../assets/bridge/left-work.webp'
import leftUp from '../assets/bridge/left-up.webp'
import rightWork from '../assets/bridge/right-work.webp'
import rightUp from '../assets/bridge/right-up.webp'

type Pt = [number, number]
type PlaceId = 'roadblock' | 'needs_answer' | 'none' | 'waiting' | 'screen'
interface Place { id: PlaceId; name: string; job: string; tag: Pt; quad: Pt[]; flat?: Pt }

interface NotedAnswer {
  card: CardView
  choice: string
  note: string
  at: string
  owner: string
}

// Positions in the picture (1600 x 1080), measured when the room was rendered.
const PLACES: Place[] = [
  { id: 'roadblock', name: 'Roadblocks', job: 'Work has stopped here until someone answers.', tag: [191, 340], flat: [520, 502], quad: [[132.2, 433.6], [250.9, 344.7], [250.9, 488], [132.2, 577]] },
  { id: 'needs_answer', name: 'Needs an answer', job: 'Nothing has stopped, but someone has a question.', tag: [356, 217], flat: [520, 502], quad: [[296.5, 310.4], [415.2, 221.5], [415.2, 364.8], [296.5, 453.7]] },
  { id: 'none', name: 'No rush', job: 'Moving along, or free to take.', tag: [520, 94], flat: [520, 502], quad: [[460.9, 187.2], [579.6, 98.3], [579.6, 241.6], [460.9, 330.5]] },
  { id: 'screen', name: 'The big screen', job: 'How things stand right now.', tag: [1180, 130], flat: [1000, 378], quad: [[745.7, 53.4], [1386.6, 307], [1386.6, 549.4], [745.7, 295.7]] },
  { id: 'waiting', name: "The captain's chairs", job: 'Everything that waits for a person.', tag: [812, 432], quad: [[650, 440], [980, 470], [980, 700], [650, 670]] },
]
const BOARDS = PLACES.filter((p) => p.quad && p.flat && p.id !== 'screen') as (Place & { id: BridgeLevel })[]
const SCREEN = PLACES.find((p) => p.id === 'screen')!

// Positions come from data (spot index), never hardcoded per figure name.
const SPOTS: { side: 'left' | 'right'; at: Pt }[] = [
  { side: 'left', at: [603, 387.8] }, { side: 'right', at: [1248.8, 619.8] },
  { side: 'left', at: [491.2, 471.7] }, { side: 'right', at: [1270.6, 733] },
  { side: 'left', at: [379.3, 555.5] }, { side: 'right', at: [1061.6, 760.1] },
  { side: 'left', at: [267.5, 639.4] }, { side: 'right', at: [1083.4, 873.3] },
]
const POSES = {
  left: { work: { src: leftWork, off: [-41, -117] }, up: { src: leftUp, off: [-41, -148] } },
  right: { work: { src: rightWork, off: [-42, -117] }, up: { src: rightUp, off: [-42, -127] } },
}
// The two chairs: the one looking sits first, then whoever else is waited for.
const CHAIRS: { tag: Pt; quad: Pt[] }[] = [
  { tag: [741, 616], quad: [[684, 455], [798, 455], [798, 612], [684, 612]] },
  { tag: [897, 680], quad: [[838, 518], [952, 518], [952, 676], [838, 676]] },
]
const LEVEL_NAME: Record<BridgeLevel, string> = { roadblock: 'Roadblock', needs_answer: 'Needs an answer', none: 'No rush' }

const rawList = ref<BridgeList | null>(null)
const serverOpen = ref<OpenBoard | null>(null)
const openReadOk = ref(false)
const placeId = ref<PlaceId | ''>('')
const crewName = ref('')
const waiterName = ref('')
const itemId = ref('')
const cardIndex = ref(0)
const cardOpen = ref(false)
const mobileShowRoom = ref(false)
const replySentNote = ref<{ itemId: string; message: string } | null>(null)
const listDraftSyncSeq = ref(0)
const unsentListReplies = ref<Record<string, string>>({})
const pendingListReply = ref<{
  itemId: string
  roomId: string
  rawText: string
  body: string
  minNum: number
  sentAtMs: number
  localId: string
} | null>(null)
const answerBusy = ref(false)
const answerErr = ref<{ itemId: string; message: string } | null>(null)
const undoErr = ref<{ cardId: string; message: string; isNetwork?: boolean } | null>(null)
const pendingAttempt = ref<{
  cardId: string
  choice: string
  note: string
  done?: () => void
} | null>(null)
const stopBusy = ref(false)
const stopErr = ref('')
const lastNoted = ref<NotedAnswer | null>(null)
const notingPause = ref(false)
const nowMs = ref(Date.now())
const talkText = ref('')
const talkErr = ref('')

function setReplySentNote(targetItemId: string, message: string) {
  replySentNote.value = message ? { itemId: targetItemId, message } : null
}

function clearReplySentNote() {
  replySentNote.value = null
  pendingListReply.value = null
}

function replySentNoteFor(i: BridgeItem | null | undefined): string {
  if (!i || !replySentNote.value) return ''
  return replySentNote.value.itemId === i.id ? replySentNote.value.message : ''
}

function dismissUnsentListReply(targetItemId: string) {
  if (!targetItemId || !(targetItemId in unsentListReplies.value)) return
  const next = { ...unsentListReplies.value }
  delete next[targetItemId]
  unsentListReplies.value = next
}

function setAnswerErr(targetItemId: string, message: string) {
  answerErr.value = message ? { itemId: targetItemId, message } : null
}

function clearAnswerErr() {
  answerErr.value = null
}

function answerErrFor(i: BridgeItem | null | undefined): string {
  if (!i || !answerErr.value) return ''
  const cid = i.card?.id ? `open-card-${i.card.id}` : ''
  if (answerErr.value.itemId === i.id || (cid && answerErr.value.itemId === cid)) {
    return answerErr.value.message
  }
  return ''
}

const undoErrForNoted = computed(() => {
  const n = lastNoted.value
  const e = undoErr.value
  if (!n || !e || e.cardId !== n.card.id) return ''
  return e.message
})

const overviewAnswerErr = computed(() => {
  if (!answerErr.value) return ''
  if (activePanelItem.value && answerErrFor(activePanelItem.value)) return ''
  return answerErr.value.message
})

const loadedTasks = reactive<Record<string, TaskView>>({})
const taskLoading = reactive<Record<string, boolean>>({})
const taskErrors = reactive<Record<string, string>>({})

const popPanelRef = ref<InstanceType<typeof BridgeAnswerPanel> | null>(null)
let advanceTimer: ReturnType<typeof setTimeout> | undefined
let undoTickTimer: ReturnType<typeof setInterval> | undefined

const list = computed<BridgeList | null>(() =>
  mergeBridgeWithOpen(rawList.value, serverOpen.value, state.currentServerId, state.me?.displayName ?? '', !state.me || openReadOk.value),
)

watch(list, (next) => {
  syncBridgeDoor(state.currentServerId, next, rawList.value)
  const tickets = rawList.value
  if (tickets && tickets.status === 'ok' && !tickets.hasMore && state.me?.id) {
    const activeListKeys = new Set(
      tickets.items
        .filter((i) => !i.card && !i.taskId)
        .map((i) => `list:${i.id}`),
    )
    pruneCardDraftsByPrefix(state.me.id, 'list:', activeListKeys)
  }
  if (crewName.value || waiterName.value) camera()
})

const items = computed(() => list.value?.items ?? [])
const at = (id: PlaceId) => {
  if (id === 'waiting') return items.value.filter((i) => i.waitingOn)
  return id === 'screen' ? [] : items.value.filter((i) => i.level === id)
}
const place = computed(() => PLACES.find((p) => p.id === placeId.value))
const item = computed(() => items.value.find((i) => i.id === itemId.value))
const waiters = computed(() => (list.value ? waitersOf(list.value) : []))
const waiter = computed(() => waiters.value.find((w) => sameName(w.name, waiterName.value)))
const shown = computed(() => {
  if (crewName.value) return items.value.filter((i) => i.owner === crewName.value)
  if (waiterName.value) return items.value.filter((i) => includesName(i.waitingOn, waiterName.value))
  return placeId.value ? at(placeId.value) : []
})
const title = computed(() => {
  if (waiterName.value) return waiter.value?.me ? 'Your chair' : `${waiterName.value}'s chair`
  return crewName.value || place.value?.name || headline.value
})
const hint = computed(() => {
  if (waiter.value) return waiter.value.count ? `${count(waiter.value.count, 'card')} waiting for ${waiter.value.me ? 'you' : waiter.value.name}.` : ''
  if (crewName.value) return crew.value.find((m) => m.name === crewName.value)?.handUp ? 'Hand up: waiting for someone.' : 'These cards are theirs.'
  return place.value ? place.value.job : footnote.value
})
const crew = computed(() => crewOf(items.value))
const asksMe = (name: string) =>
  items.value.some((i) => i.owner === name && includesName(i.waitingOn, list.value?.me ?? ''))
function seatedLabel(m: { name: string; asksMe: boolean }): string {
  if (!m.asksMe) return m.name
  if (sameName(m.name, list.value?.me ?? '')) return 'Your task'
  return `${m.name} asks you`
}
const seated = computed(() => crew.value.slice(0, SPOTS.length).map((m, i) => {
  const spot = SPOTS[i]
  const pose = POSES[spot.side][m.handUp ? 'up' : 'work']
  return { ...m, asksMe: asksMe(m.name), src: pose.src, at: spot.at, x: spot.at[0] + pose.off[0], y: spot.at[1] + pose.off[1] }
}).sort((a, b) => a.at[1] - b.at[1]))

const count = (n: number, one: string, many = one + 's') => `${n} ${n === 1 ? one : many}`
const when = (ts: string) => (ts ? new Date(ts).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '')
const shortTime = (ts: string) => (ts ? new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '')
function age(ts: string) {
  const min = Math.max(0, Math.round((Date.now() - Date.parse(ts)) / 60000))
  if (min < 60) return count(min, 'minute')
  return min < 2880 ? count(Math.round(min / 60), 'hour') : count(Math.round(min / 1440), 'day')
}
const headline = computed(() => {
  const l = list.value
  if (!l) return 'Reading the list'
  if (l.status === 'unknown') return "We can't read the list"
  if (isCalm(l)) return 'All calm'
  const parts = [
    at('roadblock').length && count(at('roadblock').length, 'roadblock'),
    at('needs_answer').length && count(at('needs_answer').length, 'question'),
  ].filter(Boolean)
  if (!parts.length && at('waiting').length) parts.push(count(at('waiting').length, 'card') + ' waiting for someone')
  if (!parts.length) return 'More cards than we can show'
  return (l.hasMore ? 'At least ' : '') + parts.join(', ')
})
const footnote = computed(() => {
  const l = list.value
  if (!l) return ''
  if (l.sample) return 'The cards and the people here are made up, so you can try the room.'
  if (l.status === 'unknown') return "So we can't tell how things stand. What you see may be missing something."
  const more = l.hasMore ? ' There are more cards than you see here.' : ''
  if (l.status === 'stale') return `This is the last list we had. It is ${age(l.asOf)} old.${more}`
  return `As of ${when(l.asOf)}${more && '.' + more}`
})
const waitsForMe = (i: BridgeItem) => includesName(i.waitingOn, list.value?.me ?? '')
const canAnswerInChat = (i: BridgeItem) => Boolean(i.ownerSlug && generalRoom.value)
function answerInChat(i: BridgeItem) {
  if (!i.ownerSlug || !i.ownerRoomId) return
  actions.openDraftInChat(`@${i.ownerSlug}, about "${i.title}": `, i.ownerRoomId)
}
function seeInChat(i: BridgeItem) {
  if (i.openItem) {
    void actions.openOpenItem(i.openItem)
    return
  }
  answerInChat(i)
}
const flag = (id: PlaceId) => (id === 'screen' ? '' : at(id).length ? String(at(id).length) : '')

// --- Undo timer for lastNoted ---------------------------------------------
const notedUndoSeconds = computed(() => {
  const pendingUntil = lastNoted.value?.card.pendingUntil
  if (!pendingUntil) return 0
  const ms = Date.parse(pendingUntil) - nowMs.value
  return ms > 0 ? Math.ceil(ms / 1000) : 0
})
const canUndoNoted = computed(() => {
  const n = lastNoted.value
  if (!n) return false
  if (n.card.notifiedAt || n.card.state === 'withdrawn') return false
  return n.card.state === 'open' || notedUndoSeconds.value > 0
})

function friendlyUndoError(e: unknown): { message: string; isNetwork: boolean } {
  const apiErr = e as { status?: number; isTimeout?: boolean; message?: string } | undefined
  const raw = typeof apiErr?.message === 'string' ? apiErr.message.trim() : ''
  const isNetwork =
    (!apiErr?.status &&
      (e instanceof TypeError ||
        apiErr?.isTimeout ||
        /failed to fetch|networkerror|load failed|network request failed|timed out|abort/i.test(raw))) ||
    Boolean(apiErr?.isTimeout)
  if (isNetwork) {
    return { message: 'No answer from the server. Try Undo again when the line is back.', isNetwork: true }
  }
  if (raw && !/failed to fetch/i.test(raw)) return { message: raw, isNetwork: false }
  return { message: 'Could not undo answer.', isNetwork: false }
}

function dismissUndoErr() {
  undoErr.value = null
  if (!canUndoNoted.value && !notingPause.value) {
    lastNoted.value = null
  }
}

function syncUndoTicker() {
  const pendingUntil = lastNoted.value?.card.pendingUntil
  const needsTick = Boolean(pendingUntil && Date.parse(pendingUntil) > Date.now())
  if (needsTick && !undoTickTimer) {
    undoTickTimer = setInterval(() => {
      nowMs.value = Date.now()
      if (!lastNoted.value?.card.pendingUntil || Date.parse(lastNoted.value.card.pendingUntil) <= nowMs.value) {
        if (undoTickTimer) { clearInterval(undoTickTimer); undoTickTimer = undefined }
        if (!canUndoNoted.value) {
          if (undoErr.value?.isNetwork) undoErr.value = null
          if (!undoErrForNoted.value) lastNoted.value = null
        }
      }
    }, 1000)
  } else if (!needsTick && undoTickTimer) {
    clearInterval(undoTickTimer)
    undoTickTimer = undefined
  }
}

watch(lastNoted, () => {
  nowMs.value = Date.now()
  syncUndoTicker()
})

// --- #General talking strip -----------------------------------------------
const generalRoom = computed(() =>
  state.rooms.find((r) => r.slug.toLowerCase() === 'general' || r.name.toLowerCase() === 'general')
  ?? state.rooms[0]
  ?? null,
)
const generalRecent = computed(() => {
  const r = generalRoom.value
  if (!r) return []
  return (state.messages[r.id] ?? [])
    .filter((m) => !m.deletedAt && !m.threadRootId)
    .slice(-3)
})
function renderTalkBody(m: Message): string {
  const callsMe = messageCallsMe(m, state.me?.id ?? '')
  return renderMarkdown(m.body, { callsMe, meName: state.me?.displayName })
}
function sendGeneral() {
  talkErr.value = ''
  const r = generalRoom.value
  const text = talkText.value.trim()
  if (!r || !text) return
  const ok = actions.sendToRoom(r.id, text)
  if (ok) {
    talkText.value = ''
  } else {
    talkErr.value = state.sendError || 'Could not send right now.'
  }
}
function putBackGeneralUnsent(m: Message) {
  actions.dismissUnsent(m.id)
  const restored = (m.body ?? '').trim()
  if (!restored) return
  const cur = talkText.value.trimEnd()
  talkText.value = cur ? `${cur} ${restored}` : restored
}

// --- Anchored in-room card state ------------------------------------------
const groupCards = computed<BridgeItem[]>(() => {
  if (crewName.value) {
    const mine = shown.value.filter((i) => waitsForMe(i))
    const rest = shown.value.filter((i) => !waitsForMe(i))
    return [...mine, ...rest]
  }
  if (waiterName.value) return shown.value
  return []
})
const popCards = computed<BridgeItem[]>(() => {
  if (item.value) return [item.value]
  return groupCards.value
})
function stepGroupCard(delta: number) {
  const list = groupCards.value
  if (list.length < 2) return
  const curIdx = Math.max(0, list.findIndex((c) => c.id === itemId.value))
  const nextIdx = (curIdx + delta + list.length) % list.length
  cardIndex.value = nextIdx
  itemId.value = list[nextIdx].id
  clearReplySentNote()
  clearAnswerErr()
  answerConflict.value = null
  clearPinnedEdit()
}
type BridgeEditSurface = 'lead' | 'pop' | 'panel'
const pinnedEdit = ref<{
  surface: BridgeEditSurface
  item: BridgeItem
  hasFocus: boolean
  hasWords: boolean
} | null>(null)

function clearPinnedEdit() {
  const prev = pinnedEdit.value
  pinnedEdit.value = null
  if (prev && answerErrFor(prev.item)) {
    clearAnswerErr()
  }
}

function moveOnFromPinned() {
  pendingAttempt.value = null
  clearPinnedEdit()
  clearAnswerErr()
}

function isCardAnsweredByMe(i: BridgeItem | null | undefined): boolean {
  const meId = state.me?.id
  if (!meId || !i?.card) return false
  return (i.card.answers ?? []).some((a) => a.byId === meId)
}

function pinnedCardLostMyTurn(pin: NonNullable<typeof pinnedEdit.value>, live: BridgeItem | undefined): boolean {
  if (!live) return true
  if (pin.item.card && !isCardAnsweredByMe(pin.item) && isCardAnsweredByMe(live)) return true
  if (pin.item.card && pin.item.card.state === 'open' && live.card && live.card.state !== 'open') return true
  return false
}

function onEditFocusIn(surface: BridgeEditSurface, current: BridgeItem | null, e: FocusEvent) {
  const el = e.target as HTMLElement | null
  if (!current || !el || (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA')) return
  if (el.closest?.('.cm-bridge-card-talk')) return
  const val = 'value' in el ? String((el as HTMLInputElement).value ?? '') : ''
  const cur = pinnedEdit.value
  if (cur && cur.surface === surface && cur.item.id === current.id) {
    cur.hasFocus = true
    if (val.length > 0) cur.hasWords = true
  } else {
    pinnedEdit.value = { surface, item: current, hasFocus: true, hasWords: val.length > 0 }
  }
}

function onEditInput(surface: BridgeEditSurface, current: BridgeItem | null, e: Event) {
  const el = e.target as HTMLElement | null
  if (!current || !el || (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA')) return
  if (el.closest?.('.cm-bridge-card-talk')) return
  const val = 'value' in el ? String((el as HTMLInputElement).value ?? '') : ''
  if (pendingAttempt.value && current.card?.id === pendingAttempt.value.cardId && val.trim() !== pendingAttempt.value.note) {
    pendingAttempt.value = null
  }
  const cur = pinnedEdit.value
  if (cur && cur.surface === surface && cur.item.id === current.id) {
    cur.hasWords = val.length > 0
    if (!cur.hasFocus && !cur.hasWords) pinnedEdit.value = null
  } else if (val.length > 0) {
    pinnedEdit.value = { surface, item: current, hasFocus: document.activeElement === el, hasWords: true }
  }
}

function onEditFocusOut(surface: BridgeEditSurface, e: FocusEvent) {
  const cur = pinnedEdit.value
  if (!cur || cur.surface !== surface) return
  const el = e.target as HTMLElement | null
  if (!el || (el.tagName !== 'INPUT' && el.tagName !== 'TEXTAREA')) return
  if (el.closest?.('.cm-bridge-card-talk')) return
  const val = 'value' in el ? String((el as HTMLInputElement).value ?? '') : ''
  cur.hasFocus = false
  cur.hasWords = val.length > 0
  if (!cur.hasWords) pinnedEdit.value = null
}

const activePopCard = computed<BridgeItem | null>(() => {
  const pin = pinnedEdit.value
  if (pin && pin.surface === 'pop' && (pin.hasFocus || pin.hasWords)) {
    const live = popCards.value.find((c) => c.id === pin.item.id)
    return pinnedCardLostMyTurn(pin, live) ? pin.item : (live ?? pin.item)
  }
  if (!popCards.value.length) return null
  const idx = Math.max(0, Math.min(cardIndex.value, popCards.value.length - 1))
  return popCards.value[idx]
})
const popPinnedAnsweredElsewhere = computed(() => {
  const pin = pinnedEdit.value
  if (!pin || pin.surface !== 'pop' || !(pin.hasFocus || pin.hasWords)) return false
  return pinnedCardLostMyTurn(pin, popCards.value.find((c) => c.id === pin.item.id))
})
const activePanelItem = computed<BridgeItem | null>(() => {
  const pin = pinnedEdit.value
  if (pin && pin.surface === 'panel' && (pin.hasFocus || pin.hasWords)) {
    const live = items.value.find((c) => c.id === pin.item.id)
    return pinnedCardLostMyTurn(pin, live) ? pin.item : (live ?? pin.item)
  }
  return item.value ?? null
})
const panelPinnedAnsweredElsewhere = computed(() => {
  const pin = pinnedEdit.value
  if (!pin || pin.surface !== 'panel' || !(pin.hasFocus || pin.hasWords)) return false
  return pinnedCardLostMyTurn(pin, items.value.find((c) => c.id === pin.item.id))
})
const popCanReplyList = computed(() => {
  const c = activePopCard.value
  if (!c || c.card || c.taskId) return false
  if (waiter.value && !waiter.value.me) return false
  return waitsForMe(c) && canAnswerInChat(c)
})
const panelCanReplyList = computed(() => {
  const c = activePanelItem.value
  if (!c || c.card || c.taskId) return false
  return waitsForMe(c) && canAnswerInChat(c)
})
const activeCrewMember = computed(() => crew.value.find((m) => m.name === crewName.value) ?? null)

const remainingWaitingForMe = computed(() =>
  items.value.filter((i) => waitsForMe(i)).length,
)
const waitingForMeItems = computed(() =>
  items.value.filter((i) => waitsForMe(i)),
)
const activeLeadItem = computed<BridgeItem | null>(() => {
  const pin = pinnedEdit.value
  if (pin && pin.surface === 'lead' && (pin.hasFocus || pin.hasWords)) {
    const live = waitingForMeItems.value.find((i) => i.id === pin.item.id)
    return pinnedCardLostMyTurn(pin, live) ? pin.item : (live ?? pin.item)
  }
  return waitingForMeItems.value[0] ?? null
})
const leadPinnedAnsweredElsewhere = computed(() => {
  const pin = pinnedEdit.value
  if (!pin || pin.surface !== 'lead' || !(pin.hasFocus || pin.hasWords)) return false
  return pinnedCardLostMyTurn(pin, waitingForMeItems.value.find((i) => i.id === pin.item.id))
})
const extraLeadItems = computed(() => {
  if (notingPause.value) return waitingForMeItems.value
  const lead = activeLeadItem.value
  if (!lead) return waitingForMeItems.value
  return waitingForMeItems.value.filter((i) => i.id !== lead.id)
})
const workingRooms = computed(() =>
  state.rooms.filter((r) => r.roomKind === 'working'),
)
const stoppedWorkingRooms = computed(() =>
  workingRooms.value.filter((r) => Boolean(r.workingPaused)),
)
const isServerAdmin = computed(() => {
  if (!state.me) return false
  const sv = state.servers.find((s) => s.id === state.currentServerId)
  if (sv && sv.ownerUserId === state.me.id) return true
  const m = state.registry.find((x) => x.userId === state.me!.id)
  return m?.role === 'owner' || m?.role === 'admin'
})
function hasMyStop(r: Room): boolean {
  return Boolean(state.me && (r.stops ?? []).some((s) => s.userId === state.me!.id))
}
function canLiftStop(r: Room): boolean {
  if (!r.workingPaused || !state.me) return false
  if (hasMyStop(r)) return true
  return (r.stops ?? []).length === 0 && isServerAdmin.value
}
function stoppersText(r: Room): string {
  const list = r.stops ?? []
  if (!list.length) return `#${r.name} stopped`
  const names = list.map((s) => s.name || 'someone')
  if (names.length === 1) return `#${r.name} stopped by ${names[0]}`
  return `#${r.name} stopped by ${names.join(', ')}`
}
const roomsMissingMyStop = computed(() =>
  workingRooms.value.filter((r) => !hasMyStop(r)),
)
const anyUnpausedWorkingRoom = computed(() =>
  workingRooms.value.some((r) => !r.workingPaused),
)
const bridgeStopLabel = computed(() =>
  anyUnpausedWorkingRoom.value ? 'Stop' : 'Stop too',
)
const bridgeStoppedSummary = computed(() => {
  const n = stoppedWorkingRooms.value.length
  if (n === 0) return ''
  if (n === 1) return `Agents stopped in #${stoppedWorkingRooms.value[0].name}`
  return `Agents stopped in ${n} rooms`
})

async function stopAllWorkingRooms() {
  const targets = roomsMissingMyStop.value
  if (!targets.length || stopBusy.value) return
  stopBusy.value = true
  stopErr.value = ''
  const failed: string[] = []
  try {
    for (const r of targets) {
      try {
        await actions.updateRoomWork(r.id, { workingPaused: true })
      } catch (e) {
        const msg = (e as Error).message || 'failed'
        failed.push(`#${r.name} (${msg})`)
      }
    }
    if (failed.length) {
      stopErr.value = `Could not stop ${failed.join(', ')}.`
    }
  } finally {
    stopBusy.value = false
  }
}

async function resumeOneWorkingRoom(r: Room) {
  if (!canLiftStop(r) || stopBusy.value) return
  stopBusy.value = true
  stopErr.value = ''
  try {
    await actions.updateRoomWork(r.id, { workingPaused: false })
  } catch (e) {
    const msg = (e as Error).message || 'failed'
    stopErr.value = `Could not resume #${r.name} (${msg}).`
  } finally {
    stopBusy.value = false
  }
}

function displayTaskFor(i: BridgeItem | null | undefined): TaskView | null {
  if (!i?.taskId) return null
  const live = i.roomId ? state.tasks[i.roomId]?.find((t) => t.id === i.taskId) : undefined
  return live ?? loadedTasks[i.taskId] ?? null
}

async function ensureTaskLoaded(i: BridgeItem | null | undefined) {
  if (!i?.taskId) return
  const tid = i.taskId
  if (taskLoading[tid]) return
  taskLoading[tid] = true
  taskErrors[tid] = ''
  try {
    loadedTasks[tid] = await api.getTask(tid)
  } catch (e) {
    taskErrors[tid] = (e as Error).message || 'Could not load task.'
  } finally {
    taskLoading[tid] = false
  }
}

watch([activePopCard, item], ([pCard, sCard]) => {
  if (pCard?.taskId) void ensureTaskLoaded(pCard)
  if (sCard?.taskId) void ensureTaskLoaded(sCard)
})

watch(() => state.tasks, () => {
  if (serverOpen.value) void readOpen()
}, { deep: true })

function clearAdvanceTimer() {
  if (advanceTimer) {
    clearTimeout(advanceTimer)
    advanceTimer = undefined
  }
}

function stepPopCard(delta: number) {
  if (popCards.value.length <= 1) return
  clearAdvanceTimer()
  notingPause.value = false
  cardIndex.value = (cardIndex.value + delta + popCards.value.length) % popCards.value.length
  clearReplySentNote()
  clearAnswerErr()
  answerConflict.value = null
  clearPinnedEdit()
}

function cardFreshnessMs(c: CardView): number {
  let maxMs = Date.parse(c.updatedAt || '') || 0
  if (c.notifiedAt) {
    const t = Date.parse(c.notifiedAt)
    if (t > maxMs) maxMs = t
  }
  for (const a of c.answers ?? []) {
    const t = Date.parse(a.at || '')
    if (t > maxMs) maxMs = t
  }
  return maxMs
}

function isFresherCard(candidate: CardView, current: CardView): boolean {
  const cRev = candidate.rev ?? 0
  const curRev = current.rev ?? 0
  if (cRev !== curRev) return cRev > curRev
  const cUpd = Date.parse(candidate.updatedAt || '') || 0
  const curUpd = Date.parse(current.updatedAt || '') || 0
  if (cUpd !== curUpd) return cUpd > curUpd
  return cardFreshnessMs(candidate) > cardFreshnessMs(current)
}

function findLiveCard(cardId: string): CardView | null {
  if (!cardId) return null
  let best: CardView | null = null
  const consider = (c?: CardView | null) => {
    if (!c || c.id !== cardId) return
    if (!best || isFresherCard(c, best)) best = c
  }
  const board = serverOpen.value
  if (board) {
    for (const group of [board.waitsForYou, board.stuck, board.working, board.finishedWeek]) {
      for (const o of group ?? []) {
        if (o.kind === 'card' && o.id === cardId && o.card) consider(o.card)
      }
    }
  }
  for (const list of Object.values(state.cards)) {
    for (const c of list ?? []) {
      if (c.id === cardId) consider(c)
    }
  }
  return best
}

function matchesMySavedAnswer(card: CardView, choice: string, note: string): boolean {
  const meId = state.me?.id
  if (!meId) return false
  const myAns = (card.answers ?? []).find((a) => a.byId === meId)
  if (!myAns) return false
  return (myAns.choice ?? '').trim() === choice.trim() && (myAns.note ?? '').trim() === note.trim()
}

function syncNotedWithFreshCard(fresh: CardView | null) {
  const noted = lastNoted.value
  if (!noted || !fresh || fresh.id !== noted.card.id) return
  if ((fresh.rev ?? 0) < (noted.card.rev ?? 0)) return
  const meId = state.me?.id
  const myAns = meId ? (fresh.answers ?? []).find((a) => a.byId === meId) : undefined
  const sameAnswer = Boolean(
    myAns
    && (myAns.choice ?? '') === (noted.choice ?? '')
    && (myAns.note ?? '') === (noted.note ?? '')
    && (!noted.at || !myAns.at || myAns.at === noted.at),
  )
  if (!sameAnswer || fresh.state === 'withdrawn') {
    clearAdvanceTimer()
    notingPause.value = false
    undoErr.value = null
    lastNoted.value = null
    return
  }
  if (fresh.notifiedAt) {
    if (undoErr.value?.cardId === noted.card.id && !undoErr.value.isNetwork) {
      lastNoted.value = { ...noted, card: fresh }
    } else {
      clearAdvanceTimer()
      notingPause.value = false
      if (undoErr.value?.cardId === noted.card.id) undoErr.value = null
      lastNoted.value = null
    }
  }
}

function isCardCurrentlyShown(cardId: string): boolean {
  if (!cardId) return false
  const pin = pinnedEdit.value
  if (pin && (pin.hasFocus || pin.hasWords) && pin.item.card?.id !== cardId) {
    return false
  }
  if (cardOpen.value) {
    return activePopCard.value?.card?.id === cardId
  }
  if (activePanelItem.value) {
    return activePanelItem.value.card?.id === cardId
  }
  return activeLeadItem.value?.card?.id === cardId
}

function settleLateAnswerQuietly(
  updated: CardView,
  att: { cardId: string; choice: string; note: string; done?: () => void },
) {
  pendingAttempt.value = null
  if (state.me?.id) clearCardDraft(state.me.id, updated.id)
  if (answerErr.value?.itemId === `open-card-${updated.id}`) {
    clearAnswerErr()
  }
  undoErr.value = null
  applyCardLocally(updated)
  const myAns = (updated.answers ?? []).find((a) => a.byId === state.me?.id)
  lastNoted.value = {
    card: updated,
    choice: myAns?.choice ?? att.choice,
    note: myAns?.note ?? att.note,
    at: myAns?.at || new Date().toISOString(),
    owner: updated.owner,
  }
}

function completeAsNoted(updated: CardView, fallbackChoice: string, fallbackNote: string, done?: () => void) {
  pendingAttempt.value = null
  done?.()
  clearPinnedEdit()
  clearAnswerErr()
  undoErr.value = null
  answerConflict.value = null
  applyCardLocally(updated)
  const myAns = (updated.answers ?? []).find((a) => a.byId === state.me?.id)
  lastNoted.value = {
    card: updated,
    choice: myAns?.choice ?? fallbackChoice,
    note: myAns?.note ?? fallbackNote,
    at: myAns?.at || new Date().toISOString(),
    owner: updated.owner,
  }
  notingPause.value = true
  void readOpen()
  advanceTimer = setTimeout(() => {
    advanceAfterNoted()
  }, 1500)
}

function reconcilePendingAttempt() {
  const att = pendingAttempt.value
  if (!att) return
  const fresh = findLiveCard(att.cardId)
  if (!fresh) return
  if (matchesMySavedAnswer(fresh, att.choice, att.note)) {
    if (isCardCurrentlyShown(att.cardId)) {
      completeAsNoted(fresh, att.choice, att.note, att.done)
    } else {
      settleLateAnswerQuietly(fresh, att)
    }
  }
}

watch(
  () => (lastNoted.value ? findLiveCard(lastNoted.value.card.id) : null),
  (fresh) => {
    if (fresh) syncNotedWithFreshCard(fresh)
  },
)

watch(
  () => (pendingAttempt.value ? findLiveCard(pendingAttempt.value.cardId) : null),
  (fresh) => {
    if (fresh && !answerBusy.value) reconcilePendingAttempt()
  },
)

function applyCardLocally(updated: CardView) {
  if (!serverOpen.value) return
  const meId = state.me?.id ?? ''
  const updateList = (arr: OpenBoard['waitsForYou']) =>
    arr.map((o) => {
      if (o.kind !== 'card' || o.id !== updated.id) return o
      const stillWaitsOnMe =
        updated.state === 'open' &&
        (updated.waitingOnIds ?? []).includes(meId) &&
        !(updated.answers ?? []).some((a) => a.byId === meId)
      return {
        ...o,
        state: updated.state,
        countsOnBadge: stillWaitsOnMe,
        pendingUndo: Boolean(updated.pendingUntil),
        card: updated,
      }
    })
  const prevWaitingCount = serverOpen.value.waitsForYou.filter((o) => o.countsOnBadge).length
  const waitsForYou = updateList(serverOpen.value.waitsForYou)
  const waitingCount = waitsForYou.filter((o) => o.countsOnBadge).length
  const nextBoard: OpenBoard = {
    ...serverOpen.value,
    waitingCount,
    waitsForYou,
  }
  serverOpen.value = nextBoard
  if (state.openScope === 'server') {
    state.openBoard = nextBoard
  }
  const delta = waitingCount - prevWaitingCount
  if (delta !== 0) {
    state.openAllWaitingCount = Math.max(0, state.openAllWaitingCount + delta)
  }
}

function advanceAfterNoted() {
  clearAdvanceTimer()
  notingPause.value = false
  // The item that was just answered is done; clear it so popCards recomputes
  // the remaining waiting items for this chair/crew/board.
  itemId.value = ''
  if (popCards.value.length > 0) {
    cardIndex.value = 0
    if (!cardOpen.value && (placeId.value || crewName.value || waiterName.value)) {
      itemId.value = popCards.value[0].id
    }
  } else {
    // After the last one, close the panel by itself; Undo stays reachable in the Bridge bar.
    cardOpen.value = false
    placeId.value = ''
    crewName.value = ''
    waiterName.value = ''
    camera()
  }
}

const answerConflict = ref<{
  freshCard: CardView
  choice: string
  note: string
  label: string
  kind: 'answer' | 'undo'
  done?: () => void
} | null>(null)

watch([items, activePanelItem, notingPause, answerConflict], () => {
  if (itemId.value && !item.value && !activePanelItem.value && !notingPause.value && !answerConflict.value) {
    itemId.value = ''
  }
})

function formatOtherDeviceAnswer(card: CardView): string {
  const ans = (card.answers ?? []).find((a) => a.byId === state.me?.id)
  if (!ans) return 'Your answer was taken back on another device.'
  const choice = ans.choice && ans.note
    ? `${ans.choice} ("${ans.note}")`
    : (ans.choice || ans.note || '')
  return choice
    ? `You already answered this on another device: ${choice}`
    : 'You already answered this on another device.'
}

function conflictCardFromError(e: unknown): CardView | null {
  const err = e as { status?: number; data?: { code?: string; card?: CardView } } | undefined
  if (err?.status !== 409 || err.data?.code !== 'answer_changed' || !err.data.card) return null
  return err.data.card
}

async function onAnswerCard(payload: { card: CardView; choice: string; note: string; done?: () => void }) {
  if (answerBusy.value) return
  answerBusy.value = true
  clearAnswerErr()
  answerConflict.value = null
  clearAdvanceTimer()
  pendingAttempt.value = {
    cardId: payload.card.id,
    choice: payload.choice.trim(),
    note: payload.note.trim(),
    done: payload.done,
  }
  try {
    const existing = (payload.card.answers ?? []).find((a) => a.byId === state.me?.id)
    const updated = await actions.answerCard(payload.card.id, payload.card.rev, payload.choice, payload.note, existing?.at ?? '')
    completeAsNoted(updated, payload.choice, payload.note, payload.done)
  } catch (e) {
    const freshCard = conflictCardFromError(e)
    if (freshCard) {
      if (matchesMySavedAnswer(freshCard, payload.choice, payload.note)) {
        completeAsNoted(freshCard, payload.choice, payload.note, payload.done)
        return
      }
      pendingAttempt.value = null
      clearPinnedEdit()
      applyCardLocally(freshCard)
      syncNotedWithFreshCard(freshCard)
      answerConflict.value = {
        freshCard,
        choice: payload.choice,
        note: payload.note,
        label: formatOtherDeviceAnswer(freshCard),
        kind: 'answer',
        done: payload.done,
      }
      void readOpen()
    } else {
      const alreadySaved = findLiveCard(payload.card.id)
      if (alreadySaved && matchesMySavedAnswer(alreadySaved, payload.choice, payload.note)) {
        completeAsNoted(alreadySaved, payload.choice, payload.note, payload.done)
        return
      }
      setAnswerErr(`open-card-${payload.card.id}`, (e as Error).message || 'Could not save answer.')
      void readOpen()
    }
  } finally {
    answerBusy.value = false
  }
}

async function confirmBridgeChange() {
  const cur = answerConflict.value
  if (!cur || answerBusy.value) return
  const existing = (cur.freshCard.answers ?? []).find((a) => a.byId === state.me?.id)
  answerBusy.value = true
  clearAnswerErr()
  pendingAttempt.value = {
    cardId: cur.freshCard.id,
    choice: cur.choice.trim(),
    note: cur.note.trim(),
    done: cur.done,
  }
  try {
    const updated = await actions.answerCard(cur.freshCard.id, cur.freshCard.rev, cur.choice, cur.note, existing?.at ?? '')
    completeAsNoted(updated, cur.choice, cur.note, cur.done)
  } catch (e) {
    const newer = conflictCardFromError(e)
    if (newer) {
      if (matchesMySavedAnswer(newer, cur.choice, cur.note)) {
        completeAsNoted(newer, cur.choice, cur.note, cur.done)
        return
      }
      pendingAttempt.value = null
      applyCardLocally(newer)
      syncNotedWithFreshCard(newer)
      answerConflict.value = { ...cur, freshCard: newer, label: formatOtherDeviceAnswer(newer) }
    } else {
      answerConflict.value = null
      setAnswerErr(`open-card-${cur.freshCard.id}`, (e as Error).message || 'Could not save answer.')
    }
    void readOpen()
  } finally {
    answerBusy.value = false
  }
}

async function onUndoCard(card: CardView) {
  if (answerBusy.value) return
  answerBusy.value = true
  clearAnswerErr()
  undoErr.value = null
  answerConflict.value = null
  clearAdvanceTimer()
  notingPause.value = false
  try {
    const existing = (card.answers ?? []).find((a) => a.byId === state.me?.id)
    const updated = await actions.undoCardAnswer(card.id, card.rev, existing?.at ?? '')
    applyCardLocally(updated)
    lastNoted.value = null
    await readOpen()
    // Re-open the restored card so the person can pick again.
    // On a phone when the room picture is hidden, stay in the list/panel view so the card never opens inside the hidden room.
    const restoredId = `open-card-${updated.id}`
    if (items.value.some((i) => i.id === restoredId)) {
      await go({ item: restoredId, pop: !isPhoneViewport() || mobileShowRoom.value })
    }
  } catch (e) {
    const freshCard = conflictCardFromError(e)
    if (freshCard) {
      clearPinnedEdit()
      applyCardLocally(freshCard)
      if (lastNoted.value?.card.id === card.id) {
        clearAdvanceTimer()
        notingPause.value = false
        undoErr.value = null
        lastNoted.value = null
      }
      answerConflict.value = {
        freshCard,
        choice: '',
        note: '',
        label: formatOtherDeviceAnswer(freshCard),
        kind: 'undo',
      }
      void readOpen()
    } else {
      const { message: msg, isNetwork } = friendlyUndoError(e)
      if (lastNoted.value?.card.id === card.id) {
        undoErr.value = { cardId: card.id, message: msg, isNetwork }
      } else {
        setAnswerErr(`open-card-${card.id}`, msg)
      }
      void readOpen()
    }
  } finally {
    answerBusy.value = false
  }
}

function onLater() {
  // "Later" sends nothing. Move to next item if there is one, otherwise close.
  clearAdvanceTimer()
  notingPause.value = false
  clearAnswerErr()
  if (popCards.value.length > 1) {
    stepPopCard(1)
  } else {
    closeCard()
  }
}

function onSendListReply(payload: { item: BridgeItem; text: string; done?: () => void }) {
  const c = payload.item
  const r = generalRoom.value
  const text = payload.text.trim()
  if (!c || !r || !c.ownerSlug || !text) return
  const body = `@${c.ownerSlug}, about "${c.title}": ${text}`
  const prevMsgs = state.messages[r.id] ?? []
  const minNum = prevMsgs.reduce((acc, m) => Math.max(acc, m.num ?? 0), 0)
  const prevLen = prevMsgs.length
  const ok = actions.sendToRoom(r.id, body)
  if (ok) {
    payload.done?.()
    clearPinnedEdit()
    const nowMsgs = state.messages[r.id] ?? []
    const last = nowMsgs.length > prevLen ? nowMsgs[nowMsgs.length - 1] : null
    const localId = last && last.id.startsWith('local-') && last.body === body ? last.id : ''
    pendingListReply.value = {
      itemId: c.id,
      roomId: r.id,
      rawText: text,
      body,
      minNum,
      sentAtMs: Date.now(),
      localId,
    }
    // Wait for server echo before saying "Sent, waiting for the list."
    setReplySentNote(c.id, 'Sending…')
  } else {
    pendingListReply.value = null
    setReplySentNote(c.id, state.sendError || 'Could not send right now.')
  }
}

watch(
  () => {
    const p = pendingListReply.value
    if (!p) return null
    const msgs = state.messages[p.roomId] ?? []
    const confirmed = msgs.some(
      (m) =>
        !m.id.startsWith('local-') &&
        m.senderId === state.me?.id &&
        m.body === p.body &&
        ((m.num ?? 0) > p.minNum || Date.parse(m.ts) >= p.sentAtMs - 5000),
    )
    if (confirmed) return { itemId: p.itemId, roomId: p.roomId, rawText: p.rawText, failedLocalId: '', state: 'sent' as const }
    const failedLocalId =
      p.localId && state.unsentIds[p.localId]
        ? p.localId
        : (msgs.find((m) => m.id.startsWith('local-') && Boolean(state.unsentIds[m.id]) && m.body === p.body)?.id ?? '')
    if (failedLocalId) {
      return { itemId: p.itemId, roomId: p.roomId, rawText: p.rawText, failedLocalId, state: 'failed' as const }
    }
    return null
  },
  (settled) => {
    if (!settled) return
    pendingListReply.value = null
    if (settled.state === 'sent') {
      // Never say "answered" when only a chat message went out.
      setReplySentNote(settled.itemId, 'Sent, waiting for the list.')
    } else {
      const uid = state.me?.id ?? ''
      const draftKey = `list:${settled.itemId}`
      const cur = uid ? loadCardDraft(uid, draftKey) : ''
      if (!cur.trim()) {
        if (uid) saveCardDraft(uid, draftKey, settled.rawText)
        listDraftSyncSeq.value += 1
        dismissUnsentListReply(settled.itemId)
        setReplySentNote(settled.itemId, 'Not sent. Your words are back in the box.')
      } else {
        const prevKept = unsentListReplies.value[settled.itemId] ?? ''
        unsentListReplies.value = {
          ...unsentListReplies.value,
          [settled.itemId]: prevKept ? `${prevKept}\n${settled.rawText}` : settled.rawText,
        }
        setReplySentNote(settled.itemId, 'Not sent. Your words are kept below.')
      }
      if (settled.failedLocalId) {
        actions.dismissUnsent(settled.failedLocalId)
        if (state.unsentIds[settled.failedLocalId]) {
          delete state.unsentIds[settled.failedLocalId]
        }
        const list = state.messages[settled.roomId]
        if (list) {
          const idx = list.findIndex((m) => m.id === settled.failedLocalId)
          if (idx !== -1) list.splice(idx, 1)
        }
      }
    }
  },
)

function onTaskJumpSource(i: BridgeItem, messageId: string) {
  if (i.openItem) {
    void actions.openOpenItem({ ...i.openItem, sourceMessageId: messageId })
  }
}

// --- walking around -------------------------------------------------------
const room = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
const panelAnswerRef = ref<InstanceType<typeof BridgeAnswerPanel> | null>(null)
const panelAutoFocus = ref(false)
const view = ref({ transform: '', scale: 1, tx: 0, ty: 0, w: 800, h: 540 })

function isPhoneViewport(): boolean {
  if (typeof window !== 'undefined') {
    if (typeof window.matchMedia === 'function') {
      return window.matchMedia('(max-width: 700px)').matches
    }
    if (window.innerWidth > 0) return window.innerWidth <= 700
  }
  return false
}

function camera() {
  const w = room.value?.clientWidth || 800
  const h = room.value?.clientHeight || 540
  let [x0, y0, x1, y1] = [40, 0, 1530, 1060]
  const who = seated.value.find((m) => m.name === crewName.value)
  if (who) [x0, y0, x1, y1] = [who.at[0] - 200, who.at[1] - 220, who.at[0] + 220, who.at[1] + 120]
  else if (waiterName.value) {
    const idx = waiters.value.findIndex((x) => sameName(x.name, waiterName.value))
    const ch = CHAIRS[Math.max(0, Math.min(idx, CHAIRS.length - 1))]
    const xs = ch.quad.map((p) => p[0]), ys = ch.quad.map((p) => p[1])
    ;[x0, y0, x1, y1] = [Math.min(...xs) - 180, Math.min(...ys) - 150, Math.max(...xs) + 180, Math.max(...ys) + 140]
  } else if (place.value) {
    const xs = place.value.quad.map((p) => p[0]), ys = place.value.quad.map((p) => p[1])
    const m = (Math.max(...xs) - Math.min(...xs)) * 0.14
    ;[x0, y0, x1, y1] = [Math.min(...xs) - m, Math.min(...ys) - m, Math.max(...xs) + m, Math.max(...ys) + m]
  }
  if (itemId.value) {
    const sxs = SCREEN.quad.map((p) => p[0]), sys = SCREEN.quad.map((p) => p[1])
    ;[x0, y0, x1, y1] = [Math.min(x0, ...sxs) - 30, Math.min(y0, ...sys) - 30, Math.max(x1, ...sxs) + 30, Math.max(y1, ...sys) + 30]
  }
  const k = Math.min(w / (x1 - x0), h / (y1 - y0), 4)
  const tx = w / 2 - (k * (x0 + x1)) / 2
  const ty = h / 2 - (k * (y0 + y1)) / 2
  view.value = { scale: k, tx, ty, w, h, transform: `translate(${tx}px, ${ty}px) scale(${k})` }
}

const popStyle = computed(() => {
  const { scale: k, tx, ty, w, h } = view.value
  if (w <= 700) return {}
  let ax = 800, ay = 520
  const who = seated.value.find((m) => m.name === crewName.value)
  if (who) {
    ax = who.at[0]
    ay = who.at[1] - 70
  } else if (waiterName.value) {
    const idx = waiters.value.findIndex((x) => sameName(x.name, waiterName.value))
    const ch = CHAIRS[Math.max(0, Math.min(idx, CHAIRS.length - 1))]
    ax = ch.tag[0]
    ay = ch.tag[1] - 80
  } else if (place.value) {
    ax = place.value.tag[0]
    ay = place.value.tag[1] + 40
  }
  const sx = tx + ax * k
  const sy = ty + ay * k
  const popW = Math.min(390, Math.max(260, w - 28))
  const left = sx + 28 + popW <= w - 14
    ? Math.max(14, sx + 28)
    : Math.max(14, Math.min(w - popW - 14, sx - popW - 28))
  const top = Math.max(14, Math.min(h - 280, sy - 44))
  return { left: `${Math.round(left)}px`, top: `${Math.round(top)}px`, width: `${Math.round(popW)}px` }
})

function onto(p: Place) {
  const [w, h] = p.flat!, [a, b, , d] = p.quad
  const m = [(b[0] - a[0]) / w, (b[1] - a[1]) / w, (d[0] - a[0]) / h, (d[1] - a[1]) / h, a[0], a[1]]
  return { width: w + 'px', height: h + 'px', transform: `matrix(${m.join()})` }
}
async function go(to: { place?: PlaceId; crew?: string; waiter?: string; item?: string; pop?: boolean } = {}) {
  clearAdvanceTimer()
  notingPause.value = false
  placeId.value = to.place ?? ''
  crewName.value = to.crew ?? ''
  waiterName.value = to.waiter ?? ''
  itemId.value = to.item ?? ''
  cardIndex.value = 0
  clearReplySentNote()
  clearAnswerErr()
  answerConflict.value = null
  clearPinnedEdit()
  const phone = isPhoneViewport()
  // On desktop (> 700px), clicking a chair, crew figure, or board opens in the
  // right column so the room picture, screen, and raised hands stay visible.
  // On phone (<= 700px), the bottom sheet lives inside the room picture, so
  // open it only while "Show room" is active.
  cardOpen.value = Boolean(to.pop && phone && mobileShowRoom.value && (to.place || to.crew || to.waiter || to.item))
  if (!cardOpen.value && to.pop && !itemId.value && (to.waiter || to.crew) && popCards.value.length > 0) {
    itemId.value = popCards.value[0].id
  }
  panelAutoFocus.value = Boolean(!cardOpen.value && to.pop && itemId.value)
  camera()
  await nextTick()
  if (!cardOpen.value) {
    panel.value?.scrollTo?.(0, 0)
    if (!panelAutoFocus.value) {
      panel.value?.querySelector<HTMLElement>('h2')?.focus()
    }
  }
}
const open = (i: BridgeItem, fromRoom = false) =>
  go({ place: placeId.value || (crewName.value ? undefined : i.level), crew: crewName.value, waiter: waiterName.value, item: i.id, pop: fromRoom })
function closeCard() {
  clearAdvanceTimer()
  notingPause.value = false
  cardOpen.value = false
  go()
}
function back() {
  if (cardOpen.value) {
    closeCard()
    return
  }
  if (item.value || itemId.value) go({ place: placeId.value || undefined, crew: crewName.value, waiter: waiterName.value })
  else if (waiterName.value) go({ place: 'waiting' })
  else if (placeId.value || crewName.value) go()
}
watch(mobileShowRoom, (showing) => {
  if (!showing && cardOpen.value) cardOpen.value = false
})
function onRoomBackdropClick(e: MouseEvent) {
  const t = e.target as HTMLElement | null
  if (!t) return
  if (t.closest('.cm-bridge-pop') || t.closest('.cm-bridge-undo-bar') || t.closest('polygon') || t.closest('.cm-bridge-flat') || t.closest('.cm-bridge-who') || t.closest('.cm-bridge-tag')) return
  if (cardOpen.value || placeId.value || crewName.value || waiterName.value || itemId.value) closeCard()
}

// --- staying current (focus + every 30 s) ---------------------------------
const EVERY = 30_000
let reads = 0
let openReads = 0
let activeController: AbortController | null = null

async function readOpen() {
  const serverId = state.currentServerId
  if (!serverId || !state.me) return
  const mine = ++openReads
  try {
    const board = await api.meOpen(serverId)
    if (mine !== openReads || state.currentServerId !== serverId) return
    serverOpen.value = board
    openReadOk.value = true
    if (state.openScope === 'server') {
      state.openBoard = board
    }
    if (lastNoted.value) syncNotedWithFreshCard(findLiveCard(lastNoted.value.card.id))
    if (!answerBusy.value) reconcilePendingAttempt()
  } catch {
    if (mine !== openReads || state.currentServerId !== serverId) return
    openReadOk.value = false
  }
}

async function read() {
  const mine = ++reads
  const serverId = state.currentServerId
  activeController?.abort()
  const controller = new AbortController()
  activeController = controller
  let timer: ReturnType<typeof setTimeout> | undefined
  const tooSlow = new Promise<BridgeList>((done) => {
    timer = setTimeout(() => {
      controller.abort()
      done(UNREADABLE)
    }, BRIDGE_FETCH_TIMEOUT_MS)
  })
  void readOpen()
  const next = await Promise.race([loadBridge(controller.signal).catch(() => UNREADABLE), tooSlow])
  clearTimeout(timer)
  if (mine !== reads || state.currentServerId !== serverId) return
  rawList.value = next
}
const readIfSeen = () => { if (document.visibilityState === 'visible') void read() }
const readOnFocus = () => { void read() }

watch(() => state.currentServerId, () => {
  rawList.value = null
  serverOpen.value = null
  openReadOk.value = false
  placeId.value = ''
  crewName.value = ''
  waiterName.value = ''
  itemId.value = ''
  cardOpen.value = false
  lastNoted.value = null
  undoErr.value = null
  pendingAttempt.value = null
  clearReplySentNote()
  clearAnswerErr()
  clearAdvanceTimer()
  camera()
  void read()
  if (generalRoom.value) actions.ensureRoomSubscribed(generalRoom.value.id)
})

watch(generalRoom, (r) => {
  if (r) actions.ensureRoomSubscribed(r.id)
}, { immediate: true })

watch(() => state.openBoard, (b) => {
  if (!b || !state.currentServerId) return
  if (b.serverId && b.serverId !== state.currentServerId) return
  if (!b.serverId) {
    const mine = (b.waitsForYou ?? []).filter((o) => o.serverId === state.currentServerId)
    serverOpen.value = {
      ...b,
      serverId: state.currentServerId,
      waitsForYou: mine,
      waitingCount: mine.filter((o) => o.countsOnBadge !== false).length,
      stuck: (b.stuck ?? []).filter((o) => o.serverId === state.currentServerId),
      working: (b.working ?? []).filter((o) => o.serverId === state.currentServerId),
      finishedWeek: (b.finishedWeek ?? []).filter((o) => o.serverId === state.currentServerId),
    }
  } else {
    serverOpen.value = b
  }
})

let clock: ReturnType<typeof setInterval> | undefined
let sizes: ResizeObserver | undefined
onMounted(() => {
  camera()
  if (typeof ResizeObserver !== 'undefined' && room.value) {
    sizes = new ResizeObserver(camera)
    sizes.observe(room.value)
  }
  void read()
  clock = setInterval(readIfSeen, EVERY)
  document.addEventListener('visibilitychange', readIfSeen)
  window.addEventListener('focus', readOnFocus)
})
const activeVoiceCardKey = computed(() => {
  if (cardOpen.value) return activePopCard.value?.id || ''
  if (activePanelItem.value) return activePanelItem.value.id
  return activeLeadItem.value?.id || ''
})
watch(
  activeVoiceCardKey,
  (k) => {
    state.activeVoiceCardKey = k
  },
  { immediate: true },
)

const keptClosedCardTalks = computed(() => {
  const byId = new Map(items.value.map((i) => [i.id, i]))
  const out: Array<{ key: string; text: string; title: string; roomId: string; roomName: string; cardId?: string; agentHandle?: string; spoken: boolean; disabledReason?: string }> = []
  const panelShowingCard = !notingPause.value && !answerConflict.value
  for (const [key, raw] of Object.entries(state.cardTalkDrafts)) {
    const text = (raw ?? '').trim()
    if (!text) continue
    const live = byId.get(key)
    const stillOpen = Boolean(live && (!live.card || live.card.state === 'open'))
    if (stillOpen && panelShowingCard) continue
    if (activeVoiceCardKey.value === key && live && panelShowingCard) continue
    const meta = state.cardTalkMeta[key]
    const roomId = meta?.roomId || generalRoom.value?.id || ''
    const r = state.rooms.find((x) => x.id === roomId)
    let disabledReason = ''
    if (r?.workingPaused) disabledReason = `Agents are stopped in #${r.name}.`
    else if (r?.peopleOnly) disabledReason = `#${r.name} is people only.`
    else if (r && (r.canWrite === false || r.writeMode === 'read' || r.writeMode === 'react')) {
      disabledReason = `#${r.name} is read only.`
    }
    out.push({
      key,
      text,
      title: meta?.title || 'Card',
      roomId,
      roomName: meta?.roomName || r?.name || generalRoom.value?.name || 'general',
      cardId: meta?.cardId,
      agentHandle: meta?.agentHandle,
      spoken: Boolean(state.cardTalkSpoken[key]),
      disabledReason,
    })
  }
  return out
})

const keptSendErr = ref('')
function sendKeptCardTalk(entry: { key: string; text: string; title: string; roomId: string; roomName: string; cardId?: string; agentHandle?: string; disabledReason?: string }) {
  keptSendErr.value = ''
  if (!entry.roomId || !entry.text) return
  if (entry.disabledReason) {
    keptSendErr.value = entry.disabledReason
    return
  }
  let body = entry.text
  if (!entry.cardId) {
    const prefix = entry.agentHandle ? `@${entry.agentHandle} ` : ''
    body = `${prefix}About: ${entry.title} - ${entry.text}`
  }
  const ok = actions.sendToRoom(entry.roomId, body, {
    spoken: Boolean(state.cardTalkSpoken[entry.key]),
    aboutCardId: entry.cardId,
    aboutCardTitle: entry.title,
    cardTalk: true,
  })
  if (ok) {
    actions.clearCardTalkDraft(entry.key)
  } else {
    keptSendErr.value = state.sendError || 'Could not send right now.'
  }
}

function openAboutCardFromTalk(card: { id: string; title: string }) {
  const match = items.value.find((i) => i.card?.id === card.id)
  if (match) {
    void open(match, false)
    return
  }
  actions.openCardById(card.id)
}

onBeforeUnmount(() => {
  state.activeVoiceCardKey = ''
  reads++
  openReads++
  activeController?.abort()
  activeController = null
  clearAdvanceTimer()
  if (undoTickTimer) clearInterval(undoTickTimer)
  clearInterval(clock)
  document.removeEventListener('visibilitychange', readIfSeen)
  window.removeEventListener('focus', readOnFocus)
  sizes?.disconnect()
})
</script>

<template>
  <section class="cm-main cm-bridge" @keydown.esc="back">
    <header class="cm-roomhead cm-bridge-head">
      <span class="h">✦ Bridge</span>
      <span v-if="list?.sample" class="topic">Made-up cards and people</span>
      <div class="cm-bridge-head-ctl">
        <button
          v-if="workingRooms.length && (roomsMissingMyStop.length || stopErr)"
          type="button"
          class="cm-btn xs danger cm-bridge-stop-btn"
          :disabled="stopBusy || !roomsMissingMyStop.length"
          @click="stopAllWorkingRooms"
        >{{ bridgeStopLabel }}</button>
        <button
          type="button"
          class="cm-btn xs alt cm-bridge-mobile-toggle"
          @click="mobileShowRoom = !mobileShowRoom"
        >{{ mobileShowRoom ? 'Back to list' : 'Show room' }}</button>
      </div>
    </header>

    <div v-if="stoppedWorkingRooms.length || stopErr" class="cm-bridge-stopped-strip" role="status">
      <span v-if="bridgeStoppedSummary" class="cm-bridge-stopped-msg">{{ bridgeStoppedSummary }}</span>
      <span v-if="stopErr" class="cm-err-inline" role="alert">{{ stopErr }}</span>
      <template v-for="r in stoppedWorkingRooms" :key="'stop-' + r.id">
        <button
          v-if="canLiftStop(r)"
          type="button"
          class="cm-btn xs alt cm-bridge-resume-btn"
          :data-room-id="r.id"
          :disabled="stopBusy"
          @click="resumeOneWorkingRoom(r)"
        >Resume #{{ r.name }}</button>
        <span v-else class="cm-bridge-stopped-by">{{ stoppersText(r) }}</span>
      </template>
    </div>

    <div class="cm-bridge-grid" :class="{ 'mobile-room': mobileShowRoom }">
      <div class="cm-bridge-room-col">
        <!-- The picture. Everything in it is in the panel too, which is what keyboards and screen readers use. -->
        <div
          ref="room"
          class="cm-bridge-room"
          :class="[list?.status, { near: placeId || crewName, 'has-pop': cardOpen }]"
          role="img"
          :aria-label="'The bridge. ' + headline"
          @click="onRoomBackdropClick"
        >
          <!-- Reachable kept-words bar when viewing the room on phone (panel is hidden while mobileShowRoom is active) -->
          <div
            v-if="mobileShowRoom && keptClosedCardTalks.length"
            class="cm-bridge-undo-bar cm-bridge-talk-kept"
            role="status"
            @click.stop
          >
            <div class="cm-bridge-talk-kept-copy">
              <strong>
                Your words about {{ keptClosedCardTalks[0].title }} are still here:
                <span v-if="keptClosedCardTalks[0].spoken" class="cm-spoken-tag" title="Transcribed from voice">by voice</span>
              </strong>
              <span class="cm-bridge-talk-kept-txt">{{ keptClosedCardTalks[0].text }}</span>
            </div>
            <div class="cm-bridge-talk-kept-acts">
              <button
                v-if="keptClosedCardTalks[0].roomId && !keptClosedCardTalks[0].disabledReason"
                type="button"
                class="cm-btn xs cm-bridge-talk-kept-send"
                @click="sendKeptCardTalk(keptClosedCardTalks[0])"
              >Send to #{{ keptClosedCardTalks[0].roomName }}</button>
              <button
                type="button"
                class="cm-btn xs alt"
                @click="actions.clearCardTalkDraft(keptClosedCardTalks[0].key)"
              >Discard</button>
            </div>
            <p v-if="keptClosedCardTalks[0].disabledReason" class="cm-hint">{{ keptClosedCardTalks[0].disabledReason }}</p>
            <p v-if="keptSendErr" class="cm-err" role="alert">{{ keptSendErr }}</p>
          </div>

          <!-- Reachable Undo bar when viewing the room on phone (desktop shows it in the right column) -->
          <div v-if="mobileShowRoom && !cardOpen && lastNoted && (canUndoNoted || undoErrForNoted)" class="cm-bridge-undo-bar cm-bridge-noted" role="status" @click.stop>
            <span>
              <strong>Noted:</strong>
              {{ lastNoted.choice || lastNoted.note }}
              <template v-if="lastNoted.owner"> · {{ lastNoted.owner }} hears this</template>
            </span>
            <button
              v-if="canUndoNoted"
              type="button"
              class="cm-btn xs alt cm-bridge-noted-undo"
              :disabled="answerBusy"
              @click="onUndoCard(lastNoted.card)"
            >{{ notedUndoSeconds > 0 ? `Undo (${notedUndoSeconds}s)` : 'Undo' }}</button>
            <button
              v-else-if="undoErrForNoted"
              type="button"
              class="cm-btn xs alt cm-bridge-noted-dismiss"
              @click="dismissUndoErr"
            >Dismiss</button>
            <p v-if="undoErrForNoted" class="cm-err cm-bridge-noted-err" role="alert">{{ undoErrForNoted }}</p>
          </div>

          <div class="cm-bridge-stage" :style="{ transform: view.transform, '--k': 1 / view.scale }">
            <img class="cm-bridge-pic" :src="roomImg" width="1600" height="1080" alt="" />
            <svg viewBox="0 0 1600 1080" aria-hidden="true">
              <polygon v-for="p in PLACES" :key="p.id" :points="p.quad.map((q) => q.join()).join(' ')" @click.stop="go({ place: p.id, pop: true })" />
              <polygon v-for="(w, n) in waiters.slice(0, CHAIRS.length)" :key="'c' + w.name" :data-chair="w.name" :points="CHAIRS[n].quad.map((q) => q.join()).join(' ')" @click.stop="go({ place: 'waiting', waiter: w.name, pop: true })" />
            </svg>

            <div class="cm-bridge-flat screen" :class="{ calm: list && isCalm(list) }" :style="onto(SCREEN)" @click.stop="go({ place: 'screen', pop: true })">
              <strong>{{ headline }}</strong><span>{{ footnote }}</span>
            </div>
            <div v-for="p in BOARDS" :key="p.id" class="cm-bridge-flat board" :class="[p.id, { some: at(p.id).length }]" :style="onto(p)" @click.stop="go({ place: p.id, pop: true })">
              <button v-for="i in at(p.id).slice(0, at(p.id).length > 4 ? 3 : 4)" :key="i.id" type="button" tabindex="-1" class="cm-bridge-note" :class="i.level" @click.stop="go({ place: p.id, item: i.id, pop: true })">{{ i.title }}</button>
              <span v-if="at(p.id).length > 4" class="cm-bridge-more">+{{ at(p.id).length - 3 }} more</span>
            </div>

            <img v-for="m in seated" :key="m.name" class="cm-bridge-who" :src="m.src" alt="" :style="{ left: m.x + 'px', top: m.y + 'px' }" @click.stop="go({ crew: m.name, pop: true })" />
            <span v-for="m in seated" :key="'n' + m.name" class="cm-bridge-name" :class="{ up: m.handUp }" :style="{ left: m.at[0] + 'px', top: m.at[1] + 'px' }">{{ seatedLabel(m) }}</span>
            <span v-if="crew.length > SPOTS.length" class="cm-bridge-name" :style="{ left: '820px', top: '930px' }">+{{ crew.length - SPOTS.length }} more</span>
            <span v-for="(w, n) in waiters.slice(0, CHAIRS.length)" :key="'w' + w.name" class="cm-bridge-name" :class="{ up: w.count }" :style="{ left: CHAIRS[n].tag[0] + 'px', top: CHAIRS[n].tag[1] + 'px' }">{{ w.me ? (w.count ? `you · ${w.count}` : 'you') : w.name }}</span>
            <button v-for="p in PLACES" :key="'t' + p.id" type="button" tabindex="-1" class="cm-bridge-tag" :class="[p.id, { some: flag(p.id) }]" :style="{ left: p.tag[0] + 'px', top: p.tag[1] + 'px' }" @click.stop="go({ place: p.id, pop: true })">
              {{ p.name }}<b v-if="flag(p.id)">{{ flag(p.id) }}</b>
            </button>
          </div>

          <!-- Anchored in-room card (desktop: at the clicked spot; phone: bottom sheet) -->
          <div
            v-if="cardOpen"
            class="cm-bridge-pop"
            :style="popStyle"
            role="dialog"
            :aria-label="title"
            @click.stop
            @keydown="(e) => popPanelRef?.onPanelKeydown(e)"
          >
            <div class="cm-bridge-pop-head">
              <div class="cm-bridge-pop-who">
                <strong>{{ title }}</strong>
                <span v-if="activePopCard && !notingPause" class="cm-bridge-pop-badge" :class="activePopCard.level">{{ LEVEL_NAME[activePopCard.level] }}</span>
                <span v-else-if="waiter?.me && !popCards.length" class="cm-bridge-pop-badge calm">All calm</span>
              </div>
              <div class="cm-bridge-pop-ctl">
                <template v-if="popCards.length > 1 && !notingPause">
                  <span class="cm-bridge-pop-idx">{{ cardIndex + 1 }} of {{ popCards.length }}</span>
                  <button type="button" class="cm-bridge-pop-btn" aria-label="Previous card" @click="stepPopCard(-1)">‹</button>
                  <button type="button" class="cm-bridge-pop-btn" aria-label="Next card" @click="stepPopCard(1)">›</button>
                </template>
                <button type="button" class="cm-bridge-pop-btn" aria-label="Close card" @click="closeCard">×</button>
              </div>
            </div>

            <!-- "Noted" + Undo banner stays reachable above the next question -->
            <div v-if="lastNoted && (notingPause || canUndoNoted || undoErrForNoted)" class="cm-bridge-noted" role="status">
              <div class="cm-bridge-noted-copy">
                <strong>Noted:</strong>
                <span>{{ lastNoted.choice || lastNoted.note }}</span>
                <span v-if="lastNoted.choice && lastNoted.note"> "{{ lastNoted.note }}"</span>
                <span class="cm-bridge-noted-meta">
                  <template v-if="shortTime(lastNoted.at)"> · {{ shortTime(lastNoted.at) }}</template>
                  <template v-if="lastNoted.owner"> · {{ lastNoted.owner }} hears this</template>
                </span>
              </div>
              <div class="cm-bridge-noted-actions">
                <button
                  v-if="canUndoNoted"
                  type="button"
                  class="cm-btn xs alt cm-bridge-noted-undo"
                  :disabled="answerBusy"
                  @click="onUndoCard(lastNoted.card)"
                >{{ notedUndoSeconds > 0 ? `Undo (${notedUndoSeconds}s)` : 'Undo' }}</button>
                <button
                  v-if="notingPause && remainingWaitingForMe > 0"
                  type="button"
                  class="cm-btn xs cm-bridge-next-btn"
                  @click="advanceAfterNoted"
                >Next ({{ remainingWaitingForMe }} left)</button>
              </div>
              <p v-if="undoErrForNoted" class="cm-err cm-bridge-noted-err" role="alert">{{ undoErrForNoted }}</p>
            </div>

            <div v-if="answerConflict" class="cm-qcard-conflict" role="alert">
              <div v-if="answerConflict.freshCard.title" class="cm-qcard-conflict-title"><strong>{{ answerConflict.freshCard.title }}</strong></div>
              <div class="cm-qcard-conflict-txt">{{ answerConflict.label }}</div>
              <div class="cm-qcard-conflict-actions">
                <button
                  v-if="answerConflict.kind === 'answer'"
                  type="button"
                  class="cm-btn xs cm-qcard-conflict-change"
                  :disabled="answerBusy"
                  @click="confirmBridgeChange"
                >Change</button>
                <button
                  type="button"
                  class="cm-btn xs alt cm-qcard-conflict-keep"
                  :disabled="answerBusy"
                  @click="answerConflict = null"
                >Keep it</button>
              </div>
            </div>

            <!-- Case 1: Specific card (question card, task, or shared-list item) -->
            <div
              v-if="activePopCard && !notingPause && !answerConflict"
              @focusin="onEditFocusIn('pop', activePopCard, $event)"
              @input="onEditInput('pop', activePopCard, $event)"
              @focusout="onEditFocusOut('pop', $event)"
            >
              <div v-if="popPinnedAnsweredElsewhere" class="cm-qcard-conflict" role="status">
                <div class="cm-qcard-conflict-txt">This question was answered on another device. Your typed words are still below.</div>
                <div class="cm-qcard-conflict-actions">
                  <button type="button" class="cm-btn xs alt" @click="moveOnFromPinned">Move on</button>
                </div>
              </div>
              <BridgeAnswerPanel
                ref="popPanelRef"
                :key="activePopCard.id"
                :item="activePopCard"
                :me="state.me"
                :general-room="generalRoom"
                :can-reply-list="popCanReplyList"
                :remaining-count="remainingWaitingForMe"
                :busy="answerBusy"
                :error="answerErrFor(activePopCard)"
                :task="displayTaskFor(activePopCard)"
                :task-loading="Boolean(activePopCard.taskId && taskLoading[activePopCard.taskId])"
                :task-error="activePopCard.taskId ? taskErrors[activePopCard.taskId] : ''"
                :list-sent-note="replySentNoteFor(activePopCard)"
                :list-draft-sync-seq="listDraftSyncSeq"
                :kept-unsent-reply="unsentListReplies[activePopCard.id] ?? ''"
                auto-focus
                :hide-body-when-working="Boolean(crewName && !activeCrewMember?.handUp)"
                @answer="onAnswerCard"
                @undo="(p) => onUndoCard(p.card)"
                @later="onLater"
                @send-list="onSendListReply"
                @close="closeCard"
                @see-in-chat="seeInChat"
                @jump-source="(mid) => activePopCard && onTaskJumpSource(activePopCard, mid)"
                @dismiss-unsent-reply="dismissUnsentListReply"
              />
              <p v-if="waiter && !waiter.me && !activePopCard.card" class="cm-bridge-pop-sub">Waiting for {{ waiter.name }}.</p>
            </div>

            <!-- Case 2: Your own chair with nothing waiting -->
            <template v-else-if="waiter?.me && !notingPause && !answerConflict">
              <p class="cm-bridge-pop-calm">Nothing is waiting for you right now.</p>
              <p class="cm-bridge-pop-sub">Click anyone at a desk to see what they're working on.</p>
            </template>

            <!-- Case 3: Big screen -->
            <template v-else-if="placeId === 'screen' && !notingPause">
              <p class="cm-bridge-pop-calm">{{ headline }}</p>
              <p class="cm-bridge-pop-sub">{{ footnote }}</p>
            </template>

            <!-- Case 4: Board or captain's chairs list -->
            <template v-else-if="!notingPause">
              <p class="cm-bridge-pop-sub">{{ hint }}</p>
              <div v-if="shown.length" class="cm-bridge-pop-list">
                <button v-for="i in shown.slice(0, 5)" :key="i.id" type="button" class="cm-bridge-pop-item" :class="i.level" @click="open(i, true)">
                  <strong>{{ i.title }}</strong>
                  <span>{{ i.waitingOn ? `waiting for ${sameName(i.waitingOn, list?.me ?? '') ? 'you' : i.waitingOn}` : (i.owner || 'free to take') }}</span>
                </button>
              </div>
              <p v-else class="cm-bridge-pop-calm">{{ list?.status !== 'ok' ? 'Nothing here that we can read.' : 'Nothing here right now.' }}</p>
            </template>
          </div>
        </div>

        <!-- Talking strip (#General: same messages, same people, same rights) -->
        <section v-if="generalRoom" class="cm-bridge-talk" :class="{ compact: cardOpen }" aria-label="Talk in General">
          <div class="cm-bridge-talk-head">
            <span>Talking in <strong>#{{ generalRoom.name }}</strong></span>
            <button type="button" class="cm-link cm-bridge-open-chat" @click="actions.selectRoom(generalRoom.id)">Open #{{ generalRoom.name }}</button>
          </div>
          <div class="cm-bridge-talk-msgs">
            <div v-for="m in generalRecent" :key="m.id" class="cm-bridge-talk-row" :class="{ unsent: state.unsentIds[m.id] }">
              <span class="cm-bridge-talk-who" :class="m.senderKind">{{ m.sender }}</span>
              <span class="cm-bridge-talk-body">
                <button
                  v-if="m.aboutCard && !m.deletedAt"
                  type="button"
                  class="cm-about-card-tag cm-bridge-talk-card-tag"
                  @click="openAboutCardFromTalk(m.aboutCard)"
                >About: {{ m.aboutCard.title }}</button>
                <span class="cm-bridge-talk-txt" v-html="renderTalkBody(m)" />
              </span>
              <span v-if="state.unsentIds[m.id]" class="cm-unsent-bar cm-bridge-talk-unsent" role="status">
                <span class="cm-unsent-label">Not sent</span>
                <button type="button" class="cm-unsent-btn" @click.stop="putBackGeneralUnsent(m)">Put it back</button>
              </span>
              <span class="cm-bridge-talk-time">{{ shortTime(m.ts) }}</span>
            </div>
            <p v-if="!generalRecent.length" class="cm-hint cm-bridge-talk-empty">No messages in #{{ generalRoom.name }} yet.</p>
          </div>
          <form class="cm-bridge-talk-form" @submit.prevent="sendGeneral">
            <input
              v-model="talkText"
              type="text"
              class="cm-bridge-talk-input"
              :placeholder="`Message #${generalRoom.name}…`"
              :aria-label="`Message #${generalRoom.name}`"
            />
            <button type="submit" class="cm-btn sm alt cm-bridge-talk-send" :disabled="!talkText.trim()">Send</button>
          </form>
          <p v-if="talkErr" class="cm-err-inline" role="alert">{{ talkErr }}</p>
        </section>
      </div>

      <!-- Plain list beside the picture (and primary essentials view on phone <= 700px) -->
      <div
        ref="panel"
        class="cm-bridge-panel"
        @keydown="(e) => panelAnswerRef?.onPanelKeydown(e)"
      >
        <div
          v-for="kept in keptClosedCardTalks"
          :key="'kept-' + kept.key"
          class="cm-bridge-talk-kept"
          role="status"
        >
          <div class="cm-bridge-talk-kept-copy">
            <strong>
              Your words about {{ kept.title }} are still here:
              <span v-if="kept.spoken" class="cm-spoken-tag" title="Transcribed from voice">by voice</span>
            </strong>
            <span class="cm-bridge-talk-kept-txt">{{ kept.text }}</span>
          </div>
          <div class="cm-bridge-talk-kept-acts">
            <button
              v-if="kept.roomId && !kept.disabledReason"
              type="button"
              class="cm-btn xs cm-bridge-talk-kept-send"
              @click="sendKeptCardTalk(kept)"
            >Send to #{{ kept.roomName }}</button>
            <button
              type="button"
              class="cm-btn xs alt"
              @click="actions.clearCardTalkDraft(kept.key)"
            >Discard</button>
          </div>
          <p v-if="kept.disabledReason" class="cm-hint">{{ kept.disabledReason }}</p>
          <p v-if="keptSendErr" class="cm-err" role="alert">{{ keptSendErr }}</p>
        </div>

        <div v-if="!cardOpen && lastNoted && (canUndoNoted || undoErrForNoted) && !notingPause" class="cm-bridge-noted cm-bridge-panel-noted" role="status">
          <div class="cm-bridge-noted-copy">
            <strong>Noted:</strong>
            <span>{{ lastNoted.choice || lastNoted.note }}</span>
            <span v-if="lastNoted.choice && lastNoted.note"> "{{ lastNoted.note }}"</span>
            <span class="cm-bridge-noted-meta">
              <template v-if="shortTime(lastNoted.at)"> · {{ shortTime(lastNoted.at) }}</template>
              <template v-if="lastNoted.owner"> · {{ lastNoted.owner }} hears this</template>
            </span>
          </div>
          <div class="cm-bridge-noted-actions">
            <button
              v-if="canUndoNoted"
              type="button"
              class="cm-btn xs alt cm-bridge-noted-undo"
              :disabled="answerBusy"
              @click="onUndoCard(lastNoted.card)"
            >{{ notedUndoSeconds > 0 ? `Undo (${notedUndoSeconds}s)` : 'Undo' }}</button>
            <button
              v-else-if="undoErrForNoted"
              type="button"
              class="cm-btn xs alt cm-bridge-noted-dismiss"
              @click="dismissUndoErr"
            >Dismiss</button>
          </div>
          <p v-if="undoErrForNoted" class="cm-err cm-bridge-noted-err" role="alert">{{ undoErrForNoted }}</p>
        </div>

        <div
          v-if="!cardOpen && answerConflict && !placeId && !crewName && !waiterName && !itemId"
          class="cm-qcard-conflict cm-bridge-overview-conflict"
          role="alert"
        >
          <div v-if="answerConflict.freshCard.title" class="cm-qcard-conflict-title"><strong>{{ answerConflict.freshCard.title }}</strong></div>
          <div class="cm-qcard-conflict-txt">{{ answerConflict.label }}</div>
          <div class="cm-qcard-conflict-actions">
            <button
              v-if="answerConflict.kind === 'answer'"
              type="button"
              class="cm-btn xs cm-qcard-conflict-change"
              :disabled="answerBusy"
              @click="confirmBridgeChange"
            >Change</button>
            <button
              type="button"
              class="cm-btn xs alt cm-qcard-conflict-keep"
              :disabled="answerBusy"
              @click="answerConflict = null"
            >Keep it</button>
          </div>
        </div>
        <p
          v-if="!cardOpen && overviewAnswerErr && !placeId && !crewName && !waiterName && !itemId"
          class="cm-err cm-bridge-overview-conflict"
          role="alert"
        >{{ overviewAnswerErr }}</p>

        <button v-if="placeId || crewName || waiterName || activePanelItem || ((answerConflict || (notingPause && lastNoted)) && itemId)" type="button" class="cm-btn xs alt" @click="back">{{ activePanelItem || itemId ? 'Back' : 'Step back' }}</button>

        <template v-if="activePanelItem || ((answerConflict || (notingPause && lastNoted)) && (placeId || crewName || waiterName || itemId))">
          <template v-if="answerConflict">
            <div class="cm-qcard-conflict" role="alert">
              <div v-if="answerConflict.freshCard.title" class="cm-qcard-conflict-title"><strong>{{ answerConflict.freshCard.title }}</strong></div>
              <div class="cm-qcard-conflict-txt">{{ answerConflict.label }}</div>
              <div class="cm-qcard-conflict-actions">
                <button
                  v-if="answerConflict.kind === 'answer'"
                  type="button"
                  class="cm-btn xs cm-qcard-conflict-change"
                  :disabled="answerBusy"
                  @click="confirmBridgeChange"
                >Change</button>
                <button
                  type="button"
                  class="cm-btn xs alt cm-qcard-conflict-keep"
                  :disabled="answerBusy"
                  @click="answerConflict = null"
                >Keep it</button>
              </div>
            </div>
          </template>
          <template v-else-if="notingPause && lastNoted">
            <div class="cm-bridge-noted cm-bridge-panel-noted" role="status">
              <div class="cm-bridge-noted-copy">
                <strong>Noted:</strong>
                <span>{{ lastNoted.choice || lastNoted.note }}</span>
                <span v-if="lastNoted.choice && lastNoted.note"> "{{ lastNoted.note }}"</span>
                <span class="cm-bridge-noted-meta">
                  <template v-if="shortTime(lastNoted.at)"> · {{ shortTime(lastNoted.at) }}</template>
                  <template v-if="lastNoted.owner"> · {{ lastNoted.owner }} hears this</template>
                </span>
              </div>
              <div class="cm-bridge-noted-actions">
                <button
                  v-if="canUndoNoted"
                  type="button"
                  class="cm-btn xs alt cm-bridge-noted-undo"
                  :disabled="answerBusy"
                  @click="onUndoCard(lastNoted.card)"
                >{{ notedUndoSeconds > 0 ? `Undo (${notedUndoSeconds}s)` : 'Undo' }}</button>
                <button
                  v-if="remainingWaitingForMe > 0"
                  type="button"
                  class="cm-btn xs cm-bridge-next-btn"
                  @click="advanceAfterNoted"
                >Next ({{ remainingWaitingForMe }} left)</button>
              </div>
              <p v-if="undoErrForNoted" class="cm-err cm-bridge-noted-err" role="alert">{{ undoErrForNoted }}</p>
            </div>
          </template>
          <template v-else-if="activePanelItem">
            <div class="cm-bridge-panel-item-head">
              <h2 tabindex="-1">{{ activePanelItem.title }}</h2>
              <div v-if="groupCards.length > 1" class="cm-bridge-pop-ctl">
                <span class="cm-bridge-pop-idx">{{ Math.max(1, groupCards.findIndex((c) => c.id === activePanelItem?.id) + 1) }} of {{ groupCards.length }}</span>
                <button type="button" class="cm-bridge-pop-btn" aria-label="Previous card" @click="stepGroupCard(-1)">‹</button>
                <button type="button" class="cm-bridge-pop-btn" aria-label="Next card" @click="stepGroupCard(1)">›</button>
              </div>
            </div>
            <p class="cm-bridge-level" :class="activePanelItem.level">{{ LEVEL_NAME[activePanelItem.level] }}</p>
            <div
              v-if="!cardOpen"
              @focusin="onEditFocusIn('panel', activePanelItem, $event)"
              @input="onEditInput('panel', activePanelItem, $event)"
              @focusout="onEditFocusOut('panel', $event)"
            >
              <div v-if="panelPinnedAnsweredElsewhere" class="cm-qcard-conflict" role="status">
                <div class="cm-qcard-conflict-txt">This question was answered on another device. Your typed words are still below.</div>
                <div class="cm-qcard-conflict-actions">
                  <button type="button" class="cm-btn xs alt" @click="moveOnFromPinned">Move on</button>
                </div>
              </div>
              <BridgeAnswerPanel
                ref="panelAnswerRef"
                :key="activePanelItem.id"
                :item="activePanelItem"
                :me="state.me"
                :general-room="generalRoom"
                :can-reply-list="panelCanReplyList"
                :remaining-count="remainingWaitingForMe"
                :busy="answerBusy"
                :error="answerErrFor(activePanelItem)"
                :task="displayTaskFor(activePanelItem)"
                :task-loading="Boolean(activePanelItem.taskId && taskLoading[activePanelItem.taskId])"
                :task-error="activePanelItem.taskId ? taskErrors[activePanelItem.taskId] : ''"
                :list-sent-note="replySentNoteFor(activePanelItem)"
                :list-draft-sync-seq="listDraftSyncSeq"
                :kept-unsent-reply="unsentListReplies[activePanelItem.id] ?? ''"
                :show-title="false"
                :auto-focus="panelAutoFocus"
                :hide-body-when-working="Boolean(crewName && !activeCrewMember?.handUp)"
                @answer="onAnswerCard"
                @undo="(p) => onUndoCard(p.card)"
                @later="onLater"
                @send-list="onSendListReply"
                @close="back"
                @see-in-chat="seeInChat"
                @jump-source="(mid) => activePanelItem && onTaskJumpSource(activePanelItem, mid)"
                @dismiss-unsent-reply="dismissUnsentListReply"
              />
            </div>
            <dl>
              <dt>Whose it is</dt><dd>{{ activePanelItem.owner || 'Nobody has taken it yet' }}</dd>
              <template v-if="activePanelItem.waitingOn"><dt>Waiting for</dt><dd>{{ sameName(activePanelItem.waitingOn, list?.me ?? '') ? 'You' : activePanelItem.waitingOn }}<span v-if="activePanelItem.waitingKnown === false && !sameName(activePanelItem.waitingOn, list?.me ?? '')" class="cm-hint"> (not in this chat)</span></dd></template>
              <template v-if="activePanelItem.updatedAt"><dt>Last change</dt><dd>{{ when(activePanelItem.updatedAt) }}</dd></template>
            </dl>
            <p v-if="waitsForMe(activePanelItem) && !activePanelItem.card && !activePanelItem.taskId && !(activePanelItem.ownerSlug && activePanelItem.ownerRoomId)" class="cm-hint">
              {{ activePanelItem.owner ? `No agent named ${activePanelItem.owner} is in this chat.` : 'No agent has taken this card yet.' }}
            </p>
          </template>
        </template>

        <template v-else>
          <h2 tabindex="-1">{{ title }}</h2>
          <p class="cm-hint" :role="placeId || crewName ? undefined : 'status'">{{ hint }}</p>
          <p v-if="placeId === 'screen'"><strong>{{ headline }}.</strong> {{ footnote }}</p>

          <template v-if="!placeId && !crewName">
            <!-- Phone essentials: answer what waits for you right here with one tap; stays in place during Noted, 409 conflict, or active typing -->
            <div v-if="(activeLeadItem || (notingPause && lastNoted) || answerConflict) && !cardOpen" class="cm-bridge-mobile-lead">
              <h3 class="cm-bridge-mobile-lead-h">
                {{ waitingForMeItems.length ? `Waiting for you (${waitingForMeItems.length})` : 'Waiting for you' }}
              </h3>
              <div
                class="cm-bridge-mobile-lead-card"
                @focusin="onEditFocusIn('lead', activeLeadItem, $event)"
                @input="onEditInput('lead', activeLeadItem, $event)"
                @focusout="onEditFocusOut('lead', $event)"
              >
                <div v-if="answerConflict" class="cm-qcard-conflict" role="alert">
                  <div v-if="answerConflict.freshCard.title" class="cm-qcard-conflict-title"><strong>{{ answerConflict.freshCard.title }}</strong></div>
                  <div class="cm-qcard-conflict-txt">{{ answerConflict.label }}</div>
                  <div class="cm-qcard-conflict-actions">
                    <button
                      v-if="answerConflict.kind === 'answer'"
                      type="button"
                      class="cm-btn xs cm-qcard-conflict-change"
                      :disabled="answerBusy"
                      @click="confirmBridgeChange"
                    >Change</button>
                    <button
                      type="button"
                      class="cm-btn xs alt cm-qcard-conflict-keep"
                      :disabled="answerBusy"
                      @click="answerConflict = null"
                    >Keep it</button>
                  </div>
                </div>
                <div v-else-if="notingPause && lastNoted" class="cm-bridge-noted" role="status">
                  <div class="cm-bridge-noted-copy">
                    <strong>Noted:</strong>
                    <span>{{ lastNoted.choice || lastNoted.note }}</span>
                    <span v-if="lastNoted.choice && lastNoted.note"> "{{ lastNoted.note }}"</span>
                    <span class="cm-bridge-noted-meta">
                      <template v-if="shortTime(lastNoted.at)"> · {{ shortTime(lastNoted.at) }}</template>
                      <template v-if="lastNoted.owner"> · {{ lastNoted.owner }} hears this</template>
                    </span>
                  </div>
                  <div class="cm-bridge-noted-actions">
                    <button
                      v-if="canUndoNoted"
                      type="button"
                      class="cm-btn xs alt cm-bridge-noted-undo"
                      :disabled="answerBusy"
                      @click="onUndoCard(lastNoted.card)"
                    >{{ notedUndoSeconds > 0 ? `Undo (${notedUndoSeconds}s)` : 'Undo' }}</button>
                    <button
                      v-if="remainingWaitingForMe > 0"
                      type="button"
                      class="cm-btn xs cm-bridge-next-btn"
                      @click="advanceAfterNoted"
                    >Next ({{ remainingWaitingForMe }} left)</button>
                  </div>
                  <p v-if="undoErrForNoted" class="cm-err cm-bridge-noted-err" role="alert">{{ undoErrForNoted }}</p>
                </div>
                <template v-else-if="activeLeadItem">
                  <div v-if="leadPinnedAnsweredElsewhere" class="cm-qcard-conflict" role="status">
                    <div class="cm-qcard-conflict-txt">This question was answered on another device. Your typed words are still below.</div>
                    <div class="cm-qcard-conflict-actions">
                      <button type="button" class="cm-btn xs alt" @click="moveOnFromPinned">Move on</button>
                    </div>
                  </div>
                  <BridgeAnswerPanel
                    :key="activeLeadItem.id"
                    :item="activeLeadItem"
                    :me="state.me"
                    :general-room="generalRoom"
                    :can-reply-list="Boolean(!activeLeadItem.card && !activeLeadItem.taskId && canAnswerInChat(activeLeadItem))"
                    :remaining-count="Math.max(0, remainingWaitingForMe - 1)"
                    :busy="answerBusy"
                    :error="answerErrFor(activeLeadItem)"
                    :task="displayTaskFor(activeLeadItem)"
                    :task-loading="Boolean(activeLeadItem.taskId && taskLoading[activeLeadItem.taskId])"
                    :task-error="activeLeadItem.taskId ? taskErrors[activeLeadItem.taskId] : ''"
                    :list-sent-note="replySentNoteFor(activeLeadItem)"
                    :list-draft-sync-seq="listDraftSyncSeq"
                    :kept-unsent-reply="unsentListReplies[activeLeadItem.id] ?? ''"
                    :show-key-hints="false"
                    @answer="onAnswerCard"
                    @undo="(p) => onUndoCard(p.card)"
                    @later="() => { moveOnFromPinned(); if (extraLeadItems.length > 0) open(extraLeadItems[0], false) }"
                    @send-list="onSendListReply"
                    @see-in-chat="seeInChat"
                    @jump-source="(mid) => activeLeadItem && onTaskJumpSource(activeLeadItem, mid)"
                    @dismiss-unsent-reply="dismissUnsentListReply"
                  />
                </template>
              </div>
              <button
                v-for="extra in extraLeadItems"
                :key="'lead-' + extra.id"
                type="button"
                class="cm-bridge-row"
                :class="[extra.level, 'some']"
                @click="open(extra)"
              >
                <strong>{{ extra.title }}</strong><span>{{ extra.owner || 'waiting for you' }}</span>
              </button>
            </div>

            <button v-for="p in PLACES.filter((q) => q.id !== 'screen')" :key="p.id" type="button" class="cm-bridge-row" :class="[p.id, { some: at(p.id).length }]" @click="go({ place: p.id })">
              <strong>{{ p.name }}</strong><span>{{ count(at(p.id).length, 'card') }}</span>
            </button>
            <h3 v-if="crew.length">Who has a card</h3>
            <button v-for="m in crew" :key="m.name" type="button" class="cm-bridge-row" @click="go({ crew: m.name })">
              <strong>{{ m.name }}</strong><span>{{ m.handUp ? 'hand up' : count(items.filter((i) => i.owner === m.name).length, 'card') }}</span>
            </button>
          </template>
          <template v-else-if="placeId === 'waiting' && !waiterName && waiters.length">
            <button v-for="w in waiters" :key="w.name" type="button" class="cm-bridge-row" :class="{ needs_answer: w.count, some: w.count }" @click="go({ place: 'waiting', waiter: w.name })">
              <strong>{{ w.me ? 'You' : w.name }}</strong><span>{{ count(w.count, 'card') }}</span>
            </button>
          </template>
          <template v-else>
            <button v-for="i in shown" :key="i.id" type="button" class="cm-bridge-row" :class="[i.level, 'some']" @click="open(i)">
              <strong>{{ i.title }}</strong><span v-if="i.waitingOn && !waiterName">waiting for {{ sameName(i.waitingOn, list?.me ?? '') ? 'you' : i.waitingOn }}</span><span v-else-if="i.owner">{{ i.owner }}</span><span v-else>free to take</span>
            </button>
            <p v-if="!shown.length && placeId !== 'screen'" class="cm-hint">{{ list?.status !== 'ok' ? 'Nothing here that we can read.' : list.hasMore ? 'Nothing here among the cards we can show.' : waiter?.me ? 'Nothing waits for you.' : 'Nothing here.' }}</p>
          </template>
        </template>
      </div>
    </div>
  </section>
</template>
