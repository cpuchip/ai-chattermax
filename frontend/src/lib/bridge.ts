// The Bridge draws one list of cards and nothing else: nobody poses the room.
// When the list can't be read, the status is 'unknown' and the room says so.
import { reactive } from 'vue'
import { api, type CardView, type OpenBoard, type OpenItem } from '../api'
import { state } from '../store'

export type BridgeStatus = 'ok' | 'stale' | 'unknown'
export type BridgeLevel = 'roadblock' | 'needs_answer' | 'none'

export interface BridgeItem {
  id: string
  title: string
  level: BridgeLevel
  stopped: string
  text: string
  shortened: boolean
  owner: string
  ownerSlug: string
  ownerRoomId: string
  waitingOn: string
  waitingKnown: boolean | null
  link: string
  updatedAt: string
  card?: CardView
  openItem?: OpenItem
  taskId?: string
  roomId?: string
  roomName?: string
}

export interface BridgeList {
  asOf: string
  status: BridgeStatus
  /** Who is looking, by the same name as in waitingOn, or '' if we don't know. */
  me: string
  /** True only for the made-up cards, so the page can say so. */
  sample: boolean
  /** There are more cards than these, so the room can't say all is calm. */
  hasMore: boolean
  items: BridgeItem[]
}

export interface Waiter {
  name: string
  me: boolean
  count: number
}

export interface CrewMember {
  name: string
  handUp: boolean
}

const LEVELS: BridgeLevel[] = ['roadblock', 'needs_answer', 'none']
const str = (v: unknown) => (typeof v === 'string' ? v : '')
const date = (v: unknown) => (Number.isNaN(Date.parse(str(v))) ? '' : str(v))

export const BRIDGE_FETCH_TIMEOUT_MS = 20_000

function safeHttpsLink(raw: unknown): string {
  const s = str(raw)
  if (!s.startsWith('https://')) return ''
  if (typeof URL.canParse === 'function') return URL.canParse(s) ? s : ''
  try {
    new URL(s)
    return s
  } catch {
    return ''
  }
}

export const sameName = (a: string, b: string) =>
  a.trim() !== '' && b.trim() !== '' && a.trim().toLowerCase() === b.trim().toLowerCase()

export const waiterNames = (raw: string): string[] =>
  raw.split(',').map((s) => s.trim()).filter(Boolean)

export const includesName = (rawList: string, target: string): boolean =>
  target.trim() !== '' && waiterNames(rawList).some((w) => sameName(w, target))

function parseCardLike(raw: unknown): CardView | undefined {
  if (!raw || typeof raw !== 'object') return undefined
  const c = raw as Record<string, unknown>
  if (typeof c.id !== 'string' || !c.id || typeof c.title !== 'string') return undefined
  if (!Array.isArray(c.choices)) return undefined
  return raw as CardView
}

function parseItem(raw: unknown): BridgeItem | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  const level = r.level as BridgeLevel
  const hasId = typeof r.id === 'number' || (typeof r.id === 'string' && r.id !== '')
  if (!hasId || !str(r.title) || !LEVELS.includes(level)) return null
  const card = parseCardLike(r.card) ?? parseCardLike(r.piece)
  return {
    id: String(r.id),
    title: str(r.title),
    level,
    stopped: level === 'roadblock' ? str(r.stopped) : '',
    text: str(r.text),
    shortened: r.shortened === true,
    owner: str(r.owner),
    ownerSlug: str(r.owner_slug),
    ownerRoomId: str(r.owner_room_id),
    waitingOn: str(r.waiting_on),
    waitingKnown: typeof r.waiting_known === 'boolean' ? r.waiting_known : null,
    link: safeHttpsLink(r.link),
    updatedAt: date(r.updated_at),
    ...(card ? { card } : {}),
  }
}

function cardOpenWaiters(card: CardView): string {
  if (card.state !== 'open') return ''
  const answeredIds = new Set((card.answers ?? []).map((a) => a.byId))
  return (card.waitingOn ?? [])
    .filter((w) => !answeredIds.has(w.id))
    .map((w) => w.name)
    .filter(Boolean)
    .join(', ')
}

function openItemToBridgeItem(o: OpenItem, meName: string): BridgeItem {
  if (o.kind === 'card' && o.card) {
    const c = o.card
    const lvl: BridgeLevel = c.level === 'roadblock' || c.level === 'needs_answer' || c.level === 'none'
      ? c.level
      : 'needs_answer'
    return {
      id: `open-card-${c.id}`,
      title: c.title || o.title,
      level: lvl,
      stopped: lvl === 'roadblock' ? (c.stopped || '') : '',
      text: c.text || '',
      shortened: false,
      owner: c.owner || o.who || '',
      ownerSlug: '',
      ownerRoomId: o.roomId,
      waitingOn: cardOpenWaiters(c),
      waitingKnown: true,
      link: '',
      updatedAt: c.updatedAt || o.updatedAt,
      card: c,
      openItem: o,
      roomId: o.roomId,
      roomName: o.roomName,
    }
  }
  const lvl: BridgeLevel = o.group === 'stuck' ? 'roadblock' : (o.group === 'waits_for_you' ? 'needs_answer' : 'none')
  return {
    id: `open-task-${o.id}`,
    title: o.title,
    level: lvl,
    stopped: lvl === 'roadblock' ? (o.stuckReason || o.needed || '') : '',
    text: o.needed || '',
    shortened: false,
    owner: o.promisedByName || o.who || '',
    ownerSlug: '',
    ownerRoomId: o.roomId,
    waitingOn: o.group === 'waits_for_you' && o.countsOnBadge ? meName : '',
    waitingKnown: true,
    link: '',
    updatedAt: o.updatedAt,
    openItem: o,
    taskId: o.id,
    roomId: o.roomId,
    roomName: o.roomName,
  }
}

