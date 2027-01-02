// The app store: a reactive singleton wiring the REST api + the gateway client
// into view state. Components read `state` and call `actions`.
import { reactive, watch } from 'vue'
import { safeAvatarUrl } from './lib/avatar'
import { loadSoundsOff, saveSoundsOff, setSoundsOffState } from './lib/soundPrefs'
import type { ShipState } from './lib/ship'
import {
  applyServerCallState,
  handleServerCallKicked,
  hangUp as hangUpActiveCall,
  setCallSelfUser,
} from './lib/callSession'
import {
  api,
  takeNotificationsUnreadCount,
  type ApiError,
  type Attachment,
  type CallState,
  type Command,
  type CreateTaskInput,
  type DndCharacter,
  type GifSendItem,
  type GiphyConfig,
  type InitiativeRound,
  type PictureNote,
  type RoomPin,
  type RoomMembersResponse,
  type RoomSceneResponse,
  type RoomUnread,
  type SceneDefinition,
  type SceneTableDetail,
  type SearchHit,
  type SubPersona,
  type TaskCheckInput,
  type TaskGoalInput,
  type TaskHandinInput,
  type TaskView,
  type ThreadResponse,
  type ThreadSummary,
  type User,
  type Server,
  type Room,
  type Persona,
  type Message,
  type CardView,
  type OpenBoard,
  type OpenItem,
  type SharedPageView,
  type Notification,
  type RoomNotificationPref,
  type Participant,
  type RegistryMember,
  type DMSummary,
} from './api'
import { Gateway } from './gateway'
export const OFFLINE_SEND_NOTICE = "No connection right now. Your text is still here, send it when you're back online."
export const UNCONFIRMED_SEND_TIMEOUT_MS = 10_000
export const SENT_AFTER_ALL_NOTICE = 'It was sent after all.'

export function formatRoomNotifSummary(roomKind: 'people' | 'working', mode: 'called' | 'silent'): string {
  if (mode === 'silent') {
    return 'Nothing rings in this room. Decision cards still appear in Alerts without a number.'
  }
  if (roomKind === 'working') {
    return 'Rings when a person calls you or a decision card waits on you. Agents and thread replies stay silent.'
  }
  return 'Rings when you are called, in threads you joined, and on decision cards or tasks.'
}
import { useCharacterPanel } from './composables/useCharacterPanel'
import { invalidateCustomEmojiCache, loadCustomEmoji } from './lib/customEmoji'
import {
  clearAllDeviceDrafts,
  clearCardDraft,
  clearCardTalkDraftStorage,
  EXPIRED_PICTURE_MESSAGE,
  loadAllUserCardTalkDrafts,
  loadAllUserDrafts,
  loadAllUserPendingSends,
  loadAllUserThreadDrafts,
  loadCardDraft,
  markUserPendingSendsOwnerClosed,
  parseCardTalkDraftKey,
  parseCardTalkDraftValue,
  parseChannelDraftValue,
  parseDraftKey,
  parseThreadDraftKey,
  removeUserPendingSend,
  saveCardTalkDraft,
  saveChannelDraft,
  saveThreadDraft,
  upsertUserPendingSend,
  type StoredPendingSend,
} from './lib/drafts'
import { captureAttachHashFromLocation, isAttachRoute } from './lib/attach'
import { loadVoiceAutoSend, saveVoiceAutoSend, recordVoiceOutcome } from './lib/voicePrefs'
import { clearAllVoiceCaches, pruneOldVoiceCaches } from './lib/voiceRecorder'

export interface ClosedPlaceNotice {
  kind: 'dm-deleted' | 'room-gone' | 'server-gone'
  channelId: string
  label: string
  message: string
  unsentDraft: string
  threadUnsentDraft?: string
  inFlightNotice?: string
}

const logoutCleanups: Array<() => void> = []
export function registerLogoutCleanup(fn: () => void) {
  logoutCleanups.push(fn)
}

const channelGoneCleanups: Array<(channelId: string, reason: 'dm-deleted' | 'room-gone' | 'server-gone') => string | void> = []
const closedChannels = new Set<string>()
export function registerChannelGoneCleanup(
  fn: (channelId: string, reason: 'dm-deleted' | 'room-gone' | 'server-gone') => string | void,
) {
  channelGoneCleanups.push(fn)
}

function runChannelGoneCleanups(channelId: string, reason: 'dm-deleted' | 'room-gone' | 'server-gone'): string[] {
  const notices: string[] = []
  for (const fn of channelGoneCleanups) {
    try {
      const msg = fn(channelId, reason)
      if (msg && !notices.includes(msg)) notices.push(msg)
    } catch { /* ignore */ }
  }
  return notices
}

const ROOM_READ_THROTTLE_MS = 2000
const ROOM_READ_RETRY_BASE_MS = 4000
const ROOM_READ_RETRY_MAX_MS = 60_000
const LEGACY_READ_PREFIX = 'cm.lastRead.'
const DM_READ_NUM_PREFIX = 'cm.lastReadNum.'
const DM_READ_INIT_PREFIX = 'cm.dmReadInit.'
const countedUnreadNums = new Map<string, Set<number>>()
const roomCountedToNum = new Map<string, number>()
let roomUnreadRemoveSeq = 0
let unreadRefreshInFlightServer = ''
let unreadRefreshNeedsRerun = false
const lastReadSentAt = new Map<string, number>()
const pendingReadMarks = new Map<string, { messageId: string; messageNum: number }>()
const inFlightReadMarks = new Map<string, { messageId: string; messageNum: number }>()
const readMarkRetryDelayMs = new Map<string, number>()
const readMarkTimers = new Map<string, ReturnType<typeof setTimeout>>()
let readFlushListenersBound = false

function pruneCountedUnreadNums(ch: string, upToNum: number) {
  if (upToNum <= 0) return
  const set = countedUnreadNums.get(ch)
  if (!set) return
  for (const n of set) {
    if (n <= upToNum) set.delete(n)
  }
  if (set.size === 0) countedUnreadNums.delete(ch)
}

function clearAllLegacyReadMarks() {
  if (typeof localStorage === 'undefined') return
  try {
    const toRemove: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i)
      if (k && (k.startsWith(LEGACY_READ_PREFIX) || k.startsWith(DM_READ_NUM_PREFIX) || k.startsWith(DM_READ_INIT_PREFIX))) toRemove.push(k)
    }
    for (const k of toRemove) localStorage.removeItem(k)
  } catch { /* ignore */ }
}

function dmReadStorageKey(dmId: string): string {
  return `${LEGACY_READ_PREFIX}${dmId}`
}

function dmReadNumStorageKey(dmId: string): string {
  return `${DM_READ_NUM_PREFIX}${dmId}`
}

function dmReadInitKey(userId: string): string {
  return `${DM_READ_INIT_PREFIX}${userId}`
}

function readStoredDMReadId(dmId: string): string {
  if (!dmId || typeof localStorage === 'undefined') return ''
  try { return localStorage.getItem(dmReadStorageKey(dmId)) ?? '' } catch { return '' }
}

function writeStoredDMReadId(dmId: string, messageId: string) {
  if (!dmId || !messageId || messageId.startsWith('local-') || typeof localStorage === 'undefined') return
  try { localStorage.setItem(dmReadStorageKey(dmId), messageId) } catch { /* private mode */ }
}

function readStoredDMReadNum(dmId: string): number {
  if (!dmId || typeof localStorage === 'undefined') return 0
  try {
    const raw = localStorage.getItem(dmReadNumStorageKey(dmId))
    const n = raw ? Number(raw) : 0
    return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
  } catch { return 0 }
}

function writeStoredDMReadNum(dmId: string, num?: number) {
  if (!dmId || typeof num !== 'number' || !Number.isFinite(num) || num <= 0 || typeof localStorage === 'undefined') return
  const next = Math.floor(num)
  const prev = readStoredDMReadNum(dmId)
  if (next <= prev) return
  try { localStorage.setItem(dmReadNumStorageKey(dmId), String(next)) } catch { /* private mode */ }
}

function latestKnownDMMessage(dmId: string): { id: string; num: number } {
  const list = state.messages[dmId]
  if (list?.length) {
    for (let i = list.length - 1; i >= 0; i--) {
      const m = list[i]
      if (m && !m.id.startsWith('local-') && !m.deletedAt) {
        return { id: m.id, num: typeof m.num === 'number' && m.num > 0 ? m.num : 0 }
      }
    }
  }
  const summary = state.dms.find((d) => d.id === dmId)
  return {
    id: summary?.lastMessageId ?? '',
    num: typeof summary?.lastMessageNum === 'number' && summary.lastMessageNum > 0 ? summary.lastMessageNum : 0,
  }
}

function clearAllRoomReadMarkState() {
  state.roomUnread = {}
  state.roomReadMarks = {}
  state.roomServerById = {}
  countedUnreadNums.clear()
  roomCountedToNum.clear()
  roomUnreadRemoveSeq = 0
  unreadRefreshInFlightServer = ''
  unreadRefreshNeedsRerun = false
  pendingReadMarks.clear()
  inFlightReadMarks.clear()
  readMarkRetryDelayMs.clear()
  lastReadSentAt.clear()
  for (const t of readMarkTimers.values()) clearTimeout(t)
  readMarkTimers.clear()
}

function unsavedReadTargetNum(ch: string): number {
  const p = pendingReadMarks.get(ch)?.messageNum ?? 0
  const f = inFlightReadMarks.get(ch)?.messageNum ?? 0
  return Math.max(p, f)
}

function applyServerRoomUnreadSnapshot(
  ch: string,
  hasMark: boolean,
  lastReadNum: number,
  lastReadId: string,
  unreadCount: number,
  countedToNum?: number,
) {
  if (!ch) return
  const unsavedNum = unsavedReadTargetNum(ch)
  if (unsavedNum > lastReadNum) {
    // A newer read mark is still waiting to save or retry; do not revert this
    // room's unread count back to a stale pre-mark snapshot.
    return
  }
  const cur = state.roomReadMarks[ch]
  if (hasMark && cur?.hasMark && lastReadNum < cur.lastReadNum) return
  const effectiveCountedTo = Math.max(lastReadNum, countedToNum ?? lastReadNum)
  state.roomReadMarks[ch] = {
    hasMark,
    lastReadNum,
    lastReadId: lastReadId || cur?.lastReadId || '',
  }
  roomCountedToNum.set(ch, Math.max(roomCountedToNum.get(ch) ?? 0, effectiveCountedTo))
  pruneCountedUnreadNums(ch, effectiveCountedTo)
  const extraLive = countedUnreadNums.get(ch)?.size ?? 0
  state.roomUnread[ch] = Math.min(100, Math.max(0, unreadCount) + extraLive)
}

function applyRoomUnreadRows(rows: RoomUnread[], serverId?: string) {
  for (const u of rows) {
    if (!u.roomId) continue
    if (serverId) state.roomServerById[u.roomId] = serverId
    applyServerRoomUnreadSnapshot(
      u.roomId,
      Boolean(u.hasReadMark),
      u.lastReadNum ?? 0,
      u.lastReadId ?? '',
      u.unreadCount ?? 0,
      u.countedToNum,
    )
  }
}

function syncRoomsUnreadsAndInit(serverId: string, fetchedRooms: Room[]) {
  const missingMarkIds: string[] = []
  for (const r of fetchedRooms) {
    if (serverId && r.id) state.roomServerById[r.id] = serverId
    if (r.hasReadMark !== undefined || r.unreadCount !== undefined) {
      applyServerRoomUnreadSnapshot(
        r.id,
        Boolean(r.hasReadMark),
        r.lastReadNum ?? 0,
        r.lastReadId ?? '',
        r.unreadCount ?? 0,
        r.countedToNum,
      )
      if (r.hasReadMark === false) {
        missingMarkIds.push(r.id)
      } else if (r.hasReadMark === true) {
        try { localStorage.removeItem(LEGACY_READ_PREFIX + r.id) } catch { /* ignore */ }
      }
    }
  }
  if (missingMarkIds.length === 0) return
  const legacyMarks: Record<string, string> = {}
  for (const rid of missingMarkIds) {
    try {
      const saved = localStorage.getItem(LEGACY_READ_PREFIX + rid)
      if (saved) legacyMarks[rid] = saved
    } catch { /* ignore */ }
  }
  void api.initServerReadMarks(serverId, legacyMarks).then((res) => {
    for (const rid of missingMarkIds) {
      try { localStorage.removeItem(LEGACY_READ_PREFIX + rid) } catch { /* ignore */ }
    }
    if (!state.me || state.currentServerId !== serverId) return
    applyRoomUnreadRows(res.rooms ?? [], serverId)
  }).catch(() => { /* non-fatal; retried on next server sync */ })
}

function applyRoomUnreadEvent(serverId: string, ch: string, op: 'add' | 'remove', messageNum: number) {
  if (!ch || messageNum <= 0) return
  if (serverId) state.roomServerById[ch] = serverId
  const mark = state.roomReadMarks[ch]
  if (mark && mark.hasMark && messageNum <= mark.lastReadNum) return
  if (op === 'add') {
    const countedTo = roomCountedToNum.get(ch) ?? 0
    if (messageNum <= countedTo) return
    let set = countedUnreadNums.get(ch)
    if (!set) {
      set = new Set<number>()
      countedUnreadNums.set(ch, set)
    }
    if (set.has(messageNum)) return
    set.add(messageNum)
    const cur = state.roomUnread[ch] ?? 0
    state.roomUnread[ch] = Math.min(100, cur + 1)
    return
  }
  if (op === 'remove') {
    roomUnreadRemoveSeq++
    if (countedUnreadNums.get(ch)?.delete(messageNum)) {
      const cur = state.roomUnread[ch] ?? 0
      if (cur >= 100) {
        void actions.refreshServerUnreads(serverId || state.currentServerId)
      } else if (cur > 0) {
        state.roomUnread[ch] = cur - 1
      }
      return
    }
    // Message was not in the post-snapshot live-add set: a fresh server count
    // may already have excluded it. Reconcile from the server instead of
    // subtracting one too many.
    const cur = state.roomUnread[ch] ?? 0
    if (cur > 0) {
      void actions.refreshServerUnreads(serverId || state.currentServerId)
    }
  }
}

function applyRoomReadMark(ch: string, lastReadNum: number, lastReadId: string, unreadCount: number, countedToNum?: number) {
  applyServerRoomUnreadSnapshot(ch, true, lastReadNum, lastReadId, unreadCount, countedToNum)
}

function schedulePendingRoomReadMark(roomId: string, delayMs: number) {
  const existing = readMarkTimers.get(roomId)
  if (existing !== undefined) {
    clearTimeout(existing)
    readMarkTimers.delete(roomId)
  }
  const timer = setTimeout(() => {
    readMarkTimers.delete(roomId)
    sendPendingRoomReadMark(roomId, false)
  }, Math.max(0, delayMs))
  readMarkTimers.set(roomId, timer)
}

function mergePendingRoomReadMark(roomId: string, mark: { messageId: string; messageNum: number }) {
  const cur = pendingReadMarks.get(roomId)
  if (
    !cur ||
    mark.messageNum > cur.messageNum ||
    (mark.messageNum === cur.messageNum && !cur.messageId && mark.messageId)
  ) {
    pendingReadMarks.set(roomId, mark)
  }
}

function sendPendingRoomReadMark(roomId: string, keepalive: boolean) {
  const pending = pendingReadMarks.get(roomId)
  if (!pending || !state.me) return
  pendingReadMarks.delete(roomId)
  const existingTimer = readMarkTimers.get(roomId)
  if (existingTimer !== undefined) {
    clearTimeout(existingTimer)
    readMarkTimers.delete(roomId)
  }
  inFlightReadMarks.set(roomId, pending)
  lastReadSentAt.set(roomId, Date.now())
  const body: { messageId?: string; messageNum?: number } = {}
  if (pending.messageId) body.messageId = pending.messageId
  if (pending.messageNum > 0) body.messageNum = pending.messageNum
  const startRemoveSeq = roomUnreadRemoveSeq
  void api.markRoomRead(roomId, body, { keepalive }).then((res) => {
    if (inFlightReadMarks.get(roomId) === pending) {
      inFlightReadMarks.delete(roomId)
    }
    readMarkRetryDelayMs.delete(roomId)
    if (!state.me || !res?.roomId) return
    applyRoomReadMark(
      res.roomId,
      res.lastReadNum,
      res.lastReadId ?? '',
      res.unreadCount,
      res.countedToNum ?? res.lastReadNum,
    )
    if (roomUnreadRemoveSeq !== startRemoveSeq && state.currentServerId) {
      void actions.refreshServerUnreads(state.currentServerId)
    }
    if (pendingReadMarks.has(roomId)) {
      const elapsed = Date.now() - (lastReadSentAt.get(roomId) ?? 0)
      if (elapsed >= ROOM_READ_THROTTLE_MS) {
        sendPendingRoomReadMark(roomId, false)
      } else {
        schedulePendingRoomReadMark(roomId, ROOM_READ_THROTTLE_MS - elapsed)
      }
    }
  }).catch((err: unknown) => {
    if (inFlightReadMarks.get(roomId) === pending) {
      inFlightReadMarks.delete(roomId)
    }
    if (!state.me) return
    const status = (err as { status?: number } | null | undefined)?.status
    if (status === 404 || status === 401 || status === 403) {
      readMarkRetryDelayMs.delete(roomId)
      return
    }
    mergePendingRoomReadMark(roomId, pending)
    const prevDelay = readMarkRetryDelayMs.get(roomId) ?? 0
    const nextDelay = Math.min(
      ROOM_READ_RETRY_MAX_MS,
      prevDelay > 0 ? prevDelay * 2 : ROOM_READ_RETRY_BASE_MS,
    )
    readMarkRetryDelayMs.set(roomId, nextDelay)
    schedulePendingRoomReadMark(roomId, nextDelay)
  })
}

function flushPendingRoomReadMarks(keepalive: boolean) {
  for (const [roomId, timer] of readMarkTimers.entries()) {
    clearTimeout(timer)
    readMarkTimers.delete(roomId)
  }
  for (const roomId of [...pendingReadMarks.keys()]) {
    sendPendingRoomReadMark(roomId, keepalive)
  }
}

function ensureReadFlushListeners() {
  if (readFlushListenersBound || typeof window === 'undefined') return
  readFlushListenersBound = true
  window.addEventListener('pagehide', () => flushPendingRoomReadMarks(true))
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) flushPendingRoomReadMarks(true)
      else clearVisibleDMUnread()
    })
  }
}

export function isDMVisibleToUser(dmId: string): boolean {
  if (!dmId || state.ui.view !== 'chat' || state.currentDMId !== dmId) return false
  if (state.shipOpen || state.ui.drawer || state.ui.rosterOpen) return false
  if (state.viewingAround[dmId]) return false
  if (typeof document !== 'undefined' && document.hidden) return false
  return true
}

function clearVisibleDMUnread() {
  const id = state.currentDMId
  if (!id || !isDMVisibleToUser(id)) return
  if (state.dmUnread[id]) delete state.dmUnread[id]
  if (state.dmHasUnreadDot[id]) delete state.dmHasUnreadDot[id]
}

export const LIVE_MESSAGE_LIMIT = 300

interface State {
  loading: boolean
  authMode: string
  me: User | null
  connected: boolean
  restarting: boolean
  restartNote: string
  serverVersion: string
  updateAvailable: boolean
  sendError: string
  channelNotice: Record<string, string>
  unsentThreadNotice: Record<string, { rootId: string; text: string }>
  replyTarget: { channel: string; id: string; num?: number; sender: string; quote: string } | null
  servers: Server[]
  currentServerId: string
  currentServerToken: string
  rooms: Room[]
  currentRoomId: string
  dms: DMSummary[]
  currentDMId: string
  personas: Persona[]
  registry: RegistryMember[]
  messages: Record<string, Message[]>
  tasks: Record<string, TaskView[]>
  cards: Record<string, CardView[]>
  roomMembers: Record<string, RoomMembersResponse>
  roomScenes: Record<string, RoomSceneResponse>
  roomViewMode: Record<string, 'scene' | 'chat'>
  sceneChairNotice: Record<string, string>
  sceneChairBoards: Record<string, OpenBoard>
  sceneTables: Record<string, SceneTableDetail>
  sceneTableLoading: Record<string, boolean>
  roster: Record<string, Participant[]>
  typing: Record<string, Record<string, number>> // channel → who → expiry ms
  typingPersonas: Record<string, Record<string, number>> // channel → personaId → expiry ms
  notifications: Notification[]
  notificationsCapped: boolean
  notificationsCappedRooms: Record<string, boolean>
  notificationsServerUnread: number | null
  roomNotifPrefs: Record<string, RoomNotificationPref>
  roomNotifOpen: boolean
  roomUnread: Record<string, number>
  roomServerById: Record<string, string>
  dmUnread: Record<string, number>
  dmHasUnreadDot: Record<string, boolean>
  roomReadMarks: Record<string, { hasMark: boolean; lastReadNum: number; lastReadId: string }>
  openBoard: OpenBoard | null
  openAllWaitingCount: number
  openWaitingByServer: Record<string, number>
  openScope: 'server' | 'all'
  openLoading: boolean
  openFocusCardId: string
  openFocusNotice: string
  sharedPage: SharedPageView | null
  sharedPageEnabled: boolean
  sharedLoading: boolean
  sharedError: string
  commands: Command[]
  initiative: Record<string, InitiativeRound | undefined> // channel → active round
  cast: Record<string, SubPersona[]> // channel → cast members (DH-2)
  dndCharacters: Record<string, DndCharacter[]> // room → campaign roster (DH-4 HP chips)
  dndCampaign: Record<string, string> // room → bound campaign name ('' = D&D off)
  filesEnabled: boolean
  filesAvailable: boolean
  voiceEnabled: boolean
  voiceHash: string
  voiceDownloadMB: number
  voiceAutoSend: boolean
  soundsOff: boolean
  spokenDrafts: Record<string, { rawText: string; spoken: boolean }>
  cardTalkDrafts: Record<string, string>
  cardTalkSpoken: Record<string, boolean>
  cardTalkMeta: Record<string, { title: string; roomId: string; roomName: string; cardId?: string; agentName?: string; agentHandle?: string }>
  activeVoiceCardKey: string
  bridgeEnabled: boolean
  shipEnabled: boolean
  callsEnabled: boolean
  roomCalls: Record<string, CallState>
  shipAboard: number
  shipHasSeat: boolean
  shipPlaces: string[]
  shipOpen: boolean
  shipState: ShipState | null
  shipKickedReason: string
  shipRejoinSeq: number
  shipErrorSeq: number
  shipErrorMessage: string
  drafts: Record<string, string>
  threadDrafts: Record<string, string>
  unsentIds: Record<string, boolean>
  pendingAttachments: Record<string, Attachment[]>
  uploadingCountByRoom: Record<string, number>
  expiredPictureNotice: Record<string, string>
  closedPlace: ClosedPlaceNotice | null
  activePicture: { roomId: string; messageId: string; sender: string; attachment: Attachment; selectNoteId?: string } | null
  pictureNotes: Record<string, PictureNote[]>
  pins: Record<string, RoomPin[]>
  pinsOpen: boolean
  viewingAround: Record<string, boolean>
  hasOlder: Record<string, boolean>
  highlightMessageId: string
  highlightChannelId: string
  highlightThreadMessageId: string
  threadNotice: string
  linkError: string
  activeThread: { roomId: string; rootId: string } | null
  threadRoots: Record<string, Message>
  threadMessages: Record<string, Message[]>
  threadLoading: boolean
  pendingComposerFocus: boolean
  composerSyncSeq: number
  giphy: GiphyConfig
  attachInitialCode: string
  error: string
  ui: { drawer: boolean; rosterOpen: boolean; workPanelOpen?: boolean; membersPanelOpen?: boolean; searchOpen?: boolean; switcherOpen?: boolean; channelMenuOpen?: boolean; setupSceneConfirmRoomId?: string; view: 'chat' | 'settings' | 'alerts' | 'bridge' | 'attach' | 'waits' | 'shared' }
}

export const state = reactive<State>({
  loading: true,
  authMode: 'dev',
  me: null,
  connected: false,
  restarting: false,
  restartNote: '',
  serverVersion: '',
  updateAvailable: false,
  sendError: '',
  channelNotice: {},
  unsentThreadNotice: {},
  replyTarget: null,
  servers: [],
  currentServerId: '',
  currentServerToken: '',
  rooms: [],
  currentRoomId: '',
  dms: [],
  currentDMId: '',
  personas: [],
  registry: [],
  messages: {},
  tasks: {},
  cards: {},
  roomMembers: {},
  roomScenes: {},
  roomViewMode: {},
  sceneChairNotice: {},
  sceneChairBoards: {},
  sceneTables: {},
  sceneTableLoading: {},
  roster: {},
  typing: {},
  typingPersonas: {},
  notifications: [],
  notificationsCapped: false,
  notificationsCappedRooms: {},
  notificationsServerUnread: null,
  roomNotifPrefs: {},
  roomNotifOpen: false,
  roomUnread: {},
  roomServerById: {},
  dmUnread: {},
  dmHasUnreadDot: {},
  roomReadMarks: {},
  openBoard: null,
  openAllWaitingCount: 0,
  openWaitingByServer: {},
  openScope: 'server',
  openLoading: false,
  openFocusCardId: '',
  openFocusNotice: '',
  sharedPage: null,
  sharedPageEnabled: false,
  sharedLoading: false,
  sharedError: '',
  commands: [],
  initiative: {},
  cast: {},
  dndCharacters: {},
  dndCampaign: {},
  filesEnabled: false,
  filesAvailable: false,
  voiceEnabled: false,
  voiceHash: '',
  voiceDownloadMB: 0,
  voiceAutoSend: false,
  soundsOff: false,
  spokenDrafts: {},
  cardTalkDrafts: {},
  cardTalkSpoken: {},
  cardTalkMeta: {},
  activeVoiceCardKey: '',
  bridgeEnabled: false,
  shipEnabled: false,
  callsEnabled: false,
  roomCalls: {},
  shipAboard: 0,
  shipHasSeat: false,
  shipPlaces: [],
  shipOpen: false,
  shipState: null,
  shipKickedReason: '',
  shipRejoinSeq: 0,
  shipErrorSeq: 0,
  shipErrorMessage: '',
  drafts: {},
  threadDrafts: {},
  unsentIds: {},
  pendingAttachments: {},
  uploadingCountByRoom: {},
  expiredPictureNotice: {},
  closedPlace: null,
  activePicture: null,
  pictureNotes: {},
  pins: {},
  pinsOpen: false,
  viewingAround: {},
  hasOlder: {},
  highlightMessageId: '',
  highlightChannelId: '',
  highlightThreadMessageId: '',
  threadNotice: '',
  linkError: '',
  activeThread: null,
  threadRoots: {},
  threadMessages: {},
  threadLoading: false,
  pendingComposerFocus: false,
  composerSyncSeq: 0,
  giphy: { enabled: false, apiKey: '', rating: 'g' },
  attachInitialCode: '',
  error: '',
  ui: { drawer: false, rosterOpen: false, workPanelOpen: false, membersPanelOpen: false, searchOpen: false, switcherOpen: false, channelMenuOpen: false, setupSceneConfirmRoomId: '', view: 'chat' },
})

