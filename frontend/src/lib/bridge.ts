// The Bridge draws one list of cards and nothing else: nobody poses the room.
// When the list can't be read, the status is 'unknown' and the room says so.
import { api } from '../api'
import { state } from '../store'

export type BridgeStatus = 'ok' | 'stale' | 'unknown'
export type BridgeLevel = 'roadblock' | 'needs_answer' | 'none'

export interface BridgeItem {
  id: string
  title: string
  level: BridgeLevel
  stopped: string
  text: string
  owner: string
  waitingOn: string
  link: string
  updatedAt: string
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

function parseItem(raw: unknown): BridgeItem | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  const level = r.level as BridgeLevel
  const hasId = typeof r.id === 'number' || (typeof r.id === 'string' && r.id !== '')
  if (!hasId || !str(r.title) || !LEVELS.includes(level)) return null
  return {
    id: String(r.id),
    title: str(r.title),
    level,
    stopped: level === 'roadblock' ? str(r.stopped) : '',
    text: str(r.text),
    owner: str(r.owner),
    waitingOn: str(r.waiting_on),
    link: safeHttpsLink(r.link),
    updatedAt: date(r.updated_at),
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
  if (list.me) waiters.set(list.me, { name: list.me, me: true, count: 0 })
  for (const { waitingOn: name } of list.items) {
    if (!name) continue
    const w = waiters.get(name) ?? { name, me: false, count: 0 }
    w.count++
    waiters.set(name, w)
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
