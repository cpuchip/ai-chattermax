// Device-only draft storage for unfinished composer text and waiting uploaded
// attachment metadata, stored under one key per user AND channel so multiple
// tabs never overwrite each other and cleared completely on real 401 / sign-out.
import type { Attachment } from '../api'

export const DRAFT_KEY_PREFIX = 'cm.drafts.v1.'
export const THREAD_DRAFT_KEY_PREFIX = 'cm.drafts.thread.v1.'
export const CARD_DRAFT_KEY_PREFIX = 'cm.drafts.card.v1.'
export const CARD_TALK_DRAFT_KEY_PREFIX = 'cm.drafts.cardtalk.v1.'
export const SCENE_TABLE_DRAFT_KEY_PREFIX = 'cm.drafts.scenetable.v1.'
export const UNSENT_DRAFT_KEY_PREFIX = 'cm.drafts.unsent.v1.'
export const EXPIRED_PICTURE_MESSAGE = 'The picture waited too long, please add it again'

const MAX_STORED_CHANNELS = 100
const MAX_TEXT_PER_CHANNEL = 32_000
const MAX_PENDING_PER_ROOM = 20
const MAX_STORED_UNSENT = 40

export interface StoredPendingReplyTarget {
  channel: string
  id: string
  num?: number
  sender: string
  quote: string
}

export interface StoredPendingSend {
  localId: string
  channel: string
  threadRootId?: string
  body: string
  attachments: Attachment[]
  replyTarget: StoredPendingReplyTarget | null
  knownIds: string[]
  minServerNum: number
  minServerTsMs: number
  sentAt: number
  notSent?: boolean
  ownerClosed?: boolean
}

export interface StoredCardTalkMeta {
  title: string
  roomId: string
  roomName: string
  cardId?: string
  agentName?: string
  agentHandle?: string
}

export interface StoredCardTalkDraft {
  text: string
  spoken?: boolean
  meta?: StoredCardTalkMeta
}

export interface StoredCardTalkDrafts {
  text: Record<string, string>
  spoken: Record<string, boolean>
  meta: Record<string, StoredCardTalkMeta>
}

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

export function threadDraftKeyFor(userId: string, rootId: string): string {
  return `${THREAD_DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}.${encodeURIComponent(rootId)}`
}

export function parseThreadDraftKey(key: string): { userId: string; rootId: string } | null {
  if (!key || !key.startsWith(THREAD_DRAFT_KEY_PREFIX)) return null
  const rest = key.slice(THREAD_DRAFT_KEY_PREFIX.length)
  const parts = rest.split('.')
  if (parts.length !== 2 || !parts[0] || !parts[1]) return null
  try {
    const userId = decodeURIComponent(parts[0])
    const rootId = decodeURIComponent(parts[1])
    if (!userId || !rootId) return null
    return { userId, rootId }
  } catch {
    return null
  }
}

export function loadAllUserThreadDrafts(userId: string): Record<string, string> {
  if (!userId || typeof localStorage === 'undefined') return {}
  try {
    const out: Record<string, string> = {}
    let count = 0
    for (let i = 0; i < localStorage.length && count < MAX_STORED_CHANNELS; i++) {
      const k = localStorage.key(i)
      if (!k) continue
      const parsed = parseThreadDraftKey(k)
      if (!parsed || parsed.userId !== userId) continue
      const raw = localStorage.getItem(k)
      if (!raw) continue
      const text = raw.slice(0, MAX_TEXT_PER_CHANNEL)
      if (text) {
        out[parsed.rootId] = text
        count++
      }
    }
    return out
  } catch {
    return {}
  }
}

export function saveThreadDraft(userId: string, rootId: string, textVal: string): void {
  if (!userId || !rootId || typeof localStorage === 'undefined') return
  try {
    const key = threadDraftKeyFor(userId, rootId)
    const text = typeof textVal === 'string' && textVal.length > 0
      ? textVal.slice(0, MAX_TEXT_PER_CHANNEL)
      : ''
    if (!text) localStorage.removeItem(key)
    else localStorage.setItem(key, text)
  } catch {
    // Private browsing or quota exceeded: degrade quietly.
  }
}