let gateway: Gateway | null = null
let sendErrorTimer: ReturnType<typeof setTimeout> | undefined
let sharedFetchSeq = 0

export const REACTION_FAILED_NOTICE = "Couldn't save that reaction. Try again when the line is back."
const REACTION_ACK_TIMEOUT_MS = 6_000

interface PendingReaction {
  channel: string
  messageId: string
  emoji: string
  op: 'add' | 'remove'
  userId: string
  baseline?: { emoji: string; emojiName?: string; reactorId: string; reactor: string; reactorKind: string }
  timer: ReturnType<typeof setTimeout>
}

const pendingReactions = new Map<string, PendingReaction>()

function pendingReactionKey(ch: string, messageId: string, emoji: string): string {
  return `${ch}|${messageId}|${emoji}`
}

function showTransientSendError(msg: string) {
  state.sendError = msg
  if (sendErrorTimer) clearTimeout(sendErrorTimer)
  sendErrorTimer = setTimeout(() => {
    if (state.sendError === msg) state.sendError = ''
  }, 6000)
}

function clearPendingReactionsInMemory() {
  for (const rec of pendingReactions.values()) {
    clearTimeout(rec.timer)
  }
  pendingReactions.clear()
}

function rollbackPendingReaction(key: string, notify = true) {
  const rec = pendingReactions.get(key)
  if (!rec) return
  clearTimeout(rec.timer)
  pendingReactions.delete(key)
  const msg = state.messages[rec.channel]?.find((m) => m.id === rec.messageId)
  if (msg) {
    const rs = (msg.reactions ||= [])
    const idx = rs.findIndex((r) => r.emoji === rec.emoji && r.reactorId === rec.userId)
    if (rec.baseline) {
      if (idx === -1) rs.push({ ...rec.baseline })
    } else if (idx !== -1) {
      rs.splice(idx, 1)
    }
  }
  if (notify) showTransientSendError(REACTION_FAILED_NOTICE)
}

function rollbackAllPendingReactions() {
  const keys = Array.from(pendingReactions.keys())
  if (!keys.length) return
  for (const key of keys) {
    rollbackPendingReaction(key, false)
  }
  showTransientSendError(REACTION_FAILED_NOTICE)
}

function reconcilePendingReactionsAgainstMessages(ch: string, serverMsgs: Message[]) {
  if (!pendingReactions.size) return
  const byId = new Map<string, Message>()
  for (const m of serverMsgs) byId.set(m.id, m)
  let anyFailed = false
  for (const [key, rec] of Array.from(pendingReactions.entries())) {
    if (rec.channel !== ch) continue
    const sm = byId.get(rec.messageId)
    if (!sm) continue
    clearTimeout(rec.timer)
    pendingReactions.delete(key)
    const serverMine = (sm.reactions ?? []).find((r) => r.emoji === rec.emoji && r.reactorId === rec.userId)
    const hasMine = !!serverMine
    const wanted = rec.op === 'add'
    if (hasMine !== wanted) {
      anyFailed = true
      const localMsg = state.messages[ch]?.find((m) => m.id === rec.messageId)
      if (localMsg) {
        const rs = (localMsg.reactions ||= [])
        const idx = rs.findIndex((r) => r.emoji === rec.emoji && r.reactorId === rec.userId)
        if (serverMine) {
          if (idx === -1) rs.push({ ...serverMine })
          else rs[idx] = { ...serverMine }
        } else if (idx !== -1) {
          rs.splice(idx, 1)
        }
      }
    }
  }
  if (anyFailed) showTransientSendError(REACTION_FAILED_NOTICE)
}

function applyReactionEvent(
  ch: string,
  messageId: string,
  emoji: string,
  op: string,
  who: { id: string; name: string; kind: string },
  emojiName?: string,
) {
  const key = pendingReactionKey(ch, messageId, emoji)
  const pending = pendingReactions.get(key)
  if (pending && pending.userId === who.id) {
    if (pending.op !== op) {
      // An earlier opposite op echoed while a newer toggle is still in flight:
      // update the rollback baseline to the server's confirmed state and keep
      // waiting for pending.op (or let its timer roll back with the notice).
      pending.baseline = op === 'add'
        ? { emoji, ...(emojiName ? { emojiName } : {}), reactorId: who.id, reactor: who.name, reactorKind: who.kind }
        : undefined
      return
    }
    clearTimeout(pending.timer)
    pendingReactions.delete(key)
  }
  const msg = state.messages[ch]?.find((m) => m.id === messageId)
  if (!msg) return
  const rs = (msg.reactions ||= [])
  const i = rs.findIndex((r) => r.emoji === emoji && r.reactorId === who.id)
  if (op === 'add' && i === -1) {
    rs.push({ emoji, ...(emojiName ? { emojiName } : {}), reactorId: who.id, reactor: who.name, reactorKind: who.kind })
  }
  if (op === 'add' && i !== -1 && emojiName && !rs[i].emojiName) {
    rs[i].emojiName = emojiName
  }
  if (op === 'remove' && i !== -1) {
    rs.splice(i, 1)
  }
}

interface PendingSendRecord {
  localId: string
  channel: string
  threadRootId?: string
  body: string
  attachments: Attachment[]
  replyTarget: { channel: string; id: string; num?: number; sender: string; quote: string } | null
  knownIds: Set<string>
  minServerNum: number
  minServerTsMs: number
  sentAt: number
  notSent: boolean
}

let localMsgSeq = 0
const pendingSends = new Map<string, PendingSendRecord>()
const pendingSendTimers = new Map<string, ReturnType<typeof setTimeout>>()
const putBackSends = new Map<string, PendingSendRecord>()
const claimedServerIds = new Set<string>()
const channelWatermarks = new Map<string, { maxNum: number; maxTsMs: number }>()
const windowOwnedPendingIds = new Set<string>()
const freshLocalSendIds = new Set<string>()
let openRefreshTimer: ReturnType<typeof setTimeout> | undefined
let openFetchSeq = 0
let notifFetchSeq = 0

function isRingingNotification(n: Notification | undefined): boolean {
  return Boolean(n && !n.readAt && !n.quiet && n.kind !== 'room_resting')
}

function applyNotificationList(list: Notification[], serverUnread: number | null) {
  state.notifications = list
  const inListUnread = list.filter((n) => isRingingNotification(n)).length
  const hasServerTotal = typeof serverUnread === 'number' && Number.isFinite(serverUnread) && serverUnread >= 0
  state.notificationsServerUnread = hasServerTotal ? serverUnread : null
  const capped = hasServerTotal ? serverUnread > 50 : inListUnread >= 50
  state.notificationsCapped = capped
  const cappedRooms: Record<string, boolean> = {}
  if (capped) {
    const tail = list[list.length - 1]
    if (tail?.roomId && isRingingNotification(tail) && tail.kind === 'mention') {
      cappedRooms[tail.roomId] = true
    }
  }
  state.notificationsCappedRooms = cappedRooms
}

async function refreshNotificationsQuiet() {
  if (!state.me) return
  const seq = ++notifFetchSeq
  try {
    const list = await api.notifications()
    const serverUnread = takeNotificationsUnreadCount(list)
    if (!state.me || seq !== notifFetchSeq) return
    applyNotificationList(list, serverUnread)
  } catch {
    // Non-fatal: keep optimistic notification state until next refresh.
  }
}

function scheduleRefreshMeOpen(delayMs = 250) {
  if (!state.me) return
  if (openRefreshTimer) clearTimeout(openRefreshTimer)
  openRefreshTimer = setTimeout(() => {
    openRefreshTimer = undefined
    void actions.loadMeOpen()
    if (state.currentRoomId && state.roomScenes[state.currentRoomId]?.exists) {
      void actions.loadRoomSceneChair(state.currentRoomId)
    }
  }, delayMs)
}

function watermarkKey(ch: string, threadRootId?: string): string {
  return threadRootId ? `${ch}:${threadRootId}` : ch
}

function noteServerWatermark(ch: string, msgs: Message[], threadRootId?: string) {
  const key = watermarkKey(ch, threadRootId)
  const cur = channelWatermarks.get(key) ?? { maxNum: 0, maxTsMs: 0 }
  for (const m of msgs) {
    if (!m || m.id.startsWith('local-')) continue
    if (typeof m.num === 'number' && m.num > cur.maxNum) cur.maxNum = m.num
    const tsMs = Date.parse(m.ts)
    if (Number.isFinite(tsMs) && tsMs > cur.maxTsMs) cur.maxTsMs = tsMs
  }
  channelWatermarks.set(key, cur)
}

function getChannelWatermark(ch: string, threadRootId?: string): { maxNum: number; maxTsMs: number } {
  const cur = { ...(channelWatermarks.get(watermarkKey(ch, threadRootId)) ?? { maxNum: 0, maxTsMs: 0 }) }
  const list = threadRootId ? (state.threadMessages[threadRootId] ?? []) : (state.messages[ch] ?? [])
  for (const m of list) {
    if (!m || m.id.startsWith('local-')) continue
    if (typeof m.num === 'number' && m.num > cur.maxNum) cur.maxNum = m.num
    const tsMs = Date.parse(m.ts)
    if (Number.isFinite(tsMs) && tsMs > cur.maxTsMs) cur.maxTsMs = tsMs
  }
  return cur
}

function toStoredPendingSend(rec: PendingSendRecord, ownerClosed?: boolean): StoredPendingSend {
  return {
    localId: rec.localId,
    channel: rec.channel,
    threadRootId: rec.threadRootId,
    body: rec.body,
    attachments: rec.attachments,
    replyTarget: rec.replyTarget ? { ...rec.replyTarget } : null,
    knownIds: Array.from(rec.knownIds),
    minServerNum: rec.minServerNum,
    minServerTsMs: rec.minServerTsMs,
    sentAt: rec.sentAt,
    notSent: rec.notSent ? true : undefined,
    ownerClosed: ownerClosed ? true : undefined,
  }
}

function persistPendingSendRecord(rec: PendingSendRecord) {
  if (!state.me) return
  upsertUserPendingSend(state.me.id, toStoredPendingSend(rec))
}

function removePersistedPendingSend(localId: string) {
  if (!state.me) return
  removeUserPendingSend(state.me.id, localId)
}

function buildLocalMessage(rec: PendingSendRecord): Message {
  return {
    id: rec.localId,
    roomId: rec.channel,
    threadRootId: rec.threadRootId,
    senderId: state.me?.id ?? '',
    sender: state.me?.displayName ?? 'You',
    senderKind: 'human',
    body: rec.body,
    ts: new Date(rec.sentAt).toISOString(),
    attachments: rec.attachments.length ? rec.attachments : undefined,
    replyTo: rec.replyTarget
      ? {
          id: rec.replyTarget.id,
          num: rec.replyTarget.num ?? 0,
          sender: rec.replyTarget.sender,
          senderKind: 'human',
          quote: rec.replyTarget.quote,
        }
      : undefined,
  }
}

function clearUnsentThreadNoticeIfNone(channel: string, rootId: string) {
  if (state.unsentThreadNotice[channel]?.rootId !== rootId) return
  for (const rec of pendingSends.values()) {
    if (rec.channel === channel && rec.threadRootId === rootId && rec.notSent) return
  }
  delete state.unsentThreadNotice[channel]
}

function markPendingNotSent(rec: PendingSendRecord, skipPersist = false) {
  clearPendingSendTimer(rec.localId)
  freshLocalSendIds.delete(rec.localId)
  rec.notSent = true
  state.unsentIds[rec.localId] = true
  if (rec.threadRootId) {
    if (state.activeThread?.rootId !== rec.threadRootId) {
      state.unsentThreadNotice[rec.channel] = {
        rootId: rec.threadRootId,
        text: "An answer in a thread wasn't sent.",
      }
    }
  }
  if (!skipPersist) persistPendingSendRecord(rec)
}

function clearPendingSendTimer(localId: string) {
  const t = pendingSendTimers.get(localId)
  if (t !== undefined) {
    clearTimeout(t)
    pendingSendTimers.delete(localId)
  }
}

function clearPendingSend(localId: string) {
  clearPendingSendTimer(localId)
  const prev = pendingSends.get(localId)
  const had = pendingSends.delete(localId)
  windowOwnedPendingIds.delete(localId)
  freshLocalSendIds.delete(localId)
  delete state.unsentIds[localId]
  if (prev?.threadRootId) {
    clearUnsentThreadNoticeIfNone(prev.channel, prev.threadRootId)
  }
  if (had) removePersistedPendingSend(localId)
}

function resetPendingInMemory() {
  for (const t of pendingSendTimers.values()) clearTimeout(t)
  pendingSendTimers.clear()
  pendingSends.clear()
  putBackSends.clear()
  claimedServerIds.clear()
  channelWatermarks.clear()
  windowOwnedPendingIds.clear()
  freshLocalSendIds.clear()
  clearPendingReactionsInMemory()
  state.unsentIds = {}
  state.unsentThreadNotice = {}
}

function resetAllPendingSends() {
  const ids = Array.from(pendingSends.keys())
  resetPendingInMemory()
  for (const id of ids) removePersistedPendingSend(id)
}

function schedulePendingTimer(rec: PendingSendRecord, delayMs: number) {
  clearPendingSendTimer(rec.localId)
  const timer = setTimeout(() => {
    pendingSendTimers.delete(rec.localId)
    const cur = pendingSends.get(rec.localId)
    if (!cur) return
    markPendingNotSent(cur)
  }, Math.max(0, delayMs))
  pendingSendTimers.set(rec.localId, timer)
}

function registerPendingSend(rec: PendingSendRecord) {
  pendingSends.set(rec.localId, rec)
  windowOwnedPendingIds.add(rec.localId)
  freshLocalSendIds.add(rec.localId)
  persistPendingSendRecord(rec)
  schedulePendingTimer(rec, UNCONFIRMED_SEND_TIMEOUT_MS)
}

// Inline server rewrites from internal/gateway/inline.go (expandInline):
// only /roll <dice> and /init <+N|-N> are rewritten inside non-slash messages.
const INLINE_CMD_RE = /\/(?:roll\s+\d*d(?:\d+|%)(?:\s*[+-]\s*\d+)?(?:\s+(?:adv|dis)\b)?|init\s+[+-]\d+\b)(?:\s*\[[^\[\]]{1,200}\])?/gi

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function matchesInlineExpandedBody(rawBody: string, serverBody: string): boolean {
  if (!INLINE_CMD_RE.test(rawBody)) return false
  INLINE_CMD_RE.lastIndex = 0
  let pattern = '^'
  let lastIdx = 0
  let match: RegExpExecArray | null
  while ((match = INLINE_CMD_RE.exec(rawBody)) !== null) {
    pattern += escapeRegExp(rawBody.slice(lastIdx, match.index))
    const rawTok = escapeRegExp(match[0])
    const tok = match[0].toLowerCase()
    const rewritten = tok.startsWith('/init') ? '⚔️ initiative [^\\n]*?' : '🎲 [^\\n]*?'
    pattern += `(?:${rawTok}|${rewritten})`
    lastIdx = match.index + match[0].length
  }
  pattern += escapeRegExp(rawBody.slice(lastIdx)) + '$'
  try {
    return new RegExp(pattern).test(serverBody)
  } catch {
    return false
  }
}

function matchesPendingRecord(rec: PendingSendRecord, ch: string, msg: Message): boolean {
  if (rec.channel !== ch) return false
  if ((rec.threadRootId || '') !== (msg.threadRootId || '')) return false
  if (!state.me || msg.senderId !== state.me.id) return false
  if (rec.knownIds.has(msg.id) || claimedServerIds.has(msg.id)) return false
  if (rec.minServerNum > 0 && typeof msg.num === 'number' && msg.num > 0 && msg.num <= rec.minServerNum) {
    return false
  }
  if (rec.minServerTsMs > 0) {
    const msgTs = Date.parse(msg.ts)
    if (Number.isFinite(msgTs) && msgTs < rec.minServerTsMs - 2000) return false
  }
  if (rec.attachments.length > 0) {
    const serverAttIds = new Set((msg.attachments ?? []).map((a) => a.id))
    if (!rec.attachments.every((a) => serverAttIds.has(a.id))) return false
  }
  if (msg.body === rec.body) return true
  if (matchesInlineExpandedBody(rec.body, msg.body)) return true
  return false
}

function findMatchingRecord(map: Map<string, PendingSendRecord>, ch: string, msg: Message, maxAgeMs?: number): PendingSendRecord | undefined {
  const now = Date.now()
  for (const [id, rec] of map.entries()) {
    if (maxAgeMs !== undefined && now - rec.sentAt > maxAgeMs) {
      map.delete(id)
      continue
    }
    if (matchesPendingRecord(rec, ch, msg)) return rec
  }
  return undefined
}

function appendBehindDraft(existing: string, added: string, sep: '\n' | ' ' = '\n'): string {
  const cleanAdded = sep === ' ' ? added.replace(/\r?\n+/g, ' ').trim() : added
  if (!cleanAdded) return existing
  if (!existing) return cleanAdded
  if (/\s$/.test(existing)) return existing + cleanAdded
  return `${existing}${sep}${cleanAdded}`
}

const loadingOlderChannels = new Set<string>()

function trimChannelTail(ch: string, limit = LIVE_MESSAGE_LIMIT): number {
  const list = state.messages[ch]
  if (!ch || !list || list.length <= limit || state.viewingAround[ch]) return 0
  const drop = list.length - limit
  list.splice(0, drop)
  state.hasOlder[ch] = true
  return drop
}

function compareServerMessages(a: Message, b: Message): number {
  const aNum = typeof a.num === 'number' && a.num > 0 ? a.num : 0
  const bNum = typeof b.num === 'number' && b.num > 0 ? b.num : 0
  if (aNum > 0 && bNum > 0 && aNum !== bNum) return aNum - bNum
  const aTs = Date.parse(a.ts)
  const bTs = Date.parse(b.ts)
  if (Number.isFinite(aTs) && Number.isFinite(bTs) && aTs !== bTs) return aTs - bTs
  return 0
}

function insertServerMessageInOrder(list: Message[], msg: Message): boolean {
  if (list.some((m) => m.id === msg.id)) return false
  let i = list.length - 1
  while (i >= 0) {
    const cur = list[i]
    if (cur.id.startsWith('local-')) {
      i--
      continue
    }
    if (compareServerMessages(cur, msg) > 0) {
      i--
      continue
    }
    break
  }
  const insertAt = i + 1
  if (insertAt === list.length) {
    list.push(msg)
  } else {
    list.splice(insertAt, 0, msg)
  }
  return true
}

function replaceLocalWithServerMessage(list: Message[], localIdx: number, msg: Message): boolean {
  if (list.some((m) => m.id === msg.id)) {
    list.splice(localIdx, 1)
    return false
  }
  let fitsInPlace = true
  for (let i = localIdx - 1; i >= 0; i--) {
    const cur = list[i]
    if (cur.id.startsWith('local-')) continue
    if (compareServerMessages(cur, msg) > 0) fitsInPlace = false
    break
  }
  if (fitsInPlace) {
    for (let i = localIdx + 1; i < list.length; i++) {
      const cur = list[i]
      if (cur.id.startsWith('local-')) continue
      if (compareServerMessages(cur, msg) < 0) fitsInPlace = false
      break
    }
  }
  if (fitsInPlace) {
    list.splice(localIdx, 1, msg)
    return true
  }
  list.splice(localIdx, 1)
  return insertServerMessageInOrder(list, msg)
}

function reconcileIncomingMessage(ch: string, msg: Message) {
  if (msg.threadRootId) {
    const rootId = msg.threadRootId
    noteServerWatermark(ch, [msg], rootId)
    const tlist = (state.threadMessages[rootId] ||= [])
    let replacedLocal = false
    if (state.me && msg.senderId === state.me.id) {
      const pending = findMatchingRecord(pendingSends, ch, msg)
      if (pending) {
        claimedServerIds.add(msg.id)
        clearPendingSend(pending.localId)
        const localIdx = tlist.findIndex((m) => m.id === pending.localId)
        if (localIdx !== -1) {
          replacedLocal = replaceLocalWithServerMessage(tlist, localIdx, msg)
        }
      } else {
        const putBack = findMatchingRecord(putBackSends, ch, msg, 5 * 60_000)
        if (putBack) {
          claimedServerIds.add(msg.id)
          putBackSends.delete(putBack.localId)
          if (state.activeThread?.rootId === rootId) {
            state.threadNotice = SENT_AFTER_ALL_NOTICE
          } else {
            state.channelNotice[ch] = SENT_AFTER_ALL_NOTICE
          }
        }
      }
    }
    const inserted = replacedLocal ? true : insertServerMessageInOrder(tlist, msg)
    if (inserted) {
      const bumpRoot = (r: Message | undefined) => {
        if (!r) return
        r.thread = {
          count: (r.thread?.count ?? 0) + 1,
          lastAt: msg.ts,
          lastSender: msg.sender,
          lastSenderKind: msg.senderKind,
        }
      }
      const mainMsg = state.messages[ch]?.find((m) => m.id === rootId)
      bumpRoot(mainMsg)
      if (state.threadRoots[rootId] && state.threadRoots[rootId] !== mainMsg) {
        bumpRoot(state.threadRoots[rootId])
      }
    }
    if (state.typing[ch]) delete state.typing[ch][msg.sender]
    if (msg.senderKind === 'persona' && state.typingPersonas[ch]) delete state.typingPersonas[ch][msg.senderId]
    return
  }
  noteServerWatermark(ch, [msg])
  const list = (state.messages[ch] ||= [])
  // Reconcile optimistic own echo: replace matching local-* message with the
  // authoritative server message (carrying its real id, #num, and replyTo).
  if (state.me && msg.senderId === state.me.id) {
    const pending = findMatchingRecord(pendingSends, ch, msg)
    if (pending) {
      claimedServerIds.add(msg.id)
      clearPendingSend(pending.localId)
      const localIdx = list.findIndex((m) => m.id === pending.localId)
      if (localIdx !== -1) {
        replaceLocalWithServerMessage(list, localIdx, msg)
        return
      }
      insertServerMessageInOrder(list, msg)
      return
    }
    const putBack = findMatchingRecord(putBackSends, ch, msg, 5 * 60_000)
    if (putBack) {
      claimedServerIds.add(msg.id)
      putBackSends.delete(putBack.localId)
      state.channelNotice[ch] = SENT_AFTER_ALL_NOTICE
    }
    if (list.some((m) => m.id === msg.id)) return
  }
  insertServerMessageInOrder(list, msg)
  const openCh = state.currentDMId || state.currentRoomId
  if ((state.ui.view !== 'chat' || openCh !== ch) && !state.viewingAround[ch] && list.length > LIVE_MESSAGE_LIMIT) {
    trimChannelTail(ch, LIVE_MESSAGE_LIMIT)
  }
  // A real message from a sender clears their "typing…" immediately.
  if (state.typing[ch]) delete state.typing[ch][msg.sender]
  if (msg.senderKind === 'persona' && state.typingPersonas[ch]) delete state.typingPersonas[ch][msg.senderId]
  // DH-4: command results that change sheets refresh the HP chips.
  if (/^(🩸|💚|⚔️|✨|📼|▶️)/u.test(msg.body)) actions.loadDndRoster(ch)
}

function reconcilePendingAgainstHistory(ch: string, topMsgs: Message[], replaceLocalsInPlace = false) {
  if (!state.me) return
  const list = state.messages[ch]
  for (const m of topMsgs) {
    if (m.senderId !== state.me.id) continue
    const pending = findMatchingRecord(pendingSends, ch, m)
    if (pending) {
      claimedServerIds.add(m.id)
      clearPendingSend(pending.localId)
      if (replaceLocalsInPlace && list) {
        const idx = list.findIndex((item) => item.id === pending.localId)
        if (idx !== -1) {
          replaceLocalWithServerMessage(list, idx, m)
        }
      }
      continue
    }
    const putBack = findMatchingRecord(putBackSends, ch, m, 5 * 60_000)
    if (putBack) {
      claimedServerIds.add(m.id)
      putBackSends.delete(putBack.localId)
      state.channelNotice[ch] = SENT_AFTER_ALL_NOTICE
    }
  }
}

