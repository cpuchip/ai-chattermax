// The app store: a reactive singleton wiring the REST api + the gateway client
// into view state. Components read `state` and call `actions`.
import { reactive } from 'vue'
import { api, type Attachment, type Command, type DndCharacter, type GifSendItem, type GiphyConfig, type InitiativeRound, type PictureNote, type SubPersona, type User, type Server, type Room, type Persona, type Message, type Notification, type Participant, type RegistryMember, type DMSummary } from './api'
import { Gateway } from './gateway'
import { useCharacterPanel } from './composables/useCharacterPanel'
import { invalidateCustomEmojiCache, loadCustomEmoji } from './lib/customEmoji'
import {
  clearAllDeviceDrafts,
  EXPIRED_PICTURE_MESSAGE,
  loadAllUserDrafts,
  parseChannelDraftValue,
  parseDraftKey,
  saveChannelDraft,
} from './lib/drafts'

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
  roster: Record<string, Participant[]>
  typing: Record<string, Record<string, number>> // channel → who → expiry ms
  typingPersonas: Record<string, Record<string, number>> // channel → personaId → expiry ms
  notifications: Notification[]
  commands: Command[]
  initiative: Record<string, InitiativeRound | undefined> // channel → active round
  cast: Record<string, SubPersona[]> // channel → cast members (DH-2)
  dndCharacters: Record<string, DndCharacter[]> // room → campaign roster (DH-4 HP chips)
  dndCampaign: Record<string, string> // room → bound campaign name ('' = D&D off)
  filesEnabled: boolean
  filesAvailable: boolean
  bridgeEnabled: boolean
  drafts: Record<string, string>
  pendingAttachments: Record<string, Attachment[]>
  expiredPictureNotice: Record<string, string>
  activePicture: { roomId: string; messageId: string; sender: string; attachment: Attachment; selectNoteId?: string } | null
  pictureNotes: Record<string, PictureNote[]>
  pendingComposerFocus: boolean
  giphy: GiphyConfig
  error: string
  ui: { drawer: boolean; rosterOpen: boolean; view: 'chat' | 'settings' | 'alerts' | 'bridge' }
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
  roster: {},
  typing: {},
  typingPersonas: {},
  notifications: [],
  commands: [],
  initiative: {},
  cast: {},
  dndCharacters: {},
  dndCampaign: {},
  filesEnabled: false,
  filesAvailable: false,
  bridgeEnabled: false,
  drafts: {},
  pendingAttachments: {},
  expiredPictureNotice: {},
  activePicture: null,
  pictureNotes: {},
  pendingComposerFocus: false,
  giphy: { enabled: false, apiKey: '', rating: 'g' },
  error: '',
  ui: { drawer: false, rosterOpen: false, view: 'chat' },
})

let gateway: Gateway | null = null
let sendErrorTimer: ReturnType<typeof setTimeout> | undefined
let lastVersionCheckMs = 0
let visibilityHooked = false
let draftStorageHooked = false
const verifiedAttachmentIds = new Set<string>()
const pendingVerifications = new Map<string, Promise<void>>()

