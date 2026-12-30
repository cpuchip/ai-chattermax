// Pure channel-call logic (no page layout or Vue components).
// livekit-client is imported dynamically ONLY when someone joins a call.
import { reactive } from 'vue'
import { api, type CallState } from '../api'
import { CALL_MEDIA_LIMITS } from './callLimits'

export interface CallMediaTrack {
  sid?: string
  kind?: string
  source?: string
  mediaStreamTrack?: MediaStreamTrack
  attach: (el?: HTMLMediaElement) => HTMLMediaElement
  detach: (el?: HTMLMediaElement) => HTMLMediaElement[]
  stop?: () => void
}

export interface LiveParticipantTile {
  userId: string
  displayName: string
  isLocal: boolean
  micOn: boolean
  camOn: boolean
  speaking: boolean
  videoTrack: CallMediaTrack | null
}

export interface LiveScreenShare {
  userId: string
  displayName: string
  isLocal: boolean
  track: CallMediaTrack | null
}

export interface DeviceOption {
  deviceId: string
  label: string
}

export interface QuietWarningEntry {
  userId: string
  displayName: string
}

export type CallStatus = 'idle' | 'quieting' | 'quiet_prompt' | 'connecting' | 'connected'

export interface ActiveCallState {
  status: CallStatus
  roomId: string
  roomName: string
  ticketId: string
  micOn: boolean
  camOn: boolean
  sharing: boolean
  micLevel: number
  audioBlocked: boolean
  reconnecting: boolean
  error: string
  notice: string
  shareConfirmOpen: boolean
  quietPromptRoomId: string
  quietPromptRoomName: string
  quietPromptMessage: string
  mics: DeviceOption[]
  cams: DeviceOption[]
  speakers: DeviceOption[]
  selectedMicId: string
  selectedCamId: string
  selectedSpeakerId: string
  canSelectSpeaker: boolean
  canShareScreen: boolean
  tiles: LiveParticipantTile[]
  activeScreen: LiveScreenShare | null
  presenterUserId: string
  presenterName: string
  warnEnding: boolean
  endsAt: string
  quietSelfConfigured: boolean
  quietSelfOk: boolean
  quietWarnings: QuietWarningEntry[]
}

// Minimal structural interface for the dynamically imported livekit-client module
// so unit tests can inject a lightweight fake without touching WebRTC.
export interface LiveKitModuleLike {
  Room: new (options?: Record<string, unknown>) => LiveKitRoomLike
  RoomEvent: Record<string, string>
  Track: {
    Source: {
      Camera: string
      Microphone: string
      ScreenShare: string
    }
    Kind?: {
      Audio?: string
      Video?: string
    }
  }
}

export interface LiveKitPublicationLike {
  trackSid?: string
  source?: string
  isMuted?: boolean
  track?: CallMediaTrack | null
}

export interface LiveKitParticipantLike {
  identity: string
  name?: string
  isSpeaking?: boolean
  isMicrophoneEnabled?: boolean
  isCameraEnabled?: boolean
  isScreenShareEnabled?: boolean
  trackPublications: Map<string, LiveKitPublicationLike>
}

export interface LiveKitLocalParticipantLike extends LiveKitParticipantLike {
  setMicrophoneEnabled: (enabled: boolean, captureOpts?: Record<string, unknown>) => Promise<unknown>
  setCameraEnabled: (enabled: boolean, captureOpts?: Record<string, unknown>, publishOpts?: Record<string, unknown>) => Promise<unknown>
  setScreenShareEnabled: (enabled: boolean, captureOpts?: Record<string, unknown>, publishOpts?: Record<string, unknown>) => Promise<unknown>
}

export interface LiveKitRoomLike {
  localParticipant: LiveKitLocalParticipantLike
  remoteParticipants: Map<string, LiveKitParticipantLike>
  canPlaybackAudio: boolean
  on: (event: string, fn: (...args: unknown[]) => void) => unknown
  off?: (event: string, fn: (...args: unknown[]) => void) => unknown
  connect: (url: string, token: string, opts?: Record<string, unknown>) => Promise<void>
  disconnect: (stopTracks?: boolean) => Promise<void>
  startAudio: () => Promise<void>
  switchActiveDevice: (kind: MediaDeviceKind, deviceId: string) => Promise<boolean>
}

