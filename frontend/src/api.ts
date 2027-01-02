// REST client for the platform API. All requests send the session cookie.

export interface User { id: string; displayName: string; avatarUrl?: string; mood?: string }
export interface Server { id: string; slug: string; name: string; ownerUserId: string; joinToken?: string }
export interface ServerInvite { id: string; serverId: string; createdBy: string; expiresAt: string; createdAt: string }
export interface CreatedInvite { id: string; serverId: string; url: string; token: string; expiresAt: string; createdAt: string }
export interface RoomStop { userId: string; name: string; stoppedAt: string }
export type WriteMode = 'write' | 'react' | 'read'
export interface PersonaRoomGrant {
  roomId: string
  writeMode: WriteMode
  writeModeByUserId?: string
  writeModeByName?: string
  writeModeByAdmin?: boolean
  writeModeAt?: string
  adminWriteModeLock?: string
  adminWriteModeByName?: string
  respondPolicy?: string | null
  effectiveRespondPolicy: string
  respondPolicyByUserId?: string
  respondPolicyByName?: string
  respondPolicyByAdmin?: boolean
  respondPolicyAt?: string
  adminRespondPolicyLock?: string | null
  adminRespondPolicyByName?: string
}

export interface Room {
  id: string
  serverId: string
  slug: string
  name: string
  visibility: string
  topic?: string
  hasScene?: boolean
  roomKind?: 'people' | 'working'
  workingUntil?: string
  workingPaused?: boolean
  workingPausedOrphan?: boolean
  peopleOnly?: boolean
  workRev?: number
  stops?: RoomStop[]
  writeMode?: WriteMode
  grantWriteMode?: WriteMode
  canWrite?: boolean
  canReact?: boolean
  reactionNote?: string
  writeModeByName?: string
  writeModeByAdmin?: boolean
  roomRespondPolicy?: string | null
  effectiveRespondPolicy?: string
  respondPolicyByName?: string
  respondPolicyByAdmin?: boolean
  adminWriteModeLock?: string
  adminWriteModeByName?: string
  adminRespondPolicyLock?: string | null
  adminRespondPolicyByName?: string
  hasReadMark?: boolean
  lastReadNum?: number
  lastReadId?: string
  unreadCount?: number
  countedToNum?: number
}

