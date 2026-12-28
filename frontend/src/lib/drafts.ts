// Device-only draft storage for unfinished composer text and waiting uploaded
// attachment metadata, stored under one key per user AND channel so multiple
// tabs never overwrite each other and cleared completely on real 401 / sign-out.
import type { Attachment } from '../api'

export const DRAFT_KEY_PREFIX = 'cm.drafts.v1.'
export const EXPIRED_PICTURE_MESSAGE = 'The picture waited too long, please add it again'

const MAX_STORED_CHANNELS = 100
const MAX_TEXT_PER_CHANNEL = 32_000
const MAX_PENDING_PER_ROOM = 20

export interface ChannelDraft {
  text: string
  pending: Attachment[]
}

export interface StoredDrafts {
  text: Record<string, string>
  pending: Record<string, Attachment[]>
}

export function draftKeyFor(userId: string, channelId: string): string {
  return `${DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}.${encodeURIComponent(channelId)}`
}

export function parseDraftKey(key: string): { userId: string; channelId: string } | null {
  if (!key || !key.startsWith(DRAFT_KEY_PREFIX)) return null
  const rest = key.slice(DRAFT_KEY_PREFIX.length)
  const parts = rest.split('.')
  if (parts.length !== 2 || !parts[0] || !parts[1]) return null
  try {
    const userId = decodeURIComponent(parts[0])
    const channelId = decodeURIComponent(parts[1])
    if (!userId || !channelId) return null
    return { userId, channelId }
  } catch {
    return null
  }
}

function sanitizeAttachment(raw: unknown): Attachment | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  if (typeof r.id !== 'string' || !r.id) return null
  const kind = r.kind === 'image' || r.kind === 'file' || r.kind === 'gif' ? r.kind : null
  if (!kind) return null
  const att: Attachment = { id: r.id, kind }
  if (typeof r.name === 'string') att.name = r.name
  if (typeof r.mime === 'string') att.mime = r.mime
  if (typeof r.size === 'number' && Number.isFinite(r.size)) att.size = r.size
  if (typeof r.width === 'number' && Number.isFinite(r.width)) att.width = r.width
  if (typeof r.height === 'number' && Number.isFinite(r.height)) att.height = r.height
  if (typeof r.url === 'string') att.url = r.url
  if (typeof r.thumbUrl === 'string') att.thumbUrl = r.thumbUrl
  return att
}

export function parseChannelDraftValue(raw: string | null): ChannelDraft | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as { text?: unknown; pending?: unknown } | null
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const text = typeof parsed.text === 'string' && parsed.text.length > 0
      ? parsed.text.slice(0, MAX_TEXT_PER_CHANNEL)
      : ''
    const pending = Array.isArray(parsed.pending)
      ? parsed.pending
          .map(sanitizeAttachment)
          .filter((a): a is Attachment => a !== null)
          .slice(0, MAX_PENDING_PER_ROOM)
      : []
    if (!text && !pending.length) return null
    return { text, pending }
  } catch {
    return null
  }
}

export function loadAllUserDrafts(userId: string): StoredDrafts {
  const empty: StoredDrafts = { text: {}, pending: {} }
  if (!userId || typeof localStorage === 'undefined') return empty
  try {
    const text: Record<string, string> = {}
    const pending: Record<string, Attachment[]> = {}
    let count = 0
    for (let i = 0; i < localStorage.length && count < MAX_STORED_CHANNELS; i++) {
      const k = localStorage.key(i)
      if (!k) continue
      const parsedKey = parseDraftKey(k)
      if (!parsedKey || parsedKey.userId !== userId) continue
      const val = parseChannelDraftValue(localStorage.getItem(k))
      if (!val) continue
      if (val.text) text[parsedKey.channelId] = val.text
      if (val.pending.length) pending[parsedKey.channelId] = val.pending
      count++
    }
    return { text, pending }
  } catch {
    return empty
  }
}

export function saveChannelDraft(
  userId: string,
  channelId: string,
  textVal: string,
  pendingList: Attachment[],
): void {
  if (!userId || !channelId || typeof localStorage === 'undefined') return
  try {
    const key = draftKeyFor(userId, channelId)
    const text = typeof textVal === 'string' && textVal.length > 0
      ? textVal.slice(0, MAX_TEXT_PER_CHANNEL)
      : ''
    const pending = Array.isArray(pendingList)
      ? pendingList
          .map(sanitizeAttachment)
          .filter((a): a is Attachment => a !== null)
          .slice(0, MAX_PENDING_PER_ROOM)
      : []
    if (!text && !pending.length) {
      localStorage.removeItem(key)
    } else {
      localStorage.setItem(key, JSON.stringify({ text, pending }))
    }
  } catch {
    // Private browsing or storage quota exceeded: degrade quietly without breaking chat.
  }
}

export function clearChannelDraft(userId: string, channelId: string): void {
  if (!userId || !channelId || typeof localStorage === 'undefined') return
  try {
    localStorage.removeItem(draftKeyFor(userId, channelId))
  } catch {
    // Ignore storage access errors.
  }
}

export function clearAllDeviceDrafts(): void {
  if (typeof localStorage === 'undefined') return
  try {
    const toRemove: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i)
      if (k && k.startsWith(DRAFT_KEY_PREFIX)) toRemove.push(k)
    }
    for (const k of toRemove) localStorage.removeItem(k)
  } catch {
    // Ignore storage access errors.
  }
}
