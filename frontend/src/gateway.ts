// Gateway client: one multiplexed WebSocket to /gateway. Reconnects with backoff
// and re-subscribes to the channels it had open.
import type { CallState, CardView, ChairSeat, DMSummary, GifSendItem, InitiativeRound, Message, Notification, Participant, PersonaRoomGrant, PictureNote, Room, RoomPin, RoomStop, ScenePerson, SubPersona, TaskView, ThreadSummary } from './api'
import type { ShipState } from './lib/ship'

export interface ServerNotice {
  code: string
  message: string
  channel?: string
  retryMs?: number
  names?: string[]
}

export interface GatewayHandlers {
  onReady?: (who: Participant, version?: string, bootId?: string) => void
  onMessage?: (channel: string, msg: Message) => void
  onMessageEdited?: (channel: string, msg: Message, changeSeq?: number) => void
  onMessageDeleted?: (channel: string, messageId: string, deletedAt: string, removedAttachmentIds?: string[], removedNoteIds?: string[], changeSeq?: number, threadRootId?: string, thread?: ThreadSummary | null) => void
  onHistory?: (channel: string, msgs: Message[], updated?: Message[], changeSeq?: number, changeOnly?: boolean) => void
  onPinsChanged?: (channel: string, pins: RoomPin[]) => void
  onPictureNoteUpdated?: (channel: string, attachmentId: string, note: PictureNote) => void
  onPictureNoteDeleted?: (channel: string, attachmentId: string, noteId: string) => void
  onPresenceSnapshot?: (channel: string, roster: Participant[]) => void
  onPresence?: (channel: string, state: string, who: Participant) => void
  onTyping?: (channel: string, who: string, stop?: boolean, whoId?: string, whoKind?: string) => void
  onPersonaStatus?: (channel: string, whoId: string, status: string, note: string, since: string) => void
  onReaction?: (channel: string, messageId: string, emoji: string, op: string, who: Participant, emojiName?: string) => void
  onNotification?: (n: Notification) => void
  onMood?: (channel: string, who: Participant) => void
  onInitiative?: (channel: string, round: InitiativeRound) => void
  onCast?: (channel: string, cast: SubPersona[]) => void
  onProgram?: (channel: string, op: string) => void
  onAttachmentRemoved?: (channel: string, messageId: string, attachmentId: string, removedAt: string) => void
  onPictureNote?: (channel: string, attachmentId: string, note: PictureNote) => void
  onCustomEmojiChanged?: (serverId: string) => void
  onUserAvatar?: (userId: string, avatarUrl: string) => void
  onRoomUpdated?: (channel: string, roomKind: 'people' | 'working', workingUntil?: string, workingPaused?: boolean, stops?: RoomStop[], workingPausedOrphan?: boolean, workRev?: number, peopleOnly?: boolean) => void
  onRoomAdded?: (room: Room) => void
  onDMAdded?: (dm: DMSummary, hasUnread: boolean) => void
  onDMDeleted?: (dmId: string) => void
  onRoomUnread?: (serverId: string, channel: string, op: 'add' | 'remove', messageNum: number) => void
  onRoomRead?: (serverId: string, channel: string, lastReadNum: number, lastReadId: string, unreadCount: number, countedToNum: number) => void
  onUnsubscribed?: (channel: string) => void
  onRoomMembersChanged?: (channel: string) => void
  onServerRolesChanged?: (serverId: string) => void
  onSharedLinesChanged?: (serverId: string) => void
  onPersonaPaused?: (
    personaId: string,
    paused: boolean,
    pausedByUserId?: string,
    pausedByName?: string,
    pausedByAdmin?: boolean,
  ) => void
  onPersonaGrant?: (personaId: string, roomId: string, grant: PersonaRoomGrant) => void
  onTaskChanged?: (channel: string, task: TaskView) => void
  onCardChanged?: (channel: string, card: CardView) => void
  onSceneState?: (channel: string, chairs: ChairSeat[], here: ScenePerson[]) => void
  onSceneUpdated?: (channel: string, hasScene: boolean) => void
  onSceneTableUpdated?: (channel: string, table: string) => void
  onShipState?: (serverId: string, state: ShipState) => void
  onShipKicked?: (serverId: string, reason: string) => void
  onShipAboard?: (serverId: string, count: number) => void
  onShipRejoin?: (serverId: string) => void
  onShipError?: (serverId: string, message: string) => void
  onCallState?: (channel: string, call: CallState) => void
  onCallKicked?: (channel: string, reason: string, message: string, ticketId?: string) => void
  onNotice?: (n: ServerNotice) => void
  onError?: (message: string) => void
  onStatus?: (connected: boolean) => void
}