export interface RoomUnread {
  roomId: string
  hasReadMark: boolean
  lastReadNum: number
  lastReadId?: string
  unreadCount: number
  countedToNum?: number
}
export interface SceneLayer {
  name: string
  file: string
  z: number
  x?: number
  y?: number
  w?: number
  h?: number
  when?: 'always' | 'aboard' | 'empty' | 'work' | string
  outline?: number[][]
}
export interface SceneOutside {
  width: number
  height: number
  layers: SceneLayer[]
}
export interface ScenePlace {
  name: string
  kind: 'door' | 'chair' | 'table' | 'window' | 'console' | 'figure' | 'floor' | 'line' | string
  x: number
  y: number
  w: number
  h: number
  z: number
  label: string
  personaId?: string
  layer?: string
  open?: boolean
}
export interface SceneDefinition {
  version: number
  width: number
  height: number
  layers: SceneLayer[]
  places: ScenePlace[]
  outside?: SceneOutside
}
export interface SceneLayerStatus {
  name: string
  file?: string
  url?: string
  missing: boolean
  missingReason?: string
}
export interface ChairSeat {
  chair: string
  userId: string
  name: string
  avatar?: string
  state: 'sitting' | 'reconnecting' | string
  away?: boolean
  satAt: string
}
export interface ScenePerson {
  id: string
  name: string
  kind: 'human' | 'persona' | string
  avatar?: string
  chair?: string
  state?: string
  away?: boolean
  paused?: boolean
  status?: string
}
export interface SceneTableSummary {
  id: string
  name: string
  open: boolean
  itemCount: number
  noteCount: number
  faintCount: number
}
export interface SceneTableDataCounts {
  totalNotes: number
  totalItems: number
}
export interface SceneTableItem {
  id: string
  table: string
  refKind: 'picture' | 'question' | 'task'
  refId: string
  addedByKind: 'human' | 'persona'
  addedById: string
  addedByName: string
  addedAt: string
  removedAt?: string
  removedByKind?: string
  removedById?: string
  removedByName?: string
  missing?: boolean
  missingText?: string
  title?: string
  fileUrl?: string
  pictureNoteCount?: number
  cardState?: string
  taskState?: string
  stuckReason?: string
}
export interface SceneStickyNote {
  id: string
  table: string
  text: string
  saidByKind: 'human' | 'persona'
  saidById: string
  saidByName: string
  writtenByKind: 'human' | 'persona'
  writtenById: string
  writtenByName: string
  sourceMessage?: string
  sourceStatus?: '' | 'ok' | 'edited' | 'deleted'
  sourceExcerpt?: string
  state: 'firm' | 'faint'
  version: number
  tappedById?: string
  tappedBy?: string
  tappedAt?: string
  editedAt?: string
  editedByKind?: string
  editedById?: string
  editedByName?: string
  at: string
  removedAt?: string
  removedByKind?: string
  removedById?: string
  removedByName?: string
}
export interface SceneTableHistory {
  items: SceneTableItem[]
  notes: SceneStickyNote[]
}
export interface SceneTableDetail {
  table: SceneTableSummary
  items: SceneTableItem[]
  notes: SceneStickyNote[]
  history: SceneTableHistory
}
export interface RoomSceneResponse {
  exists: boolean
  canEdit: boolean
  scene?: SceneDefinition
  layerStatuses?: SceneLayerStatus[]
  tables?: SceneTableSummary[]
  tableTotals?: SceneTableDataCounts
  updatedBy?: string
  updatedAt?: string
  chairs: ChairSeat[]
  here: ScenePerson[]
}
export interface Persona {
  id: string
  serverId: string
  ownerUserId: string
  slug: string
  displayName: string
  hostKind: string
  hostRef?: string
  status: string
  dmEnabled: boolean
  paused?: boolean
  pausedByUserId?: string
  pausedByName?: string
  pausedByAdmin?: boolean
  pausedAt?: string
  respondPolicy: string
  avatarUrl?: string
  roomIds?: string[]
  roomGrants?: Record<string, PersonaRoomGrant>
  ownerName?: string
  ownerInRoom?: boolean
}
export interface TurnCounts {
  serverRepliesHour: number
  serverRepliesDay: number
  serverDeliveriesHour: number
  serverDeliveriesDay: number
  reportedTurnsHour: number
  reportedTurnsDay: number
}
export interface PersonaTurnUsage extends TurnCounts {
  personaId: string
  slug: string
  displayName: string
  paused: boolean
}
export interface RoomUsage {
  roomId: string
  roomKind: 'people' | 'working'
  workingUntil?: string
  workingPaused: boolean
  note: string
  totals: TurnCounts
  agents: PersonaTurnUsage[]
}
export interface Notification { id: string; kind: string; serverId?: string; roomId: string; roomName?: string; roomVisibility?: string; cardId?: string; cardTitle?: string; taskId?: string; messageId: string; threadRootId?: string; from: string; snippet: string; quiet?: boolean; createdAt: string; readAt?: string }
export interface RoomNotificationPref { roomId: string; roomKind: 'people' | 'working'; mode: 'called' | 'silent'; summary: string }
export interface CardWaiter { id: string; name: string }
export interface CardAnswer { by: string; byId: string; choice: string; note?: string; at: string }
export interface CardView {
  id: string
  serverId: string
  roomId: string
  rev: number
  kind: string
  title: string
  text: string
  choices: string[]
  suggest?: string
  against?: string
  owner: string
  ownerPersonaId?: string
  waitingOnIds: string[]
  waitingOn: CardWaiter[]
  waitingGone?: CardWaiter[]
  waitingStatus?: string
  level: 'roadblock' | 'needs_answer' | 'none' | string
  stopped?: string
  state: 'open' | 'answered' | 'withdrawn' | string
  answers: CardAnswer[]
  pendingUntil?: string
  notifiedAt?: string
  wakeStatus?: string
  disclaimer: string
  createdAt: string
  updatedAt: string
}
export interface OpenItem {
  id: string
  kind: 'card' | 'task'
  group: 'waits_for_you' | 'stuck' | 'working' | 'finished_week'
  serverId: string
  serverName: string
  roomId: string
  roomName: string
  roomVisibility: string
  roomKind: 'people' | 'working' | string
  roomStopped: boolean
  title: string
  needed: string
  who?: string
  state: string
  waitingFor?: string
  waiterCount: number
  countsOnBadge: boolean
  pendingUndo?: boolean
  sourceMessageId?: string
  stuckReason?: string
  promisedByName?: string
  createdAt: string
  updatedAt: string
  card?: CardView
}
export interface OpenBoard {
  serverId?: string
  waitingCount: number
  waitsForYou: OpenItem[]
  stuck: OpenItem[]
  working: OpenItem[]
  finishedWeek: OpenItem[]
  generatedAt: string
}
export interface Command { name: string; args?: string; help?: string; group?: string }
export interface SubPersona { id: string; personaId: string; personaName?: string; roomId: string; displayName: string }
export interface InitiativeEntry { id: string; name: string; modifier: number; roll: number; total: number }
export interface InitiativeRound { id: string; roomId: string; round: number; currentEntryId?: string; starterId?: string; active: boolean; entries: InitiativeEntry[] | null }
export interface PersonaKey { id: string; label?: string; createdAt: string; lastUsedAt?: string; revokedAt?: string }
export interface Reaction { emoji: string; emojiName?: string; reactorId: string; reactor: string; reactorKind: string }
export interface Attachment {
  id: string
  kind: 'image' | 'file' | 'gif'
  name?: string
  mime?: string
  size?: number
  url?: string
  thumbUrl?: string
  width?: number
  height?: number
  removedAt?: string
  provider?: string
  externalId?: string
  title?: string
}
export interface PictureNote {
  id: string
  roomId: string
  attachmentId: string
  messageId: string
  messageNum?: number
  authorId: string
  authorName: string
  spotNum: number
  xPct: number
  yPct: number
  body: string
  createdAt: string
}
export interface PictureInfo {
  id: string
  name?: string
  sender?: string
  url?: string
  removedAt?: string
}
export interface GifSendItem {
  provider: 'giphy'
  externalId: string
  title: string
}
export interface GiphyConfig { enabled: boolean; apiKey?: string; rating: 'g' | 'pg' }
export interface BridgeConfig {
  enabled: boolean
  as_of?: string
  stale_after_s?: number
  status?: 'ok' | 'stale' | 'unknown'
  has_more?: boolean
  me?: string
  items?: unknown[]
}
export interface SharedLineQuestion {
  text: string
  choices: string[]
  against: string
}
export interface SharedLineNote {
  text: string
}
export interface SharedLineView {
  ref: string
  teamName: string
  title: string
  with: 'us' | 'them' | 'both' | string
  state: 'planned' | 'working' | 'waiting' | 'done' | 'no_longer_shared' | string
  waits: 'nobody' | 'a_person' | 'the_other_team' | 'a_computer' | string
  question: SharedLineQuestion | null
  notes: SharedLineNote[]
}
export interface SharedTeamCopy {
  teamName: string
  copyAge: 'none' | 'today' | 'older' | string
}
export interface SharedPageView {
  serverId: string
  enabled: boolean
  copyAge: 'none' | 'today' | 'older' | string
  teams: SharedTeamCopy[]
  trialState: 'not_started' | 'active' | 'review' | 'kept' | 'ended' | string
  canDecideTrial: boolean
  reviewUntilWeekday?: string
  myVote?: 'keep' | string
  keepCount?: number
  lines: SharedLineView[]
}
export interface SharedLineKey {
  id: string
  serverId: string
  teamName: string
  keyPrefix: string
  createdBy: string
  createdAt: string
  copyAge: 'none' | 'today' | 'older' | string
  trialBlocked?: boolean
}
export interface CustomEmoji {
  id: string
  serverId: string
  name: string
  mime: string
  sizeBytes: number
  width: number
  height: number
  animated: boolean
  createdBy?: string
  createdAt: string
  url: string
  stillUrl?: string
}
export interface CustomEmojiListResponse {
  policy: 'members' | 'owner_admin'
  canAdd: boolean
  canManage: boolean
  emojis: CustomEmoji[]
}
export interface PictureSpotRef {
  noteId: string
  attachmentId: string
  attachmentName?: string
  spotNum: number
  xPct: number
  yPct: number
  region: string
  removed?: boolean
}
export interface ThreadSummary { count: number; lastAt: string; lastSender: string; lastSenderKind: string }
export interface ThreadResponse { root: Message; messages: Message[]; total: number }
export interface ReplyQuote { id: string; num: number; senderId?: string; sender: string; senderKind: string; quote: string; deleted?: boolean }
export interface AboutCardRef { id: string; title: string }
export interface Message { id: string; num?: number; roomId?: string; dmId?: string; senderId: string; sender: string; senderKind: string; senderAvatar?: string; body: string; humanBody?: string; ts: string; editedAt?: string; deletedAt?: string; changeSeq?: number; systemNotice?: boolean; replyTo?: ReplyQuote; threadRootId?: string; thread?: ThreadSummary; reactions?: Reaction[]; attachments?: Attachment[]; pictureSpot?: PictureSpotRef; callsMe?: boolean; spoken?: boolean; aboutCard?: AboutCardRef }
export interface SearchHit extends Message { roomName: string; roomVisibility: string }
export interface RoomPin {
  roomId: string
  messageId: string
  pinnedBy?: string
  pinnedByName?: string
  pinnedAt: string
  message: Message
}
export interface AroundMessagesResponse {
  room?: Room
  targetId: string
  messages: Message[]
  hasOlder: boolean
  hasNewer: boolean
  changeSeq: number
}
export interface Participant { id: string; name: string; kind: string; avatar?: string; mood?: string; paused?: boolean; status?: string; statusNote?: string; statusSince?: string; statusExpiresAt?: number }
export interface ServerMember { userId: string; displayName: string; avatarUrl?: string; role: string }
export interface RoomMembersResponse { roomId: string; visibility: string; canManage: boolean; members: ServerMember[]; personas: Persona[] }
export interface RegistryMember { userId: string; displayName: string; avatarUrl?: string; role: string; personas: Persona[] }
export interface DMSummary { id: string; kind: string; otherId: string; otherName: string; otherKind: string; lastMessageId?: string; lastMessageNum?: number; lastMessageByOther?: boolean }

