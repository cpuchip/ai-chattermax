// Helpers for /attach#<shortCode> fragment handoff, pinned
// one-command installer line, and per-server remembered channel selection.

// Single source of truth for the pinned client commit SHA handed out by the
// Connect an agent page (verified in tests to match clients/attach/README.md).
export const ATTACH_CLIENT_REF = 'f57470b81189ad52b79a8c19c77ac35c7971307c'

export type AttachPlatform = 'windows' | 'mac' | 'linux'
export type AttachHearMode = 'channel' | 'inbox'

export function detectAttachPlatform(): AttachPlatform {
  if (typeof navigator === 'undefined') return 'linux'
  const ua = `${navigator.platform || ''} ${navigator.userAgent || ''}`
  if (/win/i.test(ua)) return 'windows'
  if (/mac|iphone|ipad|ipod/i.test(ua)) return 'mac'
  return 'linux'
}

export function buildAttachOneLiner(
  origin: string,
  platform: AttachPlatform,
  ref = ATTACH_CLIENT_REF,
  hear: AttachHearMode = 'channel',
): string {
  const cleanOrigin = String(origin || 'https://chat.cpuchip.net').replace(/\/+$/, '')
  const url = `https://raw.githubusercontent.com/cpuchip/ai-chattermax/${ref}/clients/attach/bootstrap.mjs`
  const hearPart = hear === 'inbox' ? ' --hear inbox' : ''
  if (platform === 'windows') {
    return `$f="$env:TEMP\\cm-$([guid]::NewGuid()).mjs"; try { irm "${url}" -OutFile $f; if ($?) { node $f --ref ${ref} claude --run${hearPart} --url ${cleanOrigin} } } finally { rm -EA 0 $f }`
  }
  return `(d=$(mktemp -d) && trap 'rm -rf "$d"' EXIT INT TERM && curl -fsSL "${url}" -o "$d/bootstrap.mjs" && node "$d/bootstrap.mjs" --ref ${ref} claude --run${hearPart} --url ${cleanOrigin})`
}

export function connectorSourceUrl(ref = ATTACH_CLIENT_REF): string {
  return `https://github.com/cpuchip/ai-chattermax/tree/${ref}/clients/claude-channel`
}

export const PENDING_ATTACH_CODE_KEY = 'cm.pendingAttachCode'
const ROOM_PREFS_PREFIX = 'cm.attachRooms.'

export function isAttachRoute(pathname?: string): boolean {
  const p = pathname ?? (typeof location !== 'undefined' ? location.pathname : '')
  return p === '/attach' || p === '/attach/'
}

export function normalizeAttachCode(raw: string): string {
  return String(raw || '').toUpperCase().replace(/[^A-Z0-9]/g, '')
}

/**
 * If the current URL is /attach#<shortCode>, saves the short code in
 * sessionStorage (surviving Google OAuth redirects where URL fragments are
 * dropped) and strips #... from the address bar immediately.
 */
export function captureAttachHashFromLocation(): string {
  if (typeof location === 'undefined') return ''
  if (!isAttachRoute(location.pathname)) return ''
  const rawHash = (location.hash || '').replace(/^#/, '').trim()
  if (rawHash) {
    try {
      sessionStorage.setItem(PENDING_ATTACH_CODE_KEY, rawHash)
    } catch { /* private mode */ }
    try {
      history.replaceState({}, '', '/attach')
    } catch { /* jsdom/restricted */ }
    return rawHash
  }
  return peekPendingAttachCode()
}

export function peekPendingAttachCode(): string {
  try {
    return sessionStorage.getItem(PENDING_ATTACH_CODE_KEY) || ''
  } catch {
    return ''
  }
}

export function consumePendingAttachCode(): string {
  try {
    const val = sessionStorage.getItem(PENDING_ATTACH_CODE_KEY) || ''
    sessionStorage.removeItem(PENDING_ATTACH_CODE_KEY)
    return val
  } catch {
    return ''
  }
}

export function savePendingAttachCode(code: string): void {
  const clean = String(code || '').trim()
  if (!clean) return
  try {
    sessionStorage.setItem(PENDING_ATTACH_CODE_KEY, clean)
  } catch { /* private mode */ }
}

export function clearPendingAttachCode(): void {
  try {
    sessionStorage.removeItem(PENDING_ATTACH_CODE_KEY)
  } catch { /* ignore */ }
}

export function loadRememberedRooms(serverId: string): string[] {
  if (!serverId) return []
  try {
    const raw = localStorage.getItem(ROOM_PREFS_PREFIX + serverId)
    if (!raw) return []
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

export function saveRememberedRooms(serverId: string, roomIds: string[]): void {
  if (!serverId) return
  try {
    localStorage.setItem(ROOM_PREFS_PREFIX + serverId, JSON.stringify(roomIds))
  } catch { /* private mode */ }
}