export class Gateway {
  private ws: WebSocket | null = null
  private subs = new Set<string>()
  private changeSeqs = new Map<string, number>()
  private changeSyncPages = new Map<string, number>()
  private closedByUser = false
  private backoff = 500
  private nextRetryMs: number | null = null
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null
  private livenessTimer: ReturnType<typeof setTimeout> | null = null
  private livenessPromise: Promise<boolean> | null = null
  private livenessResolve: ((ok: boolean) => void) | null = null

  constructor(private handlers: GatewayHandlers) {}

  private resolveLiveness(ok: boolean) {
    if (this.livenessTimer !== null) {
      clearTimeout(this.livenessTimer)
      this.livenessTimer = null
    }
    const resolve = this.livenessResolve
    this.livenessResolve = null
    this.livenessPromise = null
    resolve?.(ok)
  }

  private clearTimers() {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer)
      this.reconnectTimer = null
    }
    if (this.livenessTimer !== null) {
      clearTimeout(this.livenessTimer)
      this.livenessTimer = null
    }
  }

  connect() {
    this.closedByUser = false
    this.clearTimers()
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    const ws = new WebSocket(`${proto}://${location.host}/gateway`)
    this.ws = ws
    ws.onopen = () => {
      if (this.ws !== ws) return
      this.backoff = 500
      this.nextRetryMs = null
      this.handlers.onStatus?.(true)
      for (const ch of this.subs) this.rawSubscribe(ch)
    }
    ws.onclose = () => {
      if (this.ws !== ws) return
      this.resolveLiveness(false)
      this.clearTimers()
      this.changeSyncPages.clear()
      this.handlers.onStatus?.(false)
      if (!this.closedByUser) {
        const baseDelay = this.nextRetryMs ?? this.backoff
        this.nextRetryMs = null
        this.backoff = Math.min(this.backoff * 2, 8000)
        const jitter = Math.floor(Math.random() * 1500)
        this.reconnectTimer = setTimeout(() => {
          this.reconnectTimer = null
          this.connect()
        }, baseDelay + jitter)
      }
    }
    ws.onmessage = (ev) => {
      if (this.ws !== ws) return
      this.resolveLiveness(true)
      this.handle(ev.data)
    }
  }

  close() {
    this.closedByUser = true
    this.resolveLiveness(false)
    this.clearTimers()
    this.ws?.close()
    this.ws = null
  }

  isCheckingLiveness(): boolean {
    return this.livenessPromise !== null
  }

  waitForLiveness(): Promise<boolean> {
    if (this.livenessPromise) return this.livenessPromise
    return Promise.resolve(this.ws?.readyState === WebSocket.OPEN)
  }

  /**
   * Verifies that the WebSocket survived mobile sleep/network changes and
   * refreshes the active channel's live presence roster. If no frame arrives
   * within timeoutMs, closes the half-open socket so normal reconnect runs.
   */
  checkLiveness(activeChannel?: string, timeoutMs = 4000) {
    if (this.closedByUser) return
    const ws = this.ws
    if (!ws || ws.readyState === WebSocket.CLOSED) {
      this.backoff = 500
      this.nextRetryMs = null
      this.connect()
      return
    }
    if (ws.readyState !== WebSocket.OPEN) return
    if (this.livenessTimer !== null) return
    this.livenessPromise = new Promise<boolean>((resolve) => {
      this.livenessResolve = resolve
    })
    this.rawSend({ type: 'ping', channel: activeChannel || '' })
    this.livenessTimer = setTimeout(() => {
      this.livenessTimer = null
      if (this.ws === ws && !this.closedByUser) {
        // Detach and reconnect immediately: on a half-open mobile TCP socket
        // ws.close() can stall waiting for a Close frame that never arrives.
        this.ws = null
        this.changeSyncPages.clear()
        this.handlers.onStatus?.(false)
        this.resolveLiveness(false)
        try { ws.close() } catch { /* ignore */ }
        this.backoff = 500
        this.nextRetryMs = null
        this.reconnectTimer = setTimeout(() => {
          this.reconnectTimer = null
          if (!this.closedByUser) this.connect()
        }, 1500)
      } else {
        this.resolveLiveness(false)
      }
    }, timeoutMs)
  }

  subscribe(channel: string) {
    this.subs.add(channel)
    this.rawSubscribe(channel)
  }

  unsubscribe(channel: string) {
    this.subs.delete(channel)
  }

  send(channel: string, body: string, attachmentIds?: string[], gifs?: GifSendItem[], opts?: { replyTo?: string; threadRootId?: string; echo?: boolean; spoken?: boolean; aboutCardId?: string }) {
    const frame: Record<string, unknown> = { type: 'message', channel, body }
    if (attachmentIds && attachmentIds.length) frame.attachmentIds = attachmentIds
    if (gifs && gifs.length) frame.gifs = gifs
    if (opts?.replyTo) frame.replyTo = opts.replyTo
    if (opts?.threadRootId) frame.threadRootId = opts.threadRootId
    if (opts?.echo) frame.echo = true
    if (opts?.spoken) frame.spoken = true
    if (opts?.aboutCardId) frame.aboutCardId = opts.aboutCardId
    this.rawSend(frame)
  }

  sendReaction(channel: string, messageId: string, emoji: string, op: 'add' | 'remove') {
    this.rawSend({ type: 'reaction', channel, messageId, emoji, op })
  }

  sendMood(mood: string) {
    this.rawSend({ type: 'mood', mood })
  }

  sendTyping(channel: string, stop = false) {
    const frame: Record<string, unknown> = { type: 'typing', channel }
    if (stop) frame.stop = true
    this.rawSend(frame)
  }

  sendSceneSit(channel: string, chair: string) {
    this.rawSend({ type: 'scene.sit', channel, chair })
  }

  sendSceneStand(channel: string) {
    this.rawSend({ type: 'scene.stand', channel })
  }

  sendSceneAway(channel: string, away: boolean) {
    this.rawSend({ type: 'scene.away', channel, away })
  }

  sendSceneFocus(channel: string) {
    this.rawSend({ type: 'scene.focus', channel })
  }

  sendShipJoin(serverId: string, win: string) {
    this.rawSend({ type: 'ship.join', serverId, win })
  }

  sendShipMe(serverId: string, win: string, at: string, e: [number, number, number] | null, y: number, p: number, front: boolean) {
    this.rawSend({ type: 'ship.me', serverId, win, at, e, y, p, front })
  }

  sendShipTable(serverId: string, what: string | null) {
    this.rawSend({ type: 'ship.table', serverId, what })
  }

  sendShipLeave(serverId: string, win: string) {
    this.rawSend({ type: 'ship.leave', serverId, win })
  }

  setChangeSeq(channel: string, seq: number) {
    if (!channel || !Number.isFinite(seq) || seq < 0) return
    const prev = this.changeSeqs.get(channel)
    if (prev === undefined || seq > prev) this.changeSeqs.set(channel, seq)
  }

  private rawSubscribe(channel: string) {
    const seq = this.changeSeqs.get(channel)
    if (seq !== undefined) {
      this.rawSend({ type: 'subscribe', channel, afterChangeSeq: seq, threaded: true })
    } else {
      this.rawSend({ type: 'subscribe', channels: [channel], threaded: true })
    }
  }

  private rawSend(obj: unknown) {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify(obj))
  }

  private handle(data: string) {
    let f: any
    try { f = JSON.parse(data) } catch { return }
    switch (f.type) {
      case 'ready': this.handlers.onReady?.(
        f.session,
        typeof f.version === 'string' ? f.version : undefined,
        typeof f.bootId === 'string' ? f.bootId : undefined,
      ); break
      case 'message': this.handlers.onMessage?.(f.channel, f.message); break
      case 'message.edited':
        if (f.message) {
          const seq = typeof f.changeSeq === 'number' ? f.changeSeq : f.message.changeSeq
          if (typeof seq === 'number') this.setChangeSeq(f.channel, seq)
          this.handlers.onMessageEdited?.(f.channel, f.message, seq)
        }
        break
      case 'message.deleted':
        if (f.messageId) {
          if (typeof f.changeSeq === 'number') this.setChangeSeq(f.channel, f.changeSeq)
          const threadRootId = typeof f.threadRootId === 'string' && f.threadRootId ? f.threadRootId : undefined
          const threadSummary: ThreadSummary | null | undefined =
            f.thread && typeof f.thread === 'object'
              ? f.thread
              : threadRootId
                ? null
                : undefined
          this.handlers.onMessageDeleted?.(
            f.channel,
            f.messageId,
            f.deletedAt ?? new Date().toISOString(),
            Array.isArray(f.removedAttachmentIds) ? f.removedAttachmentIds : undefined,
            Array.isArray(f.removedNoteIds) ? f.removedNoteIds : undefined,
            typeof f.changeSeq === 'number' ? f.changeSeq : undefined,
            threadRootId,
            threadSummary,
          )
        }
        break
      case 'history': {
        const prevSeq = this.changeSeqs.get(f.channel) ?? -1
        const seq = typeof f.changeSeq === 'number' ? f.changeSeq : 0
        this.setChangeSeq(f.channel, seq)
        const updated = Array.isArray(f.updated) ? f.updated : undefined
        const inChangeSync = (this.changeSyncPages.get(f.channel) ?? 0) > 0
        this.handlers.onHistory?.(
          f.channel,
          f.messages ?? [],
          updated,
          seq,
          inChangeSync,
        )
        if (updated && updated.length >= 200 && seq > prevSeq) {
          const pages = (this.changeSyncPages.get(f.channel) ?? 0) + 1
          if (pages < 25) {
            this.changeSyncPages.set(f.channel, pages)
            this.rawSend({ type: 'history', channel: f.channel, afterChangeSeq: seq, limit: 1, threaded: true })
          } else {
            this.changeSyncPages.delete(f.channel)
          }
        } else {
          this.changeSyncPages.delete(f.channel)
        }
        break
      }
      case 'pins.changed':
        if (f.channel) this.handlers.onPinsChanged?.(f.channel, Array.isArray(f.pins) ? f.pins : [])
        break
      case 'picture.note.updated':
        if (f.attachmentId && f.note) this.handlers.onPictureNoteUpdated?.(f.channel, f.attachmentId, f.note)
        break
      case 'picture.note.deleted':
        if (f.attachmentId && f.noteId) this.handlers.onPictureNoteDeleted?.(f.channel, f.attachmentId, f.noteId)
        break
      case 'presence':
        if (f.roster) this.handlers.onPresenceSnapshot?.(f.channel, f.roster)
        else if (f.state && f.who) this.handlers.onPresence?.(f.channel, f.state, f.who)
        break
      case 'typing':
        if (f.who) {
          this.handlers.onTyping?.(
            f.channel,
            f.who,
            Boolean(f.stop),
            typeof f.whoId === 'string' ? f.whoId : undefined,
            typeof f.whoKind === 'string' ? f.whoKind : undefined,
          )
        }
        break
      case 'status': {
        const whoId = typeof f.whoId === 'string' ? f.whoId : f.who?.id
        if (whoId) {
          this.handlers.onPersonaStatus?.(
            f.channel,
            whoId,
            typeof f.state === 'string' ? f.state : '',
            typeof f.note === 'string' ? f.note : '',
            typeof f.since === 'string' ? f.since : '',
          )
        }
        break
      }
      case 'reaction': this.handlers.onReaction?.(f.channel, f.messageId, f.emoji, f.op, f.who, f.emojiName); break
      case 'notification': if (f.notification) this.handlers.onNotification?.(f.notification); break
      case 'mood': if (f.who) this.handlers.onMood?.(f.channel, f.who); break
      case 'initiative': if (f.round) this.handlers.onInitiative?.(f.channel, f.round); break
      case 'cast': this.handlers.onCast?.(f.channel, f.cast ?? []); break
      case 'program': this.handlers.onProgram?.(f.channel, f.op); break
      case 'attachment.removed':
        if (f.messageId && f.attachmentId) {
          this.handlers.onAttachmentRemoved?.(f.channel, f.messageId, f.attachmentId, f.removedAt ?? new Date().toISOString())
        }
        break
      case 'picture.note':
        if (f.attachmentId && f.note) {
          this.handlers.onPictureNote?.(f.channel, f.attachmentId, f.note)
        }
        break
      case 'emoji.changed':
        if (f.serverId) this.handlers.onCustomEmojiChanged?.(f.serverId)
        break
      case 'user.avatar':
        if (typeof f.userId === 'string' && f.userId) {
          this.handlers.onUserAvatar?.(f.userId, typeof f.avatarUrl === 'string' ? f.avatarUrl : '')
        }
        break
      case 'room.updated':
        if (f.channel) {
          const kind = f.roomKind === 'working' ? 'working' : 'people'
          const stops = Array.isArray(f.stops) ? (f.stops as RoomStop[]) : undefined
          const rev = typeof f.workRev === 'number' ? f.workRev : undefined
          this.handlers.onRoomUpdated?.(f.channel, kind, typeof f.workingUntil === 'string' ? f.workingUntil : undefined, Boolean(f.workingPaused), stops, Boolean(f.workingPausedOrphan), rev, Boolean(f.peopleOnly))
        }
        break
      case 'room.added':
        if (f.room && typeof f.room.id === 'string') {
          this.handlers.onRoomAdded?.(f.room as Room)
        }
        break
      case 'dm.added':
        if (f.dm && typeof f.dm.id === 'string') {
          this.handlers.onDMAdded?.(f.dm as DMSummary, Boolean(f.hasUnread))
        }
        break
      case 'dm.deleted':
        if (typeof f.dmId === 'string' && f.dmId) {
          this.handlers.onDMDeleted?.(f.dmId)
        }
        break
      case 'room.unread':
        if (typeof f.channel === 'string' && f.channel && (f.op === 'add' || f.op === 'remove') && typeof f.messageNum === 'number') {
          this.handlers.onRoomUnread?.(typeof f.serverId === 'string' ? f.serverId : '', f.channel, f.op, f.messageNum)
        }
        break
      case 'room.read':
        if (typeof f.channel === 'string' && f.channel && typeof f.lastReadNum === 'number') {
          this.handlers.onRoomRead?.(
            typeof f.serverId === 'string' ? f.serverId : '',
            f.channel,
            f.lastReadNum,
            typeof f.lastReadId === 'string' ? f.lastReadId : '',
            typeof f.unreadCount === 'number' ? f.unreadCount : 0,
            typeof f.countedToNum === 'number' ? f.countedToNum : f.lastReadNum,
          )
        }
        break
      case 'unsubscribed':
        if (typeof f.channel === 'string' && f.channel) {
          this.subs.delete(f.channel)
          this.changeSeqs.delete(f.channel)
          this.changeSyncPages.delete(f.channel)
          this.handlers.onUnsubscribed?.(f.channel)
        }
        break
      case 'room.members':
        if (typeof f.channel === 'string' && f.channel) {
          this.handlers.onRoomMembersChanged?.(f.channel)
        }
        break
      case 'server.roles':
        if (typeof f.serverId === 'string' && f.serverId) {
          this.handlers.onServerRolesChanged?.(f.serverId)
        }
        break
      case 'shared.lines':
        if (typeof f.serverId === 'string' && f.serverId) {
          this.handlers.onSharedLinesChanged?.(f.serverId)
        }
        break
      case 'persona.paused':
        if (f.personaId) {
          this.handlers.onPersonaPaused?.(
            f.personaId,
            Boolean(f.paused),
            typeof f.pausedByUserId === 'string' ? f.pausedByUserId : undefined,
            typeof f.pausedByName === 'string' ? f.pausedByName : undefined,
            Boolean(f.pausedByAdmin),
          )
        }
        break
      case 'persona.grant':
        if (f.personaId && f.roomId && f.grant) {
          this.handlers.onPersonaGrant?.(f.personaId, f.roomId, f.grant as PersonaRoomGrant)
        }
        break
      case 'task.changed':
        if (f.channel && f.task) {
          this.handlers.onTaskChanged?.(f.channel, f.task)
        }
        break
      case 'card.changed':
        if (f.channel && f.card) {
          this.handlers.onCardChanged?.(f.channel, f.card)
        }
        break
      case 'scene.state':
        if (f.channel) {
          this.handlers.onSceneState?.(
            f.channel,
            Array.isArray(f.chairs) ? (f.chairs as ChairSeat[]) : [],
            Array.isArray(f.here) ? (f.here as ScenePerson[]) : [],
          )
        }
        break
      case 'scene.updated':
        if (f.channel) {
          this.handlers.onSceneUpdated?.(f.channel, Boolean(f.hasScene))
        }
        break
      case 'scene.table.updated':
        if (f.channel && typeof f.table === 'string' && f.table) {
          this.handlers.onSceneTableUpdated?.(f.channel, f.table)
        }
        break
      case 'ship.state':
        if (typeof f.serverId === 'string' && f.serverId && typeof f.you === 'string') {
          this.handlers.onShipState?.(f.serverId, {
            v: 1,
            you: f.you,
            crew: Array.isArray(f.crew) ? f.crew : [],
            table: f.table ?? null,
          })
        }
        break
      case 'ship.kicked':
        if (typeof f.serverId === 'string' && f.serverId) {
          this.handlers.onShipKicked?.(
            f.serverId,
            typeof f.reason === 'string' && f.reason ? f.reason : 'You are no longer a member of this server.',
          )
        }
        break
      case 'ship.aboard':
        if (typeof f.serverId === 'string' && f.serverId && typeof f.count === 'number') {
          this.handlers.onShipAboard?.(f.serverId, Math.max(0, Math.floor(f.count)))
        }
        break
      case 'ship.rejoin':
        if (typeof f.serverId === 'string' && f.serverId) {
          this.handlers.onShipRejoin?.(f.serverId)
        }
        break
      case 'ship.error':
        // Ship-scoped errors must never route through chat's onError handler
        // (which marks recent chat messages as "Not sent").
        this.handlers.onShipError?.(
          typeof f.serverId === 'string' ? f.serverId : '',
          typeof f.message === 'string' ? f.message : '',
        )
        break
      case 'call.state':
        if (f.channel && f.call && typeof f.call === 'object') {
          this.handlers.onCallState?.(f.channel, f.call as CallState)
        }
        break
      case 'call.kicked':
        if (f.channel && typeof f.reason === 'string') {
          this.handlers.onCallKicked?.(
            f.channel,
            f.reason,
            typeof f.message === 'string' ? f.message : 'The call ended.',
            typeof f.ticketId === 'string' ? f.ticketId : undefined,
          )
        }
        break
      case 'notice':
        if (f.code === 'restarting' && typeof f.retryMs === 'number' && f.retryMs > 0) {
          this.nextRetryMs = f.retryMs
        }
        this.handlers.onNotice?.({ code: f.code ?? 'info', message: f.message ?? '', channel: f.channel, retryMs: f.retryMs, names: f.names })
        break
      case 'error':
        if (f.message) this.handlers.onError?.(f.message)
        break
    }
  }
}