type LiveKitLoader = () => Promise<LiveKitModuleLike>

let liveKitLoader: LiveKitLoader = () => import('livekit-client') as unknown as Promise<LiveKitModuleLike>

/** Test seam: swap the dynamic livekit-client loader in unit tests. */
export function setLiveKitLoader(loader: LiveKitLoader | null) {
  liveKitLoader = loader ?? (() => import('livekit-client') as unknown as Promise<LiveKitModuleLike>)
}

function makeClientId(): string {
  try {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      return crypto.randomUUID()
    }
  } catch { /* ignore */ }
  return `c-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

function detectCanShareScreen(): boolean {
  if (typeof navigator === 'undefined') return false
  const md = navigator.mediaDevices as (MediaDevices & { getDisplayMedia?: unknown }) | undefined
  if (!md || typeof md.getDisplayMedia !== 'function') return false
  // Android browsers report getDisplayMedia inconsistently or fail; hide there.
  if (typeof navigator.userAgent === 'string' && /Android/i.test(navigator.userAgent)) {
    return false
  }
  return true
}

function detectCanSelectSpeaker(): boolean {
  if (typeof HTMLMediaElement === 'undefined') return false
  return typeof (HTMLMediaElement.prototype as { setSinkId?: unknown }).setSinkId === 'function'
}

export const callState = reactive<ActiveCallState>({
  status: 'idle',
  roomId: '',
  roomName: '',
  ticketId: '',
  micOn: false,
  camOn: false,
  sharing: false,
  micLevel: 0,
  audioBlocked: false,
  reconnecting: false,
  error: '',
  notice: '',
  shareConfirmOpen: false,
  quietPromptRoomId: '',
  quietPromptRoomName: '',
  quietPromptMessage: '',
  mics: [],
  cams: [],
  speakers: [],
  selectedMicId: '',
  selectedCamId: '',
  selectedSpeakerId: '',
  canSelectSpeaker: detectCanSelectSpeaker(),
  canShareScreen: detectCanShareScreen(),
  tiles: [],
  activeScreen: null,
  presenterUserId: '',
  presenterName: '',
  warnEnding: false,
  endsAt: '',
  quietSelfConfigured: false,
  quietSelfOk: false,
  quietWarnings: [],
})

const tabClientId = makeClientId()
let activeRoom: LiveKitRoomLike | null = null
let activeLK: LiveKitModuleLike | null = null
let joinSeq = 0
let selfUserId = ''
let selfDisplayName = ''
let audioHostEl: HTMLDivElement | null = null
const attachedAudioEls = new Map<string, HTMLMediaElement>()
let meterCtx: AudioContext | null = null
let meterTimer: ReturnType<typeof setInterval> | null = null
let pagehideInstalled = false

function ensureAudioHost(): HTMLDivElement | null {
  if (typeof document === 'undefined' || !document.body) return null
  if (!audioHostEl) {
    audioHostEl = document.createElement('div')
    audioHostEl.setAttribute('data-call-audio-host', '1')
    audioHostEl.style.display = 'none'
    document.body.appendChild(audioHostEl)
  }
  return audioHostEl
}

function clearAllRemoteAudio() {
  for (const el of attachedAudioEls.values()) {
    try {
      el.pause?.()
      el.srcObject = null
      el.remove()
    } catch { /* ignore */ }
  }
  attachedAudioEls.clear()
}

function attachRemoteAudioTrack(track: CallMediaTrack, key: string) {
  const host = ensureAudioHost()
  if (!host) return
  if (attachedAudioEls.has(key)) return
  try {
    const el = track.attach()
    el.autoplay = true
    if (callState.selectedSpeakerId && typeof (el as HTMLMediaElement & { setSinkId?: (id: string) => Promise<void> }).setSinkId === 'function') {
      void (el as HTMLMediaElement & { setSinkId: (id: string) => Promise<void> }).setSinkId(callState.selectedSpeakerId).catch(() => {})
    }
    host.appendChild(el)
    attachedAudioEls.set(key, el)
  } catch { /* ignore */ }
}

function detachRemoteAudioTrack(track: CallMediaTrack | null | undefined, key: string) {
  const el = attachedAudioEls.get(key)
  if (el) {
    try {
      track?.detach(el)
      el.pause?.()
      el.srcObject = null
      el.remove()
    } catch { /* ignore */ }
    attachedAudioEls.delete(key)
  }
}

function stopMicLevelMeter() {
  if (meterTimer !== null) {
    clearInterval(meterTimer)
    meterTimer = null
  }
  if (meterCtx) {
    try { void meterCtx.close() } catch { /* ignore */ }
    meterCtx = null
  }
  callState.micLevel = 0
}

function startMicLevelMeter(track: MediaStreamTrack | undefined) {
  stopMicLevelMeter()
  if (!track || typeof AudioContext === 'undefined') return
  try {
    const ctx = new AudioContext()
    const stream = new MediaStream([track])
    const src = ctx.createMediaStreamSource(stream)
    const analyser = ctx.createAnalyser()
    analyser.fftSize = 256
    src.connect(analyser)
    const buf = new Uint8Array(analyser.fftSize)
    meterCtx = ctx
    meterTimer = setInterval(() => {
      if (!callState.micOn || track.readyState !== 'live') {
        stopMicLevelMeter()
        return
      }
      analyser.getByteTimeDomainData(buf)
      let sum = 0
      for (let i = 0; i < buf.length; i++) {
        const v = (buf[i] - 128) / 128
        sum += v * v
      }
      const rms = Math.sqrt(sum / buf.length)
      callState.micLevel = Math.min(1, Math.round(rms * 350) / 100)
    }, 90)
  } catch {
    callState.micLevel = 0
  }
}

function stopAllLocalMediaTracks(room: LiveKitRoomLike | null) {
  if (!room?.localParticipant?.trackPublications) return
  for (const pub of room.localParticipant.trackPublications.values()) {
    try {
      pub.track?.mediaStreamTrack?.stop?.()
      pub.track?.stop?.()
    } catch { /* ignore */ }
  }
}

function sourceIs(pub: LiveKitPublicationLike, wanted: string, fallback: string): boolean {
  const s = String(pub.source ?? '').toLowerCase()
  return s === wanted.toLowerCase() || s === fallback.toLowerCase()
}

function syncRoomParticipants() {
  const room = activeRoom
  const lk = activeLK
  if (!room || !lk) {
    callState.tiles = []
    callState.activeScreen = null
    return
  }

  const camSrc = lk.Track.Source.Camera
  const micSrc = lk.Track.Source.Microphone
  const scrSrc = lk.Track.Source.ScreenShare

  const tiles: LiveParticipantTile[] = []
  let activeScreen: LiveScreenShare | null = null

  const inspectParticipant = (p: LiveKitParticipantLike, isLocal: boolean) => {
    let videoTrack: CallMediaTrack | null = null
    let micOn = Boolean(p.isMicrophoneEnabled)
    let camOn = Boolean(p.isCameraEnabled)
    for (const pub of p.trackPublications.values()) {
      if (sourceIs(pub, camSrc, 'camera')) {
        if (!pub.isMuted && pub.track) {
          videoTrack = pub.track
          camOn = true
        } else {
          camOn = false
        }
      } else if (sourceIs(pub, micSrc, 'microphone')) {
        micOn = !pub.isMuted && Boolean(pub.track)
      } else if (sourceIs(pub, scrSrc, 'screen_share')) {
        if (!pub.isMuted && pub.track) {
          activeScreen = {
            userId: p.identity,
            displayName: p.name || (isLocal ? selfDisplayName || 'You' : 'Member'),
            isLocal,
            track: pub.track,
          }
        }
      }
    }
    tiles.push({
      userId: p.identity,
      displayName: p.name || (isLocal ? selfDisplayName || 'You' : 'Member'),
      isLocal,
      micOn,
      camOn,
      speaking: Boolean(p.isSpeaking),
      videoTrack,
    })
  }

  if (room.localParticipant) {
    inspectParticipant(room.localParticipant, true)
  }
  for (const rp of room.remoteParticipants.values()) {
    inspectParticipant(rp, false)
  }

  callState.tiles = tiles
  callState.activeScreen = activeScreen
  callState.micOn = Boolean(room.localParticipant?.isMicrophoneEnabled)
  callState.camOn = Boolean(room.localParticipant?.isCameraEnabled)
  callState.sharing = Boolean(activeScreen && (activeScreen as LiveScreenShare).isLocal)
  callState.audioBlocked = !room.canPlaybackAudio
}

function friendlyMediaError(kind: 'microphone' | 'camera' | 'screen', err: unknown): string {
  const name = (err as { name?: string } | null)?.name ?? ''
  const msg = (err as { message?: string } | null)?.message ?? String(err ?? '')
  if (name === 'NotAllowedError' || name === 'PermissionDeniedError' || /denied|permission/i.test(msg)) {
    if (kind === 'microphone') return 'Microphone access was refused. Allow it in your browser and try again.'
    if (kind === 'camera') return 'Camera access was refused. Allow it in your browser and try again.'
    return 'Showing was cancelled.'
  }
  if (name === 'NotFoundError' || name === 'DevicesNotFoundError' || /not found/i.test(msg)) {
    if (kind === 'microphone') return 'No microphone found.'
    if (kind === 'camera') return 'No camera found.'
  }
  if (name === 'NotReadableError' || name === 'TrackStartError' || /in use|could not start/i.test(msg)) {
    if (kind === 'microphone') return 'Another program is using your microphone.'
    if (kind === 'camera') return 'Another program is using your camera.'
  }
  if (kind === 'screen') return msg || 'Could not start showing.'
  return msg || `Could not open your ${kind}.`
}

function installPagehideCleanup() {
  if (pagehideInstalled || typeof window === 'undefined') return
  pagehideInstalled = true
  window.addEventListener('pagehide', () => {
    if (!callState.roomId) return
    const rid = callState.roomId
    const tid = callState.ticketId
    stopMicLevelMeter()
    stopAllLocalMediaTracks(activeRoom)
    clearAllRemoteAudio()
    try { void activeRoom?.disconnect(true) } catch { /* ignore */ }
    try {
      void fetch(`/api/rooms/${rid}/call/leave`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(tid ? { ticketId: tid } : {}),
        keepalive: true,
      })
    } catch { /* ignore */ }
  })
}

function resetLocalCallState(opts?: { keepNotice?: string; keepError?: string }) {
  stopMicLevelMeter()
  clearAllRemoteAudio()
  activeRoom = null
  activeLK = null
  callState.status = 'idle'
  callState.roomId = ''
  callState.roomName = ''
  callState.ticketId = ''
  callState.micOn = false
  callState.camOn = false
  callState.sharing = false
  callState.micLevel = 0
  callState.audioBlocked = false
  callState.reconnecting = false
  callState.shareConfirmOpen = false
  callState.quietPromptRoomId = ''
  callState.quietPromptRoomName = ''
  callState.quietPromptMessage = ''
  callState.tiles = []
  callState.activeScreen = null
  callState.presenterUserId = ''
  callState.presenterName = ''
  callState.warnEnding = false
  callState.endsAt = ''
  callState.quietSelfConfigured = false
  callState.quietSelfOk = false
  callState.quietWarnings = []
  callState.notice = opts?.keepNotice ?? ''
  callState.error = opts?.keepError ?? ''
}

/** Set the current signed-in user's identity so local tiles and quiet status resolve accurately. */
export function setCallSelfUser(userId: string, displayName: string) {
  selfUserId = userId
  selfDisplayName = displayName
}

/** Apply a server CallState snapshot to the active call (quiet warnings, presenter, 2h warning). */
export function applyServerCallState(st: CallState) {
  if (!callState.roomId || st.roomId !== callState.roomId) return
  callState.presenterUserId = st.presenterUserId ?? ''
  const presenter = st.participants.find((p) => p.userId === st.presenterUserId)
  callState.presenterName = presenter?.displayName ?? ''
  callState.warnEnding = Boolean(st.warnEnding)
  callState.endsAt = st.endsAt ?? ''

  const warnings: QuietWarningEntry[] = []
  let selfCfg = false
  let selfOk = false
  for (const p of st.participants) {
    if (p.quietWarning) {
      warnings.push({ userId: p.userId, displayName: p.displayName || 'Someone' })
    }
    if (p.userId === selfUserId) {
      selfCfg = Boolean(p.quietConfigured)
      selfOk = Boolean(p.quietOk)
    }
  }
  callState.quietWarnings = warnings
  callState.quietSelfConfigured = selfCfg
  callState.quietSelfOk = selfOk
}

/** Handle a server call.kicked frame (replaced on another device, removed from room, timeout, signed out). */
export function handleServerCallKicked(roomId: string, _reason: string, message: string, ticketId?: string) {
  if (!callState.roomId || callState.roomId !== roomId) return
  // Ignore kick frames aimed at a previous replaced ticket on another tab/device.
  if (ticketId && callState.ticketId && ticketId !== callState.ticketId) return
  joinSeq++
  const room = activeRoom
  stopMicLevelMeter()
  stopAllLocalMediaTracks(room)
  clearAllRemoteAudio()
  activeRoom = null
  activeLK = null
  try { void room?.disconnect(true) } catch { /* ignore */ }
  resetLocalCallState({ keepNotice: message || 'The call ended.' })
}

export async function refreshCallDevices() {
  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.enumerateDevices) return
  try {
    const devs = await navigator.mediaDevices.enumerateDevices()
    callState.mics = devs
      .filter((d) => d.kind === 'audioinput' && d.deviceId)
      .map((d, i) => ({ deviceId: d.deviceId, label: d.label || `Microphone ${i + 1}` }))
    callState.cams = devs
      .filter((d) => d.kind === 'videoinput' && d.deviceId)
      .map((d, i) => ({ deviceId: d.deviceId, label: d.label || `Camera ${i + 1}` }))
    callState.speakers = devs
      .filter((d) => d.kind === 'audiooutput' && d.deviceId)
      .map((d, i) => ({ deviceId: d.deviceId, label: d.label || `Speaker ${i + 1}` }))
  } catch { /* ignore */ }
}

export function dismissQuietPrompt() {
  if (callState.status === 'quiet_prompt') {
    resetLocalCallState()
  }
}

export function dismissCallNotice() {
  callState.notice = ''
  callState.error = ''
}

export async function joinCall(roomId: string, roomName: string, opts?: { joinAnyway?: boolean }) {
  installPagehideCleanup()
  // If already in a different call, leave it cleanly first.
  if (callState.status === 'connected' || callState.status === 'connecting') {
    if (callState.roomId === roomId) return
    await hangUp()
  }

  const seq = ++joinSeq
  callState.error = ''
  callState.notice = ''
  callState.quietPromptRoomId = ''
  callState.quietPromptRoomName = ''
  callState.quietPromptMessage = ''
  callState.roomId = roomId
  callState.roomName = roomName
  callState.status = 'quieting'
  callState.canShareScreen = detectCanShareScreen()
  callState.canSelectSpeaker = detectCanSelectSpeaker()

  let joinRes
  try {
    joinRes = await api.joinCall(roomId, tabClientId, Boolean(opts?.joinAnyway))
  } catch (e: unknown) {
    if (seq !== joinSeq) return
    const err = e as { status?: number; data?: { code?: string; error?: string }; body?: { code?: string; error?: string }; message?: string }
    const payload = err?.data ?? err?.body
    const code = payload?.code
    const msg = payload?.error || err?.message || 'Could not join the call.'
    if (code === 'quiet_unconfirmed') {
      callState.status = 'quiet_prompt'
      callState.quietPromptRoomId = roomId
      callState.quietPromptRoomName = roomName
      callState.quietPromptMessage = msg
      return
    }
    resetLocalCallState({ keepError: msg })
    return
  }

  if (seq !== joinSeq) {
    // User hung up while join HTTP was in flight.
    void api.leaveCall(roomId, joinRes.ticketId).catch(() => {})
    return
  }

  callState.status = 'connecting'
  callState.ticketId = joinRes.ticketId
  applyServerCallState(joinRes.state)

  let lk: LiveKitModuleLike
  try {
    lk = await liveKitLoader()
  } catch {
    if (seq !== joinSeq) return
    void api.leaveCall(roomId, joinRes.ticketId).catch(() => {})
    resetLocalCallState({ keepError: 'Could not load the call library.' })
    return
  }

  if (seq !== joinSeq) {
    void api.leaveCall(roomId, joinRes.ticketId).catch(() => {})
    return
  }

  const room = new lk.Room({
    adaptiveStream: CALL_MEDIA_LIMITS.adaptiveStream,
    dynacast: CALL_MEDIA_LIMITS.dynacast,
    audioCaptureDefaults: { ...CALL_MEDIA_LIMITS.audio },
    videoCaptureDefaults: {
      resolution: {
        width: CALL_MEDIA_LIMITS.camera.width,
        height: CALL_MEDIA_LIMITS.camera.height,
        frameRate: CALL_MEDIA_LIMITS.camera.frameRate,
      },
    },
    publishDefaults: {
      simulcast: true,
      videoEncoding: {
        maxBitrate: CALL_MEDIA_LIMITS.camera.maxBitrate,
        maxFramerate: CALL_MEDIA_LIMITS.camera.frameRate,
      },
      screenShareEncoding: {
        maxBitrate: CALL_MEDIA_LIMITS.screen.maxBitrate,
        maxFramerate: CALL_MEDIA_LIMITS.screen.frameRate,
      },
    },
  })

  activeLK = lk
  activeRoom = room
  const ev = lk.RoomEvent

  const wireRoomEvents = () => {
    room.on(ev.ParticipantConnected, () => syncRoomParticipants())
    room.on(ev.ParticipantDisconnected, () => syncRoomParticipants())
    room.on(ev.TrackSubscribed, (track: unknown, pub: unknown, participant: unknown) => {
      const tr = track as CallMediaTrack
      const p = participant as LiveKitParticipantLike
      const pb = pub as LiveKitPublicationLike
      if (tr?.kind === 'audio' || sourceIs(pb ?? {}, lk.Track.Source.Microphone, 'microphone')) {
        attachRemoteAudioTrack(tr, `${p?.identity ?? ''}:${pb?.trackSid ?? tr.sid ?? 'audio'}`)
      }
      syncRoomParticipants()
    })
    room.on(ev.TrackUnsubscribed, (track: unknown, pub: unknown, participant: unknown) => {
      const tr = track as CallMediaTrack
      const p = participant as LiveKitParticipantLike
      const pb = pub as LiveKitPublicationLike
      detachRemoteAudioTrack(tr, `${p?.identity ?? ''}:${pb?.trackSid ?? tr?.sid ?? 'audio'}`)
      syncRoomParticipants()
    })
    if (ev.TrackUnpublished) {
      room.on(ev.TrackUnpublished, () => syncRoomParticipants())
    }
    if (ev.TrackPublished) {
      room.on(ev.TrackPublished, () => syncRoomParticipants())
    }
    room.on(ev.LocalTrackPublished, (pub: unknown) => {
      const pb = pub as LiveKitPublicationLike
      const mst = pb?.track?.mediaStreamTrack
      if (mst && sourceIs(pb, lk.Track.Source.ScreenShare, 'screen_share')) {
        mst.addEventListener?.('ended', () => {
          if (callState.roomId === roomId) {
            void stopShare()
          }
        })
      }
      if (mst && sourceIs(pb, lk.Track.Source.Microphone, 'microphone')) {
        startMicLevelMeter(mst)
        mst.addEventListener?.('ended', () => {
          stopMicLevelMeter()
          syncRoomParticipants()
        })
      }
      syncRoomParticipants()
    })
    room.on(ev.LocalTrackUnpublished, (pub: unknown) => {
      const pb = pub as LiveKitPublicationLike
      if (sourceIs(pb ?? {}, lk.Track.Source.Microphone, 'microphone')) {
        stopMicLevelMeter()
      }
      if (sourceIs(pb ?? {}, lk.Track.Source.ScreenShare, 'screen_share') && callState.roomId === roomId) {
        void api.stopCallShare(roomId).catch(() => {})
      }
      syncRoomParticipants()
    })
    room.on(ev.TrackMuted, () => syncRoomParticipants())
    room.on(ev.TrackUnmuted, () => syncRoomParticipants())
    room.on(ev.ActiveSpeakersChanged, () => syncRoomParticipants())
    room.on(ev.AudioPlaybackStatusChanged, () => {
      callState.audioBlocked = !room.canPlaybackAudio
    })
    room.on(ev.Reconnecting, () => {
      callState.reconnecting = true
    })
    room.on(ev.Reconnected, () => {
      callState.reconnecting = false
      syncRoomParticipants()
    })
    room.on(ev.MediaDevicesError, (err: unknown) => {
      callState.error = friendlyMediaError('microphone', err)
    })
    room.on(ev.Disconnected, () => {
      if (activeRoom !== room) return
      stopMicLevelMeter()
      stopAllLocalMediaTracks(room)
      clearAllRemoteAudio()
      activeRoom = null
      activeLK = null
      if (callState.status !== 'idle') {
        const msg = callState.notice || 'Call disconnected.'
        resetLocalCallState({ keepNotice: msg })
      }
    })
  }
  wireRoomEvents()

  // Connect strictly through our own chat server's /call/ door, passing explicit
  // iceServers (empty array by default) so livekit-client NEVER asks Google or Twilio.
  const proto = typeof location !== 'undefined' && location.protocol === 'https:' ? 'wss' : 'ws'
  const host = typeof location !== 'undefined' && location.host ? location.host : 'localhost'
  const wsUrl = `${proto}://${host}/call/`
  const iceServers = (joinRes.iceServers ?? []).map((u) => ({ urls: u }))

  try {
    await room.connect(wsUrl, joinRes.token, {
      rtcConfig: { iceServers },
    })
  } catch (e: unknown) {
    if (seq !== joinSeq) {
      try { await room.disconnect(true) } catch { /* ignore */ }
      return
    }
    stopAllLocalMediaTracks(room)
    try { await room.disconnect(true) } catch { /* ignore */ }
    void api.leaveCall(roomId, joinRes.ticketId).catch(() => {})
    const msg = (e as { message?: string } | null)?.message || ''
    resetLocalCallState({
      keepError: /network|ice|connection|timeout|closed|failed/i.test(msg)
        ? 'Could not reach the call server. Your network may be blocking calls.'
        : (msg || 'Could not connect to the call.'),
    })
    return
  }

  if (seq !== joinSeq) {
    stopAllLocalMediaTracks(room)
    try { await room.disconnect(true) } catch { /* ignore */ }
    void api.leaveCall(roomId, joinRes.ticketId).catch(() => {})
    return
  }

  callState.status = 'connected'
  callState.reconnecting = false
  callState.audioBlocked = !room.canPlaybackAudio
  syncRoomParticipants()
  void refreshCallDevices()
}

