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
  items: BridgeItem[]
}

export interface CrewMember {
  name: string
  handUp: boolean
}

const LEVELS: BridgeLevel[] = ['roadblock', 'needs_answer', 'none']
const str = (v: unknown) => (typeof v === 'string' ? v : '')
const date = (v: unknown) => (Number.isNaN(Date.parse(str(v))) ? '' : str(v))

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
    link: str(r.link).startsWith('https://') ? str(r.link) : '',
    updatedAt: date(r.updated_at),
  }
}

/** Anything we can't fully read makes the whole list 'unknown', never 'ok'. */
export function parseBridge(raw: unknown): BridgeList {
  if (!raw || typeof raw !== 'object') return { asOf: '', status: 'unknown', items: [] }
  const r = raw as Record<string, unknown>
  const asOf = date(r.as_of)
  const rows = Array.isArray(r.items) ? r.items : null
  const parsed = (rows ?? []).map(parseItem)
  const items = parsed.filter((i): i is BridgeItem => i !== null)
  const readable = rows !== null && items.length === parsed.length && asOf !== ''
  const status = readable && (r.status === 'ok' || r.status === 'stale') ? r.status : 'unknown'
  return { asOf, status, items }
}

/** Calm only when we can read the list, it is current, and nobody is needed. */
export function isCalm(list: BridgeList): boolean {
  return list.status === 'ok' && list.items.every((i) => i.level === 'none' && !i.waitingOn)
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
export async function loadBridge(): Promise<BridgeList> {
  const serverId = state.currentServerId
  if (!serverId) return { asOf: '', status: 'unknown', items: [] }
  const data = await api.bridgeConfig(serverId)
  if (!data.enabled) return { asOf: '', status: 'unknown', items: [] }
  return parseBridge(data)
}