export function clearThreadDraft(userId: string, rootId: string): void {
  if (!userId || !rootId || typeof localStorage === 'undefined') return
  try {
    localStorage.removeItem(threadDraftKeyFor(userId, rootId))
  } catch {
    // Ignore storage access errors.
  }
}

export function unsentKeyFor(userId: string): string {
  return `${UNSENT_DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}`
}

function sanitizeReplyTarget(raw: unknown): StoredPendingReplyTarget | null {
  if (!raw || typeof raw !== 'object') return null
  const r = raw as Record<string, unknown>
  if (typeof r.channel !== 'string' || !r.channel || typeof r.id !== 'string' || !r.id) return null
  if (typeof r.sender !== 'string' || typeof r.quote !== 'string') return null
  const out: StoredPendingReplyTarget = {
    channel: r.channel,
    id: r.id,
    sender: r.sender.slice(0, 200),
    quote: r.quote.slice(0, 300),
  }
  if (typeof r.num === 'number' && Number.isFinite(r.num)) out.num = r.num
  return out
}

export function loadAllUserPendingSends(userId: string): StoredPendingSend[] {
  if (!userId || typeof localStorage === 'undefined') return []
  try {
    const raw = localStorage.getItem(unsentKeyFor(userId))
    if (!raw) return []
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const out: StoredPendingSend[] = []
    for (const item of parsed) {
      if (!item || typeof item !== 'object') continue
      const r = item as Record<string, unknown>
      if (typeof r.localId !== 'string' || !r.localId.startsWith('local-')) continue
      if (typeof r.channel !== 'string' || !r.channel) continue
      const body = typeof r.body === 'string' ? r.body.slice(0, MAX_TEXT_PER_CHANNEL) : ''
      const attachments = Array.isArray(r.attachments)
        ? r.attachments.map(sanitizeAttachment).filter((a): a is Attachment => a !== null).slice(0, MAX_PENDING_PER_ROOM)
        : []
      if (!body && !attachments.length) continue
      const knownIds = Array.isArray(r.knownIds)
        ? r.knownIds.filter((x): x is string => typeof x === 'string' && x.length > 0).slice(0, 200)
        : []
      out.push({
        localId: r.localId,
        channel: r.channel,
        threadRootId: typeof r.threadRootId === 'string' && r.threadRootId ? r.threadRootId : undefined,
        body,
        attachments,
        replyTarget: sanitizeReplyTarget(r.replyTarget),
        knownIds,
        minServerNum: typeof r.minServerNum === 'number' && Number.isFinite(r.minServerNum) ? r.minServerNum : 0,
        minServerTsMs: typeof r.minServerTsMs === 'number' && Number.isFinite(r.minServerTsMs) ? r.minServerTsMs : 0,
        sentAt: typeof r.sentAt === 'number' && Number.isFinite(r.sentAt) ? r.sentAt : Date.now(),
        notSent: r.notSent === true ? true : undefined,
        ownerClosed: r.ownerClosed === true ? true : undefined,
      })
      if (out.length >= MAX_STORED_UNSENT) break
    }
    return out
  } catch {
    return []
  }
}

export function saveUserPendingSends(userId: string, records: StoredPendingSend[]): void {
  if (!userId || typeof localStorage === 'undefined') return
  try {
    const key = unsentKeyFor(userId)
    if (!records.length) {
      localStorage.removeItem(key)
      return
    }
    const trimmed = records.slice(-MAX_STORED_UNSENT).map((r) => ({
      ...r,
      body: r.body.slice(0, MAX_TEXT_PER_CHANNEL),
      attachments: r.attachments.slice(0, MAX_PENDING_PER_ROOM),
      knownIds: r.knownIds.slice(-200),
    }))
    localStorage.setItem(key, JSON.stringify(trimmed))
  } catch {
    // Private browsing or quota exceeded: degrade quietly.
  }
}

export function upsertUserPendingSend(userId: string, record: StoredPendingSend): void {
  if (!userId || typeof localStorage === 'undefined') return
  const existing = loadAllUserPendingSends(userId)
  const idx = existing.findIndex((r) => r.localId === record.localId)
  if (idx >= 0) existing[idx] = record
  else existing.push(record)
  saveUserPendingSends(userId, existing)
}