export async function hangUp() {
  joinSeq++
  const rid = callState.roomId
  const tid = callState.ticketId
  const room = activeRoom
  stopMicLevelMeter()
  stopAllLocalMediaTracks(room)
  clearAllRemoteAudio()
  activeRoom = null
  activeLK = null
  resetLocalCallState()
  if (room) {
    try { await room.disconnect(true) } catch { /* ignore */ }
  }
  if (rid) {
    try { await api.leaveCall(rid, tid || undefined) } catch { /* ignore */ }
  }
}

export async function toggleMic() {
  if (!activeRoom || callState.status !== 'connected') return
  callState.error = ''
  const next = !callState.micOn
  try {
    if (next) {
      await activeRoom.localParticipant.setMicrophoneEnabled(true, {
        ...CALL_MEDIA_LIMITS.audio,
        ...(callState.selectedMicId ? { deviceId: callState.selectedMicId } : {}),
      })
      void refreshCallDevices()
    } else {
      stopMicLevelMeter()
      await activeRoom.localParticipant.setMicrophoneEnabled(false)
    }
    syncRoomParticipants()
  } catch (e: unknown) {
    stopMicLevelMeter()
    callState.error = friendlyMediaError('microphone', e)
    syncRoomParticipants()
  }
}

export async function toggleCam() {
  if (!activeRoom || callState.status !== 'connected') return
  callState.error = ''
  const next = !callState.camOn
  try {
    if (next) {
      await activeRoom.localParticipant.setCameraEnabled(
        true,
        {
          resolution: {
            width: CALL_MEDIA_LIMITS.camera.width,
            height: CALL_MEDIA_LIMITS.camera.height,
            frameRate: CALL_MEDIA_LIMITS.camera.frameRate,
          },
          ...(callState.selectedCamId ? { deviceId: callState.selectedCamId } : {}),
        },
        {
          simulcast: true,
          videoEncoding: {
            maxBitrate: CALL_MEDIA_LIMITS.camera.maxBitrate,
            maxFramerate: CALL_MEDIA_LIMITS.camera.frameRate,
          },
          videoSimulcastLayers: CALL_MEDIA_LIMITS.camera.simulcastLayers.map((l) => ({
            width: l.width,
            height: l.height,
            encoding: { maxBitrate: l.maxBitrate, maxFramerate: l.frameRate },
          })),
        },
      )
      void refreshCallDevices()
    } else {
      await activeRoom.localParticipant.setCameraEnabled(false)
    }
    syncRoomParticipants()
  } catch (e: unknown) {
    callState.error = friendlyMediaError('camera', e)
    syncRoomParticipants()
  }
}

