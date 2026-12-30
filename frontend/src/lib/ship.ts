// Shared ship protocol constants, frame message validation, and WebGL detection.
// Keeps the single canonical list of allowed table items and deck places in sync
// with the server (internal/ship/ship.go).

export const ALLOWED_SHIP_TABLE_WHAT = new Set<string>(['star', 'lighthouse', 'heart'])

export const ALLOWED_SHIP_AT = new Set<string>([
  'seat',
  'table',
  'nest',
  'shelf',
  'window',
  'outside',
  'under way',
])

export const SHIP_MAX_COORD = 40
export const SHIP_MAX_YAW = 2 * Math.PI
export const SHIP_MAX_PITCH = Math.PI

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
  when: number
}

export interface ShipState {
  v: 1
  you: string
  crew: ShipCrewMember[]
  table: ShipTableState | null
}

export type ShipFromFrame =
  | { type: 'me'; at: string; e: [number, number, number] | null; y: number; p: number; win?: string }
  | { type: 'table'; what: string | null }
  | { type: 'bye'; win?: string }

function isFiniteInRange(v: unknown, min: number, max: number): v is number {
  return typeof v === 'number' && Number.isFinite(v) && v >= min && v <= max
}

/**
 * Validates a postMessage payload arriving from the sandboxed ship iframe.
 * Accepts ONLY `me`, `table`, or `bye` with strict field validation and strips
 * any client-forged identity fields (id, name, kind, of, seat). Everything
 * else returns null and is dropped silently without an answer.
 */
export function validateShipMessageFromFrame(raw: unknown): ShipFromFrame | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const obj = raw as Record<string, unknown>
  const typ = obj.type
  if (typ === 'me') {
    if (typeof obj.at !== 'string' || !ALLOWED_SHIP_AT.has(obj.at)) return null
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
    if (!isFiniteInRange(obj.y, -SHIP_MAX_YAW, SHIP_MAX_YAW)) return null
    if (!isFiniteInRange(obj.p, -SHIP_MAX_PITCH, SHIP_MAX_PITCH)) return null
    const win = typeof obj.win === 'string' ? obj.win.trim().slice(0, 64) : undefined
    return { type: 'me', at: obj.at, e, y: obj.y, p: obj.p, win }
  }
  if (typ === 'table') {
    if (obj.what === null || obj.what === '') {
      return { type: 'table', what: null }
    }
    if (typeof obj.what !== 'string' || !ALLOWED_SHIP_TABLE_WHAT.has(obj.what)) {
      return null
    }
    return { type: 'table', what: obj.what }
  }
  if (typ === 'bye') {
    const win = typeof obj.win === 'string' ? obj.win.trim().slice(0, 64) : undefined
    return { type: 'bye', win }
  }
  return null
}

/**
 * Strips any transport wrapper fields so ONLY the picture (`v`, `you`, `crew`,
 * `table`) is posted into the sandboxed ship frame (never tokens, emails, or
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
      at: String(m.at ?? 'seat'),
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