export function removeUserPendingSend(userId: string, localId: string): void {
  if (!userId || !localId || typeof localStorage === 'undefined') return
  const existing = loadAllUserPendingSends(userId)
  const next = existing.filter((r) => r.localId !== localId)
  if (next.length !== existing.length) {
    saveUserPendingSends(userId, next)
  }
}

export function markUserPendingSendsOwnerClosed(userId: string, localIds: string[]): void {
  if (!userId || !localIds.length || typeof localStorage === 'undefined') return
  const idSet = new Set(localIds)
  const existing = loadAllUserPendingSends(userId)
  let changed = false
  for (const rec of existing) {
    if (idSet.has(rec.localId) && !rec.ownerClosed) {
      rec.ownerClosed = true
      changed = true
    }
  }
  if (changed) saveUserPendingSends(userId, existing)
}

export function cardDraftKeyFor(userId: string, cardKey: string): string {
  return `${CARD_DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}.${encodeURIComponent(cardKey)}`
}

export function parseCardDraftKey(key: string): { userId: string; cardKey: string } | null {
  if (!key || !key.startsWith(CARD_DRAFT_KEY_PREFIX)) return null
  const rest = key.slice(CARD_DRAFT_KEY_PREFIX.length)
  const dot = rest.indexOf('.')
  if (dot <= 0 || dot >= rest.length - 1) return null
  try {
    const userId = decodeURIComponent(rest.slice(0, dot))
    const cardKey = decodeURIComponent(rest.slice(dot + 1))
    if (!userId || !cardKey) return null
    return { userId, cardKey }
  } catch {
    return null
  }
}

export function loadCardDraft(userId: string, cardKey: string): string {
  if (!userId || !cardKey || typeof localStorage === 'undefined') return ''
  try {
    const raw = localStorage.getItem(cardDraftKeyFor(userId, cardKey))
    return raw ? raw.slice(0, MAX_TEXT_PER_CHANNEL) : ''
  } catch {
    return ''
  }
}

export function saveCardDraft(userId: string, cardKey: string, textVal: string): void {
  if (!userId || !cardKey || typeof localStorage === 'undefined') return
  try {
    const key = cardDraftKeyFor(userId, cardKey)
    const text = typeof textVal === 'string' && textVal.length > 0
      ? textVal.slice(0, MAX_TEXT_PER_CHANNEL)
      : ''
    if (!text) localStorage.removeItem(key)
    else localStorage.setItem(key, text)
  } catch {
    // Private browsing or quota exceeded: degrade quietly.
  }
}

export function clearCardDraft(userId: string, cardKey: string): void {
  if (!userId || !cardKey || typeof localStorage === 'undefined') return
  try {
    localStorage.removeItem(cardDraftKeyFor(userId, cardKey))
  } catch {
    // Ignore storage access errors.
  }
}

export function pruneCardDraftsByPrefix(userId: string, cardKeyPrefix: string, activeCardKeys: Set<string>): void {
  if (!userId || !cardKeyPrefix || typeof localStorage === 'undefined') return
  try {
    const toRemove: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i)
      if (!k) continue
      const parsed = parseCardDraftKey(k)
      if (!parsed || parsed.userId !== userId) continue
      if (!parsed.cardKey.startsWith(cardKeyPrefix)) continue
      if (!activeCardKeys.has(parsed.cardKey)) toRemove.push(k)
    }
    for (const k of toRemove) localStorage.removeItem(k)
  } catch {
    // Ignore storage access errors.
  }
}

export function cardTalkDraftKeyFor(userId: string, cardKey: string): string {
  return `${CARD_TALK_DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}.${encodeURIComponent(cardKey)}`
}

export function parseCardTalkDraftKey(key: string): { userId: string; cardKey: string } | null {
  if (!key || !key.startsWith(CARD_TALK_DRAFT_KEY_PREFIX)) return null
  const rest = key.slice(CARD_TALK_DRAFT_KEY_PREFIX.length)
  const dot = rest.indexOf('.')
  if (dot <= 0 || dot >= rest.length - 1) return null
  try {
    const userId = decodeURIComponent(rest.slice(0, dot))
    const cardKey = decodeURIComponent(rest.slice(dot + 1))
    if (!userId || !cardKey) return null
    return { userId, cardKey }
  } catch {
    return null
  }
}