function onDraftStorageEvent(e: StorageEvent) {
  if (e.key === null) {
    state.drafts = {}
    state.pendingAttachments = {}
    state.expiredPictureNotice = {}
    verifiedAttachmentIds.clear()
    return
  }
  if (!state.me) return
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

function ensureGateway() {
  if (gateway) return
  if (!visibilityHooked && typeof document !== 'undefined') {
    visibilityHooked = true
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') void checkServerVersion()
    })
  }
  let hadConnected = false
  gateway = new Gateway({
    onReady: (_who, version) => {
      noteServerVersion(version)
    },
    onStatus: (c) => {
      state.connected = c
      if (c) {
        state.restarting = false
        state.restartNote = ''
        if (hadConnected) {
          invalidateCustomEmojiCache()
          if (state.filesEnabled && state.currentServerId) {
            void loadCustomEmoji(state.currentServerId, true)
          }
          if (state.activePicture) {
            void actions.refreshActivePictureNotes()
          }
        }
        hadConnected = true
      }
    },
    onNotice: (n) => {
      if (n.code === 'restarting') {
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
      // Remove any trailing optimistic local message that the server refused.
      const ch = state.currentDMId || state.currentRoomId
      const list = state.messages[ch]
      if (list && list.length && list[list.length - 1].id.startsWith('local-')) {
        list.pop()
      }
      state.sendError = msg
      if (sendErrorTimer) clearTimeout(sendErrorTimer)
      sendErrorTimer = setTimeout(() => { state.sendError = '' }, 6000)
    },
    onHistory: (ch, msgs) => { state.messages[ch] = msgs },
    onMessage: (ch, msg) => {
      const list = (state.messages[ch] ||= [])
      // Reconcile optimistic own echo: replace matching local-* message with the
      // authoritative server message (carrying its real id, #num, and replyTo).
      if (state.me && msg.senderId === state.me.id) {
        const localIdx = list.findIndex((m) => m.id.startsWith('local-') && m.body === msg.body)
        if (localIdx !== -1) {
          list.splice(localIdx, 1, msg)
          return
        }
        if (list.some((m) => m.id === msg.id)) return
      }
      list.push(msg)
      // A real message from a sender clears their "typing…" immediately.
      if (state.typing[ch]) delete state.typing[ch][msg.sender]
      if (msg.senderKind === 'persona' && state.typingPersonas[ch]) delete state.typingPersonas[ch][msg.senderId]
      // DH-4: command results that change sheets refresh the HP chips.
      if (/^(🩸|💚|⚔️|✨|📼|▶️)/u.test(msg.body)) actions.loadDndRoster(ch)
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
    onReaction: (ch, messageId, emoji, op, who) => {
      const msg = state.messages[ch]?.find((m) => m.id === messageId)
      if (!msg) return
      const rs = msg.reactions ||= []
      const i = rs.findIndex((r) => r.emoji === emoji && r.reactorId === who.id)
      if (op === 'add' && i === -1) rs.push({ emoji, reactorId: who.id, reactor: who.name, reactorKind: who.kind })
      if (op === 'remove' && i !== -1) rs.splice(i, 1)
    },
    onNotification: (n) => { state.notifications.unshift(n) },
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
    state.loading = true
    try {
      const cfg = await api.config()
      state.authMode = cfg.authMode
      state.filesEnabled = !!cfg.filesEnabled
      state.filesAvailable = !!cfg.filesEnabled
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
      state.pendingAttachments = {}
      return
    }
    const stored = loadAllUserDrafts(state.me.id)
    state.drafts = stored.text
    state.pendingAttachments = stored.pending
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
    try { await api.logout() } catch { /* ignore */ }
    gateway?.close(); gateway = null
    state.me = null
    state.servers = []; state.rooms = []; state.personas = []; state.registry = []; state.dms = []
    state.currentServerId = ''; state.currentRoomId = ''; state.currentDMId = ''
    state.drafts = {}; state.pendingAttachments = {}; state.expiredPictureNotice = {}; state.pendingComposerFocus = false
    state.activePicture = null; state.pictureNotes = {}
    verifiedAttachmentIds.clear()
    pendingVerifications.clear()
    clearAllDeviceDrafts()
    state.messages = {}; state.roster = {}
    state.bridgeEnabled = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  },

  async afterAuth() {
    ensureGateway()
    this.hydrateDrafts()
    state.servers = await api.servers()
    try { state.notifications = await api.notifications() } catch { state.notifications = [] }
    try { state.commands = await api.commands() } catch { state.commands = [] }
    this.checkFilesHealth()
    // Invite link: chat.ibeco.me/?join=<token> auto-joins that server.
    const joinTok = new URLSearchParams(location.search).get('join')
    if (joinTok) {
      try { await this.joinByToken(joinTok) } catch { /* invalid/expired */ }
      history.replaceState({}, '', location.pathname)
      if (state.currentServerId) return
    }
    // Sticky server: restore the last server selected on this device, if you're
    // still a member; otherwise fall back to the first server.
    const remembered = localStorage.getItem('cm.lastServerId')
    const pick = (remembered && state.servers.some(s => s.id === remembered))
      ? remembered
      : state.servers[0]?.id
    if (pick) await this.selectServer(pick)
  },

  async selectServer(id: string) {
    state.currentServerId = id
    try { localStorage.setItem('cm.lastServerId', id) } catch { /* private mode */ }
    state.currentServerToken = ''
    state.currentDMId = ''
    state.bridgeEnabled = false
    if (state.ui.view === 'bridge') state.ui.view = 'chat'
    state.rooms = await api.rooms(id)
    try { state.personas = await api.personas(id) } catch { state.personas = [] }
    try { state.registry = await api.registry(id) } catch { state.registry = [] }
    try { state.dms = await api.listDMs() } catch { state.dms = [] }
    try { state.currentServerToken = (await api.server(id)).joinToken ?? '' } catch { /* non-admin */ }
    void api.bridgeConfig(id)
      .then((cfg) => { if (state.currentServerId === id) state.bridgeEnabled = !!cfg.enabled })
      .catch(() => { if (state.currentServerId === id) state.bridgeEnabled = false })
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    void api.giphyConfig(id)
      .then((cfg) => { if (state.currentServerId === id) state.giphy = cfg })
      .catch(() => { if (state.currentServerId === id) state.giphy = { enabled: false, apiKey: '', rating: 'g' } })
    if (state.rooms.length) this.selectRoom(state.rooms[0].id)
    else state.currentRoomId = ''
  },

  async joinByToken(token: string) {
    const sv = await api.joinServer(token.trim())
    state.servers = await api.servers()
    await this.selectServer(sv.id)
    return sv
  },

  selectRoom(id: string) {
    state.currentRoomId = id
    state.currentDMId = ''
    state.activePicture = null
    gateway?.subscribe(id) // idempotent server-side; ensures presence + history
    state.ui.view = 'chat'
    state.ui.drawer = false
    this.loadDndRoster(id)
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
    state.currentDMId = id
    state.activePicture = null
    gateway?.subscribe(id)
    state.ui.view = 'chat'
    state.ui.drawer = false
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

  async deletePersona(id: string) {
    await api.deletePersona(id)
    state.personas = state.personas.filter((p) => p.id !== id)
    try { state.registry = await api.registry(state.currentServerId) } catch { /* ignore */ }
  },

  async deleteDM(id: string) {
    await api.deleteDM(id)
    state.dms = state.dms.filter((d) => d.id !== id)
    delete state.messages[id]
    delete state.drafts[id]
    delete state.pendingAttachments[id]
    delete state.expiredPictureNotice[id]
    this.persistChannelDraft(id)
    if (state.currentDMId === id) {
      state.currentDMId = ''
      if (state.rooms.length) this.selectRoom(state.rooms[0].id)
    }
  },

  // REM-3 — mention alerts + mood.
  unreadCount(): number { return state.notifications.filter((n) => !n.readAt).length },
  openAlerts() { state.ui.view = 'alerts'; state.ui.drawer = false; state.activePicture = null },
  async openNotification(n: Notification) {
    if (!n.readAt) {
      n.readAt = new Date().toISOString()
      try { await api.readNotifications([n.id]) } catch { /* ignore */ }
    }
    if (state.rooms.some((r) => r.id === n.roomId)) this.selectRoom(n.roomId)
  },
  async markAllAlertsRead() {
    const now = new Date().toISOString()
    for (const n of state.notifications) if (!n.readAt) n.readAt = now
    try { await api.readNotifications() } catch { /* ignore */ }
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
  closeDrawers() { state.ui.drawer = false; state.ui.rosterOpen = false },
  openSettings() { state.ui.view = 'settings'; state.ui.drawer = false; state.activePicture = null },
  openBridge() {
    if (!state.bridgeEnabled) return
    state.ui.view = 'bridge'
    state.ui.drawer = false
    state.activePicture = null
  },
  openChat() { state.ui.view = 'chat' },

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
  async addPictureNote(roomId: string, attachmentId: string, xPct: number, yPct: number, body: string): Promise<PictureNote> {
    const res = await api.createPictureNote(roomId, attachmentId, xPct, yPct, body)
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
  toggleReaction(messageId: string, emoji: string) {
    const ch = state.currentDMId || state.currentRoomId
    if (!ch || !state.me || messageId.startsWith('local-')) return
    const msg = state.messages[ch]?.find((m) => m.id === messageId)
    if (!msg) return
    const rs = msg.reactions ||= []
    const i = rs.findIndex((r) => r.emoji === emoji && r.reactorId === state.me!.id)
    const op = i === -1 ? 'add' : 'remove'
    if (op === 'add') rs.push({ emoji, reactorId: state.me.id, reactor: state.me.displayName, reactorKind: 'human' })
    else rs.splice(i, 1)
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

  async uploadFiles(files: File[], targetRoomId?: string) {
    const roomId = targetRoomId || state.currentRoomId
    if (!roomId || (!targetRoomId && state.currentDMId)) {
      throw new Error('Files can only be shared in channels.')
    }
    try {
      const res = await api.uploadFiles(roomId, files)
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

  send(body: string, attachmentIds?: string[], gifs?: GifSendItem[]) {
    const ch = state.currentDMId || state.currentRoomId
    const hasAtts = !!(attachmentIds && attachmentIds.length)
    const hasGifs = !!(gifs && gifs.length)
    if (!ch || (!body.trim() && !hasAtts && !hasGifs) || !state.me) return
    // /char is a client command: it opens the sheet panel, posts nothing.
    const charCmd = body.trim().match(/^\/char(?:\s+(.+))?$/i)
    if (charCmd) {
      if (state.currentRoomId) useCharacterPanel().open(state.currentRoomId, charCmd[1]?.trim() || undefined)
      return
    }
    const rep = state.replyTarget && state.replyTarget.channel === ch ? state.replyTarget : null
    state.replyTarget = null
    // Optimistic insert + echo:true so the server replaces local-* with the
    // authoritative id/#num right away. Messages with attachments or GIFs wait
    // for the authoritative echo with resolved URLs/ids instead of duplicating.
    if (!body.startsWith('/') && !hasAtts && !hasGifs) {
      ;(state.messages[ch] ||= []).push({
        id: 'local-' + Date.now(), senderId: state.me.id,
        sender: state.me.displayName, senderKind: 'human', body, ts: new Date().toISOString(),
        replyTo: rep ? { id: rep.id, num: rep.num ?? 0, sender: rep.sender, senderKind: 'human', quote: rep.quote } : undefined,
      })
    }
    gateway?.send(ch, body, attachmentIds, gifs, { replyTo: rep?.id, echo: true })
  },

  async createServer(name: string) {
    const sv = await api.createServer(name)
    state.servers.push(sv)
    await this.selectServer(sv.id)
  },

  async createRoom(name: string, visibility: string) {
    const r = await api.createRoom(state.currentServerId, name, visibility)
    state.rooms.push(r)
    this.selectRoom(r.id)
  },

  async createPersona(displayName: string, hostRef: string) {
    await api.createPersona(state.currentServerId, displayName, hostRef)
    state.personas = await api.personas(state.currentServerId)
    state.registry = await api.registry(state.currentServerId)
  },

  mintKey(personaId: string) {
    return api.mintKey(personaId)
  },

  currentRoom(): Room | undefined {
    return state.rooms.find((r) => r.id === state.currentRoomId)
  },
  currentServer(): Server | undefined {
    return state.servers.find((s) => s.id === state.currentServerId)
  },
}
