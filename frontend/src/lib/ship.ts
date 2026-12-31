// Shared ship protocol constants, frame message validation, and WebGL detection.
// Matches Section 0 of the shared ship contract: every postMessage carries
// `ship: 1`; frame -> page uses `word: 'ready' | 'me' | 'table'`; page -> frame
// sends `{ ship: 1, state }` and `{ ship: 1, line: boolean }`.

export const ALLOWED_SHIP_TABLE_WHAT = new Set<string>(['star', 'heart', 'lighthouse'])

export const DEFAULT_SHIP_PLACES = [
  'seat',
  'table',
  'window',
  'roadblocks',
  'workbench',
  'ideas',
  'pictures',
  'sound',
  'norush',
  'shelf',
  'nest',
  'outside',
  'under way',
]

export const SHIP_MAX_COORD = 40
export const SHIP_MAX_YAW = 1000
export const SHIP_MAX_PITCH = 2

export interface ShipCrewMember {
  id: string
  name: string
  kind: 'person' | 'partner'
  of: string | null
  look?: string
  seat: number | null
  at: string
  e: [number, number, number] | null
  y: number
  p: number
}

export interface ShipTableState {
  what: string
  by: string
  byName: string
  when: number
}

export interface ShipState {
  v: 1
  you: string
  crew: ShipCrewMember[]
  table: ShipTableState | null
}

export type ShipFromFrame =
  | { word: 'ready' }
  | { word: 'me'; at: string; e: [number, number, number] | null; y: number; p: number; front?: boolean }
  | { word: 'table'; what: string | null }
  | { word: 'escape' }

function isFiniteInRange(v: unknown, min: number, max: number): v is number {
  return typeof v === 'number' && Number.isFinite(v) && v >= min && v <= max
}

/**
 * Validates a postMessage payload arriving from the sandboxed ship iframe.
 * Every message MUST carry `ship: 1`. Accepts ONLY `ready`, `me`, `table`, or
 * `escape` (from our prologue's Escape listener) with strict field validation
 * and strips any client-forged identity fields (id, name, kind, of, seat).
 * Everything else returns null and is dropped silently without an answer.
 */
export function validateShipMessageFromFrame(
  raw: unknown,
  allowedPlaces?: ReadonlyArray<string>,
): ShipFromFrame | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const obj = raw as Record<string, unknown>
  if (obj.ship !== 1) return null
  const word = obj.word
  if (word === 'ready') {
    return { word: 'ready' }
  }
  if (word === 'escape') {
    return { word: 'escape' }
  }
  if (word === 'me') {
    const places = allowedPlaces && allowedPlaces.length > 0 ? allowedPlaces : DEFAULT_SHIP_PLACES
    if (typeof obj.at !== 'string' || !places.includes(obj.at)) return null
    let e: [number, number, number] | null = null
    if (obj.e !== null && obj.e !== undefined) {
      if (!Array.isArray(obj.e) || obj.e.length !== 3) return null
      if (
        !isFiniteInRange(obj.e[0], -SHIP_MAX_COORD, SHIP_MAX_COORD) ||
        !isFiniteInRange(obj.e[1], -SHIP_MAX_COORD, SHIP_MAX_COORD) ||
        !isFiniteInRange(obj.e[2], -SHIP_MAX_COORD, SHIP_MAX_COORD)
      ) {
        return null
      }
      e = [obj.e[0], obj.e[1], obj.e[2]]
    }
    const yVal = obj.y === undefined ? 0 : obj.y
    const pVal = obj.p === undefined ? 0 : obj.p
    if (!isFiniteInRange(yVal, -SHIP_MAX_YAW, SHIP_MAX_YAW)) return null
    if (!isFiniteInRange(pVal, -SHIP_MAX_PITCH, SHIP_MAX_PITCH)) return null
    const front = typeof obj.front === 'boolean' ? obj.front : undefined
    return { word: 'me', at: obj.at, e, y: yVal, p: pVal, front }
  }
  if (word === 'table') {
    if (obj.what === null || obj.what === '') {
      return { word: 'table', what: null }
    }
    if (typeof obj.what !== 'string' || !ALLOWED_SHIP_TABLE_WHAT.has(obj.what)) {
      return null
    }
    return { word: 'table', what: obj.what }
  }
  return null
}

/**
 * Reports whether the picture contains the signed-in person's own assigned
 * seat (0..2). The first picture sent into the frame decides her chair, so it
 * must only be forwarded once the person's seat is present.
 */
export function hasOwnSeatInPicture(picture: ShipState | null): boolean {
  if (!picture || !picture.you || !Array.isArray(picture.crew)) return false
  const me = picture.crew.find((c) => c.id === picture.you)
  return Boolean(me && typeof me.seat === 'number' && Number.isInteger(me.seat) && me.seat >= 0 && me.seat <= 2)
}

/**
 * Strips any transport wrapper fields so ONLY the picture (`v`, `you`, `crew`,
 * `table`) is posted inside `{ ship: 1, state }` (never tokens, emails, or
 * room/server metadata).
 */
export function sanitizeShipPictureForFrame(picture: ShipState): ShipState {
  const crew: ShipCrewMember[] = (picture.crew ?? []).map((m) => {
    const entry: ShipCrewMember = {
      id: String(m.id ?? ''),
      name: String(m.name ?? ''),
      kind: m.kind === 'partner' ? 'partner' : 'person',
      of: m.of ?? null,
      seat: typeof m.seat === 'number' ? m.seat : null,
      at: String(m.at ?? 'outside'),
      e: Array.isArray(m.e) && m.e.length === 3 ? [m.e[0], m.e[1], m.e[2]] : null,
      y: typeof m.y === 'number' && Number.isFinite(m.y) ? m.y : 0,
      p: typeof m.p === 'number' && Number.isFinite(m.p) ? m.p : 0,
    }
    if (m.look) entry.look = String(m.look)
    return entry
  })
  const table: ShipTableState | null =
    picture.table && ALLOWED_SHIP_TABLE_WHAT.has(picture.table.what)
      ? {
          what: picture.table.what,
          by: String(picture.table.by ?? ''),
          byName: String(picture.table.byName ?? ''),
          when: Number(picture.table.when ?? 0),
        }
      : null
  return {
    v: 1,
    you: String(picture.you ?? ''),
    crew,
    table,
  }
}

export const shipSupport = {
  hasWebGL(): boolean {
    if (typeof document === 'undefined') return false
    try {
      const c = document.createElement('canvas')
      return Boolean(c.getContext('webgl2') || c.getContext('webgl') || c.getContext('experimental-webgl'))
    } catch {
      return false
    }
  },
}