/** Merges server-scoped open cards and tasks from GET /api/me/open into the Bridge list. */
export function mergeBridgeWithOpen(
  list: BridgeList | null,
  board: OpenBoard | null,
  serverId: string,
  meName: string,
  openKnown = true,
): BridgeList | null {
  if (!openKnown) {
    // The last read failed. Keep showing what was read before, so a card somebody is typing in stays, but never call it calm.
    if (!list || list.sample) return list
    const kept = mergeBridgeWithOpen(list, board, serverId, meName) ?? list
    return { ...kept, status: 'unknown' }
  }
  if (!board) return list
  const scoped = (items: OpenItem[]) => items.filter((o) => !serverId || !o.serverId || o.serverId === serverId)
  const openRows = [
    ...scoped(board.waitsForYou ?? []),
    ...scoped(board.stuck ?? []),
    ...scoped(board.working ?? []),
  ]
  if (!openRows.length) return list

  const base: BridgeList = list && list.status !== 'unknown'
    ? list
    : {
        asOf: board.generatedAt || new Date().toISOString(),
        status: list?.status === 'unknown' ? 'unknown' : 'ok',
        me: list?.me || meName,
        sample: false,
        hasMore: list?.hasMore ?? false,
        items: list?.items ?? [],
      }

  const effectiveMe = base.me || meName
  const existingCardIds = new Set(base.items.map((i) => i.card?.id).filter(Boolean))
  const seenOpen = new Set<string>()
  const projected: BridgeItem[] = []
  for (const o of openRows) {
    const key = `${o.kind}:${o.id}`
    if (seenOpen.has(key)) continue
    seenOpen.add(key)
    if (o.kind === 'card' && existingCardIds.has(o.id)) continue
    // Drop cards that have already been answered by everyone and are no longer open.
    if (o.kind === 'card' && o.card && o.card.state !== 'open') continue
    projected.push(openItemToBridgeItem(o, effectiveMe))
  }
  return {
    ...base,
    me: effectiveMe,
    items: [...projected, ...base.items],
  }
}

export const UNREADABLE: BridgeList = { asOf: '', status: 'unknown', me: '', sample: false, hasMore: false, items: [] }

/** Anything we can't fully read makes the whole list 'unknown', never 'ok'. */
export function parseBridge(raw: unknown): BridgeList {
  if (!raw || typeof raw !== 'object') return UNREADABLE
  const r = raw as Record<string, unknown>
  const asOf = date(r.as_of)
  const rows = Array.isArray(r.items) ? r.items : null
  const parsed = (rows ?? []).map(parseItem)
  const items = parsed.filter((i): i is BridgeItem => i !== null)
  const readable = rows !== null && items.length === parsed.length && asOf !== ''
  const status = readable && (r.status === 'ok' || r.status === 'stale') ? r.status : 'unknown'
  const hasMore = r.has_more !== undefined && r.has_more !== null && r.has_more !== false
  return { asOf, status, me: str(r.me), sample: r.sample === true, hasMore, items }
}

/** Calm only when we can read the whole list, it is current, and nobody is needed. */
export function isCalm(list: BridgeList): boolean {
  return list.status === 'ok' && !list.hasMore && list.items.every((i) => i.level === 'none' && !i.waitingOn)
}

/** Who the cards wait for. You come first, even when nothing waits for you. */
export function waitersOf(list: BridgeList): Waiter[] {
  const waiters = new Map<string, Waiter>()
  const meKey = list.me.trim().toLowerCase()
  if (meKey) waiters.set(meKey, { name: list.me.trim(), me: true, count: 0 })
  for (const { waitingOn: rawName } of list.items) {
    for (const name of waiterNames(rawName)) {
      const key = name.toLowerCase()
      const w = waiters.get(key) ?? { name, me: false, count: 0 }
      w.count++
      waiters.set(key, w)
    }
  }
  return [...waiters.values()]
}

/** One character per owner. A hand goes up only when the list says they wait. */
export function crewOf(items: BridgeItem[]): CrewMember[] {
  const crew = new Map<string, CrewMember>()
  for (const i of items) {
    if (!i.owner) continue
    const m = crew.get(i.owner) ?? { name: i.owner, handUp: false }
    if (i.waitingOn) m.handUp = true
    crew.set(i.owner, m)
  }
  return [...crew.values()]
}