export async function selectMicDevice(deviceId: string) {
  callState.selectedMicId = deviceId
  if (activeRoom && deviceId) {
    try { await activeRoom.switchActiveDevice('audioinput', deviceId) } catch { /* ignore */ }
  }
}

export async function selectCamDevice(deviceId: string) {
  callState.selectedCamId = deviceId
  if (activeRoom && deviceId) {
    try { await activeRoom.switchActiveDevice('videoinput', deviceId) } catch { /* ignore */ }
  }
}

export async function selectSpeakerDevice(deviceId: string) {
  callState.selectedSpeakerId = deviceId
  if (activeRoom && deviceId && callState.canSelectSpeaker) {
    try { await activeRoom.switchActiveDevice('audiooutput', deviceId) } catch { /* ignore */ }
    for (const el of attachedAudioEls.values()) {
      try {
        await (el as HTMLMediaElement & { setSinkId?: (id: string) => Promise<void> }).setSinkId?.(deviceId)
      } catch { /* ignore */ }
    }
  }
}

export async function unlockCallAudio() {
  if (!activeRoom) return
  try {
    await activeRoom.startAudio()
    callState.audioBlocked = !activeRoom.canPlaybackAudio
  } catch { /* ignore */ }
}

export function requestShareConfirm() {
  if (!activeRoom || callState.status !== 'connected' || !callState.canShareScreen) return
  callState.error = ''
  if (callState.presenterUserId && callState.presenterUserId !== selfUserId) {
    callState.error = `${callState.presenterName || 'Someone'} is showing`
    return
  }
  callState.shareConfirmOpen = true
}