function setChannelMessages(ch: string, serverMsgs: Message[], opts?: { isLiveTail?: boolean }) {
  const topMsgs = serverMsgs.filter((m) => !m.threadRootId)
  reconcilePendingAgainstHistory(ch, topMsgs, false)
  reconcilePendingReactionsAgainstMessages(ch, topMsgs)
  noteServerWatermark(ch, topMsgs)
  if (opts?.isLiveTail) {
    const existingLocalsById = new Map<string, Message>()
    for (const m of state.messages[ch] ?? []) {
      if (m.id.startsWith('local-')) existingLocalsById.set(m.id, m)
    }
    const pendingForCh: Message[] = []
    for (const rec of pendingSends.values()) {
      if (rec.channel !== ch || rec.threadRootId) continue
      pendingForCh.push(existingLocalsById.get(rec.localId) ?? buildLocalMessage(rec))
    }
    state.messages[ch] = [...topMsgs, ...pendingForCh]
  } else {
    state.messages[ch] = topMsgs
  }
}

function handleGatewayError(msg: string) {
  // Never delete an optimistic/unsent message on a gateway error: error frames
  // do not identify which send failed. Mark any recently sent unmarked pending
  // send in the active channel/thread (or any channel while on Bridge, where
  // card-talk sends target the card's own room) as "Not sent" immediately; if
  // it actually succeeded, its confirmation clears the mark automatically.
  const ch = state.currentDMId || state.currentRoomId
  const onBridge = state.ui.view === 'bridge'
  const openRoot = state.activeThread?.roomId === ch ? state.activeThread.rootId : undefined
  const now = Date.now()
  for (const rec of pendingSends.values()) {
    if (rec.notSent) continue
    if (!onBridge && rec.channel !== ch) continue
    if (now - rec.sentAt > 15_000) continue
    if (!onBridge && rec.threadRootId && rec.threadRootId !== openRoot) continue
    markPendingNotSent(rec)
  }
  state.sendError = msg
  if (sendErrorTimer) clearTimeout(sendErrorTimer)
  sendErrorTimer = setTimeout(() => { state.sendError = '' }, 6000)
}

function applyThreadResponse(roomId: string, requestedRootId: string, res: ThreadResponse) {
  if (!res.root?.id) return
  const canonicalId = res.root.id
  const serverMsgs = res.messages ?? []
  if (state.me) {
    for (const sm of serverMsgs) {
      if (sm.senderId !== state.me.id) continue
      const pending = findMatchingRecord(pendingSends, roomId, sm)
      if (pending) {
        claimedServerIds.add(sm.id)
        clearPendingSend(pending.localId)
        continue
      }
      const putBack = findMatchingRecord(putBackSends, roomId, sm, 5 * 60_000)
      if (putBack) {
        claimedServerIds.add(sm.id)
        putBackSends.delete(putBack.localId)
        if (state.activeThread?.rootId === canonicalId) {
          state.threadNotice = SENT_AFTER_ALL_NOTICE
        } else {
          state.channelNotice[roomId] = SENT_AFTER_ALL_NOTICE
        }
      }
    }
  }
  noteServerWatermark(roomId, serverMsgs, canonicalId)
  const serverIds = new Set(serverMsgs.map((m) => m.id))
  const maxServerNum = serverMsgs.reduce((acc, m) => Math.max(acc, m.num ?? 0), 0)
  const existingExtras = (state.threadMessages[canonicalId] ?? []).filter((m) => {
    if (m.id.startsWith('local-')) return pendingSends.has(m.id)
    return !serverIds.has(m.id) && (m.num ?? 0) > maxServerNum
  })
  const existingExtraIds = new Set(existingExtras.map((m) => m.id))
  const restoredLocals: Message[] = []
  for (const rec of pendingSends.values()) {
    if (rec.channel !== roomId || rec.threadRootId !== canonicalId) continue
    if (!existingExtraIds.has(rec.localId)) restoredLocals.push(buildLocalMessage(rec))
  }
  const extras = [...existingExtras, ...restoredLocals]
  const merged = [...serverMsgs, ...extras]
  state.threadRoots[canonicalId] = res.root
  state.threadMessages[canonicalId] = merged
  if (state.activeThread?.rootId === requestedRootId) {
    state.activeThread = { roomId, rootId: canonicalId }
  }
  const mainMsg = state.messages[roomId]?.find((m) => m.id === canonicalId)
  const serverCount = Math.max(res.root.thread?.count ?? 0, res.total ?? 0)
  const lastServer = [...serverMsgs].reverse().find((m) => !m.deletedAt) ?? serverMsgs[serverMsgs.length - 1]
  if (serverCount > 0 || res.root.thread) {
    const summary = {
      count: serverCount,
      lastAt: res.root.thread?.lastAt || lastServer?.ts || '',
      lastSender: res.root.thread?.lastSender || lastServer?.sender || '',
      lastSenderKind: res.root.thread?.lastSenderKind || lastServer?.senderKind || 'human',
    }
    if (mainMsg) mainMsg.thread = summary
    state.threadRoots[canonicalId].thread = summary
  } else if (mainMsg && res.root.thread) {
    mainMsg.thread = res.root.thread
  }
}

async function reconcilePendingThreadsOnReconnect() {
  if (!state.me) return
  const seen = new Set<string>()
  const targets: Array<{ roomId: string; rootId: string }> = []
  const collect = (map: Map<string, PendingSendRecord>) => {
    for (const rec of map.values()) {
      if (!rec.threadRootId) continue
      if (state.activeThread?.roomId === rec.channel && state.activeThread.rootId === rec.threadRootId) continue
      const key = `${rec.channel}:${rec.threadRootId}`
      if (seen.has(key)) continue
      seen.add(key)
      targets.push({ roomId: rec.channel, rootId: rec.threadRootId })
    }
  }
  collect(pendingSends)
  collect(putBackSends)
  for (const target of targets) {
    try {
      const res = await api.getThread(target.roomId, target.rootId)
      if (!state.me) return
      applyThreadResponse(target.roomId, target.rootId, res)
    } catch {
      // Non-fatal: pending timer or next thread open handles it.
    }
  }
}

function reconcileHistory(ch: string, msgs: Message[], updated?: Message[], changeOnly?: boolean) {
  if (!changeOnly) {
    if (!state.viewingAround[ch]) {
      setChannelMessages(ch, msgs, { isLiveTail: true })
      state.hasOlder[ch] = msgs.length >= 50
    } else if (msgs.length) {
      const topMsgs = msgs.filter((m) => !m.threadRootId)
      reconcilePendingAgainstHistory(ch, topMsgs, true)
      reconcilePendingReactionsAgainstMessages(ch, topMsgs)
      noteServerWatermark(ch, topMsgs)
    }
  }
  if (updated?.length) {
    for (const u of updated) {
      if (u.deletedAt) {
        applyMessageDeleteToState(ch, u.id, u.deletedAt, undefined, undefined, u.threadRootId, u.thread)
      } else {
        applyMessageEditToState(ch, u)
      }
    }
  }
}
let lastVersionCheckMs = 0
let visibilityHooked = false
let draftStorageHooked = false
const verifiedAttachmentIds = new Set<string>()
const pendingVerifications = new Map<string, Promise<void>>()
const desiredChairByRoom = new Map<string, string>()
const reSitAfterDisconnectRooms = new Set<string>()
const pendingReSitRooms = new Set<string>()
const sceneTableLoadSeq = new Map<string, number>()
let lastServerBootId: string | null = null
let sawServerRestartNotice = false
let reconnectEpoch = 0

function chairLabelForRoom(roomId: string, chairName: string): string {
  const place = state.roomScenes[roomId]?.scene?.places.find((p) => p.name === chairName)
  return place?.label || chairName
}

async function tryAutoReSit(roomId: string) {
  if (!roomId || !state.me || pendingReSitRooms.has(roomId)) return
  const chair = desiredChairByRoom.get(roomId)
  if (!chair) return
  const cur = state.roomScenes[roomId]
  if (!cur?.exists) return
  if (cur.chairs.some((c) => c.userId === state.me?.id)) return
  pendingReSitRooms.add(roomId)
  try {
    const res = await api.sitRoomSceneChair(roomId, chair)
    const latest = state.roomScenes[roomId]
    if (latest) {
      latest.chairs = res.chairs
      latest.here = res.here
    }
    delete state.sceneChairNotice[roomId]
  } catch (err) {
    const status = (err as ApiError)?.status
    if (status === 409) {
      desiredChairByRoom.delete(roomId)
      const label = chairLabelForRoom(roomId, chair)
      const takenBy = state.roomScenes[roomId]?.chairs.find((c) => c.chair === chair)?.name
      state.sceneChairNotice[roomId] = takenBy
        ? `${label} was taken by ${takenBy} while reconnecting.`
        : `Someone else sat in ${label} while reconnecting.`
    } else if (status === 400 || status === 404) {
      desiredChairByRoom.delete(roomId)
    }
  } finally {
    pendingReSitRooms.delete(roomId)
  }
}

function onDraftStorageEvent(e: StorageEvent) {
  if (e.key === null) {
    state.drafts = {}
    state.threadDrafts = {}
    state.cardTalkDrafts = {}
    state.cardTalkSpoken = {}
    state.cardTalkMeta = {}
    state.pendingAttachments = {}
    state.expiredPictureNotice = {}
    verifiedAttachmentIds.clear()
    return
  }
  if (!state.me) return
  const parsedCardTalk = parseCardTalkDraftKey(e.key)
  if (parsedCardTalk && parsedCardTalk.userId === state.me.id) {
    const next = parseCardTalkDraftValue(e.newValue)
    if (!next) {
      delete state.cardTalkDrafts[parsedCardTalk.cardKey]
      delete state.cardTalkSpoken[parsedCardTalk.cardKey]
      delete state.cardTalkMeta[parsedCardTalk.cardKey]
    } else {
      state.cardTalkDrafts[parsedCardTalk.cardKey] = next.text
      if (next.spoken) state.cardTalkSpoken[parsedCardTalk.cardKey] = true
      else delete state.cardTalkSpoken[parsedCardTalk.cardKey]
      if (next.meta) state.cardTalkMeta[parsedCardTalk.cardKey] = next.meta
      else delete state.cardTalkMeta[parsedCardTalk.cardKey]
    }
    return
  }
  const parsedThread = parseThreadDraftKey(e.key)
  if (parsedThread && parsedThread.userId === state.me.id) {
    if (e.newValue) state.threadDrafts[parsedThread.rootId] = e.newValue
    else delete state.threadDrafts[parsedThread.rootId]
    return
  }
  const parsedKey = parseDraftKey(e.key)
  if (!parsedKey || parsedKey.userId !== state.me.id) return
  const ch = parsedKey.channelId
  const next = parseChannelDraftValue(e.newValue)
  if (!next) {
    delete state.drafts[ch]
    delete state.pendingAttachments[ch]
    delete state.expiredPictureNotice[ch]
    return
  }
  if (next.text) state.drafts[ch] = next.text
  else delete state.drafts[ch]
  if (next.pending.length) state.pendingAttachments[ch] = next.pending
  else delete state.pendingAttachments[ch]
}

function ensureDraftStorageSync() {
  if (draftStorageHooked || typeof window === 'undefined') return
  draftStorageHooked = true
  window.addEventListener('pagehide', () => {
    if (!state.me || !windowOwnedPendingIds.size) return
    markUserPendingSendsOwnerClosed(state.me.id, Array.from(windowOwnedPendingIds))
  })
  window.addEventListener('storage', onDraftStorageEvent)
}
ensureDraftStorageSync()

export function noteServerVersion(v?: string) {
  const clean = (v ?? '').trim()
  if (!clean) return
  if (!state.serverVersion) {
    state.serverVersion = clean
  } else if (state.serverVersion !== clean) {
    state.updateAvailable = true
  }
}

async function checkServerVersion() {
  const now = Date.now()
  if (now - lastVersionCheckMs < 60_000) return
  lastVersionCheckMs = now
  try {
    const res = await api.version()
    noteServerVersion(res.version || res.build)
  } catch { /* ignore transient offline errors */ }
}

function shortQuoteText(body: string): string {
  const flat = body.replace(/\s+/g, ' ').trim()
  return flat.length > 120 ? flat.slice(0, 117) + '...' : flat
}

function truncateStickyExcerpt(body: string, max = 120): string {
  const clean = (body || '').replace(/\n/g, ' ').trim()
  const chars = Array.from(clean)
  if (chars.length <= max) return clean
  return chars.slice(0, max).join('') + '...'
}

function applyMessageEditToState(ch: string, updated: Message) {
  const mergeMeta = (prev: Message | undefined, next: Message): Message => ({
    ...next,
    thread: next.thread ?? prev?.thread,
    callsMe: next.callsMe ?? prev?.callsMe,
  })
  const list = state.messages[ch]
  if (list) {
    const idx = list.findIndex((m) => m.id === updated.id)
    if (idx >= 0) {
      list.splice(idx, 1, mergeMeta(list[idx], updated))
    }
    const nextQuote = shortQuoteText(updated.body)
    for (const m of list) {
      if (m.replyTo && m.replyTo.id === updated.id) {
        m.replyTo = { ...m.replyTo, quote: nextQuote, deleted: false }
      }
    }
  }
  const pinList = state.pins[ch]
  if (pinList) {
    for (const p of pinList) {
      if (p.messageId === updated.id) p.message = mergeMeta(p.message, updated)
    }
  }
  const tRoot = state.threadRoots[updated.id]
  if (tRoot) state.threadRoots[updated.id] = mergeMeta(tRoot, updated)
  for (const tid of Object.keys(state.threadMessages)) {
    const tlist = state.threadMessages[tid]
    if (!tlist) continue
    const tidx = tlist.findIndex((m) => m.id === updated.id)
    if (tidx >= 0) tlist.splice(tidx, 1, mergeMeta(tlist[tidx], updated))
    const nextQuote = shortQuoteText(updated.body)
    for (const m of tlist) {
      if (m.replyTo && m.replyTo.id === updated.id) {
        m.replyTo = { ...m.replyTo, quote: nextQuote, deleted: false }
      }
    }
  }
  const tablePrefix = `${ch}:`
  for (const key of Object.keys(state.sceneTables)) {
    if (!key.startsWith(tablePrefix)) continue
    const detail = state.sceneTables[key]
    if (!detail) continue
    const nextExcerpt = truncateStickyExcerpt(updated.body)
    for (const n of detail.notes) {
      if (n.sourceMessage === updated.id && n.sourceStatus !== 'deleted') {
        n.sourceStatus = 'edited'
        n.sourceExcerpt = nextExcerpt
      }
    }
    for (const n of detail.history.notes) {
      if (n.sourceMessage === updated.id && n.sourceStatus !== 'deleted') {
        n.sourceStatus = 'edited'
        n.sourceExcerpt = nextExcerpt
      }
    }
  }
}

export function applyMessageDeleteToState(
  ch: string,
  messageId: string,
  deletedAt: string,
  removedAttachmentIds?: string[],
  removedNoteIds?: string[],
  threadRootId?: string,
  threadSummary?: ThreadSummary | null,
) {
  const list = state.messages[ch]
  if (list) {
    const target = list.find((m) => m.id === messageId)
    if (target) {
      target.body = ''
      target.deletedAt = deletedAt
      target.editedAt = undefined
      target.attachments = []
      target.pictureSpot = undefined
      target.reactions = []
    }
    for (const m of list) {
      if (m.replyTo && m.replyTo.id === messageId) {
        m.replyTo = { ...m.replyTo, quote: '', deleted: true }
      }
    }
  }
  if (state.pins[ch]) {
    state.pins[ch] = state.pins[ch].filter((p) => p.messageId !== messageId)
  }
  const tRoot = state.threadRoots[messageId]
  if (tRoot) {
    tRoot.body = ''
    tRoot.deletedAt = deletedAt
    tRoot.editedAt = undefined
    tRoot.attachments = []
    tRoot.pictureSpot = undefined
    tRoot.reactions = []
  }
  for (const tid of Object.keys(state.threadMessages)) {
    const tlist = state.threadMessages[tid]
    if (!tlist) continue
    const ttarget = tlist.find((m) => m.id === messageId)
    if (ttarget) {
      const wasLive = !ttarget.deletedAt
      ttarget.body = ''
      ttarget.deletedAt = deletedAt
      ttarget.editedAt = undefined
      ttarget.attachments = []
      ttarget.pictureSpot = undefined
      ttarget.reactions = []
      // Only recompute locally when the server didn't supply an authoritative
      // threadSummary AND this thread is actually open (full list loaded).
      if (threadSummary === undefined) {
        const mainRoot = state.messages[ch]?.find((m) => m.id === tid)
        if (state.activeThread?.rootId === tid) {
          const live = tlist.filter((m) => !m.deletedAt)
          const nextSummary = live.length
            ? {
                count: live.length,
                lastAt: live[live.length - 1].ts,
                lastSender: live[live.length - 1].sender,
                lastSenderKind: live[live.length - 1].senderKind,
              }
            : undefined
          if (mainRoot) mainRoot.thread = nextSummary
          if (state.threadRoots[tid]) state.threadRoots[tid].thread = nextSummary
        } else if (wasLive && mainRoot?.thread) {
          const nextCount = Math.max(0, mainRoot.thread.count - 1)
          const nextSummary = nextCount > 0 ? { ...mainRoot.thread, count: nextCount } : undefined
          mainRoot.thread = nextSummary
          if (state.threadRoots[tid]) state.threadRoots[tid].thread = nextSummary
        }
      }
    }
    for (const m of tlist) {
      if (m.replyTo && m.replyTo.id === messageId) {
        m.replyTo = { ...m.replyTo, quote: '', deleted: true }
      }
    }
  }
  if (threadRootId && threadSummary !== undefined) {
    const nextSummary = threadSummary && threadSummary.count > 0 ? threadSummary : undefined
    const mainRoot = state.messages[ch]?.find((m) => m.id === threadRootId)
    if (mainRoot) mainRoot.thread = nextSummary
    if (state.threadRoots[threadRootId]) state.threadRoots[threadRootId].thread = nextSummary
  }
  if (removedAttachmentIds?.length) {
    const attSet = new Set(removedAttachmentIds)
    if (state.activePicture && attSet.has(state.activePicture.attachment.id)) {
      state.activePicture.attachment.removedAt = deletedAt
      state.activePicture.attachment.url = undefined
      state.activePicture.attachment.name = undefined
      state.activePicture.sender = ''
      state.pictureNotes[state.activePicture.attachment.id] = []
    }
    for (const aid of removedAttachmentIds) {
      if (state.pictureNotes[aid]) state.pictureNotes[aid] = []
    }
  }
  if (removedNoteIds?.length) {
    const noteSet = new Set(removedNoteIds)
    for (const aid of Object.keys(state.pictureNotes)) {
      state.pictureNotes[aid] = state.pictureNotes[aid].filter((n) => !noteSet.has(n.id))
    }
  }
  if (state.replyTarget && state.replyTarget.id === messageId) {
    state.replyTarget = null
  }
  const tablePrefix = `${ch}:`
  const attSet = removedAttachmentIds?.length ? new Set(removedAttachmentIds) : null
  for (const key of Object.keys(state.sceneTables)) {
    if (!key.startsWith(tablePrefix)) continue
    const detail = state.sceneTables[key]
    if (!detail) continue
    for (const n of detail.notes) {
      if (n.sourceMessage === messageId) {
        n.sourceStatus = 'deleted'
        n.sourceExcerpt = ''
      }
    }
    for (const n of detail.history.notes) {
      if (n.sourceMessage === messageId) {
        n.sourceStatus = 'deleted'
        n.sourceExcerpt = ''
      }
    }
    if (attSet) {
      for (const it of detail.items) {
        if (it.refKind === 'picture' && attSet.has(it.refId)) {
          it.missing = true
          it.missingText = 'No longer there'
          it.fileUrl = undefined
          it.title = undefined
        }
      }
      for (const it of detail.history.items) {
        if (it.refKind === 'picture' && attSet.has(it.refId)) {
          it.missing = true
          it.missingText = 'No longer there'
          it.fileUrl = undefined
          it.title = undefined
        }
      }
    }
  }
}

const deletedTaskIds = new Set<string>()

export function upsertTask(roomId: string, incoming: TaskView) {
  if (!roomId || !incoming?.id) return
  if (incoming.deleted) {
    deletedTaskIds.add(incoming.id)
    const list = state.tasks[roomId]
    if (list) {
      state.tasks[roomId] = list.filter((t) => t.id !== incoming.id)
    }
    return
  }
  if (deletedTaskIds.has(incoming.id)) return
  const list = (state.tasks[roomId] ||= [])
  const idx = list.findIndex((t) => t.id === incoming.id)
  if (idx >= 0) {
    if ((list[idx].rev ?? 0) > (incoming.rev ?? 0)) return
    list.splice(idx, 1, incoming)
  } else {
    list.push(incoming)
  }
}

export function upsertCard(roomId: string, incoming: CardView) {
  if (!roomId || !incoming?.id) return
  const list = (state.cards[roomId] ||= [])
  const idx = list.findIndex((c) => c.id === incoming.id)
  if (idx >= 0) {
    if ((list[idx].rev ?? 0) > (incoming.rev ?? 0)) return
    list.splice(idx, 1, incoming)
  } else {
    list.push(incoming)
  }
}

function applyUserAvatarToState(userId: string, avatarUrl: string) {
  if (!userId) return
  const val = safeAvatarUrl(avatarUrl) || undefined
  if (state.me && state.me.id === userId) {
    state.me.avatarUrl = val
  }
  for (const m of state.registry) {
    if (m.userId === userId) m.avatarUrl = val
  }
  for (const list of Object.values(state.roster)) {
    for (const p of list) {
      if (p.kind === 'human' && p.id === userId) p.avatar = val
    }
  }
  for (const list of Object.values(state.messages)) {
    for (const m of list) {
      if (m.senderKind === 'human' && m.senderId === userId) m.senderAvatar = val
    }
  }
  for (const root of Object.values(state.threadRoots)) {
    if (root.senderKind === 'human' && root.senderId === userId) root.senderAvatar = val
  }
  for (const list of Object.values(state.threadMessages)) {
    for (const m of list) {
      if (m.senderKind === 'human' && m.senderId === userId) m.senderAvatar = val
    }
  }
}

export function mergeRoomWithWorkRev(existing: Room | undefined, incoming: Room): Room {
  if (!existing) return incoming
  const hasScene = incoming.hasScene ?? existing.hasScene
  const curRev = existing.workRev ?? 0
  const nextRev = incoming.workRev ?? 0
  if (nextRev < curRev) {
    return {
      ...incoming,
      hasScene,
      roomKind: existing.roomKind,
      workingUntil: existing.workingUntil,
      workingPaused: existing.workingPaused,
      workingPausedOrphan: existing.workingPausedOrphan,
      peopleOnly: existing.peopleOnly,
      stops: existing.stops,
      workRev: existing.workRev,
    }
  }
  return { ...incoming, hasScene }
}

function pruneRoomFromOpenBoard(ch: string) {
  if (ch) delete state.sceneChairBoards[ch]
  const board = state.openBoard
  if (!board || !ch) return
  const waitsForYou = board.waitsForYou.filter((item) => item.roomId !== ch)
  const stuck = board.stuck.filter((item) => item.roomId !== ch)
  const working = board.working.filter((item) => item.roomId !== ch)
  const finishedWeek = board.finishedWeek.filter((item) => item.roomId !== ch)
  let waitingCount = 0
  for (const item of waitsForYou) {
    if (item.countsOnBadge) waitingCount++
  }
  const delta = Math.max(0, board.waitingCount - waitingCount)
  if (delta > 0) {
    state.openAllWaitingCount = Math.max(0, state.openAllWaitingCount - delta)
  }
  state.openBoard = {
    ...board,
    waitsForYou,
    stuck,
    working,
    finishedWeek,
    waitingCount,
  }
}

function handleUnsubscribed(ch: string) {
  closedChannels.add(ch)
  const prevRoom = state.rooms.find((r) => r.id === ch)
  const wasCurrent = !state.currentDMId && state.currentRoomId === ch
  const capturedDraft = (state.drafts[ch] ?? '').trimEnd()
  const capturedThreadDraft = state.activeThread?.roomId === ch
    ? (state.threadDrafts[state.activeThread.rootId] ?? '').trimEnd()
    : ''
  const hadUploading = (state.uploadingCountByRoom[ch] ?? 0) > 0
  const existed = state.rooms.some((r) => r.id === ch)
  if (existed) {
    state.rooms = state.rooms.filter((r) => r.id !== ch)
  }
  delete state.messages[ch]
  delete state.pins[ch]
  delete state.tasks[ch]
  delete state.cards[ch]
  delete state.roster[ch]
  delete state.roomMembers[ch]
  delete state.roomNotifPrefs[ch]
  delete state.roomUnread[ch]
  delete state.roomReadMarks[ch]
  countedUnreadNums.delete(ch)
  pendingReadMarks.delete(ch)
  lastReadSentAt.delete(ch)
  const rTimer = readMarkTimers.get(ch)
  if (rTimer !== undefined) {
    clearTimeout(rTimer)
    readMarkTimers.delete(ch)
  }
  delete state.typing[ch]
  delete state.typingPersonas[ch]
  delete state.channelNotice[ch]
  delete state.unsentThreadNotice[ch]
  delete state.viewingAround[ch]
  delete state.hasOlder[ch]
  delete state.drafts[ch]
  delete state.pendingAttachments[ch]
  delete state.expiredPictureNotice[ch]
  delete state.spokenDrafts[ch]
  actions.persistChannelDraft(ch)
  if (state.replyTarget?.channel === ch) state.replyTarget = null
  if (state.activeThread?.roomId === ch) {
    const rootId = state.activeThread.rootId
    state.activeThread = null
    delete state.threadRoots[rootId]
    delete state.threadMessages[rootId]
    delete state.threadDrafts[rootId]
    delete state.spokenDrafts[`thread:${rootId}`]
    actions.persistThreadDraft(rootId)
  }
  if (state.activePicture?.roomId === ch) state.activePicture = null
  const inFlightNotices = runChannelGoneCleanups(ch, 'room-gone')
  if (hadUploading) {
    inFlightNotices.push("Your upload was not sent because you're no longer in this channel.")
  }
  let removedRinging = 0
  state.notifications = state.notifications.filter((n) => {
    if (n.roomId !== ch) return true
    if (isRingingNotification(n)) removedRinging++
    return false
  })
  const wasCapped = state.notificationsCapped || Boolean(state.notificationsCappedRooms[ch])
  delete state.notificationsCappedRooms[ch]
  if (removedRinging > 0 && state.notificationsServerUnread !== null) {
    state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - removedRinging)
    if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
  }
  if (actions.unreadCount() === 0) {
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
  }
  if (wasCapped) {
    void refreshNotificationsQuiet()
  }
  pruneRoomFromOpenBoard(ch)
  scheduleRefreshMeOpen(0)
  if (wasCurrent) {
    state.ui.membersPanelOpen = false
    state.ui.setupSceneConfirmRoomId = ''
    state.ui.channelMenuOpen = false
    state.pinsOpen = false
    state.roomNotifOpen = false
    state.pendingComposerFocus = false
    state.currentRoomId = ''
    state.closedPlace = {
      kind: 'room-gone',
      channelId: ch,
      label: prevRoom ? `${prevRoom.visibility === 'private' ? '🔒 ' : '#'}${prevRoom.name}` : '',
      message: "You're no longer in this channel.",
      unsentDraft: capturedDraft,
      threadUnsentDraft: capturedThreadDraft || undefined,
      inFlightNotice: inFlightNotices.length ? inFlightNotices.join(' ') : undefined,
    }
    syncSceneFocus()
  } else if (state.currentRoomId === ch) {
    state.currentRoomId = ''
  }
}