/** Splits cards waiting for the signed-in person into chat items (/api/me/open) vs Bridge work-board items. */
export function waitingForMeBreakdown(list: BridgeList | null): { total: number; chat: number; board: number } {
  if (!list || list.status === 'unknown' || !list.me.trim()) return { total: 0, chat: 0, board: 0 }
  let chat = 0
  let board = 0
  for (const i of list.items) {
    if (!includesName(i.waitingOn, list.me)) continue
    if (i.openItem) chat++
    else board++
  }
  return { total: chat + board, chat, board }
}

/** Counts cards waiting specifically for the signed-in person on a readable list. */
export function waitingForMeCount(list: BridgeList | null): number {
  return waitingForMeBreakdown(list).total
}

/** Shared summary for the Bridge door light in the menu. */
export const bridgeDoorState = reactive({
  serverId: '',
  waitingCount: 0,
  chatWaitingCount: 0,
  boardWaitingCount: 0,
  calm: false,
  readable: false,
})

let lastDoorServerId = ''
let lastDoorTickets: BridgeList | null = null

export function resetBridgeDoor() {
  lastDoorServerId = ''
  lastDoorTickets = null
  bridgeDoorState.serverId = ''
  bridgeDoorState.waitingCount = 0
  bridgeDoorState.chatWaitingCount = 0
  bridgeDoorState.boardWaitingCount = 0
  bridgeDoorState.calm = false
  bridgeDoorState.readable = false
}

export function syncBridgeDoor(serverId: string, list: BridgeList | null, ticketList?: BridgeList | null) {
  if (ticketList !== undefined && serverId && state.currentServerId === serverId) {
    lastDoorServerId = serverId
    lastDoorTickets = ticketList
  }
  if (!serverId || state.currentServerId !== serverId || !list || list.status === 'unknown') {
    bridgeDoorState.serverId = serverId
    bridgeDoorState.waitingCount = 0
    bridgeDoorState.chatWaitingCount = 0
    bridgeDoorState.boardWaitingCount = 0
    bridgeDoorState.calm = false
    bridgeDoorState.readable = false
    return
  }
  const counts = waitingForMeBreakdown(list)
  bridgeDoorState.serverId = serverId
  bridgeDoorState.waitingCount = counts.total
  bridgeDoorState.chatWaitingCount = counts.chat
  bridgeDoorState.boardWaitingCount = counts.board
  bridgeDoorState.calm = isCalm(list)
  bridgeDoorState.readable = true
}

/** Re-merges a live /api/me/open update into the Bridge door without waiting for the 60s poll. */
export function syncBridgeDoorWithOpen(serverId: string, openBoard: OpenBoard | null): boolean {
  if (!serverId || state.currentServerId !== serverId || !state.bridgeEnabled) return false
  if (lastDoorServerId !== serverId || !lastDoorTickets) return false
  if (state.me && !openBoard) return false
  const merged = mergeBridgeWithOpen(lastDoorTickets, openBoard, serverId, state.me?.displayName ?? '', true)
  syncBridgeDoor(serverId, merged)
  return true
}

let doorReads = 0
let doorController: AbortController | null = null

export async function refreshBridgeDoor(): Promise<void> {
  const serverId = state.currentServerId
  if (!serverId || !state.bridgeEnabled) {
    doorReads++
    doorController?.abort()
    doorController = null
    resetBridgeDoor()
    return
  }
  const mine = ++doorReads
  doorController?.abort()
  const controller = new AbortController()
  doorController = controller
  const [next, openBoard] = await Promise.all([
    loadBridge(controller.signal).catch(() => UNREADABLE),
    state.me ? api.meOpen(serverId).catch(() => null) : Promise.resolve(null),
  ])
  if (mine !== doorReads || state.currentServerId !== serverId || !state.bridgeEnabled) return
  const openKnown = !state.me || openBoard !== null
  const merged = mergeBridgeWithOpen(next, openBoard, serverId, state.me?.displayName ?? '', openKnown)
  syncBridgeDoor(serverId, merged, next)
}

/** Reads the signed, plain-text Bridge list from Chattermax for the active server. */
export async function loadBridge(signal?: AbortSignal): Promise<BridgeList> {
  const serverId = state.currentServerId
  if (!serverId) return UNREADABLE
  const timeoutSignal = typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function'
    ? AbortSignal.timeout(BRIDGE_FETCH_TIMEOUT_MS)
    : undefined
  const reqSignal = signal && timeoutSignal && typeof AbortSignal.any === 'function'
    ? AbortSignal.any([signal, timeoutSignal])
    : (signal ?? timeoutSignal)
  const data = await api.bridgeConfig(serverId, reqSignal)
  if (signal?.aborted || state.currentServerId !== serverId) return UNREADABLE
  if (!data.enabled) return UNREADABLE
  // Never let a server response claim to be the made-up sample file.
  return { ...parseBridge(data), sample: false }
}