function sanitizeCardTalkMeta(raw: unknown): StoredCardTalkMeta | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined
  const r = raw as Record<string, unknown>
  if (typeof r.title !== 'string' || typeof r.roomId !== 'string' || typeof r.roomName !== 'string') return undefined
  const title = r.title.slice(0, 300)
  const roomId = r.roomId.slice(0, 200)
  const roomName = r.roomName.slice(0, 200)
  if (!title || !roomId || !roomName) return undefined
  const out: StoredCardTalkMeta = { title, roomId, roomName }
  if (typeof r.cardId === 'string' && r.cardId) out.cardId = r.cardId.slice(0, 200)
  if (typeof r.agentName === 'string' && r.agentName) out.agentName = r.agentName.slice(0, 200)
  if (typeof r.agentHandle === 'string' && r.agentHandle) out.agentHandle = r.agentHandle.slice(0, 200)
  return out
}

export function parseCardTalkDraftValue(raw: string | null): StoredCardTalkDraft | null {
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown> | null
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed) && parsed.v === 1 && typeof parsed.text === 'string') {
      const text = parsed.text.slice(0, MAX_TEXT_PER_CHANNEL)
      if (!text) return null
      const out: StoredCardTalkDraft = { text }
      if (parsed.spoken === true) out.spoken = true
      const meta = sanitizeCardTalkMeta(parsed.meta)
      if (meta) out.meta = meta
      return out
    }
  } catch {
    // Legacy plain-text card-talk draft entry: fall through below.
  }
  const text = raw.slice(0, MAX_TEXT_PER_CHANNEL)
  return text ? { text } : null
}

export function loadAllUserCardTalkDrafts(userId: string): StoredCardTalkDrafts {
  const empty: StoredCardTalkDrafts = { text: {}, spoken: {}, meta: {} }
  if (!userId || typeof localStorage === 'undefined') return empty
  try {
    const text: Record<string, string> = {}
    const spoken: Record<string, boolean> = {}
    const meta: Record<string, StoredCardTalkMeta> = {}
    let count = 0
    for (let i = 0; i < localStorage.length && count < MAX_STORED_CHANNELS; i++) {
      const k = localStorage.key(i)
      if (!k) continue
      const parsed = parseCardTalkDraftKey(k)
      if (!parsed || parsed.userId !== userId) continue
      const val = parseCardTalkDraftValue(localStorage.getItem(k))
      if (!val) continue
      text[parsed.cardKey] = val.text
      if (val.spoken) spoken[parsed.cardKey] = true
      if (val.meta) meta[parsed.cardKey] = val.meta
      count++
    }
    return { text, spoken, meta }
  } catch {
    return empty
  }
}

export function saveCardTalkDraft(
  userId: string,
  cardKey: string,
  textVal: string,
  opts?: { spoken?: boolean; meta?: StoredCardTalkMeta },
): void {
  if (!userId || !cardKey || typeof localStorage === 'undefined') return
  try {
    const key = cardTalkDraftKeyFor(userId, cardKey)
    const text = typeof textVal === 'string' && textVal.length > 0
      ? textVal.slice(0, MAX_TEXT_PER_CHANNEL)
      : ''
    if (!text) {
      localStorage.removeItem(key)
      return
    }
    const payload: Record<string, unknown> = { v: 1, text }
    if (opts?.spoken) payload.spoken = true
    const cleanMeta = sanitizeCardTalkMeta(opts?.meta)
    if (cleanMeta) payload.meta = cleanMeta
    localStorage.setItem(key, JSON.stringify(payload))
  } catch {
    // Private browsing or quota exceeded: degrade quietly.
  }
}

export function clearCardTalkDraftStorage(userId: string, cardKey: string): void {
  if (!userId || !cardKey || typeof localStorage === 'undefined') return
  try {
    localStorage.removeItem(cardTalkDraftKeyFor(userId, cardKey))
  } catch {
    // Ignore storage access errors.
  }
}

export interface StoredSceneTableDraft {
  text: string
  quoteMode?: boolean
  quoteMessageId?: string
  idempotencyKey?: string
  idempotencyFingerprint?: string
}