export function cancelShareConfirm() {
  callState.shareConfirmOpen = false
}

export async function confirmStartShare() {
  callState.shareConfirmOpen = false
  if (!activeRoom || callState.status !== 'connected' || !callState.roomId) return
  const roomId = callState.roomId
  callState.error = ''

  try {
    const st = await api.startCallShare(roomId)
    applyServerCallState(st)
  } catch (e: unknown) {
    const err = e as { data?: { error?: string }; body?: { error?: string }; message?: string }
    callState.error = err?.data?.error || err?.body?.error || err?.message || 'Someone else is already showing.'
    return
  }

  try {
    await activeRoom.localParticipant.setScreenShareEnabled(
      true,
      {
        audio: CALL_MEDIA_LIMITS.screen.audio,
        resolution: {
          width: CALL_MEDIA_LIMITS.screen.width,
          height: CALL_MEDIA_LIMITS.screen.height,
          frameRate: CALL_MEDIA_LIMITS.screen.frameRate,
        },
        contentHint: 'detail',
      },
      {
        screenShareEncoding: {
          maxBitrate: CALL_MEDIA_LIMITS.screen.maxBitrate,
          maxFramerate: CALL_MEDIA_LIMITS.screen.frameRate,
        },
      },
    )
    syncRoomParticipants()
  } catch (e: unknown) {
    // Release server presenter slot immediately if browser picker was cancelled or failed.
    void api.stopCallShare(roomId).then(applyServerCallState).catch(() => {})
    const name = (e as { name?: string } | null)?.name ?? ''
    if (name !== 'AbortError' && name !== 'NotAllowedError') {
      callState.error = friendlyMediaError('screen', e)
    }
    syncRoomParticipants()
  }
}

export async function stopShare() {
  const roomId = callState.roomId
  if (activeRoom) {
    try { await activeRoom.localParticipant.setScreenShareEnabled(false) } catch { /* ignore */ }
  }
  if (roomId) {
    try {
      const st = await api.stopCallShare(roomId)
      applyServerCallState(st)
    } catch { /* ignore */ }
  }
  syncRoomParticipants()
}

export async function keepCallGoing() {
  if (!callState.roomId) return
  try {
    const st = await api.extendCall(callState.roomId)
    applyServerCallState(st)
  } catch (e: unknown) {
    callState.error = (e as { message?: string } | null)?.message || 'Could not extend the call.'
  }
}

/** True whenever the user is in or joining a call (disables speech-to-text Talk). */
export function isInCall(): boolean {
  return callState.status === 'connected' || callState.status === 'connecting' || callState.status === 'quieting'
}