// DH-4 — a dnd-tools character sheet (mirrors the service's JSON).
export interface DndAttack { name: string; ability?: string; proficient: boolean; magic_bonus?: number; damage: string; damage_type?: string; range?: string; notes?: string }
export interface DndSpell { name: string; level: number; key?: string; prepared?: boolean; notes?: string }
export interface DndItem { name: string; qty: number; notes?: string }
export interface DndCharacter {
  id: number; campaign: string; name: string; player: string; kind: string
  species: string; class: string; background: string; alignment: string
  level: number; xp: number
  abilities: Record<string, number>; skills: string[]; saves: string[]
  hp_max: number; hp_current: number; ac: number; speed: number
  inventory: DndItem[]; spell_slots: Record<string, number>
  attacks: DndAttack[]; spells: DndSpell[]; conditions: string[]
  features: string[]; notes: string
}

// Tasks with a goal (one record, two sides).
export interface TaskActorRef {
  kind: 'user' | 'persona' | 'system' | string
  id?: string
  name: string
}
export interface TaskCriterion {
  id: string
  position: number
  name: string
  text: string
  personDecides: boolean
  passed: boolean
}
export interface TaskGoalView {
  version: number
  outcome: string
  outOfScope?: string
  writtenBy: TaskActorRef
  reason?: string
  redacted?: boolean
  redactedAt?: string
  redactedBy?: TaskActorRef
  createdAt: string
  criteria: TaskCriterion[]
}
export interface TaskFace {
  attachmentId?: string
  line?: string
}
export interface TaskPromise {
  by: TaskActorRef
  text: string
  at: string
}
export interface TaskHandinAnswer {
  criterionId: string
  criterionName: string
  answer: string
  evidence: string
}
export interface TaskHandinView {
  version: number
  goalVersion: number
  by: TaskActorRef
  summary?: string
  answers: TaskHandinAnswer[]
  createdAt: string
}
export interface TaskCheckView {
  id: string
  goalVersion: number
  handinVersion: number
  by: TaskActorRef
  verdict: 'passed' | 'handed_back' | string
  criteria?: string[]
  note?: string
  sameOwner?: boolean
  sameOwnerNotice?: string
  stale?: boolean
  staleNotice?: string
  createdAt: string
}
export interface TaskEventView {
  id: number
  actor: TaskActorRef
  event: string
  reason?: string
  detail?: Record<string, unknown>
  createdAt: string
}
export interface TaskLinkView {
  id: string
  relation: string
  targetKind: 'task' | 'card' | string
  targetId: string
  targetRoomId: string
  targetTitle: string
  addedBy: TaskActorRef
  createdAt: string
}
export type TaskState = 'waiting' | 'in_progress' | 'stuck' | 'finished'
export type TaskUse = 'used_today' | 'used_lately' | 'resting'
export interface TaskView {
  id: string
  serverId: string
  roomId: string
  rev: number
  kind: string
  title: string
  state: TaskState | string
  waitingFor?: string
  waitingSummary?: string
  stuckReason?: string
  sourceMessageId?: string
  face?: TaskFace
  asked?: TaskActorRef
  promise?: TaskPromise
  deleted?: boolean
  goalVersion: number
  goal?: TaskGoalView
  handinVersion: number
  handin?: TaskHandinView
  checks: TaskCheckView[]
  back: TaskEventView[]
  backTotal?: number
  builders: TaskActorRef[]
  links?: TaskLinkView[]
  use: TaskUse | string
  createdBy: TaskActorRef
  disclaimer?: string
  createdAt: string
  updatedAt: string
}
export interface TaskCriterionInput {
  name?: string
  text: string
  personDecides?: boolean
}
export interface TaskGoalInput {
  outcome: string
  outOfScope?: string
  reason?: string
  criteria: TaskCriterionInput[]
}
export interface CreateTaskInput {
  title: string
  reason?: string
  sourceMessageId?: string
  faceAttachmentId?: string
  faceLine?: string
  asked?: { kind: 'user' | 'persona'; id: string }
  goal?: TaskGoalInput
}
export interface TaskHandinAnswerInput {
  criterion: string
  answer: string
  evidence: string
}
export interface TaskHandinInput {
  summary?: string
  answers: TaskHandinAnswerInput[]
}
export interface TaskCheckInput {
  goalVersion: number
  handinVersion: number
  rev: number
  verdict: 'passed' | 'handed_back'
  criteria?: string[]
  note?: string
}

export type ApiError = Error & { status?: number; data?: unknown; isTimeout?: boolean }

export const DEFAULT_REQUEST_TIMEOUT_MS = 20_000
export const UPLOAD_STALL_TIMEOUT_MS = 20_000
export const READ_TIMEOUT_MSG = 'Request timed out. Check your connection and try again.'
export const UNCERTAIN_SAVE_TIMEOUT_MSG = "This took too long. We don't know yet whether it was saved. Check and try again if needed."
export const UPLOAD_STALL_TIMEOUT_MSG = "Upload stalled. We don't know yet whether it was saved. Try again when the line is back."

export interface ReqOptions {
  signal?: AbortSignal
  idempotencyKey?: string
  timeoutMs?: number
  noTimeout?: boolean
}