export function sceneTableDraftKeyFor(userId: string, roomId: string, tableId: string): string {
  return `${SCENE_TABLE_DRAFT_KEY_PREFIX}${encodeURIComponent(userId)}.${encodeURIComponent(roomId)}.${encodeURIComponent(tableId)}`
}

export function loadSceneTableDraft(userId: string, roomId: string, tableId: string): StoredSceneTableDraft | null {
  if (!userId || !roomId || !tableId || typeof localStorage === 'undefined') return null
  try {
    const raw = localStorage.getItem(sceneTableDraftKeyFor(userId, roomId, tableId))
    if (!raw) return null
    const parsed = JSON.parse(raw) as Record<string, unknown> | null
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
    const text = typeof parsed.text === 'string' ? parsed.text.slice(0, MAX_TEXT_PER_CHANNEL) : ''
    const quoteMode = parsed.quoteMode === true
    const quoteMessageId = typeof parsed.quoteMessageId === 'string' ? parsed.quoteMessageId.slice(0, 200) : ''
    if (!text && !quoteMode && !quoteMessageId) return null
    const idempotencyKey = typeof parsed.idempotencyKey === 'string' ? parsed.idempotencyKey.trim().slice(0, 128) : ''
    const idempotencyFingerprint = typeof parsed.idempotencyFingerprint === 'string'
      ? parsed.idempotencyFingerprint.slice(0, MAX_TEXT_PER_CHANNEL + 512)
      : ''
    const out: StoredSceneTableDraft = { text, quoteMode, quoteMessageId }
    if (idempotencyKey && idempotencyFingerprint) {
      out.idempotencyKey = idempotencyKey
      out.idempotencyFingerprint = idempotencyFingerprint
    }
    return out
  } catch {
    return null
  }
}

export function saveSceneTableDraft(
  userId: string,
  roomId: string,
  tableId: string,
  draft: StoredSceneTableDraft,
): void {
  if (!userId || !roomId || !tableId || typeof localStorage === 'undefined') return
  try {
    const key = sceneTableDraftKeyFor(userId, roomId, tableId)
    const text = typeof draft.text === 'string' ? draft.text.slice(0, MAX_TEXT_PER_CHANNEL) : ''
    const quoteMode = draft.quoteMode === true
    const quoteMessageId = typeof draft.quoteMessageId === 'string' ? draft.quoteMessageId.slice(0, 200) : ''
    if (!text && !quoteMode && !quoteMessageId) {
      localStorage.removeItem(key)
    } else {
      const payload: StoredSceneTableDraft = { text, quoteMode, quoteMessageId }
      const idempotencyKey = typeof draft.idempotencyKey === 'string' ? draft.idempotencyKey.trim().slice(0, 128) : ''
      const idempotencyFingerprint = typeof draft.idempotencyFingerprint === 'string'
        ? draft.idempotencyFingerprint.slice(0, MAX_TEXT_PER_CHANNEL + 512)
        : ''
      if (idempotencyKey && idempotencyFingerprint) {
        payload.idempotencyKey = idempotencyKey
        payload.idempotencyFingerprint = idempotencyFingerprint
      }
      localStorage.setItem(key, JSON.stringify(payload))
    }
  } catch {
    // Private browsing or storage quota exceeded: degrade quietly.
  }
}

export function clearSceneTableDraft(userId: string, roomId: string, tableId: string): void {
  if (!userId || !roomId || !tableId || typeof localStorage === 'undefined') return
  try {
    localStorage.removeItem(sceneTableDraftKeyFor(userId, roomId, tableId))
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
      if (k && (k.startsWith(DRAFT_KEY_PREFIX) || k.startsWith(THREAD_DRAFT_KEY_PREFIX) || k.startsWith(CARD_DRAFT_KEY_PREFIX) || k.startsWith(CARD_TALK_DRAFT_KEY_PREFIX) || k.startsWith(SCENE_TABLE_DRAFT_KEY_PREFIX) || k.startsWith(UNSENT_DRAFT_KEY_PREFIX))) toRemove.push(k)
    }
    for (const k of toRemove) localStorage.removeItem(k)
  } catch {
    // Ignore storage access errors.
  }
}