let lastSentSceneFocus: string | null = null

function currentFocusedSceneRoomId(): string {
  if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return ''
  if (state.shipOpen) return ''
  if (state.ui.view !== 'chat') return ''
  if (state.currentDMId) return ''
  return state.currentRoomId || ''
}

function syncSceneFocus(force = false) {
  if (!gateway || !state.connected) return
  const next = currentFocusedSceneRoomId()
  if (!force && lastSentSceneFocus === next) return
  lastSentSceneFocus = next
  gateway.sendSceneFocus(next)
}

watch(
  () => [state.connected, state.ui.view, state.currentRoomId, state.currentDMId, state.shipOpen] as const,
  () => {
    syncSceneFocus()
  },
)

watch(
  () => [
    state.ui.view,
    state.currentDMId,
    state.shipOpen,
    state.ui.drawer,
    state.ui.rosterOpen,
    state.currentDMId ? Boolean(state.viewingAround[state.currentDMId]) : false,
  ] as const,
  () => {
    clearVisibleDMUnread()
  },
)

function ensureGateway() {
  if (gateway) return
  if (!visibilityHooked && typeof document !== 'undefined') {
    visibilityHooked = true
    const wakeGateway = () => {
      void checkServerVersion()
      gateway?.checkLiveness(actions.activeChannelId())
    }
    document.addEventListener('visibilitychange', () => {
      const hidden = document.visibilityState === 'hidden'
      if (!hidden) wakeGateway()
      syncSceneFocus()
    })
    if (typeof window !== 'undefined') {
      window.addEventListener('online', () => {
        wakeGateway()
        if (pendingReadMarks.size > 0) {
          readMarkRetryDelayMs.clear()
          flushPendingRoomReadMarks(false)
        }
      })
      window.addEventListener('pageshow', (ev) => {
        if ((ev as PageTransitionEvent).persisted) wakeGateway()
      })
    }
  }
  let hadConnected = false
  gateway = new Gateway({
    onReady: (_who, version, bootId) => {
      noteServerVersion(version)
      const serverRestarted = Boolean(
        (lastServerBootId && bootId && bootId !== lastServerBootId) || sawServerRestartNotice,
      )
      if (bootId) lastServerBootId = bootId
      sawServerRestartNotice = false
      if (reSitAfterDisconnectRooms.size > 0) {
        const settleEpoch = reconnectEpoch
        const roomsToSettle = [...reSitAfterDisconnectRooms]
        for (const rid of roomsToSettle) {
          if (!serverRestarted) {
            reSitAfterDisconnectRooms.delete(rid)
            void actions.loadRoomScene(rid).then(() => {
              if (reconnectEpoch !== settleEpoch) return
              const sc = state.roomScenes[rid]
              const meId = state.me?.id
              if (!sc || !meId) return
              const mySeat = sc.chairs.find((c) => c.userId === meId)
              if (mySeat) desiredChairByRoom.set(rid, mySeat.chair)
              else desiredChairByRoom.delete(rid)
            })
            continue
          }
          void actions.loadRoomScene(rid)
            .then(() => {
              if (reconnectEpoch !== settleEpoch) return
              return tryAutoReSit(rid)
            })
            .finally(() => {
              if (reconnectEpoch === settleEpoch) {
                reSitAfterDisconnectRooms.delete(rid)
              }
            })
        }
      }
    },
    onStatus: (c) => {
      state.connected = c
      if (!c) {
        reconnectEpoch++
        lastSentSceneFocus = null
        rollbackAllPendingReactions()
        countedUnreadNums.clear()
        roomCountedToNum.clear()
        for (const roomId of desiredChairByRoom.keys()) {
          reSitAfterDisconnectRooms.add(roomId)
        }
        return
      }
      if (c) {
        state.restarting = false
        state.restartNote = ''
        if (state.sendError === OFFLINE_SEND_NOTICE) {
          state.sendError = ''
        }
        syncSceneFocus(true)
        if (hadConnected) {
          invalidateCustomEmojiCache()
          if (pendingReadMarks.size > 0) {
            readMarkRetryDelayMs.clear()
            flushPendingRoomReadMarks(false)
          }
          if (state.currentServerId) {
            void actions.refreshServerState(state.currentServerId)
          }
          void actions.refreshOtherServerUnreads()
          void api.listDMs().then((dms) => { if (state.me) actions.syncDMs(dms) }).catch(() => {})
          void actions.loadMeOpen()
          void refreshNotificationsQuiet()
          if (state.filesEnabled && state.currentServerId) {
            void loadCustomEmoji(state.currentServerId, true)
          }
          if (state.activePicture) {
            void actions.refreshActivePictureNotes()
          }
          if (state.currentRoomId) {
            const rid = state.currentRoomId
            void actions.loadPins(rid)
            void actions.loadRoomTasks(rid)
            void actions.loadRoomCards(rid)
            if (!reSitAfterDisconnectRooms.has(rid)) {
              void actions.loadRoomScene(rid)
            }
          }
          if (state.activeThread) {
            void actions.refreshActiveThread()
          }
          void reconcilePendingThreadsOnReconnect()
        }
        hadConnected = true
      }
    },
    onNotice: (n) => {
      if (n.code === 'restarting') {
        sawServerRestartNotice = true
        state.restarting = true
        state.restartNote = n.message || 'Back in a minute'
      } else if ((n.code === 'agent_offline' || n.code === 'ambiguous_mention') && n.message) {
        const ch = n.channel || state.currentDMId || state.currentRoomId
        if (ch) {
          const msgText = n.message
          state.channelNotice[ch] = msgText
          window.setTimeout(() => {
            if (state.channelNotice[ch] === msgText) delete state.channelNotice[ch]
          }, 12000)
        }
      }
    },
    onError: (msg) => {
      handleGatewayError(msg)
    },
    onHistory: (ch, msgs, updated, _seq, changeOnly) => {
      reconcileHistory(ch, msgs, updated, changeOnly)
    },
    onMessageEdited: (ch, msg) => {
      applyMessageEditToState(ch, msg)
    },
    onMessageDeleted: (ch, messageId, deletedAt, removedAttachmentIds, removedNoteIds, _changeSeq, threadRootId, threadSummary) => {
      applyMessageDeleteToState(ch, messageId, deletedAt, removedAttachmentIds, removedNoteIds, threadRootId, threadSummary)
      const sc = state.roomScenes[ch]
      if (sc?.exists && removedAttachmentIds && removedAttachmentIds.length) {
        const gone = new Set(removedAttachmentIds)
        if (sc.layerStatuses?.some((ls) => ls.file && gone.has(ls.file))) {
          for (const ls of sc.layerStatuses) {
            if (ls.file && gone.has(ls.file)) {
              ls.missing = true
              ls.url = undefined
            }
          }
          void actions.loadRoomScene(ch)
        }
      }
    },
    onPinsChanged: (ch, pins) => {
      state.pins[ch] = pins
    },
    onPictureNoteUpdated: (_ch, attachmentId, note) => {
      const list = state.pictureNotes[attachmentId]
      if (!list) return
      const idx = list.findIndex((n) => n.id === note.id)
      if (idx >= 0) list.splice(idx, 1, note)
    },
    onPictureNoteDeleted: (_ch, attachmentId, noteId) => {
      const list = state.pictureNotes[attachmentId]
      if (!list) return
      state.pictureNotes[attachmentId] = list.filter((n) => n.id !== noteId)
    },
    onMessage: (ch, msg) => {
      reconcileIncomingMessage(ch, msg)
    },
    // "<who> is typing…" — refreshed every ~3s while active; stop=true clears
    // immediately, and a 6s expiry clears on its own if a turn ends quietly.
    // Persona typing is tracked separately by persona ID so a human sharing an
    // agent's display name never marks that agent "working" in the roster.
    onTyping: (ch, who, stop, whoId, whoKind) => {
      if (stop) {
        if (state.typing[ch]) delete state.typing[ch][who]
        if (whoId && state.typingPersonas[ch]) delete state.typingPersonas[ch][whoId]
        return
      }
      const exp = Date.now() + 6000
      ;(state.typing[ch] ||= {})[who] = exp
      if (whoKind === 'persona' && whoId) {
        ;(state.typingPersonas[ch] ||= {})[whoId] = exp
      }
    },
    onPersonaStatus: (ch, whoId, status, note, since) => {
      const p = state.roster[ch]?.find((x) => x.id === whoId)
      if (!p) return
      p.status = status || undefined
      p.statusNote = note || undefined
      p.statusSince = since || undefined
      p.statusExpiresAt = status === 'working' ? Date.now() + 150_000 : undefined
    },
    onReaction: (ch, messageId, emoji, op, who, emojiName) => {
      applyReactionEvent(ch, messageId, emoji, op, who, emojiName)
    },
    onNotification: (n) => {
      if (n.quiet && n.kind !== 'decision_card' && n.kind !== 'room_resting') return
      if (state.notifications.some((x) => x.id === n.id)) return
      state.notifications.unshift(n)
      if (isRingingNotification(n) && state.notificationsServerUnread !== null) {
        state.notificationsServerUnread += 1
        if (state.notificationsServerUnread > 50) state.notificationsCapped = true
      }
      scheduleRefreshMeOpen()
    },
    onInitiative: (ch, round) => {
      if (round.active) state.initiative[ch] = round
      else delete state.initiative[ch]
    },
    onCast: (ch, cast) => { state.cast[ch] = cast },
    // DH-4 room gating: /dnd enable|disable (op 'state') and archive/resume
    // all mean "re-check the room's campaign binding".
    onProgram: (ch) => { actions.loadDndRoster(ch) },
    onAttachmentRemoved: (ch, messageId, attachmentId, removedAt) => {
      const msg = state.messages[ch]?.find((m) => m.id === messageId)
      const att = msg?.attachments?.find((a) => a.id === attachmentId)
      if (att) {
        att.removedAt = removedAt
        att.url = undefined
        att.thumbUrl = undefined
        att.name = undefined
        att.mime = undefined
        att.size = undefined
      }
      if (state.activePicture?.attachment.id === attachmentId) {
        state.activePicture.attachment.removedAt = removedAt
        state.activePicture.attachment.url = undefined
      }
      const sc = state.roomScenes[ch]
      if (sc?.exists && sc.layerStatuses?.some((ls) => ls.file === attachmentId)) {
        for (const ls of sc.layerStatuses) {
          if (ls.file === attachmentId) {
            ls.missing = true
            ls.url = undefined
          }
        }
        void actions.loadRoomScene(ch)
      }
    },
    onPictureNote: (_ch, attachmentId, note) => {
      const list = (state.pictureNotes[attachmentId] ||= [])
      if (!list.some((n) => n.id === note.id)) {
        list.push(note)
        list.sort((a, b) => (a.spotNum ?? 0) - (b.spotNum ?? 0))
      }
    },
    onCustomEmojiChanged: (serverId) => {
      if (state.filesEnabled && serverId) {
        void loadCustomEmoji(serverId, true)
      }
    },
    onUserAvatar: (userId, avatarUrl) => {
      applyUserAvatarToState(userId, avatarUrl)
    },
    onRoomUpdated: (ch, roomKind, workingUntil, workingPaused, stops, workingPausedOrphan, workRev, peopleOnly) => {
      const r = state.rooms.find((x) => x.id === ch)
      if (!r) return
      const curRev = r.workRev ?? 0
      const nextRev = workRev ?? 0
      if (nextRev < curRev) return
      r.roomKind = roomKind
      r.workingUntil = workingUntil
      r.workingPaused = Boolean(workingPaused)
      r.workingPausedOrphan = Boolean(workingPausedOrphan)
      r.peopleOnly = Boolean(peopleOnly)
      r.workRev = nextRev
      r.stops = stops ?? (workingPaused ? r.stops : [])
      const cachedPref = state.roomNotifPrefs[ch]
      if (cachedPref) {
        const rk = roomKind === 'working' ? 'working' : 'people'
        cachedPref.roomKind = rk
        cachedPref.summary = formatRoomNotifSummary(rk, cachedPref.mode)
      }
      scheduleRefreshMeOpen()
    },
    onRoomAdded: (room) => {
      closedChannels.delete(room.id)
      if (!state.me || room.serverId !== state.currentServerId) return
      if (!state.rooms.some((r) => r.id === room.id)) {
        state.rooms.push(room)
      }
      void actions.refreshServerState(state.currentServerId)
      scheduleRefreshMeOpen(0)
    },
    onDMAdded: (dm, hasUnread) => {
      actions.applyDMAdded(dm, hasUnread)
    },
    onDMDeleted: (dmId) => {
      actions.applyDMDeleted(dmId)
    },
    onRoomUnread: (serverId, ch, op, messageNum) => {
      applyRoomUnreadEvent(serverId, ch, op, messageNum)
    },
    onRoomRead: (serverId, ch, lastReadNum, lastReadId, unreadCount, countedToNum) => {
      if (serverId && ch) state.roomServerById[ch] = serverId
      applyRoomReadMark(ch, lastReadNum, lastReadId, unreadCount, countedToNum)
    },
    onUnsubscribed: (ch) => {
      desiredChairByRoom.delete(ch)
      reSitAfterDisconnectRooms.delete(ch)
      roomCountedToNum.delete(ch)
      countedUnreadNums.delete(ch)
      pendingReadMarks.delete(ch)
      inFlightReadMarks.delete(ch)
      readMarkRetryDelayMs.delete(ch)
      const t = readMarkTimers.get(ch)
      if (t !== undefined) {
        clearTimeout(t)
        readMarkTimers.delete(ch)
      }
      delete state.sceneChairNotice[ch]
      delete state.roomScenes[ch]
      delete state.roomViewMode[ch]
      handleUnsubscribed(ch)
    },
    onRoomMembersChanged: (ch) => {
      if (state.currentRoomId === ch || state.roomMembers[ch]) {
        void actions.loadRoomMembers(ch)
      }
      if (state.currentServerId) {
        void actions.refreshPersonas()
      }
    },
    onServerRolesChanged: (serverId) => {
      if (state.currentServerId !== serverId) return
      void actions.refreshServerRoles(serverId)
    },
    onSharedLinesChanged: (serverId) => {
      if (state.currentServerId !== serverId) return
      void actions.loadSharedPage(serverId)
    },
    onPersonaPaused: (personaId, paused, pausedByUserId, pausedByName, pausedByAdmin) => {
      const applyPause = (target: Persona | undefined) => {
        if (!target) return
        target.paused = paused
        if (paused) {
          if (pausedByUserId !== undefined) target.pausedByUserId = pausedByUserId
          if (pausedByName !== undefined) target.pausedByName = pausedByName
          if (pausedByAdmin !== undefined) target.pausedByAdmin = pausedByAdmin
        } else {
          target.pausedByUserId = undefined
          target.pausedByName = undefined
          target.pausedByAdmin = false
          target.pausedAt = undefined
        }
      }
      applyPause(state.personas.find((x) => x.id === personaId))
      for (const m of state.registry) {
        applyPause(m.personas?.find((x) => x.id === personaId))
      }
      if (paused) {
        const displayName =
          state.personas.find((x) => x.id === personaId)?.displayName
          ?? state.registry.flatMap((m) => m.personas ?? []).find((x) => x.id === personaId)?.displayName
        for (const ch of Object.keys(state.typingPersonas)) {
          if (state.typingPersonas[ch]) delete state.typingPersonas[ch][personaId]
        }
        if (displayName) {
          for (const ch of Object.keys(state.typing)) {
            if (state.typing[ch]) delete state.typing[ch][displayName]
          }
        }
        for (const ch of Object.keys(state.roster)) {
          const entry = state.roster[ch]?.find((x) => x.id === personaId)
          if (entry) {
            entry.status = undefined
            entry.statusNote = undefined
            entry.statusSince = undefined
            entry.statusExpiresAt = undefined
          }
        }
      }
    },
    onPersonaGrant: (personaId, roomId, grant) => {
      const apply = (p?: { roomGrants?: Record<string, typeof grant> }) => {
        if (!p) return
        if (!p.roomGrants) p.roomGrants = {}
        p.roomGrants[roomId] = grant
      }
      apply(state.personas.find((x) => x.id === personaId))
      for (const m of state.registry) {
        apply(m.personas?.find((x) => x.id === personaId))
      }
    },
    onTaskChanged: (ch, task) => {
      upsertTask(ch, task)
      if (state.me && (task.state === 'finished' || task.deleted)) {
        const nowIso = new Date().toISOString()
        let clearedRinging = 0
        for (const n of state.notifications) {
          if (n.kind === 'task_asked' && n.taskId === task.id && !n.readAt) {
            if (isRingingNotification(n)) clearedRinging++
            n.readAt = nowIso
          }
        }
        if (clearedRinging > 0 && state.notificationsServerUnread !== null) {
          state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - clearedRinging)
          if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
        }
        if (actions.unreadCount() === 0) {
          state.notificationsCapped = false
          state.notificationsCappedRooms = {}
        }
        void refreshNotificationsQuiet()
      }
      scheduleRefreshMeOpen()
    },
    onCardChanged: (ch, card) => {
      upsertCard(ch, card)
      const meId = state.me?.id
      if (meId) {
        const myAnsObj = (card.answers ?? []).find((a) => a.byId === meId)
        const myAns = Boolean(myAnsObj)
        const waitingOnMe = (card.waitingOnIds ?? []).includes(meId)
        if (myAns || card.state !== 'open') {
          const savedDraft = loadCardDraft(meId, card.id).trim()
          const savedAnsNote = (myAnsObj?.note ?? '').trim()
          const canStillUndo = Boolean(
            myAns &&
            !card.notifiedAt &&
            card.state !== 'withdrawn' &&
            (card.state === 'open' || (card.pendingUntil && Date.parse(card.pendingUntil) > Date.now())),
          )
          if (card.state === 'withdrawn' || !savedDraft || savedDraft === savedAnsNote || !canStillUndo) {
            clearCardDraft(meId, card.id)
          }
        }
        if (myAns || card.state === 'withdrawn') {
          const nowIso = new Date().toISOString()
          let clearedRinging = 0
          for (const n of state.notifications) {
            if (n.kind === 'decision_card' && n.cardId === card.id && !n.readAt) {
              if (isRingingNotification(n)) clearedRinging++
              n.readAt = nowIso
            }
          }
          if (clearedRinging > 0 && state.notificationsServerUnread !== null) {
            state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - clearedRinging)
            if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
          }
          if (actions.unreadCount() === 0) {
            state.notificationsCapped = false
            state.notificationsCappedRooms = {}
          }
          void refreshNotificationsQuiet()
        } else if (waitingOnMe && card.state === 'open') {
          let restoredRinging = 0
          for (const n of state.notifications) {
            if (n.kind === 'decision_card' && n.cardId === card.id && n.readAt) {
              n.readAt = undefined
              if (isRingingNotification(n)) restoredRinging++
            }
          }
          if (restoredRinging > 0 && state.notificationsServerUnread !== null) {
            state.notificationsServerUnread += restoredRinging
          }
          void refreshNotificationsQuiet()
        }
      }
      scheduleRefreshMeOpen(0)
    },
    onSceneState: (ch, chairs, here) => {
      const existing = state.roomScenes[ch]
      if (existing) {
        existing.chairs = chairs
        existing.here = here
      } else {
        state.roomScenes[ch] = { exists: false, canEdit: false, chairs, here }
      }
      // Only re-sit after this page's own gateway line went down (handled in
      // onStatus reconnect). While this page stays connected, follow the
      // server's chair state so standing up on another device is respected.
      if (state.me && !reSitAfterDisconnectRooms.has(ch)) {
        const mySeat = chairs.find((c) => c.userId === state.me?.id)
        if (mySeat) desiredChairByRoom.set(ch, mySeat.chair)
        else desiredChairByRoom.delete(ch)
      }
    },
    onSceneUpdated: (ch, hasScene) => {
      const r = state.rooms.find((x) => x.id === ch)
      if (r) r.hasScene = hasScene
      if (!hasScene) {
        desiredChairByRoom.delete(ch)
        reSitAfterDisconnectRooms.delete(ch)
        delete state.sceneChairNotice[ch]
        delete state.sceneChairBoards[ch]
        for (const k of Object.keys(state.sceneTables)) {
          if (k.startsWith(ch + ':')) delete state.sceneTables[k]
        }
        state.roomViewMode[ch] = 'chat'
      } else if (!state.roomViewMode[ch]) {
        state.roomViewMode[ch] = 'scene'
      }
      void actions.loadRoomScene(ch)
    },
    onSceneTableUpdated: (ch, table) => {
      void actions.loadRoomScene(ch)
      const key = `${ch}:${table}`
      if (state.sceneTables[key]) {
        void actions.loadSceneTable(ch, table).catch(() => {})
      }
    },
    onShipState: (serverId, picture) => {
      if (serverId !== state.currentServerId) return
      state.shipState = picture
      const distinctPeople = picture.crew.filter((m) => m.kind === 'person').length
      state.shipAboard = distinctPeople
    },
    onShipKicked: (serverId, reason) => {
      if (serverId !== state.currentServerId) return
      state.shipKickedReason = reason
      state.shipState = null
    },
    onShipAboard: (serverId, count) => {
      if (serverId !== state.currentServerId) return
      state.shipAboard = count
    },
    onShipRejoin: (serverId) => {
      if (serverId !== state.currentServerId) return
      state.shipRejoinSeq += 1
    },
    onShipError: (serverId, message) => {
      if (serverId && serverId !== state.currentServerId) return
      state.shipErrorMessage = message
      state.shipErrorSeq += 1
    },
    onCallState: (ch, call) => {
      if (call.active && call.participants.length > 0) {
        state.roomCalls[ch] = call
      } else {
        delete state.roomCalls[ch]
      }
      applyServerCallState(call)
    },
    onCallKicked: (ch, reason, message, ticketId) => {
      handleServerCallKicked(ch, reason, message, ticketId)
    },
    onMood: (ch, who) => {
      const p = state.roster[ch]?.find((x) => x.id === who.id)
      if (p) p.mood = who.mood
      if (state.me && who.id === state.me.id) state.me.mood = who.mood
    },
    onPresenceSnapshot: (ch, roster) => {
      const exp = Date.now() + 150_000
      for (const p of roster) {
        if (p.kind === 'persona' && p.status === 'working') {
          p.statusExpiresAt = exp
        }
      }
      state.roster[ch] = roster
    },
    onPresence: (ch, st, who) => {
      const list = state.roster[ch] ||= []
      if (st === 'join') {
        if (!list.some((p) => p.id === who.id)) list.push(who)
        if (who.kind === 'persona' && state.channelNotice[ch]) delete state.channelNotice[ch]
      } else {
        state.roster[ch] = list.filter((p) => p.id !== who.id)
      }
    },
  })
  gateway.connect()
}