export function makeIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `ik-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
}

const notificationsUnreadByList = new WeakMap<Notification[], number | null>()
export function takeNotificationsUnreadCount(list: Notification[]): number | null {
  const v = notificationsUnreadByList.get(list) ?? null
  notificationsUnreadByList.delete(list)
  return v
}

function normalizeReqOpts(signalOrOpts?: AbortSignal | ReqOptions): ReqOptions {
  if (!signalOrOpts) return {}
  if (typeof AbortSignal !== 'undefined' && signalOrOpts instanceof AbortSignal) {
    return { signal: signalOrOpts }
  }
  if ('aborted' in signalOrOpts && typeof (signalOrOpts as AbortSignal).aborted === 'boolean') {
    return { signal: signalOrOpts as AbortSignal }
  }
  return signalOrOpts as ReqOptions
}

function makeTimeoutError(message: string): ApiError {
  const err = new Error(message) as ApiError
  err.isTimeout = true
  return err
}

function createBoundSignal(opts: { signal?: AbortSignal; timeoutMs?: number; noTimeout?: boolean }) {
  if (opts.noTimeout || typeof AbortController === 'undefined') {
    return {
      signal: opts.signal,
      didTimeout: () => false,
      cleanup: () => {},
    }
  }
  const ctrl = new AbortController()
  let timedOut = false
  const outer = opts.signal
  const onOuterAbort = () => ctrl.abort(outer?.reason)
  if (outer) {
    if (outer.aborted) {
      ctrl.abort(outer.reason)
    } else {
      outer.addEventListener('abort', onOuterAbort, { once: true })
    }
  }
  const ms = opts.timeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS
  const timer = setTimeout(() => {
    timedOut = true
    ctrl.abort()
  }, ms)
  return {
    signal: ctrl.signal,
    didTimeout: () => timedOut,
    cleanup: () => {
      clearTimeout(timer)
      if (outer) outer.removeEventListener('abort', onOuterAbort)
    },
  }
}

async function req<T>(method: string, path: string, body?: unknown, signalOrOpts?: AbortSignal | ReqOptions): Promise<T> {
  const opts = normalizeReqOpts(signalOrOpts)
  const headers: Record<string, string> = {}
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (opts.idempotencyKey) headers['Idempotency-Key'] = opts.idempotencyKey
  const isRead = method.toUpperCase() === 'GET' || method.toUpperCase() === 'HEAD'
  const bound = createBoundSignal(opts)
  try {
    const res = await fetch(path, {
      method,
      credentials: 'include',
      headers: Object.keys(headers).length ? headers : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: bound.signal,
    })
    if (!res.ok) {
      const msg = await res.json().catch(() => ({ error: res.statusText }))
      const err = new Error(msg.error || `request failed (${res.status})`) as ApiError
      err.status = res.status
      err.data = msg
      throw err
    }
    if (res.status === 204) return undefined as T
    return (await res.json()) as T
  } catch (e) {
    if (bound.didTimeout()) {
      throw makeTimeoutError(isRead ? READ_TIMEOUT_MSG : UNCERTAIN_SAVE_TIMEOUT_MSG)
    }
    throw e
  } finally {
    bound.cleanup()
  }
}

function uploadFormDataWithProgress<T>(
  path: string,
  formData: FormData,
  opts: { idempotencyKey?: string; noTimeout?: boolean; stallTimeoutMs?: number } = {},
): Promise<T> {
  if (typeof XMLHttpRequest === 'undefined') {
    const bound = createBoundSignal({ noTimeout: opts.noTimeout, timeoutMs: opts.stallTimeoutMs ?? UPLOAD_STALL_TIMEOUT_MS })
    return fetch(path, {
      method: 'POST',
      credentials: 'include',
      headers: opts.idempotencyKey ? { 'Idempotency-Key': opts.idempotencyKey } : undefined,
      body: formData,
      signal: bound.signal,
    })
      .then(async (res) => {
        if (!res.ok) {
          const msg = await res.json().catch(() => ({ error: res.statusText }))
          const err = new Error(msg.error || `upload failed (${res.status})`) as ApiError
          err.status = res.status
          err.data = msg
          throw err
        }
        return (await res.json()) as T
      })
      .catch((e) => {
        if (bound.didTimeout()) throw makeTimeoutError(UPLOAD_STALL_TIMEOUT_MSG)
        throw e
      })
      .finally(() => bound.cleanup())
  }

  return new Promise<T>((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', path, true)
    xhr.withCredentials = true
    if (opts.idempotencyKey) {
      xhr.setRequestHeader('Idempotency-Key', opts.idempotencyKey)
    }

    const stallMs = opts.stallTimeoutMs ?? UPLOAD_STALL_TIMEOUT_MS
    let stalled = false
    let lastLoaded = -1
    let timer: ReturnType<typeof setTimeout> | undefined
    const clearTimer = () => {
      if (timer !== undefined) {
        clearTimeout(timer)
        timer = undefined
      }
    }
    const armTimer = () => {
      if (opts.noTimeout || stalled) return
      clearTimer()
      timer = setTimeout(() => {
        stalled = true
        xhr.abort()
      }, stallMs)
    }

    if (xhr.upload && typeof xhr.upload.addEventListener === 'function') {
      xhr.upload.addEventListener('progress', (ev: ProgressEvent) => {
        if (ev.loaded > lastLoaded || lastLoaded < 0) {
          lastLoaded = ev.loaded
          armTimer()
        }
      })
      xhr.upload.addEventListener('load', () => {
        armTimer()
      })
    }
    xhr.addEventListener('progress', () => {
      armTimer()
    })
    xhr.addEventListener('load', () => {
      clearTimer()
      let parsed: unknown = null
      try {
        parsed = xhr.responseText ? JSON.parse(xhr.responseText) : null
      } catch {
        parsed = null
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        const errMsg =
          parsed && typeof parsed === 'object' && 'error' in parsed && typeof (parsed as { error?: unknown }).error === 'string'
            ? (parsed as { error: string }).error
            : xhr.statusText || `upload failed (${xhr.status})`
        const err = new Error(errMsg) as ApiError
        err.status = xhr.status
        err.data = parsed
        reject(err)
        return
      }
      resolve(parsed as T)
    })
    xhr.addEventListener('error', () => {
      clearTimer()
      reject(new TypeError('Failed to fetch'))
    })
    xhr.addEventListener('abort', () => {
      clearTimer()
      if (stalled) {
        reject(makeTimeoutError(UPLOAD_STALL_TIMEOUT_MSG))
      } else {
        reject(new DOMException('The operation was aborted.', 'AbortError'))
      }
    })

    armTimer()
    xhr.send(formData)
  })
}

export interface AttachLookupResponse {
  requestId: string
  agentKind: string
  deviceName: string
  ageSeconds: number
  roughOrigin?: string
  connectionMatch?: string
  connectionText?: string
  choices: number[]
  expiresAt: string
  servers: Server[]
  roomsByServer: Record<string, Room[]>
}

export interface AttachRoomGrantInput {
  writeMode?: WriteMode
  respondPolicy?: string
}

export interface AttachApproveResponse {
  requestId: string
  status: string
  personaName: string
  personaSlug: string
  roomIds: string[]
  approvedAt: string
}

export interface AttachStatusResponse {
  requestId: string
  state: 'waiting' | 'connected' | 'cancelled' | 'burned' | 'expired'
  personaName: string
  personaSlug: string
  roomIds: string[]
  approvedAt?: string
  claimedAt?: string
  connectedSince?: string
  channels?: string[]
  expiresAt: string
}

export interface CallParticipant {
  userId: string
  displayName: string
  avatarUrl?: string
  quietConfigured?: boolean
  quietOk?: boolean
  quietWarning?: boolean
  sharing?: boolean
}

export interface CallState {
  roomId: string
  active: boolean
  participants: CallParticipant[]
  presenterUserId?: string
  startedAt?: string
  endsAt?: string
  warnEnding?: boolean
  maxParticipants: number
}

export interface CallJoinResult {
  token: string
  roomName: string
  ticketId: string
  iceServers: string[]
  state: CallState
}

export const api = {
  config: () => req<{ authMode: string; filesEnabled?: boolean; voiceEnabled?: boolean; voiceHash?: string; voiceDownloadMB?: number; callsEnabled?: boolean }>('GET', '/api/config'),
  me: () => req<User>('GET', '/api/me'),
  login: (name?: string) => req<User>('POST', '/api/auth/login', name ? { name } : {}),
  logout: () => req<void>('POST', '/api/auth/logout'),

  servers: () => req<Server[]>('GET', '/api/servers'),
  server: (id: string) => req<Server>('GET', `/api/servers/${id}`),
  bridgeConfig: (serverId: string, signal?: AbortSignal) => req<BridgeConfig>('GET', `/api/servers/${serverId}/bridge`, undefined, signal),
  shipConfig: (serverId: string, signal?: AbortSignal) => req<{ enabled: boolean; aboard: number; hasSeat?: boolean; places?: string[] }>('GET', `/api/servers/${serverId}/ship/config`, undefined, signal),
  shipUrl: (serverId: string) => `/api/servers/${serverId}/ship`,
  giphyConfig: (serverId: string) => req<GiphyConfig>('GET', `/api/servers/${serverId}/giphy`),
  updateGiphyConfig: (serverId: string, rating: 'g' | 'pg', apiKey?: string) =>
    req<{ enabled: boolean; rating: 'g' | 'pg' }>(
      'PATCH',
      `/api/servers/${serverId}/giphy`,
      apiKey === undefined ? { rating } : { apiKey, rating },
    ),
  listInvites: (serverId: string) => req<ServerInvite[]>('GET', `/api/servers/${serverId}/invites`),
  createInvite: (serverId: string) => req<CreatedInvite>('POST', `/api/servers/${serverId}/invites`, {}, { noTimeout: true }),
  revokeInvite: (serverId: string, inviteId: string) =>
    req<void>('DELETE', `/api/servers/${serverId}/invites/${inviteId}`),
  createServer: (name: string, idempotencyKey?: string) =>
    req<Server>('POST', '/api/servers', { name }, { idempotencyKey, noTimeout: !idempotencyKey }),
  joinServer: (token: string) => req<Server>('POST', '/api/servers/join', { token }),

  rooms: (serverId: string) => req<Room[]>('GET', `/api/servers/${serverId}/rooms`),
  serverCalls: (serverId: string) => req<{ calls: CallState[] }>('GET', `/api/servers/${serverId}/calls`),
  roomCall: (roomId: string) => req<CallState>('GET', `/api/rooms/${roomId}/call`),
  joinCall: (roomId: string, clientId: string, joinAnyway = false) =>
    req<CallJoinResult>('POST', `/api/rooms/${roomId}/call/join`, { clientId, joinAnyway }, { noTimeout: true }),
  leaveCall: (roomId: string, ticketId?: string) =>
    req<CallState>('POST', `/api/rooms/${roomId}/call/leave`, ticketId ? { ticketId } : {}),
  startCallShare: (roomId: string) => req<CallState>('POST', `/api/rooms/${roomId}/call/share/start`, {}),
  stopCallShare: (roomId: string) => req<CallState>('POST', `/api/rooms/${roomId}/call/share/stop`, {}),
  extendCall: (roomId: string) => req<CallState>('POST', `/api/rooms/${roomId}/call/extend`, {}),
  createRoom: (serverId: string, name: string, visibility: string, idempotencyKey?: string) =>
    req<Room>('POST', `/api/servers/${serverId}/rooms`, { name, visibility }, { idempotencyKey, noTimeout: !idempotencyKey }),
  searchServer: (
    serverId: string,
    opts: { q: string; roomId?: string; sender?: string; after?: string; before?: string; limit?: number },
    signal?: AbortSignal,
  ) => {
    const p = new URLSearchParams()
    p.set('q', opts.q)
    if (opts.roomId) p.set('roomId', opts.roomId)
    if (opts.sender) p.set('sender', opts.sender)
    if (opts.after) p.set('after', opts.after)
    if (opts.before) p.set('before', opts.before)
    if (opts.limit) p.set('limit', String(opts.limit))
    return req<{ hits: SearchHit[] }>('GET', `/api/servers/${serverId}/search?${p.toString()}`, undefined, signal)
  },
  async uploadMyAvatar(file: File): Promise<User> {
    const fd = new FormData()
    fd.append('file', file)
    return uploadFormDataWithProgress<User>('/api/me/avatar', fd)
  },
  deleteMyAvatar: () => req<User>('DELETE', '/api/me/avatar'),
  updateServerMemberRole: (serverId: string, userId: string, role: 'admin' | 'moderator' | 'member') =>
    req<ServerMember>('PATCH', `/api/servers/${serverId}/members/${userId}/role`, { role }),
  roomMembers: (roomId: string) => req<RoomMembersResponse>('GET', `/api/rooms/${roomId}/members`),
  addRoomMember: (roomId: string, userId: string) =>
    req<RoomMembersResponse>('POST', `/api/rooms/${roomId}/members`, { userId }),
  removeRoomMember: (roomId: string, userId: string) =>
    req<void>('DELETE', `/api/rooms/${roomId}/members/${userId}`),
  addRoomPersona: (roomId: string, personaId: string) =>
    req<RoomMembersResponse>('POST', `/api/rooms/${roomId}/personas`, { personaId }),
  removeRoomPersona: (roomId: string, personaId: string) =>
    req<void>('DELETE', `/api/rooms/${roomId}/personas/${personaId}`),
  updateRoomWork: (
    roomId: string,
    patch: { roomKind?: 'people' | 'working'; durationHours?: number; extendHours?: number; workingPaused?: boolean; peopleOnly?: boolean },
  ) => req<Room>('PATCH', `/api/rooms/${roomId}/work`, patch),
  roomUsage: (roomId: string) => req<RoomUsage>('GET', `/api/rooms/${roomId}/usage`),

  registry: (serverId: string) => req<RegistryMember[]>('GET', `/api/servers/${serverId}/registry`),
  personas: (serverId: string) => req<Persona[]>('GET', `/api/servers/${serverId}/personas`),
  createPersona: (serverId: string, displayName: string, hostRef: string, idempotencyKey?: string) =>
    req<Persona>('POST', `/api/servers/${serverId}/personas`, { displayName, hostRef }, { idempotencyKey, noTimeout: !idempotencyKey }),
  mintKey: (personaId: string, label?: string) =>
    req<{ key: string; personaId: string }>('POST', `/api/personas/${personaId}/keys`, { label }, { noTimeout: true }),
  grantPersona: (personaId: string, roomId: string, opts?: { writeMode?: WriteMode; respondPolicy?: string | null }) =>
    req<{ personaId: string; roomId: string } & Partial<PersonaRoomGrant>>('POST', `/api/personas/${personaId}/grants`, { roomId, ...opts }),
  updatePersonaGrant: (personaId: string, roomId: string, patch: { writeMode?: WriteMode; respondPolicy?: string | null }) =>
    req<PersonaRoomGrant>('PATCH', `/api/personas/${personaId}/grants/${roomId}`, patch),

  // AXR2 — persona management (owner or server admin).
  personaGrants: (personaId: string) => req<Room[]>('GET', `/api/personas/${personaId}/grants`),
  revokeGrant: (personaId: string, roomId: string) =>
    req<void>('DELETE', `/api/personas/${personaId}/grants/${roomId}`),
  personaKeys: (personaId: string) => req<PersonaKey[]>('GET', `/api/personas/${personaId}/keys`),
  revokeKey: (personaId: string, keyId: string) =>
    req<void>('DELETE', `/api/personas/${personaId}/keys/${keyId}`),
  setPersonaDM: (personaId: string, dmEnabled: boolean) =>
    req<Persona>('PATCH', `/api/personas/${personaId}`, { dmEnabled }),
  setPersonaRespondPolicy: (personaId: string, respondPolicy: string) =>
    req<Persona>('PATCH', `/api/personas/${personaId}`, { respondPolicy }),
  setPersonaPaused: (personaId: string, paused: boolean) =>
    req<Persona>('PATCH', `/api/personas/${personaId}/pause`, { paused }),
  deletePersona: (personaId: string) => req<void>('DELETE', `/api/personas/${personaId}`),

  // Build / version check (detects newer deploys for quiet reload prompt).
  version: () => req<{ build: string; version?: string }>('GET', '/api/version'),

  // DH-1 — slash command registry (drives the composer autocomplete).
  commands: () => req<Command[]>('GET', '/api/commands'),

  // REM-3 — mention notifications.
  async notifications(): Promise<Notification[]> {
    const bound = createBoundSignal({})
    try {
      const res = await fetch('/api/notifications', { method: 'GET', credentials: 'include', signal: bound.signal })
      if (!res.ok) {
        const msg = await res.json().catch(() => ({ error: res.statusText }))
        const err = new Error(msg.error || `request failed (${res.status})`) as ApiError
        err.status = res.status
        err.data = msg
        throw err
      }
      const hdr = res.headers.get('X-Unread-Count')
      const count = hdr !== null && /^\d+$/.test(hdr.trim()) ? Number(hdr.trim()) : null
      const list = (await res.json()) as Notification[]
      if (Array.isArray(list)) {
        notificationsUnreadByList.set(list, count)
      }
      return list
    } catch (e) {
      if (bound.didTimeout()) throw makeTimeoutError(READ_TIMEOUT_MSG)
      throw e
    } finally {
      bound.cleanup()
    }
  },
  readNotifications: (ids?: string[]) =>
    req<void>('POST', '/api/notifications/read', ids?.length ? { ids } : {}),
  roomNotificationPref: (roomId: string) =>
    req<RoomNotificationPref>('GET', `/api/rooms/${roomId}/notifications`),
  setRoomNotificationPref: (roomId: string, mode: 'called' | 'silent') =>
    req<RoomNotificationPref>('PUT', `/api/rooms/${roomId}/notifications`, { mode }),
  meOpen: (serverId?: string) =>
    req<OpenBoard>('GET', serverId ? `/api/me/open?server=${encodeURIComponent(serverId)}` : '/api/me/open'),
  listRoomCards: (roomId: string, limit = 50) =>
    req<{ cards: CardView[] }>('GET', `/api/rooms/${roomId}/cards?limit=${limit}`),
  answerCard: (cardId: string, rev: number, choice: string | null, note: string, seenAnswerAt = '') =>
    req<CardView>('POST', `/api/cards/${cardId}/answer`, { rev, choice, note, seenAnswerAt }),
  undoCardAnswer: (cardId: string, rev: number, seenAnswerAt?: string) => {
    const qs = new URLSearchParams({ rev: String(rev) })
    if (seenAnswerAt !== undefined) qs.set('seenAnswerAt', seenAnswerAt)
    return req<CardView>('DELETE', `/api/cards/${cardId}/answer?${qs.toString()}`)
  },

  messages: (roomId: string) => req<Message[]>('GET', `/api/rooms/${roomId}/messages`),
  roomMessagesAround: (roomId: string, messageId: string) =>
    req<AroundMessagesResponse>('GET', `/api/rooms/${roomId}/messages/around/${messageId}`),
  editRoomMessage: (roomId: string, messageId: string, body: string, expectedEditedAt?: string) =>
    req<Message>(
      'PATCH',
      `/api/rooms/${roomId}/messages/${messageId}`,
      expectedEditedAt !== undefined ? { body, expectedEditedAt } : { body },
    ),
  deleteRoomMessage: (roomId: string, messageId: string) =>
    req<Message>('DELETE', `/api/rooms/${roomId}/messages/${messageId}`),
  listRoomPins: (roomId: string) =>
    req<{ pins: RoomPin[]; limit: number }>('GET', `/api/rooms/${roomId}/pins`),
  pinMessage: (roomId: string, messageId: string) =>
    req<RoomPin>('POST', `/api/rooms/${roomId}/pins`, { messageId }),
  unpinMessage: (roomId: string, messageId: string) =>
    req<void>('DELETE', `/api/rooms/${roomId}/pins/${messageId}`),

  // Channel file attachments.
  filesHealth: () => req<{ available: boolean }>('GET', '/api/files/health'),
  async uploadFiles(roomId: string, files: File[], idempotencyKey?: string): Promise<{ attachments: Attachment[]; warnings?: string[] }> {
    const fd = new FormData()
    for (const f of files) fd.append('files', f)
    return uploadFormDataWithProgress<{ attachments: Attachment[]; warnings?: string[] }>(
      `/api/rooms/${roomId}/files`,
      fd,
      { idempotencyKey, noTimeout: !idempotencyKey },
    )
  },
  removeFile: (id: string) => req<{ attachmentId: string; removedAt: string }>('DELETE', `/api/files/${id}`),
  listPictureNotes: (roomId: string, attachmentId: string) =>
    req<{ picture?: PictureInfo; notes: PictureNote[] }>('GET', `/api/rooms/${roomId}/attachments/${attachmentId}/notes`),
  createPictureNote: (roomId: string, attachmentId: string, xPct: number, yPct: number, body: string, idempotencyKey?: string) =>
    req<{ note: PictureNote; message: Message }>(
      'POST',
      `/api/rooms/${roomId}/attachments/${attachmentId}/notes`,
      { xPct, yPct, body },
      { idempotencyKey, noTimeout: !idempotencyKey },
    ),
  // Verify a restored waiting attachment still exists on the server. Uses GET
  // (aborting immediately after headers for non-thumbnails) because the file
  // route streams the body on any 200 response.
  async checkFileExists(url: string): Promise<'ok' | 'gone' | 'unknown'> {
    const isThumb = url.endsWith('/thumb')
    const ac = typeof AbortController !== 'undefined' ? new AbortController() : null
    const bound = createBoundSignal({ signal: ac?.signal })
    try {
      const res = await fetch(url, {
        method: 'GET',
        credentials: 'include',
        signal: bound.signal,
      })
      if (res.status === 404 || res.status === 410 || res.status === 403) return 'gone'
      if (res.ok) {
        if (!isThumb && ac) {
          try { await res.body?.cancel?.() } catch { /* ignore */ }
          ac.abort()
        }
        return 'ok'
      }
      return 'unknown'
    } catch {
      return 'unknown'
    } finally {
      bound.cleanup()
    }
  },

  // Server-scoped custom emoji.
  listCustomEmoji: (serverId: string) => req<CustomEmojiListResponse>('GET', `/api/servers/${serverId}/emoji`),
  setCustomEmojiPolicy: (serverId: string, policy: 'members' | 'owner_admin') =>
    req<{ policy: 'members' | 'owner_admin' }>('PUT', `/api/servers/${serverId}/emoji/policy`, { policy }),
  async uploadCustomEmoji(serverId: string, name: string, file: File, idempotencyKey?: string): Promise<CustomEmoji> {
    const fd = new FormData()
    fd.append('name', name)
    fd.append('file', file)
    return uploadFormDataWithProgress<CustomEmoji>(
      `/api/servers/${serverId}/emoji`,
      fd,
      { idempotencyKey, noTimeout: !idempotencyKey },
    )
  },
  deleteCustomEmoji: (serverId: string, emojiId: string) =>
    req<{ id: string; name: string }>('DELETE', `/api/servers/${serverId}/emoji/${emojiId}`),

  // AXR3 — direct messages.
  listDMs: () => req<DMSummary[]>('GET', '/api/dms'),
  openDMWithPersona: (personaId: string) =>
    req<DMSummary>('POST', '/api/dms', { kind: 'user_persona', personaId }),
  openDMWithUser: (serverId: string, userId: string) =>
    req<DMSummary>('POST', '/api/dms', { kind: 'user_user', serverId, userId }),
  dmMessages: (dmId: string) => req<Message[]>('GET', `/api/dms/${dmId}/messages`),
  dmMessagesAround: (dmId: string, messageId: string) =>
    req<AroundMessagesResponse>('GET', `/api/dms/${dmId}/messages/around/${messageId}`),
  editDMMessage: (dmId: string, messageId: string, body: string, expectedEditedAt?: string) =>
    req<Message>(
      'PATCH',
      `/api/dms/${dmId}/messages/${messageId}`,
      expectedEditedAt !== undefined ? { body, expectedEditedAt } : { body },
    ),
  deleteDMMessage: (dmId: string, messageId: string) =>
    req<Message>('DELETE', `/api/dms/${dmId}/messages/${messageId}`),
  deleteDM: (dmId: string) => req<void>('DELETE', `/api/dms/${dmId}`),
  getThread: (roomId: string, messageId: string, limit = 100) =>
    req<ThreadResponse>('GET', `/api/rooms/${roomId}/threads/${encodeURIComponent(messageId)}?limit=${limit}`),

  // DH-4 — character sheets (proxied to the dnd-tools service; the API key
  // stays server-side).
  dndRoomCharacters: (roomId: string) =>
    req<{ campaign: string; characters: DndCharacter[] }>('GET', `/api/dnd/rooms/${roomId}/characters`),
  dndMyCharacter: (roomId: string) => req<DndCharacter>('GET', `/api/dnd/rooms/${roomId}/me`),
  dndCharacter: (roomId: string, name: string) =>
    req<DndCharacter>('GET', `/api/dnd/rooms/${roomId}/characters/${encodeURIComponent(name)}`),
  dndPatchCharacter: (roomId: string, name: string, patch: Partial<DndCharacter>) =>
    req<DndCharacter>('PATCH', `/api/dnd/rooms/${roomId}/characters/${encodeURIComponent(name)}`, patch),
  dndRoomCampaign: (roomId: string) =>
    req<{ campaign: string }>('GET', `/api/dnd/rooms/${roomId}/campaign`),
  dndCampaigns: () => req<{ id: number; name: string; status: string; room_id: string }[]>('GET', '/api/dnd/campaigns'),
  dndBindCampaign: (roomId: string, campaign: string) =>
    req<{ campaign: string }>('PUT', `/api/dnd/rooms/${roomId}/campaign`, { campaign }),

  // One-button agent connect (short code + number match + live status).
  attachLookup: (shortCode: string) =>
    req<AttachLookupResponse>('POST', '/api/attach/lookup', { shortCode }),
  attachApprove: (body: {
    requestId: string
    serverId: string
    personaName: string
    roomIds: string[]
    roomGrants?: Record<string, AttachRoomGrantInput>
    tappedNumber?: number
    noneOfThese?: boolean
  }) => req<AttachApproveResponse>('POST', '/api/attach/approve', body),
  attachStatus: (requestId: string) =>
    req<AttachStatusResponse>('GET', `/api/attach/status/${encodeURIComponent(requestId)}`),

  // Tasks with a goal.
  listRoomTasks: (roomId: string, limit = 50) =>
    req<{ tasks: TaskView[] }>('GET', `/api/rooms/${roomId}/tasks?limit=${limit}`),
  getTask: (taskId: string) => req<TaskView>('GET', `/api/tasks/${taskId}`),
  createRoomTask: (roomId: string, input: CreateTaskInput, idempotencyKey?: string) =>
    req<TaskView>('POST', `/api/rooms/${roomId}/tasks`, input, { idempotencyKey, noTimeout: !idempotencyKey }),
  setTaskGoal: (taskId: string, input: TaskGoalInput) =>
    req<TaskView>('PUT', `/api/tasks/${taskId}/goal`, input),
  redactTaskGoal: (taskId: string, goalVersion: number, reason = '') =>
    req<TaskView>('POST', `/api/tasks/${taskId}/goal/redact`, { goalVersion, reason }),
  deleteTask: (taskId: string) =>
    req<TaskView>('DELETE', `/api/tasks/${taskId}`),
  promiseTask: (taskId: string, text: string) =>
    req<TaskView>('POST', `/api/tasks/${taskId}/promise`, { text }),
  releaseTaskPromise: (taskId: string, reason?: string) =>
    req<TaskView>('DELETE', `/api/tasks/${taskId}/promise`, reason ? { reason } : undefined),
  setTaskStuck: (taskId: string, stuck: boolean, reason?: string) =>
    req<TaskView>('POST', `/api/tasks/${taskId}/stuck`, { stuck, reason: reason ?? '' }),
  submitTaskHandin: (taskId: string, input: TaskHandinInput, idempotencyKey?: string) =>
    req<TaskView>('POST', `/api/tasks/${taskId}/handin`, input, { idempotencyKey, noTimeout: !idempotencyKey }),
  checkTask: (taskId: string, input: TaskCheckInput, idempotencyKey?: string) =>
    req<TaskView>('POST', `/api/tasks/${taskId}/check`, input, { idempotencyKey, noTimeout: !idempotencyKey }),

  // Shared page ("What we're building") — linked boards step 1.
  sharedPage: (serverId: string) =>
    req<SharedPageView>('GET', `/api/servers/${serverId}/shared-lines`),
  voteSharedTrial: (serverId: string, choice: 'keep') =>
    req<SharedPageView>('POST', `/api/servers/${serverId}/shared-lines/trial`, { choice }),
  stopSharedPage: (serverId: string) =>
    req<SharedPageView>('POST', `/api/servers/${serverId}/shared-lines/stop`, {}),
  listSharedLineKeys: (serverId: string) =>
    req<{ keys: SharedLineKey[] }>('GET', `/api/servers/${serverId}/shared-lines/keys`),
  createSharedLineKey: (serverId: string, teamName: string) =>
    req<{ key: SharedLineKey; secret: string }>('POST', `/api/servers/${serverId}/shared-lines/keys`, { teamName }, { noTimeout: true }),
  revokeSharedLineKey: (serverId: string, keyId: string) =>
    req<void>('DELETE', `/api/servers/${serverId}/shared-lines/keys/${keyId}`),

  // Channel room scenes (live presence, chairs, layers, places).
  getRoomScene: (roomId: string) =>
    req<RoomSceneResponse>('GET', `/api/rooms/${roomId}/scene`),
  getRoomSceneChair: (roomId: string) =>
    req<OpenBoard>('GET', `/api/rooms/${roomId}/scene/chair`),
  putRoomScene: (roomId: string, scene: SceneDefinition) =>
    req<RoomSceneResponse>('PUT', `/api/rooms/${roomId}/scene`, scene),
  deleteRoomScene: (roomId: string) =>
    req<{ exists: boolean }>('DELETE', `/api/rooms/${roomId}/scene`),
  sitRoomSceneChair: (roomId: string, chair: string) =>
    req<{ chairs: ChairSeat[]; here: ScenePerson[] }>('POST', `/api/rooms/${roomId}/scene/sit`, { chair }),
  standRoomSceneChair: (roomId: string) =>
    req<{ chairs: ChairSeat[]; here: ScenePerson[] }>('POST', `/api/rooms/${roomId}/scene/stand`),
  listSceneTables: (roomId: string) =>
    req<{ tables: SceneTableSummary[] }>('GET', `/api/rooms/${roomId}/scene/tables`),
  getSceneTable: (roomId: string, table: string) =>
    req<SceneTableDetail>('GET', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}`),
  addSceneTableItem: (roomId: string, table: string, refKind: 'picture' | 'question' | 'task', refId: string) =>
    req<{ item: SceneTableItem }>('POST', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/items`, { refKind, refId }),
  removeSceneTableItem: (roomId: string, table: string, itemId: string) =>
    req<{ item: SceneTableItem }>('DELETE', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/items/${encodeURIComponent(itemId)}`),
  createSceneStickyNote: (
    roomId: string,
    table: string,
    body: { text: string; saidByKind?: 'human' | 'persona'; saidById?: string; sourceMessage?: string },
    idempotencyKey?: string,
  ) =>
    req<{ note: SceneStickyNote }>(
      'POST',
      `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/notes`,
      body,
      { idempotencyKey, noTimeout: !idempotencyKey },
    ),
  confirmSceneStickyNote: (roomId: string, table: string, noteId: string, version: number) =>
    req<{ note: SceneStickyNote }>('POST', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/notes/${encodeURIComponent(noteId)}/confirm`, { version }),
  updateSceneStickyNote: (roomId: string, table: string, noteId: string, text: string, version?: number) =>
    req<{ note: SceneStickyNote }>('PATCH', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/notes/${encodeURIComponent(noteId)}`, version ? { text, version } : { text }),
  removeSceneStickyNote: (roomId: string, table: string, noteId: string) =>
    req<{ note: SceneStickyNote }>('DELETE', `/api/rooms/${roomId}/scene/tables/${encodeURIComponent(table)}/notes/${encodeURIComponent(noteId)}`),

  // Server-backed per-user channel read marks and capped unread counts.
  serverUnreads: (serverId: string) =>
    req<{ rooms: RoomUnread[] }>('GET', `/api/servers/${serverId}/unread`),
  initServerReadMarks: (serverId: string, legacyMarks: Record<string, string>) =>
    req<{ rooms: RoomUnread[] }>('POST', `/api/servers/${serverId}/read-marks/init`, { legacyMarks }),
  async markRoomRead(
    roomId: string,
    body: { messageId?: string; messageNum?: number },
    opts?: { keepalive?: boolean },
  ): Promise<RoomUnread> {
    const bound = createBoundSignal({ noTimeout: Boolean(opts?.keepalive) })
    try {
      const res = await fetch(`/api/rooms/${roomId}/read`, {
        method: 'PUT',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
        keepalive: opts?.keepalive,
        signal: bound.signal,
      })
      if (!res.ok) {
        const msg = await res.json().catch(() => ({ error: res.statusText }))
        const err = new Error(msg.error || `request failed (${res.status})`) as ApiError
        err.status = res.status
        err.data = msg
        throw err
      }
      return (await res.json()) as RoomUnread
    } catch (e) {
      if (bound.didTimeout()) throw makeTimeoutError(UNCERTAIN_SAVE_TIMEOUT_MSG)
      throw e
    } finally {
      bound.cleanup()
    }
  },
}