export const actions = {
  async init() {
    ensureDraftStorageSync()
    const capturedAttachCode = captureAttachHashFromLocation()
    if (capturedAttachCode) state.attachInitialCode = capturedAttachCode
    state.loading = true
    try {
      const cfg = await api.config()
      state.authMode = cfg.authMode
      state.filesEnabled = !!cfg.filesEnabled
      state.filesAvailable = !!cfg.filesEnabled
      state.voiceEnabled = !!cfg.voiceEnabled && !!cfg.voiceHash
      state.voiceHash = cfg.voiceHash ?? ''
      state.voiceDownloadMB = cfg.voiceDownloadMB ?? 0
      state.callsEnabled = !!cfg.callsEnabled
      if (!state.voiceEnabled) {
        void clearAllVoiceCaches()
      } else if (state.voiceHash) {
        void pruneOldVoiceCaches(state.voiceHash)
      }
    } catch { /* ignore */ }
    void checkServerVersion()
    let unauthenticated = false
    try {
      state.me = await api.me()
    } catch (e) {
      state.me = null
      unauthenticated = (e as { status?: number } | null)?.status === 401
    }
    if (state.me) {
      await this.afterAuth()
    } else if (unauthenticated) {
      state.drafts = {}
      state.threadDrafts = {}
      state.cardTalkDrafts = {}
      state.cardTalkSpoken = {}
      state.cardTalkMeta = {}
      state.pendingAttachments = {}
      state.expiredPictureNotice = {}
      verifiedAttachmentIds.clear()
      pendingVerifications.clear()
      clearAllDeviceDrafts()
    }
    state.loading = false
  },

  hydrateDrafts() {
    ensureDraftStorageSync()
    verifiedAttachmentIds.clear()
    pendingVerifications.clear()
    state.expiredPictureNotice = {}
    if (!state.me) {
      state.drafts = {}
      state.threadDrafts = {}
      state.spokenDrafts = {}
      state.cardTalkDrafts = {}
      state.cardTalkSpoken = {}
      state.cardTalkMeta = {}
      state.activeVoiceCardKey = ''
      state.voiceAutoSend = false
      state.soundsOff = false
      setSoundsOffState(false)
      state.pendingAttachments = {}
      return
    }
    state.voiceAutoSend = loadVoiceAutoSend(state.me.id)
    state.soundsOff = loadSoundsOff(state.me.id)
    setSoundsOffState(state.soundsOff)
    const stored = loadAllUserDrafts(state.me.id)
    state.drafts = stored.text
    state.pendingAttachments = stored.pending
    state.threadDrafts = loadAllUserThreadDrafts(state.me.id)
    const storedCardTalk = loadAllUserCardTalkDrafts(state.me.id)
    state.cardTalkDrafts = storedCardTalk.text
    state.cardTalkSpoken = storedCardTalk.spoken
    state.cardTalkMeta = storedCardTalk.meta
    const storedPending = loadAllUserPendingSends(state.me.id)
    const now = Date.now()
    for (const item of storedPending) {
      if (pendingSends.has(item.localId)) continue
      const remaining = UNCONFIRMED_SEND_TIMEOUT_MS - Math.max(0, now - item.sentAt)
      const shouldMarkNow = Boolean(item.notSent || item.ownerClosed || remaining <= 0)
      const rec: PendingSendRecord = {
        localId: item.localId,
        channel: item.channel,
        threadRootId: item.threadRootId,
        body: item.body,
        attachments: item.attachments,
        replyTarget: item.replyTarget ? { ...item.replyTarget } : null,
        knownIds: new Set(item.knownIds),
        minServerNum: item.minServerNum,
        minServerTsMs: item.minServerTsMs,
        sentAt: item.sentAt,
        notSent: shouldMarkNow,
      }
      pendingSends.set(rec.localId, rec)
      if (shouldMarkNow) {
        markPendingNotSent(rec, true)
      } else {
        schedulePendingTimer(rec, remaining)
      }
      if (!rec.threadRootId && !state.viewingAround[rec.channel]) {
        const list = (state.messages[rec.channel] ||= [])
        if (!list.some((m) => m.id === rec.localId)) list.push(buildLocalMessage(rec))
      }
    }
    void this.verifyPendingAttachments()
  },

  persistChannelDraft(channelId: string) {
    if (!state.me || !channelId) return
    saveChannelDraft(
      state.me.id,
      channelId,
      state.drafts[channelId] ?? '',
      state.pendingAttachments[channelId] ?? [],
    )
  },

  persistThreadDraft(rootId: string) {
    if (!state.me || !rootId) return
    saveThreadDraft(state.me.id, rootId, state.threadDrafts[rootId] ?? '')
  },

  persistCardTalkDraft(cardKey: string) {
    if (!state.me || !cardKey) return
    saveCardTalkDraft(state.me.id, cardKey, state.cardTalkDrafts[cardKey] ?? '', {
      spoken: Boolean(state.cardTalkSpoken[cardKey]),
      meta: state.cardTalkMeta[cardKey],
    })
  },

  hasInFlightVerification(roomId: string): boolean {
    return Boolean(roomId && pendingVerifications.has(roomId))
  },

  async waitForPendingVerification(roomId: string): Promise<void> {
    const p = pendingVerifications.get(roomId)
    if (p) await p
  },

  async verifyPendingAttachments(targetRoomId?: string): Promise<void> {
    if (!state.me) return
    const userId = state.me.id
    const rooms = targetRoomId ? [targetRoomId] : Object.keys(state.pendingAttachments)
    const tasks: Promise<void>[] = []
    for (const roomId of rooms) {
      if (!roomId || pendingVerifications.has(roomId)) continue
      const list = [...(state.pendingAttachments[roomId] ?? [])]
      const toCheck = list.filter((a) => !verifiedAttachmentIds.has(a.id))
      if (!toCheck.length) continue
      const p = (async () => {
        const goneIds = new Set<string>()
        for (const att of toCheck) {
          const url = att.thumbUrl || att.url || `/api/files/${att.id}`
          const status = await api.checkFileExists(url)
          if (state.me?.id !== userId) return
          if (status === 'ok') {
            verifiedAttachmentIds.add(att.id)
          } else if (status === 'gone') {
            verifiedAttachmentIds.add(att.id)
            goneIds.add(att.id)
          }
        }
        if (state.me?.id !== userId || !goneIds.size) return
        const current = state.pendingAttachments[roomId] ?? []
        const remaining = current.filter((a) => !goneIds.has(a.id))
        if (remaining.length) state.pendingAttachments[roomId] = remaining
        else delete state.pendingAttachments[roomId]
        this.persistChannelDraft(roomId)
        state.expiredPictureNotice[roomId] = EXPIRED_PICTURE_MESSAGE
      })().finally(() => {
        if (pendingVerifications.get(roomId) === p) pendingVerifications.delete(roomId)
      })
      pendingVerifications.set(roomId, p)
      tasks.push(p)
    }
    if (tasks.length) await Promise.all(tasks)
  },

  async login(name?: string) {
    state.error = ''
    try {
      state.me = await api.login(name)
      await this.afterAuth()
    } catch (e) {
      state.error = (e as Error).message
    }
  },

  async logout() {
    void hangUpActiveCall()
    setCallSelfUser('', '')
    state.roomCalls = {}
    for (const fn of logoutCleanups) {
      try { fn() } catch { /* ignore */ }
    }
    try { await api.logout() } catch { /* ignore */ }
    gateway?.close(); gateway = null
    lastSentSceneFocus = null
    state.me = null
    state.servers = []; state.rooms = []; state.personas = []; state.registry = []; state.dms = []
    state.dmUnread = {}
    state.dmHasUnreadDot = {}
    state.currentServerId = ''; state.currentRoomId = ''; state.currentDMId = ''
    state.drafts = {}; state.threadDrafts = {}; state.unsentIds = {}; state.pendingAttachments = {}; state.uploadingCountByRoom = {}; state.expiredPictureNotice = {}; state.closedPlace = null; state.pendingComposerFocus = false
    closedChannels.clear()
    resetAllPendingSends()
    state.activePicture = null; state.pictureNotes = {}
    state.pins = {}; state.pinsOpen = false; state.viewingAround = {}; state.hasOlder = {}; state.highlightMessageId = ''; state.highlightChannelId = ''; state.highlightThreadMessageId = ''; state.threadNotice = ''; state.linkError = ''
    state.activeThread = null; state.threadRoots = {}; state.threadMessages = {}; state.threadLoading = false
    verifiedAttachmentIds.clear()
    pendingVerifications.clear()
    desiredChairByRoom.clear()
    reSitAfterDisconnectRooms.clear()
    pendingReSitRooms.clear()
    sceneTableLoadSeq.clear()
    lastServerBootId = null
    sawServerRestartNotice = false
    reconnectEpoch++
    deletedTaskIds.clear()
    clearAllDeviceDrafts()
    state.messages = {}; state.tasks = {}; state.cards = {}; state.roomMembers = {}; state.roomScenes = {}; state.roomViewMode = {}; state.sceneChairNotice = {}; state.sceneChairBoards = {}; state.sceneTables = {}; state.sceneTableLoading = {}; state.roster = {}
    state.notifications = []; state.notificationsCapped = false; state.notificationsCappedRooms = {}; state.notificationsServerUnread = null
    state.roomNotifPrefs = {}; state.roomNotifOpen = false
    clearAllRoomReadMarkState()
    clearAllLegacyReadMarks()
    if (openRefreshTimer) { clearTimeout(openRefreshTimer); openRefreshTimer = undefined }
    state.openBoard = null; state.openAllWaitingCount = 0; state.openWaitingByServer = {}; state.openLoading = false; state.openScope = 'server'
    state.openFocusCardId = ''; state.openFocusNotice = ''
    sharedFetchSeq++
    state.sharedPage = null; state.sharedPageEnabled = false; state.sharedLoading = false; state.sharedError = ''
    if (state.ui.view === 'shared') state.ui.view = 'chat'
    state.bridgeEnabled = false
    state.shipEnabled = false
    state.shipAboard = 0
    state.shipHasSeat = false
    state.shipPlaces = []
    state.shipOpen = false
    state.shipState = null
    state.shipKickedReason = ''
    state.shipRejoinSeq = 0
    state.shipErrorSeq = 0
    state.shipErrorMessage = ''
    state.roomCalls = {}
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    state.soundsOff = false
    setSoundsOffState(false)
  },

  async afterAuth() {
    if (state.me) {
      setCallSelfUser(state.me.id, state.me.displayName)
    }
    ensureGateway()
    this.hydrateDrafts()
    state.servers = await api.servers()
    try {
      const list = await api.notifications()
      const serverUnread = takeNotificationsUnreadCount(list)
      applyNotificationList(list, serverUnread)
    } catch {
      state.notifications = []
      state.notificationsCapped = false
      state.notificationsCappedRooms = {}
      state.notificationsServerUnread = null
    }
    try { state.commands = await api.commands() } catch { state.commands = [] }
    this.checkFilesHealth()
    void this.loadMeOpen()
    // Invite link: chat.ibeco.me/?join=<token> auto-joins that server.
    const params = new URLSearchParams(location.search)
    const joinTok = params.get('join')
    if (joinTok) {
      try { await this.joinByToken(joinTok) } catch { /* invalid/expired */ }
      history.replaceState({}, '', location.pathname)
      if (state.currentServerId) return
    }
    // Message permalink: /?room=<roomId>&msg=<msgId> or /?dm=<dmId>&msg=<msgId>.
    const linkRoom = params.get('room')
    const linkDM = params.get('dm')
    const linkMsg = params.get('msg')
    let preservedLinkError = ''
    if (linkRoom && linkMsg) {
      const opened = await this.openMessageLink(linkRoom, linkMsg)
      if (opened) return
      preservedLinkError = state.linkError
    } else if (linkDM && linkMsg) {
      const opened = await this.openDMMessageLink(linkDM, linkMsg)
      if (opened) return
      preservedLinkError = state.linkError
    }
    // Sticky server: restore the last server selected on this device, if you're
    // still a member; otherwise fall back to the first server.
    const remembered = localStorage.getItem('cm.lastServerId')
    const pick = (remembered && state.servers.some(s => s.id === remembered))
      ? remembered
      : state.servers[0]?.id
    if (pick) await this.selectServer(pick)
    void this.refreshOtherServerUnreads()
    if (preservedLinkError) state.linkError = preservedLinkError
    if (isAttachRoute()) {
      state.ui.view = 'attach'
      state.ui.drawer = false
    }
  },

  async selectServer(id: string, preserveRoomId?: string) {
    state.currentServerId = id
    try { localStorage.setItem('cm.lastServerId', id) } catch { /* private mode */ }
    state.currentServerToken = ''
    state.currentDMId = ''
    state.closedPlace = null
    state.bridgeEnabled = false
    state.shipEnabled = false
    state.shipAboard = 0
    state.shipHasSeat = false
    state.shipPlaces = []
    state.shipOpen = false
    state.shipState = null
    state.shipKickedReason = ''
    state.shipRejoinSeq = 0
    state.shipErrorSeq = 0
    state.shipErrorMessage = ''
    state.roomCalls = {}
    sharedFetchSeq++
    state.sharedPage = null
    state.sharedPageEnabled = false
    state.sharedLoading = false
    state.sharedError = ''
    state.pinsOpen = false
    if (state.ui.view === 'bridge' || state.ui.view === 'shared') state.ui.view = 'chat'
    const startRemoveSeq = roomUnreadRemoveSeq
    const fetchedRooms = await api.rooms(id)
    if (!state.me || state.currentServerId !== id) return
    const prevById = new Map(state.rooms.map((r) => [r.id, r]))
    for (const r of fetchedRooms) closedChannels.delete(r.id)
    state.rooms = fetchedRooms.map((r) => mergeRoomWithWorkRev(prevById.get(r.id), r))
    syncRoomsUnreadsAndInit(id, fetchedRooms)
    if (roomUnreadRemoveSeq !== startRemoveSeq) {
      void actions.refreshServerUnreads(id)
    }
    try { state.personas = await api.personas(id) } catch { state.personas = [] }
    try { state.registry = await api.registry(id) } catch { state.registry = [] }
    try { this.syncDMs(await api.listDMs()) } catch { state.dms = []; state.dmHasUnreadDot = {} }
    try { state.currentServerToken = (await api.server(id)).joinToken ?? '' } catch { /* non-admin */ }
    void api.bridgeConfig(id)
      .then((cfg) => { if (state.currentServerId === id) state.bridgeEnabled = !!cfg.enabled })
      .catch(() => { if (state.currentServerId === id) state.bridgeEnabled = false })
    if (state.callsEnabled) {
      void api.serverCalls(id)
        .then((res) => {
          if (state.currentServerId !== id) return
          const next: Record<string, CallState> = {}
          for (const c of res.calls ?? []) {
            if (c.active && c.participants.length > 0) next[c.roomId] = c
          }
          state.roomCalls = next
        })
        .catch(() => {})
    }
    void api.shipConfig(id)
      .then((cfg) => {
        if (state.currentServerId === id) {
          state.shipEnabled = !!cfg.enabled
          state.shipAboard = cfg.enabled ? Math.max(0, cfg.aboard ?? 0) : 0
          state.shipHasSeat = cfg.enabled ? Boolean(cfg.hasSeat) : false
          state.shipPlaces = cfg.enabled && Array.isArray(cfg.places) ? cfg.places : []
        }
      })
      .catch(() => {
        if (state.currentServerId === id) {
          state.shipEnabled = false
          state.shipAboard = 0
          state.shipHasSeat = false
          state.shipPlaces = []
        }
      })
    const sharedSeq = ++sharedFetchSeq
    void api.sharedPage(id)
      .then((page) => {
        if (state.currentServerId === id && sharedSeq === sharedFetchSeq) {
          state.sharedPageEnabled = !!page.enabled
          state.sharedPage = page
        }
      })
      .catch(() => {
        if (state.currentServerId === id && sharedSeq === sharedFetchSeq) {
          state.sharedPageEnabled = false
        }
      })
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    void api.giphyConfig(id)
      .then((cfg) => { if (state.currentServerId === id) state.giphy = cfg })
      .catch(() => { if (state.currentServerId === id) state.giphy = { enabled: false, apiKey: '', rating: 'g' } })
    if (preserveRoomId && state.rooms.some((r) => r.id === preserveRoomId)) {
      state.currentRoomId = preserveRoomId
      state.ui.view = 'chat'
      state.ui.drawer = false
      void this.loadDndRoster(preserveRoomId)
      void this.loadPins(preserveRoomId)
      void this.loadRoomTasks(preserveRoomId)
      void this.loadRoomCards(preserveRoomId)
      void this.loadRoomNotifPref(preserveRoomId)
      if (state.rooms.find((r) => r.id === preserveRoomId)?.visibility === 'private') {
        void this.loadRoomMembers(preserveRoomId)
      }
    } else if (state.rooms.length && !state.rooms.some((r) => r.id === state.currentRoomId)) {
      this.selectRoom(state.rooms[0].id)
    } else if (!state.rooms.length) {
      state.currentRoomId = ''
    }
    if (state.openScope === 'server') {
      void this.loadMeOpen('server')
    }
  },

  async joinByToken(token: string) {
    const sv = await api.joinServer(token.trim())
    state.servers = await api.servers()
    await this.selectServer(sv.id)
    return sv
  },

  selectRoom(id: string) {
    closedChannels.delete(id)
    state.currentRoomId = id
    state.currentDMId = ''
    state.closedPlace = null
    state.activePicture = null
    state.pinsOpen = false
    state.roomNotifOpen = false
    state.viewingAround[id] = false
    state.highlightMessageId = ''
    state.highlightChannelId = ''
    state.highlightThreadMessageId = ''
    state.threadNotice = ''
    state.linkError = ''
    state.activeThread = null
    state.ui.view = 'chat'
    syncSceneFocus()
    gateway?.subscribe(id) // idempotent server-side; ensures presence + history
    state.ui.drawer = false
    state.ui.rosterOpen = false
    state.ui.workPanelOpen = false
    state.ui.membersPanelOpen = false
    state.ui.setupSceneConfirmRoomId = ''
    this.loadDndRoster(id)
    void this.loadPins(id)
    void this.loadRoomTasks(id)
    void this.loadRoomCards(id)
    void this.loadRoomNotifPref(id)
    if (state.rooms.find((r) => r.id === id)?.visibility === 'private') {
      void this.loadRoomMembers(id)
    }
    void this.loadRoomScene(id)
  },

  async refreshServerState(serverId: string) {
    if (!serverId || !state.me) return
    try {
      const startRemoveSeq = roomUnreadRemoveSeq
      const fetched = await api.rooms(serverId)
      if (!state.me || state.currentServerId !== serverId) return
      const prevById = new Map(state.rooms.map((r) => [r.id, r]))
      for (const r of fetched) closedChannels.delete(r.id)
      state.rooms = fetched.map((r) => mergeRoomWithWorkRev(prevById.get(r.id), r))
      syncRoomsUnreadsAndInit(serverId, fetched)
      if (roomUnreadRemoveSeq !== startRemoveSeq) {
        void actions.refreshServerUnreads(serverId)
      }
      if (!state.currentDMId && state.currentRoomId && prevById.has(state.currentRoomId) && !state.rooms.some((r) => r.id === state.currentRoomId)) {
        handleUnsubscribed(state.currentRoomId)
      }
    } catch (err) {
      const status = (err as ApiError | null)?.status
      if ((status === 403 || status === 404) && state.me && state.currentServerId === serverId && !state.currentDMId && state.currentRoomId) {
        let confirmedGone = false
        let freshServers: Server[] | null = null
        try {
          freshServers = await api.servers()
          confirmedGone = !freshServers.some((s) => s.id === serverId)
        } catch {
          confirmedGone = false
        }
        if (confirmedGone && state.me && state.currentServerId === serverId && !state.currentDMId && state.currentRoomId) {
          const ch = state.currentRoomId
          const svName = state.servers.find((s) => s.id === serverId)?.name ?? ''
          if (freshServers) state.servers = freshServers
          for (const r of state.rooms) {
            if (r.serverId === serverId) closedChannels.add(r.id)
          }
          closedChannels.add(ch)
          const draft = (state.drafts[ch] ?? '').trimEnd()
          const threadDraft = state.activeThread?.roomId === ch
            ? (state.threadDrafts[state.activeThread.rootId] ?? '').trimEnd()
            : ''
          delete state.drafts[ch]
          delete state.pendingAttachments[ch]
          delete state.expiredPictureNotice[ch]
          delete state.spokenDrafts[ch]
          this.persistChannelDraft(ch)
          if (state.activeThread?.roomId === ch) {
            const rootId = state.activeThread.rootId
            state.activeThread = null
            delete state.threadRoots[rootId]
            delete state.threadMessages[rootId]
            delete state.threadDrafts[rootId]
            delete state.spokenDrafts[`thread:${rootId}`]
            this.persistThreadDraft(rootId)
          }
          const notices = runChannelGoneCleanups(ch, 'server-gone')
          if ((state.uploadingCountByRoom[ch] ?? 0) > 0) {
            notices.push('Your upload was not sent because this server is no longer available.')
          }
          state.currentRoomId = ''
          state.closedPlace = {
            kind: 'server-gone',
            channelId: ch,
            label: svName,
            message: "You're no longer in this server.",
            unsentDraft: draft,
            threadUnsentDraft: threadDraft || undefined,
            inFlightNotice: notices.length ? notices.join(' ') : undefined,
          }
          syncSceneFocus()
        }
      }
      // Non-fatal: keep existing room list until next refresh.
    }
    try {
      const personas = await api.personas(serverId)
      if (!state.me || state.currentServerId !== serverId) return
      state.personas = personas
    } catch {
      // Non-fatal: keep existing personas until next refresh.
    }
  },

  async loadRoomTasks(roomId: string) {
    if (!roomId || !state.me) return
    try {
      const res = await api.listRoomTasks(roomId)
      if (!state.me) return
      const incoming = (res.tasks ?? []).filter((t) => !t.deleted && !deletedTaskIds.has(t.id))
      const existing = (state.tasks[roomId] ?? []).filter((t) => !t.deleted && !deletedTaskIds.has(t.id))
      const byId = new Map<string, TaskView>()
      for (const t of incoming) byId.set(t.id, t)
      const missingIds: string[] = []
      for (const prev of existing) {
        const fetched = byId.get(prev.id)
        if (!fetched) {
          byId.set(prev.id, prev)
          missingIds.push(prev.id)
        } else if ((prev.rev ?? 0) > (fetched.rev ?? 0)) {
          byId.set(prev.id, prev)
        }
      }
      state.tasks[roomId] = [...byId.values()]
      // Probe cards missing from the fresh list: 404 means the task was removed while offline.
      for (const id of missingIds) {
        void api.getTask(id).then(
          (fresh) => {
            if (!state.me) return
            upsertTask(fresh.roomId || roomId, fresh)
          },
          (err) => {
            if (!state.me) return
            if ((err as ApiError)?.status === 404) {
              deletedTaskIds.add(id)
              const cur = state.tasks[roomId]
              if (cur) state.tasks[roomId] = cur.filter((t) => t.id !== id)
            }
          },
        )
      }
    } catch {
      if (state.me && !state.tasks[roomId]) state.tasks[roomId] = []
    }
  },

  async loadRoomCards(roomId: string) {
    if (!roomId || !state.me) return
    try {
      const res = await api.listRoomCards(roomId)
      if (!state.me) return
      const incoming = res.cards ?? []
      const existing = state.cards[roomId] ?? []
      const byId = new Map<string, CardView>()
      for (const c of incoming) byId.set(c.id, c)
      for (const prev of existing) {
        const fetched = byId.get(prev.id)
        if (fetched && (prev.rev ?? 0) > (fetched.rev ?? 0)) {
          byId.set(prev.id, prev)
        }
      }
      state.cards[roomId] = [...byId.values()]
    } catch {
      if (state.me && !state.cards[roomId]) state.cards[roomId] = []
    }
  },

  async createTask(roomId: string, input: CreateTaskInput, idempotencyKey?: string): Promise<TaskView> {
    const created = await api.createRoomTask(roomId, input, idempotencyKey)
    upsertTask(created.roomId || roomId, created)
    scheduleRefreshMeOpen(0)
    return created
  },

  async setTaskGoal(taskId: string, input: TaskGoalInput): Promise<TaskView> {
    const updated = await api.setTaskGoal(taskId, input)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async redactTaskGoal(taskId: string, goalVersion: number, reason = ''): Promise<TaskView> {
    const updated = await api.redactTaskGoal(taskId, goalVersion, reason)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async deleteTask(taskId: string): Promise<TaskView> {
    const removed = await api.deleteTask(taskId)
    upsertTask(removed.roomId, { ...removed, deleted: true })
    scheduleRefreshMeOpen(0)
    return removed
  },

  async refreshTask(taskId: string): Promise<TaskView> {
    const fresh = await api.getTask(taskId)
    upsertTask(fresh.roomId, fresh)
    return fresh
  },

  async promiseTask(taskId: string, text: string): Promise<TaskView> {
    const updated = await api.promiseTask(taskId, text)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async releaseTaskPromise(taskId: string, reason?: string): Promise<TaskView> {
    const updated = await api.releaseTaskPromise(taskId, reason)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async setTaskStuck(taskId: string, stuck: boolean, reason?: string): Promise<TaskView> {
    const updated = await api.setTaskStuck(taskId, stuck, reason)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async submitTaskHandin(taskId: string, input: TaskHandinInput, idempotencyKey?: string): Promise<TaskView> {
    const updated = await api.submitTaskHandin(taskId, input, idempotencyKey)
    upsertTask(updated.roomId, updated)
    scheduleRefreshMeOpen(0)
    return updated
  },

  async checkTask(taskId: string, input: TaskCheckInput, idempotencyKey?: string): Promise<TaskView> {
    try {
      const updated = await api.checkTask(taskId, input, idempotencyKey)
      upsertTask(updated.roomId, updated)
      scheduleRefreshMeOpen(0)
      return updated
    } catch (e) {
      const err = e as ApiError
      const payload = err?.data as { task?: TaskView } | undefined
      if (err?.status === 409 && payload?.task?.id) {
        upsertTask(payload.task.roomId, payload.task)
        const staleErr = new Error('The task changed before your check went through. Read the latest version and try again.') as ApiError
        staleErr.status = 409
        staleErr.data = err.data
        throw staleErr
      }
      throw e
    }
  },

  // DH-4: the room campaign's sheets (HP chips). Rooms without a bound
  // campaign — or servers without dnd-tools — just stay empty.
  async loadDndRoster(roomId: string) {
    if (!roomId) return
    try {
      const res = await api.dndRoomCharacters(roomId)
      state.dndCharacters[roomId] = res.characters ?? []
      state.dndCampaign[roomId] = res.campaign ?? ''
    } catch {
      state.dndCharacters[roomId] = []
      state.dndCampaign[roomId] = ''
    }
  },

  selectDM(id: string) {
    closedChannels.delete(id)
    state.currentDMId = id
    state.closedPlace = null
    state.activePicture = null
    state.pinsOpen = false
    state.roomNotifOpen = false
    state.viewingAround[id] = false
    state.highlightMessageId = ''
    state.highlightChannelId = ''
    state.highlightThreadMessageId = ''
    state.threadNotice = ''
    state.linkError = ''
    state.activeThread = null
    state.ui.view = 'chat'
    syncSceneFocus()
    gateway?.subscribe(id)
    state.ui.drawer = false
    state.ui.rosterOpen = false
    state.ui.workPanelOpen = false
    state.ui.setupSceneConfirmRoomId = ''
    clearVisibleDMUnread()
  },

  async loadPins(roomId: string) {
    if (!roomId) return
    try {
      const res = await api.listRoomPins(roomId)
      state.pins[roomId] = res.pins ?? []
    } catch {
      if (!state.pins[roomId]) state.pins[roomId] = []
    }
  },

  togglePinsPanel() {
    const rid = state.currentRoomId
    const curRoom = !state.currentDMId && rid ? this.currentRoom() : undefined
    if (curRoom?.hasScene && state.roomViewMode[rid] !== 'chat') {
      this.setRoomViewMode(rid, 'chat')
      state.pinsOpen = true
      void this.loadPins(rid)
      return
    }
    state.pinsOpen = !state.pinsOpen
    if (state.pinsOpen && rid) {
      void this.loadPins(rid)
    }
  },
  closePinsPanel() { state.pinsOpen = false },

  async pinMessage(roomId: string, messageId: string) {
    const pin = await api.pinMessage(roomId, messageId)
    const list = (state.pins[roomId] ||= [])
    if (!list.some((p) => p.messageId === pin.messageId)) {
      list.unshift(pin)
    }
    return pin
  },

  async unpinMessage(roomId: string, messageId: string) {
    await api.unpinMessage(roomId, messageId)
    if (state.pins[roomId]) {
      state.pins[roomId] = state.pins[roomId].filter((p) => p.messageId !== messageId)
    }
  },

  async editMessage(channelId: string, isDM: boolean, messageId: string, body: string, expectedEditedAt?: string) {
    try {
      const updated = isDM
        ? await api.editDMMessage(channelId, messageId, body, expectedEditedAt)
        : await api.editRoomMessage(channelId, messageId, body, expectedEditedAt)
      applyMessageEditToState(channelId, updated)
      return updated
    } catch (e) {
      const err = e as ApiError
      const data = err?.data as { code?: string; message?: Message } | undefined
      if (err?.status === 409 && data?.code === 'edit_conflict' && data.message?.id) {
        applyMessageEditToState(channelId, data.message)
      }
      throw e
    }
  },

  async deleteMessage(channelId: string, isDM: boolean, messageId: string) {
    const deleted = isDM
      ? await api.deleteDMMessage(channelId, messageId)
      : await api.deleteRoomMessage(channelId, messageId)
    applyMessageDeleteToState(channelId, messageId, deleted.deletedAt ?? new Date().toISOString())
    return deleted
  },

  async openMessageLink(roomId: string, messageId: string): Promise<boolean> {
    state.linkError = ''
    try {
      const res = await api.roomMessagesAround(roomId, messageId)
      const targetId = res.targetId || messageId
      const targetMsg = (res.messages ?? []).find((m) => m.id === targetId)
      const targetServerId = res.room?.serverId || state.currentServerId
      state.highlightChannelId = roomId
      state.highlightMessageId = targetId
      state.viewingAround[roomId] = res.hasNewer
      state.hasOlder[roomId] = Boolean(res.hasOlder)
      setChannelMessages(roomId, res.messages ?? [], { isLiveTail: !res.hasNewer })
      if (targetServerId && targetServerId !== state.currentServerId && state.servers.some((s) => s.id === targetServerId)) {
        await this.selectServer(targetServerId, roomId)
      } else {
        if (targetServerId && !state.currentServerId) {
          await this.selectServer(targetServerId, roomId)
        } else {
          state.currentRoomId = roomId
          state.currentDMId = ''
          state.closedPlace = null
          state.ui.view = 'chat'
          state.ui.drawer = false
          void this.loadDndRoster(roomId)
          void this.loadPins(roomId)
          void this.loadRoomTasks(roomId)
        }
      }
      state.activePicture = null
      state.activeThread = null
      state.pinsOpen = false
      state.viewingAround[roomId] = res.hasNewer
      state.hasOlder[roomId] = Boolean(res.hasOlder)
      setChannelMessages(roomId, res.messages ?? [], { isLiveTail: !res.hasNewer })
      if (targetMsg?.deletedAt) {
        state.linkError = 'That message was deleted.'
      }
      if (typeof res.changeSeq === 'number') gateway?.setChangeSeq(roomId, res.changeSeq)
      gateway?.subscribe(roomId)
      state.highlightChannelId = roomId
      state.highlightMessageId = ''
      state.highlightMessageId = targetId
      return true
    } catch {
      // Identical neutral answer for non-member, deleted room, missing message, or bad id.
      state.linkError = 'Message not found.'
      return false
    }
  },

  async openDMMessageLink(dmId: string, messageId: string): Promise<boolean> {
    state.linkError = ''
    try {
      const res = await api.dmMessagesAround(dmId, messageId)
      const targetId = res.targetId || messageId
      state.highlightChannelId = dmId
      state.highlightMessageId = targetId
      if (!state.currentServerId && state.servers.length) {
        await this.selectServer(state.servers[0].id)
      }
      state.currentDMId = dmId
      state.closedPlace = null
      state.ui.view = 'chat'
      state.ui.drawer = false
      state.viewingAround[dmId] = res.hasNewer
      state.hasOlder[dmId] = Boolean(res.hasOlder)
      setChannelMessages(dmId, res.messages ?? [], { isLiveTail: !res.hasNewer })
      if (typeof res.changeSeq === 'number') gateway?.setChangeSeq(dmId, res.changeSeq)
      gateway?.subscribe(dmId)
      state.highlightChannelId = dmId
      state.highlightMessageId = ''
      state.highlightMessageId = targetId
      return true
    } catch {
      state.linkError = 'Message not found.'
      return false
    }
  },

  async jumpToMessage(channelId: string, isDM: boolean, messageId: string) {
    if (!channelId || !messageId) return
    const loaded = state.messages[channelId] ?? []
    const localMatch = loaded.find((m) => m.id === messageId)
    if (localMatch) {
      state.linkError = localMatch.deletedAt ? 'That message was deleted.' : ''
      state.highlightChannelId = channelId
      state.highlightMessageId = ''
      state.highlightMessageId = messageId
      return
    }
    try {
      const res = isDM
        ? await api.dmMessagesAround(channelId, messageId)
        : await api.roomMessagesAround(channelId, messageId)
      const targetId = res.targetId || messageId
      const targetMsg = (res.messages ?? []).find((m) => m.id === targetId)
      state.viewingAround[channelId] = res.hasNewer
      state.hasOlder[channelId] = Boolean(res.hasOlder)
      setChannelMessages(channelId, res.messages ?? [], { isLiveTail: !res.hasNewer })
      state.linkError = targetMsg?.deletedAt ? 'That message was deleted.' : ''
      if (typeof res.changeSeq === 'number') gateway?.setChangeSeq(channelId, res.changeSeq)
      state.highlightChannelId = channelId
      state.highlightMessageId = ''
      state.highlightMessageId = targetId
    } catch {
      state.linkError = 'Message not found.'
    }
  },

  async returnToLiveTail(channelId: string, isDM: boolean) {
    if (!channelId) return
    state.viewingAround[channelId] = false
    try {
      const fresh = isDM ? await api.dmMessages(channelId) : await api.messages(channelId)
      setChannelMessages(channelId, fresh, { isLiveTail: true })
      state.hasOlder[channelId] = fresh.length >= 50
    } catch { /* keep current list if offline */ }
  },

  trimLiveWindow(channelId: string, limit = LIVE_MESSAGE_LIMIT): number {
    return trimChannelTail(channelId, limit)
  },

  async loadOlderMessages(
    channelId: string,
    isDM: boolean,
    onBeforePrepend?: () => boolean | void,
  ): Promise<number> {
    if (!channelId || loadingOlderChannels.has(channelId)) return 0
    if (state.hasOlder[channelId] === false) return 0
    const list = state.messages[channelId]
    if (!list?.length) return 0
    const oldest = list.find((m) => !m.id.startsWith('local-'))
    if (!oldest) return 0
    loadingOlderChannels.add(channelId)
    try {
      const res = isDM
        ? await api.dmMessagesAround(channelId, oldest.id)
        : await api.roomMessagesAround(channelId, oldest.id)
      const curList = state.messages[channelId]
      if (!curList || !curList.some((m) => m.id === oldest.id)) return 0
      const returned = res.messages ?? []
      const anchorIdx = returned.findIndex((m) => m.id === oldest.id)
      const candidates = anchorIdx > 0 ? returned.slice(0, anchorIdx) : []
      const existingIds = new Set(curList.map((m) => m.id))
      const older = candidates.filter((m) => !m.threadRootId && !existingIds.has(m.id))
      if (older.length > 0 && onBeforePrepend && onBeforePrepend() === false) {
        return 0
      }
      state.hasOlder[channelId] = older.length > 0 && Boolean(res.hasOlder)
      if (older.length > 0) {
        curList.unshift(...older)
      }
      return older.length
    } catch {
      return 0
    } finally {
      loadingOlderChannels.delete(channelId)
    }
  },

  async openDMWithPersona(personaId: string) {
    const dm = await api.openDMWithPersona(personaId)
    if (!state.dms.some((d) => d.id === dm.id)) state.dms.unshift(dm)
    this.selectDM(dm.id)
  },

  async openDMWithUser(userId: string) {
    const dm = await api.openDMWithUser(state.currentServerId, userId)
    if (!state.dms.some((d) => d.id === dm.id)) state.dms.unshift(dm)
    this.selectDM(dm.id)
  },

  activeChannelId(): string { return state.currentDMId || state.currentRoomId },
  currentDM(): DMSummary | undefined { return state.dms.find((d) => d.id === state.currentDMId) },
  isChannelGone(ch: string): boolean {
    if (!ch) return false
    return closedChannels.has(ch) || state.closedPlace?.channelId === ch
  },
  addRoomUploadingCount(roomId: string, delta: number) {
    if (!roomId) return
    const next = Math.max(0, (state.uploadingCountByRoom[roomId] ?? 0) + delta)
    if (next > 0) state.uploadingCountByRoom[roomId] = next
    else delete state.uploadingCountByRoom[roomId]
  },
  noteClosedPlaceInFlight(channelId: string, notice: string) {
    if (!notice) return
    if (state.closedPlace && state.closedPlace.channelId === channelId) {
      if (!state.closedPlace.inFlightNotice) {
        state.closedPlace.inFlightNotice = notice
      } else if (!state.closedPlace.inFlightNotice.includes(notice)) {
        state.closedPlace.inFlightNotice = `${state.closedPlace.inFlightNotice} ${notice}`
      }
      return
    }
    state.sendError = notice
  },
  noteClosedPlaceDraft(channelId: string, text: string, isThread = false) {
    const clean = text.trim()
    if (!clean || !state.closedPlace || state.closedPlace.channelId !== channelId) return
    if (isThread) {
      state.closedPlace.threadUnsentDraft = state.closedPlace.threadUnsentDraft
        ? `${state.closedPlace.threadUnsentDraft}\n${clean}`
        : clean
    } else {
      state.closedPlace.unsentDraft = state.closedPlace.unsentDraft
        ? `${state.closedPlace.unsentDraft}\n${clean}`
        : clean
    }
  },

  async deletePersona(id: string) {
    await api.deletePersona(id)
    state.personas = state.personas.filter((p) => p.id !== id)
    try { state.registry = await api.registry(state.currentServerId) } catch { /* ignore */ }
  },

  syncDMs(dms: DMSummary[]) {
    for (const d of dms) closedChannels.delete(d.id)
    const prevOpenDM = state.currentDMId
    const wasListed = prevOpenDM && state.dms.some((d) => d.id === prevOpenDM)
    if (wasListed && !dms.some((d) => d.id === prevOpenDM)) {
      this.applyDMDeleted(prevOpenDM)
    }
    state.dms = dms
    if (!state.me) {
      state.dmHasUnreadDot = {}
      return
    }
    const initKey = dmReadInitKey(state.me.id)
    let initialized = false
    if (typeof localStorage !== 'undefined') {
      try { initialized = localStorage.getItem(initKey) === '1' } catch { initialized = false }
    }
    if (!initialized) {
      for (const d of dms) {
        if (d.lastMessageId) writeStoredDMReadId(d.id, d.lastMessageId)
        if (d.lastMessageNum) writeStoredDMReadNum(d.id, d.lastMessageNum)
      }
      if (typeof localStorage !== 'undefined') {
        try { localStorage.setItem(initKey, '1') } catch { /* private mode */ }
      }
      state.dmHasUnreadDot = {}
      return
    }
    const nextDots: Record<string, boolean> = {}
    for (const d of dms) {
      if (isDMVisibleToUser(d.id)) {
        delete state.dmUnread[d.id]
        continue
      }
      if (d.lastMessageId && d.lastMessageByOther) {
        const savedId = readStoredDMReadId(d.id)
        const savedNum = readStoredDMReadNum(d.id)
        const serverNum = typeof d.lastMessageNum === 'number' && d.lastMessageNum > 0 ? d.lastMessageNum : 0
        if (serverNum > 0 && savedNum > 0) {
          if (serverNum > savedNum) nextDots[d.id] = true
        } else if (savedId === d.lastMessageId) {
          if (serverNum > 0) writeStoredDMReadNum(d.id, serverNum)
        } else {
          // Fallback when lastMessageNum is absent: if the older message sits at or before
          // the saved read message in loaded history, it was already read.
          const list = state.messages[d.id]
          const savedIdx = savedId && list?.length ? list.findIndex((m) => m.id === savedId) : -1
          const lastIdx = list?.length ? list.findIndex((m) => m.id === d.lastMessageId) : -1
          if (!(savedIdx >= 0 && lastIdx >= 0 && lastIdx <= savedIdx)) {
            nextDots[d.id] = true
          }
        }
      }
    }
    state.dmHasUnreadDot = nextDots
  },

  markDMRead(dmId: string, messageId?: string, messageNum?: number) {
    if (!dmId) return
    const latest = latestKnownDMMessage(dmId)
    const idToStore = messageId && !messageId.startsWith('local-') ? messageId : latest.id
    let numToStore = typeof messageNum === 'number' && messageNum > 0 ? messageNum : 0
    if (numToStore === 0 && idToStore) {
      if (idToStore === latest.id && latest.num > 0) {
        numToStore = latest.num
      } else {
        const match = state.messages[dmId]?.find((m) => m.id === idToStore)
        if (match && typeof match.num === 'number' && match.num > 0) numToStore = match.num
        else {
          const summary = state.dms.find((d) => d.id === dmId)
          if (summary && summary.lastMessageId === idToStore && summary.lastMessageNum && summary.lastMessageNum > 0) {
            numToStore = summary.lastMessageNum
          }
        }
      }
    }
    if (idToStore) writeStoredDMReadId(dmId, idToStore)
    if (numToStore > 0) writeStoredDMReadNum(dmId, numToStore)
    if (state.dmUnread[dmId]) delete state.dmUnread[dmId]
    if (state.dmHasUnreadDot[dmId]) delete state.dmHasUnreadDot[dmId]
  },

  applyDMAdded(dm: DMSummary, hasUnread: boolean) {
    if (!state.me || !dm?.id) return
    closedChannels.delete(dm.id)
    const idx = state.dms.findIndex((d) => d.id === dm.id)
    if (idx === -1) {
      state.dms.unshift(dm)
    } else {
      state.dms.splice(idx, 1, dm)
      if (hasUnread && idx > 0) {
        state.dms.splice(idx, 1)
        state.dms.unshift(dm)
      }
    }
    if (isDMVisibleToUser(dm.id)) {
      delete state.dmUnread[dm.id]
      delete state.dmHasUnreadDot[dm.id]
      return
    }
    if (hasUnread) {
      state.dmUnread[dm.id] = Math.min(100, (state.dmUnread[dm.id] ?? 0) + 1)
    }
  },

  applyDMDeleted(id: string) {
    if (!id) return
    closedChannels.add(id)
    const wasCurrent = state.currentDMId === id
    const prevDM = state.dms.find((d) => d.id === id)
    const capturedDraft = (state.drafts[id] ?? '').trimEnd()
    const capturedThreadDraft = state.activeThread?.roomId === id
      ? (state.threadDrafts[state.activeThread.rootId] ?? '').trimEnd()
      : ''
    gateway?.unsubscribe(id)
    state.dms = state.dms.filter((d) => d.id !== id)
    delete state.dmUnread[id]
    delete state.dmHasUnreadDot[id]
    delete state.messages[id]
    delete state.drafts[id]
    delete state.pendingAttachments[id]
    delete state.expiredPictureNotice[id]
    delete state.spokenDrafts[id]
    this.persistChannelDraft(id)
    if (state.replyTarget?.channel === id) state.replyTarget = null
    if (state.activeThread?.roomId === id) {
      const rootId = state.activeThread.rootId
      state.activeThread = null
      delete state.threadRoots[rootId]
      delete state.threadMessages[rootId]
      delete state.threadDrafts[rootId]
      delete state.spokenDrafts[`thread:${rootId}`]
      this.persistThreadDraft(rootId)
    }
    if (state.activePicture?.roomId === id) {
      state.activePicture = null
    }
    const inFlightNotices = runChannelGoneCleanups(id, 'dm-deleted')
    if (wasCurrent) {
      state.currentDMId = ''
      state.currentRoomId = ''
      state.ui.membersPanelOpen = false
      state.ui.channelMenuOpen = false
      state.pinsOpen = false
      state.roomNotifOpen = false
      state.pendingComposerFocus = false
      state.closedPlace = {
        kind: 'dm-deleted',
        channelId: id,
        label: prevDM ? `${prevDM.otherKind === 'persona' ? '◆ ' : '@'}${prevDM.otherName}` : '',
        message: 'This conversation was deleted.',
        unsentDraft: capturedDraft,
        threadUnsentDraft: capturedThreadDraft || undefined,
        inFlightNotice: inFlightNotices.length ? inFlightNotices.join(' ') : undefined,
      }
      syncSceneFocus()
    }
  },

  async deleteDM(id: string) {
    await api.deleteDM(id)
    this.applyDMDeleted(id)
  },

  // REM-3 — mention alerts + mood. Quiet notices sit on the alert list
  // without incrementing the bell unread badge.
  unreadCount(): number {
    const inList = state.notifications.filter((n) => isRingingNotification(n)).length
    if (state.notificationsServerUnread !== null) {
      return Math.max(inList, state.notificationsServerUnread)
    }
    return inList
  },
  unreadCountLabel(): string {
    const c = this.unreadCount()
    if (!c) return ''
    if (c > 50 || (state.notificationsCapped && c >= 50)) return '50+'
    return String(c)
  },
  isRoomCallsCapped(roomId: string): boolean {
    if (!roomId || !state.notificationsCapped) return false
    const hasUnread = state.notifications.some((n) => !n.readAt && !n.quiet && n.kind === 'mention' && n.roomId === roomId)
    return hasUnread && Boolean(state.notificationsCappedRooms[roomId])
  },
  roomNotifMode(roomId: string): 'called' | 'silent' {
    return state.roomNotifPrefs[roomId]?.mode === 'silent' ? 'silent' : 'called'
  },
  roomNotifSummary(roomId: string): string {
    const cached = state.roomNotifPrefs[roomId]
    if (cached?.summary) return cached.summary
    const room = state.rooms.find((r) => r.id === roomId)
    const rk = room?.roomKind === 'working' ? 'working' : 'people'
    return formatRoomNotifSummary(rk, 'called')
  },
  toggleRoomNotifOpen() {
    state.roomNotifOpen = !state.roomNotifOpen
    if (state.roomNotifOpen && state.currentRoomId && !state.currentDMId) {
      void this.loadRoomNotifPref(state.currentRoomId)
    }
  },
  closeRoomNotifOpen() { state.roomNotifOpen = false },
  async loadRoomNotifPref(roomId: string) {
    if (!roomId || !state.me) return
    try {
      const pref = await api.roomNotificationPref(roomId)
      if (!state.me) return
      state.roomNotifPrefs[roomId] = pref
    } catch {
      // Non-fatal: keep default summary.
    }
  },
  async setRoomNotifPref(roomId: string, mode: 'called' | 'silent') {
    if (!roomId || !state.me) return
    const pref = await api.setRoomNotificationPref(roomId, mode)
    state.roomNotifPrefs[roomId] = pref
    scheduleRefreshMeOpen(0)
  },
  openAlerts() {
    state.ui.view = 'alerts'
    state.ui.drawer = false
    state.activePicture = null
    state.activeThread = null
    syncSceneFocus()
    void refreshNotificationsQuiet()
  },
  openWaits() {
    state.ui.view = 'waits'
    state.ui.drawer = false
    state.activePicture = null
    state.activeThread = null
    state.openFocusCardId = ''
    state.openFocusNotice = ''
    syncSceneFocus()
    void this.loadMeOpen()
  },
  openCardById(cardId: string) {
    if (!cardId) return
    state.ui.view = 'waits'
    state.ui.drawer = false
    state.activePicture = null
    state.activeThread = null
    state.openFocusCardId = cardId
    state.openFocusNotice = ''
    syncSceneFocus()
    void this.loadMeOpen()
  },
  serverWaitingCount(serverId: string): number {
    if (!serverId) return 0
    return state.openWaitingByServer[serverId] ?? 0
  },
  serverHasNew(serverId: string): boolean {
    if (!serverId || serverId === state.currentServerId) return false
    if (this.serverWaitingCount(serverId) > 0) return true
    if (state.notifications.some((n) => isRingingNotification(n) && n.serverId === serverId)) return true
    for (const [roomId, count] of Object.entries(state.roomUnread)) {
      if (count > 0 && state.roomServerById[roomId] === serverId) return true
    }
    return false
  },
  async loadMeOpen(scope?: 'server' | 'all') {
    if (!state.me) return
    const targetScope = scope ?? state.openScope
    const serverParam = targetScope === 'server' ? (state.currentServerId || undefined) : undefined
    const needAllBoard = Boolean(serverParam && state.servers.length > 1)
    const seq = ++openFetchSeq
    state.openLoading = true
    try {
      const [board, allBoard] = await Promise.all([
        api.meOpen(serverParam),
        needAllBoard ? api.meOpen(undefined).catch(() => null) : Promise.resolve(null),
      ])
      if (!state.me) return
      if (seq !== openFetchSeq) return
      if (state.openScope !== targetScope) return
      if (targetScope === 'server' && (serverParam ?? '') !== (state.currentServerId || '')) return
      state.openBoard = board
      const countsByServer: Record<string, number> = {}
      const sourceBoard = needAllBoard ? (allBoard ?? board) : board
      for (const item of sourceBoard.waitsForYou ?? []) {
        if (item.countsOnBadge === false || !item.serverId) continue
        countsByServer[item.serverId] = (countsByServer[item.serverId] ?? 0) + 1
      }
      state.openWaitingByServer = countsByServer
      if (needAllBoard) {
        state.openAllWaitingCount = allBoard ? allBoard.waitingCount : Math.max(state.openAllWaitingCount, board.waitingCount)
      } else {
        state.openAllWaitingCount = board.waitingCount
      }
    } catch {
      // Non-fatal: keep previous list until next refresh.
    } finally {
      if (seq === openFetchSeq) state.openLoading = false
    }
  },
  setOpenScope(scope: 'server' | 'all') {
    state.openScope = scope
    state.openFocusNotice = ''
    void this.loadMeOpen(scope)
  },
  async answerCard(cardId: string, rev: number, choice: string | null, note = '', seenAnswerAt = ''): Promise<CardView> {
    let updated: CardView
    try {
      updated = seenAnswerAt
        ? await api.answerCard(cardId, rev, choice, note, seenAnswerAt)
        : await api.answerCard(cardId, rev, choice, note)
    } catch (e) {
      const data = (e as ApiError)?.data as { card?: CardView } | undefined
      if (data?.card?.roomId) {
        upsertCard(data.card.roomId, data.card)
        scheduleRefreshMeOpen(0)
      }
      throw e
    }
    if (updated.roomId) upsertCard(updated.roomId, updated)
    const now = new Date().toISOString()
    let clearedRinging = 0
    for (const n of state.notifications) {
      if (n.kind === 'decision_card' && n.cardId === cardId && !n.readAt) {
        if (isRingingNotification(n)) clearedRinging++
        n.readAt = now
      }
    }
    if (clearedRinging > 0 && state.notificationsServerUnread !== null) {
      state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - clearedRinging)
      if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
    }
    if (this.unreadCount() === 0) {
      state.notificationsCapped = false
      state.notificationsCappedRooms = {}
    }
    void refreshNotificationsQuiet()
    scheduleRefreshMeOpen(0)
    return updated
  },
  async undoCardAnswer(cardId: string, rev: number, seenAnswerAt?: string): Promise<CardView> {
    let updated: CardView
    try {
      updated = await api.undoCardAnswer(cardId, rev, seenAnswerAt)
    } catch (e) {
      const data = (e as ApiError)?.data as { card?: CardView } | undefined
      if (data?.card?.roomId) {
        upsertCard(data.card.roomId, data.card)
        scheduleRefreshMeOpen(0)
      }
      throw e
    }
    if (updated.roomId) upsertCard(updated.roomId, updated)
    for (const n of state.notifications) {
      if (n.kind === 'decision_card' && n.cardId === cardId) n.readAt = undefined
    }
    void refreshNotificationsQuiet()
    scheduleRefreshMeOpen(0)
    return updated
  },
  async openOpenItem(item: OpenItem) {
    if (!item.roomId) return
    const wasInCurrent = state.rooms.some((r) => r.id === item.roomId)
    if (!wasInCurrent && item.serverId && state.servers.some((s) => s.id === item.serverId)) {
      await this.selectServer(item.serverId, item.roomId)
    } else {
      this.selectRoom(item.roomId)
    }
    if (item.sourceMessageId) {
      await this.jumpToMessage(item.roomId, false, item.sourceMessageId)
    } else if (item.card?.id) {
      state.openFocusCardId = item.card.id
    }
  },
  async openNotification(n: Notification) {
    if (!n.readAt) {
      const inState = state.notifications.some((x) => x.id === n.id && !x.readAt)
      if (inState) {
        await this.markNotificationsRead([n.id])
      } else {
        const wasRinging = isRingingNotification(n)
        n.readAt = new Date().toISOString()
        if (wasRinging && state.notificationsServerUnread !== null) {
          state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - 1)
          if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
        }
        if (this.unreadCount() === 0) {
          state.notificationsCapped = false
          state.notificationsCappedRooms = {}
        }
        try { await api.readNotifications([n.id]) } catch { /* ignore */ }
      }
    }
    if (n.kind === 'decision_card') {
      state.ui.view = 'waits'
      state.ui.drawer = false
      state.activePicture = null
      state.activeThread = null
      const otherServer = Boolean(n.serverId && n.serverId !== state.currentServerId)
      if (otherServer) {
        state.openScope = 'all'
        state.openBoard = null
      }
      const targetScope: 'server' | 'all' = otherServer ? 'all' : state.openScope
      state.openLoading = true
      state.openFocusNotice = n.cardId ? '' : 'That question is no longer waiting for you.'
      state.openFocusCardId = n.cardId || ''
      await this.loadMeOpen(targetScope)
      return
    }
    if (!n.roomId) return

    const ensureRoomOnServer = async (hintServerId?: string): Promise<boolean> => {
      if (state.rooms.some((r) => r.id === n.roomId)) return true
      if (hintServerId && hintServerId !== state.currentServerId && state.servers.some((s) => s.id === hintServerId)) {
        await this.selectServer(hintServerId, n.roomId)
        return state.rooms.some((r) => r.id === n.roomId)
      }
      for (const sv of state.servers) {
        if (sv.id === state.currentServerId) continue
        try {
          const rooms = await api.rooms(sv.id)
          if (rooms.some((r) => r.id === n.roomId)) {
            await this.selectServer(sv.id, n.roomId)
            return state.rooms.some((r) => r.id === n.roomId)
          }
        } catch { /* ignore inaccessible server */ }
      }
      return false
    }

    // Notice without a message (for example room_resting): switch server if needed and open the room.
    if (!n.messageId) {
      const wasInCurrent = state.rooms.some((r) => r.id === n.roomId)
      const ok = await ensureRoomOnServer(n.serverId)
      if (ok) {
        if (wasInCurrent) {
          this.selectRoom(n.roomId)
        } else {
          state.currentRoomId = n.roomId
          state.currentDMId = ''
          state.activePicture = null
          state.activeThread = null
          state.pinsOpen = false
          state.viewingAround[n.roomId] = false
          state.highlightMessageId = ''
          state.highlightChannelId = ''
          state.highlightThreadMessageId = ''
          state.threadNotice = ''
          state.linkError = ''
          state.ui.view = 'chat'
          state.ui.drawer = false
          gateway?.subscribe(n.roomId)
        }
      }
      return
    }

    // Thread reply alert: switch server/room, open the thread, and scroll to + flash that answer.
    if (n.threadRootId) {
      let targetServerId = n.serverId
      if (!targetServerId && !state.rooms.some((r) => r.id === n.roomId)) {
        try {
          const probe = await api.roomMessagesAround(n.roomId, n.threadRootId)
          targetServerId = probe.room?.serverId
        } catch { /* fallback to server scan below */ }
      }
      const ok = await ensureRoomOnServer(targetServerId)
      if (!ok) {
        state.linkError = 'That message was deleted or could not be found.'
        return
      }
      // Open the room (and try jumping the main timeline to the thread root in the background).
      state.currentRoomId = n.roomId
      state.currentDMId = ''
      state.activePicture = null
      state.pinsOpen = false
      state.linkError = ''
      state.threadNotice = ''
      state.ui.view = 'chat'
      state.ui.drawer = false
      gateway?.subscribe(n.roomId)
      void this.loadDndRoster(n.roomId)
      void this.loadPins(n.roomId)
      void this.loadRoomTasks(n.roomId)

      state.highlightThreadMessageId = n.messageId
      await this.openThreadById(n.roomId, n.threadRootId)
      const rootId = state.activeThread?.rootId || n.threadRootId
      const replies = state.threadMessages[rootId] ?? []
      const targetReply = replies.find((m) => m.id === n.messageId)
      const rootMsg = state.threadRoots[rootId]
      const targetIsRoot = n.messageId === rootId
      if (targetIsRoot) {
        if (!rootMsg || rootMsg.deletedAt) {
          state.threadNotice = 'That message was deleted.'
          state.highlightThreadMessageId = ''
        }
      } else if (targetReply) {
        if (targetReply.deletedAt) {
          state.threadNotice = 'That message was deleted.'
          state.highlightThreadMessageId = ''
        }
      } else {
        // Not in the loaded newest replies: probe messages/around so an older
        // existing reply (>100 answers back) is not mislabeled as deleted.
        state.highlightThreadMessageId = ''
        let olderExisting = false
        try {
          const probe = await api.roomMessagesAround(n.roomId, n.messageId)
          const foundId = probe.targetId || n.messageId
          const found = (probe.messages ?? []).find((m) => m.id === foundId)
          if (found && !found.deletedAt) olderExisting = true
        } catch { /* fall through to deleted notice */ }
        state.threadNotice = olderExisting
          ? 'That answer is further back than this thread shows.'
          : 'That message was deleted.'
      }
      return
    }

    // Channel message alert: fetch window centered on n.messageId (resolves cross-server,
    // older-than-loaded, and deleted state cleanly) and let the jump win over scroll-to-newest.
    state.linkError = ''
    try {
      const res = await api.roomMessagesAround(n.roomId, n.messageId)
      const targetId = res.targetId || n.messageId
      const targetMsg = (res.messages ?? []).find((m) => m.id === targetId)
      const targetServerId = res.room?.serverId || n.serverId || state.currentServerId

      state.highlightChannelId = n.roomId
      state.highlightMessageId = targetId
      state.viewingAround[n.roomId] = res.hasNewer
      state.hasOlder[n.roomId] = Boolean(res.hasOlder)
      setChannelMessages(n.roomId, res.messages ?? [], { isLiveTail: !res.hasNewer })

      let switchedServer = false
      if (targetServerId && targetServerId !== state.currentServerId && state.servers.some((s) => s.id === targetServerId)) {
        switchedServer = true
        await this.selectServer(targetServerId, n.roomId)
      } else if (targetServerId && !state.currentServerId) {
        switchedServer = true
        await this.selectServer(targetServerId, n.roomId)
      } else {
        state.currentRoomId = n.roomId
        state.currentDMId = ''
        state.ui.view = 'chat'
        state.ui.drawer = false
        void this.loadDndRoster(n.roomId)
        void this.loadPins(n.roomId)
        void this.loadRoomTasks(n.roomId)
      }

      state.activePicture = null
      state.activeThread = null
      state.pinsOpen = false
      state.viewingAround[n.roomId] = res.hasNewer
      state.linkError = targetMsg?.deletedAt ? 'That message was deleted.' : ''
      if (typeof res.changeSeq === 'number') gateway?.setChangeSeq(n.roomId, res.changeSeq)
      gateway?.subscribe(n.roomId)
      if (switchedServer && targetMsg && !state.highlightMessageId) {
        state.highlightChannelId = n.roomId
        state.highlightMessageId = targetId
      }
    } catch {
      const ok = await ensureRoomOnServer(n.serverId)
      if (ok) {
        this.selectRoom(n.roomId)
      } else {
        state.ui.view = 'chat'
      }
      state.linkError = 'That message was deleted or could not be found.'
    }
  },
  async markAllAlertsRead() {
    const now = new Date().toISOString()
    for (const n of state.notifications) if (!n.readAt) n.readAt = now
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
    state.notificationsServerUnread = 0
    try { await api.readNotifications() } catch { /* ignore */ }
  },
  async markNotificationsRead(ids: string[]) {
    if (!ids.length) return
    const idSet = new Set(ids)
    const toMark: string[] = []
    let clearedRinging = 0
    const now = new Date().toISOString()
    for (const n of state.notifications) {
      if (!n.readAt && idSet.has(n.id)) {
        if (isRingingNotification(n)) clearedRinging++
        n.readAt = now
        toMark.push(n.id)
      }
    }
    if (!toMark.length) return
    if (clearedRinging > 0 && state.notificationsServerUnread !== null) {
      state.notificationsServerUnread = Math.max(0, state.notificationsServerUnread - clearedRinging)
      if (state.notificationsServerUnread <= 50) state.notificationsCapped = false
    }
    if (this.unreadCount() === 0) {
      state.notificationsCapped = false
      state.notificationsCappedRooms = {}
    }
    try { await api.readNotifications(toMark) } catch { /* ignore */ }
  },
  setMood(mood: string) {
    if (!state.me) return
    state.me.mood = mood
    gateway?.sendMood(mood)
  },
  sendTyping(stop = false, channel?: string) {
    const ch = channel ?? (state.currentDMId || state.currentRoomId)
    if (!ch || !state.me) return
    gateway?.sendTyping(ch, stop)
  },

  toggleDrawer() { state.ui.drawer = !state.ui.drawer; if (state.ui.drawer) state.ui.rosterOpen = false },
  toggleRoster() { state.ui.rosterOpen = !state.ui.rosterOpen; if (state.ui.rosterOpen) state.ui.drawer = false },
  toggleWorkPanel() { state.ui.workPanelOpen = !state.ui.workPanelOpen },
  closeDrawers() { state.ui.drawer = false; state.ui.rosterOpen = false },
  openSettings() { state.ui.view = 'settings'; state.ui.drawer = false; state.activePicture = null; state.activeThread = null; syncSceneFocus() },
  openBridge() {
    if (!state.bridgeEnabled) return
    state.ui.view = 'bridge'
    state.ui.drawer = false
    state.activePicture = null
    state.activeThread = null
    syncSceneFocus()
  },
  openShip() {
    if (!state.shipEnabled || !state.currentServerId) return
    state.shipState = null
    state.shipKickedReason = ''
    state.shipRejoinSeq = 0
    state.shipErrorSeq = 0
    state.shipErrorMessage = ''
    state.shipOpen = true
    state.ui.drawer = false
    state.ui.rosterOpen = false
    syncSceneFocus()
  },
  closeShip(win?: string) {
    if (win && state.currentServerId) {
      gateway?.sendShipLeave(state.currentServerId, win)
    }
    state.shipOpen = false
    state.shipState = null
    state.shipKickedReason = ''
    state.shipRejoinSeq = 0
    state.shipErrorSeq = 0
    state.shipErrorMessage = ''
    syncSceneFocus()
  },
  sendShipJoin(win: string) {
    if (!state.currentServerId || !state.me) return
    gateway?.sendShipJoin(state.currentServerId, win)
  },
  sendShipMe(win: string, at: string, e: [number, number, number] | null, y: number, p: number, front: boolean) {
    if (!state.currentServerId || !state.me) return
    gateway?.sendShipMe(state.currentServerId, win, at, e, y, p, front)
  },
  sendShipTable(what: string | null) {
    if (!state.currentServerId || !state.me) return
    gateway?.sendShipTable(state.currentServerId, what)
  },
  sendShipLeave(win: string) {
    if (!state.currentServerId) return
    gateway?.sendShipLeave(state.currentServerId, win)
  },
  openShared() {
    if (!state.sharedPageEnabled) return
    state.ui.view = 'shared'
    state.ui.drawer = false
    state.activePicture = null
    state.activeThread = null
    syncSceneFocus()
    void this.loadSharedPage()
  },
  async loadSharedPage(serverId?: string) {
    const id = serverId || state.currentServerId
    if (!id) {
      state.sharedPage = null
      state.sharedPageEnabled = false
      return
    }
    const seq = ++sharedFetchSeq
    state.sharedLoading = true
    state.sharedError = ''
    try {
      const page = await api.sharedPage(id)
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedPageEnabled = !!page.enabled
        state.sharedPage = page
        if (!page.enabled && state.ui.view === 'shared') state.ui.view = 'chat'
      }
    } catch (e) {
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedError = e instanceof Error ? e.message : String(e)
      }
    } finally {
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedLoading = false
      }
    }
  },
  async voteSharedTrial(choice: 'keep') {
    const id = state.currentServerId
    if (!id) return
    const seq = ++sharedFetchSeq
    state.sharedError = ''
    try {
      const page = await api.voteSharedTrial(id, choice)
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedPageEnabled = !!page.enabled
        state.sharedPage = page
      }
    } catch (e) {
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedError = e instanceof Error ? e.message : String(e)
      }
    }
  },
  async stopSharedPage() {
    const id = state.currentServerId
    if (!id) return
    const seq = ++sharedFetchSeq
    state.sharedError = ''
    try {
      const page = await api.stopSharedPage(id)
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedPageEnabled = !!page.enabled
        state.sharedPage = page
      }
    } catch (e) {
      if (state.currentServerId === id && seq === sharedFetchSeq) {
        state.sharedError = e instanceof Error ? e.message : String(e)
      }
    }
  },
  openChat() {
    state.ui.view = 'chat'
    state.openFocusCardId = ''
    state.openFocusNotice = ''
  },

  async refreshActivePictureNotes() {
    const pic = state.activePicture
    if (!pic || !pic.roomId || !pic.attachment?.id) return
    const attId = pic.attachment.id
    try {
      const res = await api.listPictureNotes(pic.roomId, attId)
      const sorted = [...(res.notes ?? [])].sort((a, b) => (a.spotNum ?? 0) - (b.spotNum ?? 0))
      state.pictureNotes[attId] = sorted
      if (res.picture && state.activePicture?.attachment.id === attId) {
        if (res.picture.removedAt) {
          state.activePicture.attachment.removedAt = res.picture.removedAt
          state.activePicture.attachment.url = undefined
          state.activePicture.attachment.name = undefined
          state.activePicture.sender = ''
        } else {
          if (res.picture.name) state.activePicture.attachment.name = res.picture.name
          if (res.picture.url) state.activePicture.attachment.url = res.picture.url
          if (res.picture.sender) state.activePicture.sender = res.picture.sender
        }
      }
    } catch {
      if (!state.pictureNotes[attId]) state.pictureNotes[attId] = []
    }
  },
  async openPicture(roomId: string, messageId: string, sender: string, attachment: Attachment, selectNoteId?: string) {
    if (!roomId || !attachment?.id) return
    state.activeThread = null
    state.activePicture = { roomId, messageId, sender, attachment: { ...attachment }, selectNoteId }
    await this.refreshActivePictureNotes()
  },
  openPictureByAttachmentId(roomId: string, attachmentId: string, selectNoteId?: string, removed?: boolean) {
    if (!roomId || !attachmentId) return
    const msgs = state.messages[roomId] ?? []
    for (const m of msgs) {
      const att = m.attachments?.find((a) => a.id === attachmentId)
      if (att) {
        void this.openPicture(roomId, m.id, m.sender, att, selectNoteId)
        return
      }
    }
    const stub: Attachment = removed
      ? { id: attachmentId, kind: 'image', removedAt: new Date().toISOString() }
      : { id: attachmentId, kind: 'image', url: `/api/files/${attachmentId}` }
    void this.openPicture(roomId, '', '', stub, selectNoteId)
  },
  closePicture() {
    state.activePicture = null
  },
  async openThread(roomId: string, rootMsg: Message) {
    if (!roomId || !rootMsg?.id) return
    state.activePicture = null
    if (state.unsentThreadNotice[roomId]?.rootId === rootMsg.id) {
      delete state.unsentThreadNotice[roomId]
    }
    state.threadRoots[rootMsg.id] = rootMsg
    state.activeThread = { roomId, rootId: rootMsg.id }
    await this.refreshActiveThread()
  },
  async openThreadById(roomId: string, rootId: string) {
    if (!roomId || !rootId) return
    const existing = state.messages[roomId]?.find((m) => m.id === rootId)
    if (existing) state.threadRoots[rootId] = existing
    state.activePicture = null
    if (state.unsentThreadNotice[roomId]?.rootId === rootId) {
      delete state.unsentThreadNotice[roomId]
    }
    state.activeThread = { roomId, rootId }
    await this.refreshActiveThread()
  },
  async refreshActiveThread() {
    const t = state.activeThread
    if (!t || !t.roomId || !t.rootId) return
    state.threadLoading = true
    try {
      const res = await api.getThread(t.roomId, t.rootId)
      applyThreadResponse(t.roomId, t.rootId, res)
    } catch {
      if (!state.threadMessages[t.rootId]) state.threadMessages[t.rootId] = []
    } finally {
      state.threadLoading = false
    }
  },
  closeThread() {
    state.activeThread = null
    state.highlightThreadMessageId = ''
    state.threadNotice = ''
  },
  setVoiceAutoSend(enabled: boolean) {
    state.voiceAutoSend = Boolean(enabled)
    if (state.me) saveVoiceAutoSend(state.me.id, state.voiceAutoSend)
  },
  setSoundsOff(off: boolean) {
    state.soundsOff = Boolean(off)
    setSoundsOffState(state.soundsOff)
    if (state.me) saveSoundsOff(state.me.id, state.soundsOff)
  },

  appendCardTalkDraft(cardKey: string, spokenText: string) {
    const clean = spokenText.trim()
    if (!cardKey || !clean) return
    const prev = state.cardTalkDrafts[cardKey] ?? ''
    state.cardTalkDrafts[cardKey] = prev.trim() ? `${prev.trimEnd()} ${clean}` : clean
    state.cardTalkSpoken[cardKey] = true
    this.persistCardTalkDraft(cardKey)
    state.composerSyncSeq += 1
  },

  clearCardTalkDraft(cardKey: string) {
    if (!cardKey) return
    delete state.cardTalkDrafts[cardKey]
    delete state.cardTalkSpoken[cardKey]
    delete state.cardTalkMeta[cardKey]
    if (state.me) clearCardTalkDraftStorage(state.me.id, cardKey)
  },

  appendSpokenDraft(channelId: string, spokenText: string, threadRootId?: string) {
    const clean = spokenText.trim()
    if (!channelId || !clean) return
    if (threadRootId) {
      const prev = state.threadDrafts[threadRootId] ?? ''
      state.threadDrafts[threadRootId] = prev.trim() ? `${prev.trimEnd()} ${clean}` : clean
      const key = `thread:${threadRootId}`
      state.spokenDrafts[key] = { rawText: clean, spoken: true }
      this.persistThreadDraft(threadRootId)
      state.composerSyncSeq += 1
      return
    }
    const prev = state.drafts[channelId] ?? ''
    state.drafts[channelId] = prev.trim() ? `${prev.trimEnd()} ${clean}` : clean
    state.spokenDrafts[channelId] = { rawText: clean, spoken: true }
    this.persistChannelDraft(channelId)
    state.composerSyncSeq += 1
  },

  discardSpokenDraft(channelId: string, threadRootId?: string) {
    const key = threadRootId ? `thread:${threadRootId}` : channelId
    if (state.spokenDrafts[key]) {
      delete state.spokenDrafts[key]
      if (state.me) recordVoiceOutcome(state.me.id, 'discarded')
    }
  },

  sendThreadReply(roomId: string, rootId: string, body: string, opts?: { spoken?: boolean }) {
    const text = body.trim()
    if (!roomId || !rootId || !text || !state.me) return
    if (this.isChannelGone(roomId)) {
      this.noteClosedPlaceInFlight(roomId, "Your thread reply was not sent because you're no longer in this channel.")
      return
    }
    if (!state.connected) {
      state.sendError = OFFLINE_SEND_NOTICE
      return
    }
    const spKey = `thread:${rootId}`
    const spMeta = state.spokenDrafts[spKey]
    const isSpoken = Boolean(opts?.spoken || spMeta?.spoken)
    if (spMeta) {
      delete state.spokenDrafts[spKey]
      recordVoiceOutcome(state.me.id, text === spMeta.rawText ? 'sent' : 'edited')
    }
    const now = new Date().toISOString()
    const localId = `local-${Date.now()}-${++localMsgSeq}`
    const existingList = state.threadMessages[rootId] ?? []
    const knownIds = new Set(existingList.filter((m) => !m.id.startsWith('local-')).map((m) => m.id))
    const wm = getChannelWatermark(roomId, rootId)
    const localMsg: Message = {
      id: localId,
      roomId,
      threadRootId: rootId,
      senderId: state.me.id,
      sender: state.me.displayName,
      senderKind: 'human',
      body: text,
      ts: now,
      spoken: isSpoken || undefined,
    }
    ;(state.threadMessages[rootId] ||= []).push(localMsg)
    registerPendingSend({
      localId,
      channel: roomId,
      threadRootId: rootId,
      body: text,
      attachments: [],
      replyTarget: null,
      knownIds,
      minServerNum: wm.maxNum,
      minServerTsMs: wm.maxTsMs,
      sentAt: Date.now(),
      notSent: false,
    })
    gateway?.send(roomId, text, undefined, undefined, { threadRootId: rootId, echo: true, spoken: isSpoken || undefined })
  },
  putBackUnsent(localId: string, opts?: { singleLine?: boolean }) {
    const rec = pendingSends.get(localId)
    if (!rec) return
    clearPendingSend(localId)
    putBackSends.set(localId, rec)

    if (rec.threadRootId) {
      const rootId = rec.threadRootId
      const tlist = state.threadMessages[rootId]
      if (tlist) {
        const idx = tlist.findIndex((m) => m.id === localId)
        if (idx !== -1) tlist.splice(idx, 1)
      }
      state.threadDrafts[rootId] = appendBehindDraft(state.threadDrafts[rootId] ?? '', rec.body)
      this.persistThreadDraft(rootId)
      return
    }

    const list = state.messages[rec.channel]
    if (list) {
      const idx = list.findIndex((m) => m.id === localId)
      if (idx !== -1) list.splice(idx, 1)
    }
    if (rec.body) {
      state.drafts[rec.channel] = appendBehindDraft(
        state.drafts[rec.channel] ?? '',
        rec.body,
        opts?.singleLine ? ' ' : '\n',
      )
    }
    if (rec.attachments.length > 0) {
      const curAtts = (state.pendingAttachments[rec.channel] ||= [])
      const existingAttIds = new Set(curAtts.map((a) => a.id))
      for (const att of rec.attachments) {
        if (!existingAttIds.has(att.id)) curAtts.push(att)
      }
    }
    if (rec.replyTarget && (!state.replyTarget || state.replyTarget.channel !== rec.channel)) {
      state.replyTarget = { ...rec.replyTarget }
    }
    this.persistChannelDraft(rec.channel)
    state.pendingComposerFocus = true
    state.composerSyncSeq++
  },
  dismissUnsent(localId: string) {
    const rec = pendingSends.get(localId)
    if (!rec) return
    clearPendingSend(localId)
    putBackSends.set(localId, rec)
    const list = rec.threadRootId ? state.threadMessages[rec.threadRootId] : state.messages[rec.channel]
    if (list) {
      const idx = list.findIndex((m) => m.id === localId)
      if (idx !== -1) list.splice(idx, 1)
    }
  },
  handleIncomingMessageForTest(ch: string, msg: Message) {
    reconcileIncomingMessage(ch, msg)
  },
  handleHistoryForTest(ch: string, msgs: Message[], updated?: Message[], changeOnly?: boolean) {
    reconcileHistory(ch, msgs, updated, changeOnly)
  },
  handleErrorForTest(msg: string) {
    handleGatewayError(msg)
  },
  handleUnsubscribedForTest(ch: string) {
    handleUnsubscribed(ch)
  },
  resetPendingInMemoryForTest() {
    resetPendingInMemory()
  },
  resetPendingSendsForTest() {
    resetAllPendingSends()
  },
  async addPictureNote(roomId: string, attachmentId: string, xPct: number, yPct: number, body: string, idempotencyKey?: string): Promise<PictureNote> {
    const res = await api.createPictureNote(roomId, attachmentId, xPct, yPct, body, idempotencyKey)
    const list = (state.pictureNotes[attachmentId] ||= [])
    if (!list.some((n) => n.id === res.note.id)) {
      list.push(res.note)
      list.sort((a, b) => (a.spotNum ?? 0) - (b.spotNum ?? 0))
    }
    if (res.message) {
      const msgs = (state.messages[roomId] ||= [])
      if (!msgs.some((m) => m.id === res.message.id)) msgs.push(res.message)
    }
    return res.note
  },

  openDraftInChat(starter: string, targetRoomId?: string): string {
    const room = (targetRoomId ? state.rooms.find((r) => r.id === targetRoomId) : undefined)
      ?? state.rooms.find((r) => r.slug.toLowerCase() === 'general' || r.name.toLowerCase() === 'general')
      ?? state.rooms[0]
    if (!room) return ''
    const existing = state.drafts[room.id] ?? ''
    const trimmedStarter = starter.trimEnd()
    const trimmedExisting = existing.trimEnd()
    const alreadyPresent = trimmedStarter !== '' && trimmedExisting.endsWith(trimmedStarter)
    if (!alreadyPresent) {
      state.drafts[room.id] = existing
        ? (existing.endsWith('\n') ? `${existing}${starter}` : `${existing}\n${starter}`)
        : starter
      this.persistChannelDraft(room.id)
    }
    this.selectRoom(room.id)
    state.pendingComposerFocus = true
    return room.id
  },

  // Toggle my reaction on a message. The server broadcasts back to everyone
  // including me, and onReaction's idempotent patch applies it — but we also
  // patch optimistically so the chip responds instantly.
  handleReactionForTest(
    ch: string,
    messageId: string,
    emoji: string,
    op: 'add' | 'remove',
    who: { id: string; name: string; kind: string },
    emojiName?: string,
  ) {
    applyReactionEvent(ch, messageId, emoji, op, who, emojiName)
  },
  toggleReaction(messageId: string, emoji: string, emojiName?: string) {
    const ch = state.currentDMId || state.currentRoomId
    if (!ch || !state.me || messageId.startsWith('local-')) return
    if (!state.connected) {
      state.sendError = OFFLINE_SEND_NOTICE
      return
    }
    const msg = state.messages[ch]?.find((m) => m.id === messageId)
    if (!msg) return
    const rs = msg.reactions ||= []
    const i = rs.findIndex((r) => r.emoji === emoji && r.reactorId === state.me!.id)
    const op = i === -1 ? 'add' : 'remove'
    const key = pendingReactionKey(ch, messageId, emoji)
    const existing = pendingReactions.get(key)
    const baseline = existing ? existing.baseline : (i !== -1 ? { ...rs[i] } : undefined)
    if (existing) clearTimeout(existing.timer)
    if (op === 'add') rs.push({ emoji, ...(emojiName ? { emojiName } : {}), reactorId: state.me.id, reactor: state.me.displayName, reactorKind: 'human' })
    else rs.splice(i, 1)
    const timer = setTimeout(() => {
      rollbackPendingReaction(key, true)
    }, REACTION_ACK_TIMEOUT_MS)
    pendingReactions.set(key, {
      channel: ch,
      messageId,
      emoji,
      op,
      userId: state.me.id,
      baseline,
      timer,
    })
    gateway?.sendReaction(ch, messageId, emoji, op)
  },

  async checkFilesHealth() {
    if (!state.filesEnabled) {
      state.filesAvailable = false
      return
    }
    try {
      const h = await api.filesHealth()
      state.filesAvailable = !!h.available
    } catch {
      state.filesAvailable = false
    }
  },

  async uploadFiles(files: File[], targetRoomId?: string, idempotencyKey?: string) {
    const roomId = targetRoomId || state.currentRoomId
    if (!roomId || (!targetRoomId && state.currentDMId)) {
      throw new Error('Files can only be shared in channels.')
    }
    try {
      const res = await api.uploadFiles(roomId, files, idempotencyKey)
      state.filesAvailable = true
      return res
    } catch (e: unknown) {
      if ((e as { status?: number } | null)?.status === 503) {
        await actions.checkFilesHealth()
      }
      throw e
    }
  },

  async removeFile(id: string) {
    await api.removeFile(id)
  },

  setGiphyConfig(cfg: GiphyConfig) {
    state.giphy = cfg
  },

  setReplyTarget(m: Message) {
    const ch = state.currentDMId || state.currentRoomId
    if (!ch || m.id.startsWith('local-')) return
    const flat = m.body.replace(/\s+/g, ' ').trim()
    state.replyTarget = {
      channel: ch,
      id: m.id,
      num: m.num,
      sender: m.sender,
      quote: flat.length > 120 ? flat.slice(0, 117) + '...' : flat,
    }
  },
  clearReplyTarget() { state.replyTarget = null },

  hasGateway(): boolean {
    return gateway !== null
  },

  isFreshLocalSend(id: string): boolean {
    return freshLocalSendIds.has(id)
  },

  isCheckingLiveness(): boolean {
    return Boolean(gateway?.isCheckingLiveness())
  },

  async waitForLiveness(): Promise<boolean> {
    if (gateway?.isCheckingLiveness()) {
      const ok = await gateway.waitForLiveness()
      return ok && state.connected
    }
    return state.connected
  },

  async probeLiveness(channel?: string): Promise<boolean> {
    if (!gateway) return state.connected
    if (!gateway.isCheckingLiveness()) {
      gateway.checkLiveness(channel ?? this.activeChannelId())
    }
    return this.waitForLiveness()
  },

  ensureRoomSubscribed(roomId: string) {
    if (!roomId || !state.me) return
    if (!state.rooms.some((r) => r.id === roomId)) return
    gateway?.subscribe(roomId)
  },

  markRoomRead(roomId: string, messageId: string, messageNum = 0) {
    if (!roomId || !state.me) return
    if (messageId && messageId.startsWith('local-')) return
    ensureReadFlushListeners()
    const cur = state.roomReadMarks[roomId]
    if (cur?.hasMark) {
      if (messageNum > 0 && messageNum < cur.lastReadNum) return
      if (messageNum > 0 && messageNum === cur.lastReadNum && (state.roomUnread[roomId] ?? 0) === 0) return
      if (messageNum === 0 && messageId && messageId === cur.lastReadId && (state.roomUnread[roomId] ?? 0) === 0) return
    }
    const nextNum = Math.max(cur?.lastReadNum ?? 0, messageNum)
    const nextId = (messageNum > (cur?.lastReadNum ?? 0) || !cur?.hasMark) ? (messageId || cur?.lastReadId || '') : (cur?.lastReadId || messageId || '')
    state.roomReadMarks[roomId] = { hasMark: true, lastReadNum: nextNum, lastReadId: nextId }
    state.roomUnread[roomId] = 0
    pruneCountedUnreadNums(roomId, nextNum)
    mergePendingRoomReadMark(roomId, { messageId: nextId, messageNum: nextNum })
    const now = Date.now()
    const last = lastReadSentAt.get(roomId)
    if (last === undefined || now - last >= ROOM_READ_THROTTLE_MS) {
      sendPendingRoomReadMark(roomId, false)
    } else if (!readMarkTimers.has(roomId)) {
      schedulePendingRoomReadMark(roomId, ROOM_READ_THROTTLE_MS - (now - last))
    }
  },

  async refreshOtherServerUnreads() {
    if (!state.me) return
    const others = state.servers.filter((s) => s.id && s.id !== state.currentServerId)
    await Promise.all(
      others.map(async (s) => {
        try {
          const res = await api.serverUnreads(s.id)
          if (!state.me) return
          applyRoomUnreadRows(res.rooms ?? [], s.id)
        } catch { /* non-fatal */ }
      }),
    )
  },

  async refreshServerUnreads(serverId?: string) {
    const sid = serverId || state.currentServerId
    if (!sid || !state.me) return
    if (sid !== state.currentServerId) {
      if (!state.servers.some((s) => s.id === sid)) return
      try {
        const res = await api.serverUnreads(sid)
        if (!state.me) return
        applyRoomUnreadRows(res.rooms ?? [], sid)
      } catch { /* non-fatal */ }
      return
    }
    if (unreadRefreshInFlightServer === sid) {
      unreadRefreshNeedsRerun = true
      return
    }
    unreadRefreshInFlightServer = sid
    unreadRefreshNeedsRerun = false
    try {
      for (;;) {
        const startSeq = roomUnreadRemoveSeq
        const res = await api.serverUnreads(sid)
        if (!state.me || state.currentServerId !== sid) return
        if (roomUnreadRemoveSeq !== startSeq || unreadRefreshNeedsRerun) {
          unreadRefreshNeedsRerun = false
          continue
        }
        applyRoomUnreadRows(res.rooms ?? [], sid)
        return
      }
    } catch { /* non-fatal */ } finally {
      if (unreadRefreshInFlightServer === sid) {
        unreadRefreshInFlightServer = ''
        unreadRefreshNeedsRerun = false
      }
    }
  },

  applyRoomUnreadEventForTest(serverId: string, ch: string, op: 'add' | 'remove', messageNum: number) {
    applyRoomUnreadEvent(serverId, ch, op, messageNum)
  },

  resetRoomUnreadsForTest() {
    clearAllRoomReadMarkState()
  },

  sendToRoom(
    roomId: string,
    body: string,
    opts?: { spoken?: boolean; aboutCardId?: string; aboutCardTitle?: string; cardTalk?: boolean },
  ): boolean {
    const text = body.trimEnd()
    if (!roomId || !text.trim() || !state.me) return false
    const room = state.rooms.find((r) => r.id === roomId)
    if (!room) return false
    if (opts?.aboutCardId || opts?.cardTalk) {
      if (room.workingPaused) {
        state.sendError = 'This room is paused right now.'
        return false
      }
      if (room.peopleOnly || room.canWrite === false || room.writeMode === 'read' || room.writeMode === 'react') {
        state.sendError = 'Agents cannot answer in this room.'
        return false
      }
    }
    if (!state.connected) {
      state.sendError = OFFLINE_SEND_NOTICE
      return false
    }
    if (!text.startsWith('/')) {
      const localId = `local-${Date.now()}-${++localMsgSeq}`
      const existingList = state.messages[roomId] ?? []
      const knownIds = new Set(existingList.filter((m) => !m.id.startsWith('local-')).map((m) => m.id))
      const wm = getChannelWatermark(roomId)
      ;(state.messages[roomId] ||= []).push({
        id: localId,
        senderId: state.me.id,
        sender: state.me.displayName,
        senderKind: 'human',
        body: text,
        ts: new Date().toISOString(),
        spoken: opts?.spoken ? true : undefined,
        aboutCard: opts?.aboutCardId ? { id: opts.aboutCardId, title: opts.aboutCardTitle || '' } : undefined,
      })
      registerPendingSend({
        localId,
        channel: roomId,
        body: text,
        attachments: [],
        replyTarget: null,
        knownIds,
        minServerNum: wm.maxNum,
        minServerTsMs: wm.maxTsMs,
        sentAt: Date.now(),
        notSent: false,
      })
    }
    gateway?.send(roomId, text, undefined, undefined, {
      echo: true,
      spoken: opts?.spoken,
      aboutCardId: opts?.aboutCardId,
    })
    return true
  },

  send(body: string, attachmentIds?: string[], gifs?: GifSendItem[], opts?: { spoken?: boolean; channelId?: string }) {
    const activeCh = state.currentDMId || state.currentRoomId
    const ch = opts?.channelId ?? activeCh
    const hasAtts = !!(attachmentIds && attachmentIds.length)
    const hasGifs = !!(gifs && gifs.length)
    const text = body.trimEnd()
    if (!ch || (!text.trim() && !hasAtts && !hasGifs) || !state.me) return
    if (this.isChannelGone(ch) || (opts?.channelId && opts.channelId !== activeCh)) {
      this.noteClosedPlaceInFlight(ch, 'Your message was not sent because this channel is no longer available.')
      return
    }
    // /char is a client command: only match when '/' is at index 0 (leading space escapes it).
    const charCmd = text.match(/^\/char(?:\s+(.+))?$/i)
    if (charCmd) {
      if (state.currentRoomId) useCharacterPanel().open(state.currentRoomId, charCmd[1]?.trim() || undefined)
      return
    }
    if (!state.connected) {
      state.sendError = OFFLINE_SEND_NOTICE
      return
    }
    const spMeta = state.spokenDrafts[ch]
    const isSpoken = Boolean((opts?.spoken || spMeta?.spoken) && !text.startsWith('/'))
    if (spMeta) {
      delete state.spokenDrafts[ch]
      if (!text.startsWith('/')) {
        recordVoiceOutcome(state.me.id, text.trim() === spMeta.rawText ? 'sent' : 'edited')
      }
    }
    const rep = state.replyTarget && state.replyTarget.channel === ch ? state.replyTarget : null
    state.replyTarget = null
    const snapshotAtts: Attachment[] = hasAtts
      ? (attachmentIds ?? [])
          .map((id) => (state.pendingAttachments[ch] ?? []).find((a) => a.id === id))
          .filter((a): a is Attachment => Boolean(a))
      : []
    // Optimistic insert + echo:true so the server replaces local-* with the
    // authoritative id/#num right away (and unconfirmed sends surface "Not sent"
    // with "Put it back" after 10s). GIF-only sends still wait for resolved echo.
    if (!text.startsWith('/') && !hasGifs) {
      const localId = `local-${Date.now()}-${++localMsgSeq}`
      const existingList = state.messages[ch] ?? []
      const knownIds = new Set(existingList.filter((m) => !m.id.startsWith('local-')).map((m) => m.id))
      const wm = getChannelWatermark(ch)
      ;(state.messages[ch] ||= []).push({
        id: localId, senderId: state.me.id,
        sender: state.me.displayName, senderKind: 'human', body: text, ts: new Date().toISOString(),
        spoken: isSpoken || undefined,
        attachments: snapshotAtts.length ? snapshotAtts : undefined,
        replyTo: rep ? { id: rep.id, num: rep.num ?? 0, sender: rep.sender, senderKind: 'human', quote: rep.quote } : undefined,
      })
      registerPendingSend({
        localId,
        channel: ch,
        body: text,
        attachments: snapshotAtts,
        replyTarget: rep ? { ...rep } : null,
        knownIds,
        minServerNum: wm.maxNum,
        minServerTsMs: wm.maxTsMs,
        sentAt: Date.now(),
        notSent: false,
      })
    }
    gateway?.send(ch, text, attachmentIds, gifs, { replyTo: rep?.id, echo: true, spoken: isSpoken || undefined })
  },

  async createServer(name: string, idempotencyKey?: string) {
    const sv = await api.createServer(name, idempotencyKey)
    if (!state.servers.some((s) => s.id === sv.id)) state.servers.push(sv)
    await this.selectServer(sv.id)
  },

  async createRoom(name: string, visibility: string, idempotencyKey?: string) {
    const r = await api.createRoom(state.currentServerId, name, visibility, idempotencyKey)
    if (!state.rooms.some((x) => x.id === r.id)) state.rooms.push(r)
    this.selectRoom(r.id)
  },

  async loadRoomMembers(roomId: string) {
    if (!roomId || !state.me) return
    try {
      const res = await api.roomMembers(roomId)
      if (!state.me) return
      state.roomMembers[roomId] = res
    } catch {
      delete state.roomMembers[roomId]
    }
  },

  toggleMembersPanel() {
    state.ui.membersPanelOpen = !state.ui.membersPanelOpen
    if (state.ui.membersPanelOpen && state.currentRoomId) {
      state.pinsOpen = false
      state.ui.workPanelOpen = false
      void this.loadRoomMembers(state.currentRoomId)
      if (state.currentServerId) void this.refreshPersonas()
    }
  },

  closeMembersPanel() {
    state.ui.membersPanelOpen = false
  },

  async addRoomMember(roomId: string, userId: string) {
    const res = await api.addRoomMember(roomId, userId)
    state.roomMembers[roomId] = res
    return res
  },

  async removeRoomMember(roomId: string, userId: string) {
    await api.removeRoomMember(roomId, userId)
    if (state.me && userId === state.me.id) {
      handleUnsubscribed(roomId)
      return
    }
    await this.loadRoomMembers(roomId)
  },

  async addRoomPersona(roomId: string, personaId: string) {
    const res = await api.addRoomPersona(roomId, personaId)
    state.roomMembers[roomId] = res
    await this.refreshPersonas()
    return res
  },

  async removeRoomPersona(roomId: string, personaId: string) {
    await api.removeRoomPersona(roomId, personaId)
    await this.loadRoomMembers(roomId)
    await this.refreshPersonas()
  },

  async updateServerMemberRole(serverId: string, userId: string, role: 'admin' | 'moderator' | 'member') {
    const updated = await api.updateServerMemberRole(serverId, userId, role)
    const m = state.registry.find((x) => x.userId === userId)
    if (m) m.role = updated.role
    if (state.currentRoomId && state.roomMembers[state.currentRoomId]) {
      void this.loadRoomMembers(state.currentRoomId)
    }
    return updated
  },

  async refreshServerRoles(serverId: string) {
    if (!serverId || !state.me) return
    try { state.registry = await api.registry(serverId) } catch { /* ignore */ }
    try { state.currentServerToken = (await api.server(serverId)).joinToken ?? '' } catch { state.currentServerToken = '' }
    if (state.currentRoomId && state.roomMembers[state.currentRoomId]) {
      void this.loadRoomMembers(state.currentRoomId)
    }
  },

  async updateRoomWork(
    roomId: string,
    patch: { roomKind?: 'people' | 'working'; durationHours?: number; extendHours?: number; workingPaused?: boolean; peopleOnly?: boolean },
  ) {
    const updated = await api.updateRoomWork(roomId, patch)
    const idx = state.rooms.findIndex((r) => r.id === roomId)
    if (idx >= 0) {
      const merged = mergeRoomWithWorkRev(state.rooms[idx], updated)
      state.rooms.splice(idx, 1, merged)
      return merged
    }
    return updated
  },

  async setPersonaPaused(personaId: string, paused: boolean) {
    const updated = await api.setPersonaPaused(personaId, paused)
    const sync = (target: Persona | undefined) => {
      if (!target) return
      target.paused = updated.paused
      target.pausedByUserId = updated.paused ? updated.pausedByUserId : undefined
      target.pausedByName = updated.paused ? updated.pausedByName : undefined
      target.pausedByAdmin = updated.paused ? Boolean(updated.pausedByAdmin) : false
      target.pausedAt = updated.paused ? updated.pausedAt : undefined
    }
    sync(state.personas.find((x) => x.id === personaId))
    for (const m of state.registry) {
      sync(m.personas?.find((x) => x.id === personaId))
    }
    return updated
  },

  async createPersona(displayName: string, hostRef: string, idempotencyKey?: string) {
    await api.createPersona(state.currentServerId, displayName, hostRef, idempotencyKey)
    await this.refreshPersonas()
  },

  async refreshPersonas() {
    if (!state.currentServerId) return
    try { state.personas = await api.personas(state.currentServerId) } catch { /* ignore */ }
    try { state.registry = await api.registry(state.currentServerId) } catch { /* ignore */ }
  },

  openAttach(code = '') {
    if (code) state.attachInitialCode = code
    state.ui.view = 'attach'
    state.ui.drawer = false
  },

  openSearch() {
    state.ui.switcherOpen = false
    state.ui.drawer = false
    state.ui.searchOpen = true
  },
  closeSearch() {
    state.ui.searchOpen = false
  },
  toggleSearch() {
    if (state.ui.searchOpen) this.closeSearch()
    else this.openSearch()
  },

  openSwitcher() {
    state.ui.searchOpen = false
    state.ui.drawer = false
    state.ui.switcherOpen = true
  },
  closeSwitcher() {
    state.ui.switcherOpen = false
  },
  toggleSwitcher() {
    if (state.ui.switcherOpen) this.closeSwitcher()
    else this.openSwitcher()
  },

  async openSearchHit(hit: SearchHit) {
    state.ui.searchOpen = false
    if (!hit.roomId) return
    if (hit.threadRootId) {
      if (state.currentRoomId !== hit.roomId || state.currentDMId || state.ui.view !== 'chat') {
        this.selectRoom(hit.roomId)
      }
      state.highlightThreadMessageId = hit.id
      await this.openThreadById(hit.roomId, hit.threadRootId)
      return
    }
    await this.openMessageLink(hit.roomId, hit.id)
  },

  async uploadMyAvatar(file: File): Promise<User> {
    const updated = await api.uploadMyAvatar(file)
    applyUserAvatarToState(updated.id, updated.avatarUrl ?? '')
    return updated
  },

  async deleteMyAvatar(): Promise<User> {
    const updated = await api.deleteMyAvatar()
    applyUserAvatarToState(updated.id, '')
    return updated
  },

  mintKey(personaId: string) {
    return api.mintKey(personaId)
  },

  async loadRoomScene(roomId: string) {
    if (!roomId || !state.me) return
    try {
      const res = await api.getRoomScene(roomId)
      if (!state.me) return
      state.roomScenes[roomId] = res
      const r = state.rooms.find((x) => x.id === roomId)
      if (r) r.hasScene = res.exists
      if (res.exists && !state.roomViewMode[roomId]) {
        state.roomViewMode[roomId] = 'scene'
      } else if (!res.exists) {
        state.roomViewMode[roomId] = 'chat'
      }
      if (res.exists) {
        void this.loadRoomSceneChair(roomId)
      }
    } catch {
      // Non-fatal: keep existing scene snapshot or chat fallback.
    }
  },

  async loadRoomSceneChair(roomId: string) {
    if (!roomId || !state.me) return
    const key = `chair:${roomId}`
    const seq = (sceneTableLoadSeq.get(key) ?? 0) + 1
    sceneTableLoadSeq.set(key, seq)
    try {
      const board = await api.getRoomSceneChair(roomId)
      if (!state.me || sceneTableLoadSeq.get(key) !== seq) return
      state.sceneChairBoards[roomId] = board
    } catch {
      // Non-fatal: keep previous chair board snapshot until next refresh.
    }
  },

  async saveRoomScene(roomId: string, scene: SceneDefinition) {
    const res = await api.putRoomScene(roomId, scene)
    state.roomScenes[roomId] = res
    const r = state.rooms.find((x) => x.id === roomId)
    if (r) r.hasScene = true
    state.roomViewMode[roomId] = 'scene'
    return res
  },

  async deleteRoomScene(roomId: string) {
    await api.deleteRoomScene(roomId)
    desiredChairByRoom.delete(roomId)
    reSitAfterDisconnectRooms.delete(roomId)
    delete state.sceneChairNotice[roomId]
    delete state.sceneChairBoards[roomId]
    const prev = state.roomScenes[roomId]
    state.roomScenes[roomId] = {
      exists: false,
      canEdit: prev?.canEdit ?? false,
      chairs: [],
      here: prev?.here ?? [],
    }
    const r = state.rooms.find((x) => x.id === roomId)
    if (r) r.hasScene = false
    state.roomViewMode[roomId] = 'chat'
  },

  async sitInChair(roomId: string, chair: string) {
    delete state.sceneChairNotice[roomId]
    const res = await api.sitRoomSceneChair(roomId, chair)
    desiredChairByRoom.set(roomId, chair)
    reSitAfterDisconnectRooms.delete(roomId)
    const cur = state.roomScenes[roomId]
    if (cur) {
      cur.chairs = res.chairs
      cur.here = res.here
    }
    return res
  },

  async standUpFromChair(roomId: string) {
    desiredChairByRoom.delete(roomId)
    reSitAfterDisconnectRooms.delete(roomId)
    delete state.sceneChairNotice[roomId]
    const res = await api.standRoomSceneChair(roomId)
    const cur = state.roomScenes[roomId]
    if (cur) {
      cur.chairs = res.chairs
      cur.here = res.here
    }
    return res
  },

  setRoomViewMode(roomId: string, mode: 'scene' | 'chat') {
    if (!roomId) return
    state.roomViewMode[roomId] = mode
  },

  async loadSceneTable(roomId: string, table: string) {
    if (!roomId || !table || !state.me) return null
    const key = `${roomId}:${table}`
    const seq = (sceneTableLoadSeq.get(key) ?? 0) + 1
    sceneTableLoadSeq.set(key, seq)
    state.sceneTableLoading[key] = true
    try {
      const detail = await api.getSceneTable(roomId, table)
      if (!state.me || sceneTableLoadSeq.get(key) !== seq) return null
      state.sceneTables[key] = detail
      const sc = state.roomScenes[roomId]
      if (sc?.tables) {
        const idx = sc.tables.findIndex((t) => t.id === table)
        if (idx >= 0) sc.tables[idx] = detail.table
      }
      return detail
    } finally {
      if (sceneTableLoadSeq.get(key) === seq) {
        state.sceneTableLoading[key] = false
      }
    }
  },

  async addSceneTableItem(roomId: string, table: string, refKind: 'picture' | 'question' | 'task', refId: string) {
    const res = await api.addSceneTableItem(roomId, table, refKind, refId)
    await this.loadSceneTable(roomId, table)
    return res.item
  },

  async removeSceneTableItem(roomId: string, table: string, itemId: string) {
    const res = await api.removeSceneTableItem(roomId, table, itemId)
    await this.loadSceneTable(roomId, table)
    return res.item
  },

  async createSceneStickyNote(
    roomId: string,
    table: string,
    body: { text: string; saidByKind?: 'human' | 'persona'; saidById?: string; sourceMessage?: string },
    idempotencyKey?: string,
  ) {
    const res = await api.createSceneStickyNote(roomId, table, body, idempotencyKey)
    await this.loadSceneTable(roomId, table)
    return res.note
  },

  async confirmSceneStickyNote(roomId: string, table: string, noteId: string, version: number) {
    try {
      const res = await api.confirmSceneStickyNote(roomId, table, noteId, version)
      await this.loadSceneTable(roomId, table)
      return res.note
    } catch (err) {
      const apiErr = err as ApiError
      if (apiErr?.status === 409) {
        await this.loadSceneTable(roomId, table).catch(() => {})
      }
      throw err
    }
  },

  async updateSceneStickyNote(roomId: string, table: string, noteId: string, text: string, version?: number) {
    try {
      const res = await api.updateSceneStickyNote(roomId, table, noteId, text, version)
      await this.loadSceneTable(roomId, table)
      return res.note
    } catch (err) {
      const apiErr = err as ApiError
      if (apiErr?.status === 409) {
        await this.loadSceneTable(roomId, table).catch(() => {})
      }
      throw err
    }
  },

  async removeSceneStickyNote(roomId: string, table: string, noteId: string) {
    const res = await api.removeSceneStickyNote(roomId, table, noteId)
    await this.loadSceneTable(roomId, table)
    return res.note
  },

  currentRoom(): Room | undefined {
    return state.rooms.find((r) => r.id === state.currentRoomId)
  },
  currentServer(): Server | undefined {
    return state.servers.find((s) => s.id === state.currentServerId)
  },
}
