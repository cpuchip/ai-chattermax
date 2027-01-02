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
  on?: (event: string, fn: (...args: unknown[]) => void) => unknown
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
  micPending: boolean
  camPending: boolean
  sharePending: boolean
  micLevel: number
  audioBlocked: boolean
  reconnecting: boolean
  error: string
  notice: string
  shareConfirmOpen: boolean
  joinDialogVisible: boolean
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
  DisconnectReason?: Record<string, unknown>
  createLocalScreenTracks?: (options?: Record<string, unknown>) => Promise<CallMediaTrack[]>
  Track: {
    Source: {
      Camera: string
      Microphone: string
      ScreenShare: string
      ScreenShareAudio?: string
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
  createTracks?: (options?: Record<string, unknown>) => Promise<CallMediaTrack[]>
  publishTrack?: (track: CallMediaTrack, options?: Record<string, unknown>) => Promise<LiveKitPublicationLike>
  unpublishTrack?: (track: CallMediaTrack, stopOnUnpublish?: boolean) => Promise<unknown>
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

export const CALL_RECONNECT_MAX_MS = 200_000 // > 3 minutes so a 28-63 s chat deploy never drops a call

export const callReconnectPolicy = {
  nextRetryDelayInMs(context: { retryCount: number; elapsedMs: number }): number | null {
    if (context.elapsedMs >= CALL_RECONNECT_MAX_MS) return null
    const steps = [300, 700, 1500, 2500, 3500, 4500]
    const base = steps[Math.min(Math.max(0, context.retryCount), steps.length - 1)]
    return base + Math.floor(Math.random() * 400)
  },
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
  micPending: false,
  camPending: false,
  sharePending: false,
  micLevel: 0,
  audioBlocked: false,
  reconnecting: false,
  error: '',
  notice: '',
  shareConfirmOpen: false,
  joinDialogVisible: false,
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
let meterSrc: MediaStreamAudioSourceNode | null = null
let meterTimer: ReturnType<typeof setInterval> | null = null
let joinDialogTimer: ReturnType<typeof setTimeout> | null = null
let pagehideInstalled = false
let shareConflictError = false
let lastDisconnected: { roomId: string; ticketId: string; at: number } | null = null
let serverParticipants: Array<{ userId: string; displayName: string }> = []
let micWanted = false
let camWanted = false
let shareWanted = false
let micWorkerPromise: Promise<void> | null = null
let camWorkerPromise: Promise<void> | null = null
const watchedEndedTracks = new WeakSet<MediaStreamTrack>()
const watchedRestartTracks = new WeakSet<CallMediaTrack>()
const intentionalStoppedTracks = new WeakSet<MediaStreamTrack>()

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
  if (meterSrc) {
    try { meterSrc.disconnect() } catch { /* ignore */ }
    meterSrc = null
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
    if (ctx.state === 'suspended') {
      void ctx.resume().catch(() => {})
    }
    const stream = new MediaStream([track])
    const src = ctx.createMediaStreamSource(stream)
    const analyser = ctx.createAnalyser()
    analyser.fftSize = 256
    src.connect(analyser)
    const buf = new Uint8Array(analyser.fftSize)
    meterCtx = ctx
    meterSrc = src
    meterTimer = setInterval(() => {
      if (!callState.micOn || track.readyState !== 'live') {
        stopMicLevelMeter()
        return
      }
      if (ctx.state === 'suspended') {
        void ctx.resume().catch(() => {})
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

function stopMediaTracks(tracks: CallMediaTrack[]) {
  for (const tr of tracks) {
    try {
      const mst = tr?.mediaStreamTrack
      if (mst) intentionalStoppedTracks.add(mst)
      mst?.stop?.()
      tr?.stop?.()
    } catch { /* ignore */ }
  }
}

function isSessionCurrent(room: LiveKitRoomLike | null, roomId: string, ticketId: string): boolean {
  return Boolean(
    room &&
    activeRoom === room &&
    callState.status === 'connected' &&
    callState.roomId === roomId &&
    callState.ticketId === ticketId,
  )
}

async function unpublishAllOfSource(
  room: LiveKitRoomLike,
  lk: LiveKitModuleLike,
  wanted: string,
  fallback: string,
) {
  const pubs: LiveKitPublicationLike[] = []
  for (const pub of room.localParticipant.trackPublications.values()) {
    if (sourceIs(pub, wanted, fallback)) {
      pubs.push(pub)
    }
  }
  for (const pub of pubs) {
    const mst = pub.track?.mediaStreamTrack
    if (mst) intentionalStoppedTracks.add(mst)
    if (pub.track && typeof room.localParticipant.unpublishTrack === 'function') {
      try { await room.localParticipant.unpublishTrack(pub.track, true) } catch { /* ignore */ }
    }
    try {
      mst?.stop?.()
      pub.track?.stop?.()
    } catch { /* ignore */ }
  }
  if (typeof room.localParticipant.unpublishTrack !== 'function') {
    try {
      if (fallback === 'microphone') await room.localParticipant.setMicrophoneEnabled(false)
      else if (fallback === 'camera') await room.localParticipant.setCameraEnabled(false)
      else if (fallback === 'screen_share') await room.localParticipant.setScreenShareEnabled(false)
    } catch { /* ignore */ }
  }
}

function stopAllLocalMediaTracks(room: LiveKitRoomLike | null) {
  if (!room?.localParticipant?.trackPublications) return
  for (const pub of room.localParticipant.trackPublications.values()) {
    try {
      const mst = pub.track?.mediaStreamTrack
      if (mst) intentionalStoppedTracks.add(mst)
      mst?.stop?.()
      pub.track?.stop?.()
    } catch { /* ignore */ }
  }
}

function isTrackLive(pub: LiveKitPublicationLike): boolean {
  if (pub.isMuted || !pub.track) return false
  const mst = pub.track.mediaStreamTrack
  if (mst && mst.readyState === 'ended') return false
  return true
}

function sourceIs(pub: LiveKitPublicationLike, wanted: string, fallback: string): boolean {
  const s = String(pub.source ?? '').toLowerCase()
  return s === wanted.toLowerCase() || s === fallback.toLowerCase()
}

function refreshLocalMediaWatchers(room: LiveKitRoomLike, lk: LiveKitModuleLike, roomId: string, which: 'microphone' | 'camera') {
  if (!room?.localParticipant?.trackPublications) return
  const wanted = which === 'microphone' ? lk.Track.Source.Microphone : lk.Track.Source.Camera
  for (const pub of room.localParticipant.trackPublications.values()) {
    if (sourceIs(pub, wanted, which) && isTrackLive(pub)) {
      watchLocalTrackEnded(room, lk, roomId, pub)
      if (which === 'microphone' && pub.track?.mediaStreamTrack) {
        startMicLevelMeter(pub.track.mediaStreamTrack)
      }
    }
  }
}

function watchLocalTrackEnded(room: LiveKitRoomLike, lk: LiveKitModuleLike, roomId: string, pub: LiveKitPublicationLike | undefined) {
  const trObj = pub?.track
  if (trObj && !watchedRestartTracks.has(trObj) && typeof trObj.on === 'function') {
    watchedRestartTracks.add(trObj)
    trObj.on('restarted', () => {
      if (activeRoom !== room || callState.roomId !== roomId) return
      if (sourceIs(pub!, lk.Track.Source.Microphone, 'microphone')) {
        refreshLocalMediaWatchers(room, lk, roomId, 'microphone')
      } else if (sourceIs(pub!, lk.Track.Source.Camera, 'camera')) {
        refreshLocalMediaWatchers(room, lk, roomId, 'camera')
      }
    })
  }
  const mst = trObj?.mediaStreamTrack
  if (!pub || !mst) return
  // Re-enabling or switching to a live track clears any stale intentional-stop mark.
  if (mst.readyState !== 'ended') {
    intentionalStoppedTracks.delete(mst)
  }
  if (sourceIs(pub, lk.Track.Source.Microphone, 'microphone') && isTrackLive(pub)) {
    startMicLevelMeter(mst)
  }
  if (watchedEndedTracks.has(mst)) return
  watchedEndedTracks.add(mst)

  if (sourceIs(pub, lk.Track.Source.ScreenShare, 'screen_share')) {
    mst.addEventListener?.('ended', () => {
      if (activeRoom === room && callState.roomId === roomId && !intentionalStoppedTracks.has(mst)) {
        void stopShare()
      }
    })
    return
  }

  if (sourceIs(pub, lk.Track.Source.Microphone, 'microphone')) {
    mst.addEventListener?.('ended', () => {
      stopMicLevelMeter()
      if (activeRoom !== room || callState.roomId !== roomId || intentionalStoppedTracks.has(mst)) {
        syncRoomParticipants()
        return
      }
      micWanted = false
      shareConflictError = false
      callState.error = 'Your microphone was disconnected.'
      const tr = pub.track
      const cleanup = tr && typeof room.localParticipant.unpublishTrack === 'function'
        ? room.localParticipant.unpublishTrack(tr, true)
        : room.localParticipant.setMicrophoneEnabled(false)
      void Promise.resolve(cleanup).catch(() => {}).finally(() => {
        if (activeRoom === room && callState.roomId === roomId) {
          syncRoomParticipants()
        }
      })
      syncRoomParticipants()
    })
    return
  }

  if (sourceIs(pub, lk.Track.Source.Camera, 'camera')) {
    mst.addEventListener?.('ended', () => {
      if (activeRoom !== room || callState.roomId !== roomId || intentionalStoppedTracks.has(mst)) {
        syncRoomParticipants()
        return
      }
      camWanted = false
      shareConflictError = false
      callState.error = 'Your camera was disconnected.'
      const tr = pub.track
      const cleanup = tr && typeof room.localParticipant.unpublishTrack === 'function'
        ? room.localParticipant.unpublishTrack(tr, true)
        : room.localParticipant.setCameraEnabled(false)
      void Promise.resolve(cleanup).catch(() => {}).finally(() => {
        if (activeRoom === room && callState.roomId === roomId) {
          syncRoomParticipants()
        }
      })
      syncRoomParticipants()
    })
  }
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
  const seenUIDs = new Set<string>()
  let activeScreen: LiveScreenShare | null = null
  let localMicOn = Boolean(room.localParticipant?.isMicrophoneEnabled)
  let localCamOn = Boolean(room.localParticipant?.isCameraEnabled)

  const inspectParticipant = (p: LiveKitParticipantLike, isLocal: boolean) => {
    let videoTrack: CallMediaTrack | null = null
    let micOn = false
    let camOn = false
    let sawMicPub = false
    let sawCamPub = false
    for (const pub of p.trackPublications.values()) {
      if (sourceIs(pub, camSrc, 'camera')) {
        sawCamPub = true
        if (isTrackLive(pub)) {
          videoTrack = pub.track ?? null
          camOn = true
        }
      } else if (sourceIs(pub, micSrc, 'microphone')) {
        sawMicPub = true
        if (isTrackLive(pub)) {
          micOn = true
        }
      } else if (sourceIs(pub, scrSrc, 'screen_share')) {
        if (isTrackLive(pub)) {
          activeScreen = {
            userId: p.identity,
            displayName: p.name || (isLocal ? selfDisplayName || 'You' : 'Member'),
            isLocal,
            track: pub.track ?? null,
          }
        }
      }
    }
    if (!sawMicPub) micOn = Boolean(p.isMicrophoneEnabled)
    if (!sawCamPub) camOn = Boolean(p.isCameraEnabled)
    if (isLocal) {
      localMicOn = micOn
      localCamOn = camOn
    }
    seenUIDs.add(p.identity)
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
  // Include muted subscriber-only peers reported by the server even before
  // LiveKit emits a remote participant update so participant counts stay exact.
  for (const sp of serverParticipants) {
    if (!sp.userId || seenUIDs.has(sp.userId)) continue
    seenUIDs.add(sp.userId)
    tiles.push({
      userId: sp.userId,
      displayName: sp.displayName || 'Member',
      isLocal: sp.userId === selfUserId,
      micOn: false,
      camOn: false,
      speaking: false,
      videoTrack: null,
    })
  }

  callState.tiles = tiles
  callState.activeScreen = activeScreen
  callState.micOn = localMicOn
  callState.camOn = localCamOn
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
    const room = activeRoom
    callState.roomId = ''
    const url = `/api/rooms/${rid}/call/leave`
    const payload = JSON.stringify(tid ? { ticketId: tid } : {})
    let sent = false
    try {
      if (typeof navigator !== 'undefined' && typeof navigator.sendBeacon === 'function') {
        sent = navigator.sendBeacon(url, new Blob([payload], { type: 'application/json' }))
      }
    } catch { /* fallback below */ }
    if (!sent) {
      try {
        void fetch(url, {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' },
          body: payload,
          keepalive: true,
        })
      } catch { /* ignore */ }
    }
    stopMicLevelMeter()
    stopAllLocalMediaTracks(room)
    clearAllRemoteAudio()
    try { void room?.disconnect(true) } catch { /* ignore */ }
  })
}

function clearJoinDialogTimer() {
  if (joinDialogTimer !== null) {
    clearTimeout(joinDialogTimer)
    joinDialogTimer = null
  }
  callState.joinDialogVisible = false
}

function resetLocalCallState(opts?: { keepNotice?: string; keepError?: string }) {
  clearJoinDialogTimer()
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
  callState.micPending = false
  callState.camPending = false
  callState.sharePending = false
  callState.micLevel = 0
  micWanted = false
  camWanted = false
  shareWanted = false
  serverParticipants = []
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
  shareConflictError = false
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
  if (!callState.presenterUserId && shareConflictError) {
    callState.error = ''
    shareConflictError = false
  }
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
  serverParticipants = st.participants.map((p) => ({
    userId: p.userId,
    displayName: p.displayName || 'Member',
  }))
  if (activeRoom && activeLK) {
    syncRoomParticipants()
  }
}

/** Handle a server call.kicked frame (replaced on another device, removed from room, timeout, signed out). */
export function handleServerCallKicked(roomId: string, _reason: string, message: string, ticketId?: string) {
  if (!callState.roomId || callState.roomId !== roomId) {
    // Handle reverse race: LiveKit WS closed moments before call.kicked arrived over chat WS.
    if (
      callState.status === 'idle' &&
      lastDisconnected &&
      lastDisconnected.roomId === roomId &&
      Date.now() - lastDisconnected.at < 10_000 &&
      (!ticketId || lastDisconnected.ticketId === ticketId)
    ) {
      if (message) callState.notice = message
      lastDisconnected = null
    }
    return
  }
  // Ignore kick frames aimed at a different (previous) ticket, including while a new join
  // is still awaiting its own ticketId (callState.ticketId === '').
  if (ticketId && callState.ticketId !== ticketId) return
  joinSeq++
  const room = activeRoom
  stopMicLevelMeter()
  stopAllLocalMediaTracks(room)
  clearAllRemoteAudio()
  activeRoom = null
  activeLK = null
  lastDisconnected = null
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
  shareConflictError = false
  callState.notice = ''
  callState.error = ''
}

export async function joinCall(roomId: string, roomName: string, opts?: { joinAnyway?: boolean }) {
  installPagehideCleanup()
  lastDisconnected = null
  shareConflictError = false
  // If already in a different call, leave it cleanly first.
  if (callState.status === 'connected' || callState.status === 'connecting') {
    if (callState.roomId === roomId) return
    await hangUp()
  }

  const seq = ++joinSeq
  clearJoinDialogTimer()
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
  joinDialogTimer = setTimeout(() => {
    joinDialogTimer = null
    if (seq === joinSeq && callState.status === 'quieting') {
      callState.joinDialogVisible = true
    }
  }, 400)

  let joinRes
  try {
    joinRes = await api.joinCall(roomId, tabClientId, Boolean(opts?.joinAnyway))
  } catch (e: unknown) {
    if (seq !== joinSeq) return
    clearJoinDialogTimer()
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
  clearJoinDialogTimer()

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
    reconnectPolicy: callReconnectPolicy,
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
      watchLocalTrackEnded(room, lk, roomId, pub as LiveKitPublicationLike)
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
    if (ev.ActiveDeviceChanged) {
      room.on(ev.ActiveDeviceChanged, (kind: unknown) => {
        if (activeRoom !== room) return
        if (kind === 'audioinput') {
          refreshLocalMediaWatchers(room, lk, roomId, 'microphone')
        } else if (kind === 'videoinput') {
          refreshLocalMediaWatchers(room, lk, roomId, 'camera')
        }
      })
    }
    room.on(ev.Reconnecting, () => {
      callState.reconnecting = true
    })
    if (ev.SignalReconnecting) {
      room.on(ev.SignalReconnecting, () => {
        callState.reconnecting = true
      })
    }
    room.on(ev.Reconnected, () => {
      callState.reconnecting = false
      syncRoomParticipants()
    })
    if (ev.SignalConnected) {
      room.on(ev.SignalConnected, () => {
        callState.reconnecting = false
        syncRoomParticipants()
      })
    }
    room.on(ev.MediaDevicesError, (err: unknown) => {
      shareConflictError = false
      callState.error = friendlyMediaError('microphone', err)
    })
    room.on(ev.Disconnected, (reason: unknown) => {
      if (activeRoom !== room) return
      const prevRoomId = callState.roomId
      const prevTicketId = callState.ticketId
      stopMicLevelMeter()
      stopAllLocalMediaTracks(room)
      clearAllRemoteAudio()
      activeRoom = null
      activeLK = null
      if (callState.status !== 'idle') {
        const dupConst = lk.DisconnectReason?.DUPLICATE_IDENTITY
        const isDuplicate = reason === 2 || (dupConst !== undefined && reason === dupConst) || String(reason ?? '').toUpperCase() === 'DUPLICATE_IDENTITY'
        const msg = callState.notice || (isDuplicate ? 'Ended because you joined on another device.' : 'Call disconnected.')
        if (prevRoomId) {
          lastDisconnected = { roomId: prevRoomId, ticketId: prevTicketId, at: Date.now() }
        }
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
  lastDisconnected = null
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

async function drainMicWorker(): Promise<void> {
  try {
    while (true) {
      const want = micWanted
      const room = activeRoom
      const lk = activeLK
      const roomId = callState.roomId
      const ticketId = callState.ticketId
      if (!room || !lk || !isSessionCurrent(room, roomId, ticketId)) {
        break
      }
      const audioOpts: Record<string, unknown> = {
        ...CALL_MEDIA_LIMITS.audio,
        ...(callState.selectedMicId ? { deviceId: callState.selectedMicId } : {}),
      }
      try {
        if (want) {
          if (callState.micOn) {
            break
          }
          callState.micPending = true
          // Remove any stale ended microphone publications before capturing a fresh one.
          for (const pub of [...room.localParticipant.trackPublications.values()]) {
            if (sourceIs(pub, lk.Track.Source.Microphone, 'microphone') && pub.track && pub.track.mediaStreamTrack?.readyState === 'ended') {
              if (typeof room.localParticipant.unpublishTrack === 'function') {
                try { await room.localParticipant.unpublishTrack(pub.track, true) } catch { /* ignore */ }
              }
            }
          }
          if (
            typeof room.localParticipant.createTracks === 'function' &&
            typeof room.localParticipant.publishTrack === 'function'
          ) {
            const created = await room.localParticipant.createTracks({ audio: audioOpts })
            // Re-check immediately after capture: hung up, kicked, or user toggled off while asking.
            if (!isSessionCurrent(room, roomId, ticketId) || !micWanted) {
              stopMediaTracks(created)
              continue
            }
            try {
              for (const tr of created) {
                const pub = await room.localParticipant.publishTrack(tr, { source: lk.Track.Source.Microphone })
                watchLocalTrackEnded(room, lk, roomId, pub)
              }
            } catch (pubErr) {
              stopMediaTracks(created)
              throw pubErr
            }
            // Re-check immediately after publish in case call ended or wish flipped mid-publish.
            if (!isSessionCurrent(room, roomId, ticketId) || !micWanted) {
              stopMediaTracks(created)
              await unpublishAllOfSource(room, lk, lk.Track.Source.Microphone, 'microphone')
              continue
            }
          } else {
            await room.localParticipant.setMicrophoneEnabled(true, audioOpts)
            if (!isSessionCurrent(room, roomId, ticketId) || !micWanted) {
              await unpublishAllOfSource(room, lk, lk.Track.Source.Microphone, 'microphone')
              continue
            }
          }
          syncRoomParticipants()
          refreshLocalMediaWatchers(room, lk, roomId, 'microphone')
          void refreshCallDevices()
        } else {
          stopMicLevelMeter()
          await unpublishAllOfSource(room, lk, lk.Track.Source.Microphone, 'microphone')
          syncRoomParticipants()
        }
      } catch (e: unknown) {
        stopMicLevelMeter()
        if (!isSessionCurrent(room, roomId, ticketId)) {
          continue
        }
        micWanted = false
        shareConflictError = false
        callState.error = friendlyMediaError('microphone', e)
        syncRoomParticipants()
        break
      } finally {
        callState.micPending = false
      }
      if (micWanted === want) break
    }
  } finally {
    micWorkerPromise = null
    callState.micPending = false
    syncRoomParticipants()
  }
}

export function toggleMic(): Promise<void> {
  if (!activeRoom || !activeLK || callState.status !== 'connected') return Promise.resolve()
  shareConflictError = false
  callState.error = ''
  micWanted = !micWanted
  if (!micWorkerPromise) {
    micWorkerPromise = drainMicWorker()
  }
  return micWorkerPromise
}

async function drainCamWorker(): Promise<void> {
  try {
    while (true) {
      const want = camWanted
      const room = activeRoom
      const lk = activeLK
      const roomId = callState.roomId
      const ticketId = callState.ticketId
      if (!room || !lk || !isSessionCurrent(room, roomId, ticketId)) {
        break
      }
      const captureOpts: Record<string, unknown> = {
        resolution: {
          width: CALL_MEDIA_LIMITS.camera.width,
          height: CALL_MEDIA_LIMITS.camera.height,
          frameRate: CALL_MEDIA_LIMITS.camera.frameRate,
        },
        ...(callState.selectedCamId ? { deviceId: callState.selectedCamId } : {}),
      }
      const publishOpts: Record<string, unknown> = {
        source: lk.Track.Source.Camera,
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
      }
      try {
        if (want) {
          if (callState.camOn) {
            break
          }
          callState.camPending = true
          for (const pub of [...room.localParticipant.trackPublications.values()]) {
            if (sourceIs(pub, lk.Track.Source.Camera, 'camera') && pub.track && pub.track.mediaStreamTrack?.readyState === 'ended') {
              if (typeof room.localParticipant.unpublishTrack === 'function') {
                try { await room.localParticipant.unpublishTrack(pub.track, true) } catch { /* ignore */ }
              }
            }
          }
          if (
            typeof room.localParticipant.createTracks === 'function' &&
            typeof room.localParticipant.publishTrack === 'function'
          ) {
            const created = await room.localParticipant.createTracks({ video: captureOpts })
            if (!isSessionCurrent(room, roomId, ticketId) || !camWanted) {
              stopMediaTracks(created)
              continue
            }
            try {
              for (const tr of created) {
                const pub = await room.localParticipant.publishTrack(tr, publishOpts)
                watchLocalTrackEnded(room, lk, roomId, pub)
              }
            } catch (pubErr) {
              stopMediaTracks(created)
              throw pubErr
            }
            if (!isSessionCurrent(room, roomId, ticketId) || !camWanted) {
              stopMediaTracks(created)
              await unpublishAllOfSource(room, lk, lk.Track.Source.Camera, 'camera')
              continue
            }
          } else {
            await room.localParticipant.setCameraEnabled(true, captureOpts, publishOpts)
            if (!isSessionCurrent(room, roomId, ticketId) || !camWanted) {
              await unpublishAllOfSource(room, lk, lk.Track.Source.Camera, 'camera')
              continue
            }
          }
          syncRoomParticipants()
          refreshLocalMediaWatchers(room, lk, roomId, 'camera')
          void refreshCallDevices()
        } else {
          await unpublishAllOfSource(room, lk, lk.Track.Source.Camera, 'camera')
          syncRoomParticipants()
        }
      } catch (e: unknown) {
        if (!isSessionCurrent(room, roomId, ticketId)) {
          continue
        }
        camWanted = false
        shareConflictError = false
        callState.error = friendlyMediaError('camera', e)
        syncRoomParticipants()
        break
      } finally {
        callState.camPending = false
      }
      if (camWanted === want) break
    }
  } finally {
    camWorkerPromise = null
    callState.camPending = false
    syncRoomParticipants()
  }
}

export function toggleCam(): Promise<void> {
  if (!activeRoom || !activeLK || callState.status !== 'connected') return Promise.resolve()
  shareConflictError = false
  callState.error = ''
  camWanted = !camWanted
  if (!camWorkerPromise) {
    camWorkerPromise = drainCamWorker()
  }
  return camWorkerPromise
}

export async function selectMicDevice(deviceId: string) {
  callState.selectedMicId = deviceId
  const room = activeRoom
  const lk = activeLK
  const roomId = callState.roomId
  if (room && lk && deviceId) {
    try {
      await room.switchActiveDevice('audioinput', deviceId)
      if (activeRoom === room && callState.roomId === roomId) {
        syncRoomParticipants()
        refreshLocalMediaWatchers(room, lk, roomId, 'microphone')
      }
    } catch { /* ignore */ }
  }
}

export async function selectCamDevice(deviceId: string) {
  callState.selectedCamId = deviceId
  const room = activeRoom
  const lk = activeLK
  const roomId = callState.roomId
  if (room && lk && deviceId) {
    try {
      await room.switchActiveDevice('videoinput', deviceId)
      if (activeRoom === room && callState.roomId === roomId) {
        syncRoomParticipants()
        refreshLocalMediaWatchers(room, lk, roomId, 'camera')
      }
    } catch { /* ignore */ }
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
  shareConflictError = false
  callState.error = ''
  if (callState.presenterUserId && callState.presenterUserId !== selfUserId) {
    shareConflictError = true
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
  if (!activeRoom || !activeLK || callState.status !== 'connected' || !callState.roomId || callState.sharePending) return
  const room = activeRoom
  const lk = activeLK
  const roomId = callState.roomId
  const ticketId = callState.ticketId
  shareConflictError = false
  callState.error = ''
  shareWanted = true
  callState.sharePending = true

  try {
    const st = await api.startCallShare(roomId)
    if (!isSessionCurrent(room, roomId, ticketId) || !shareWanted) {
      void api.stopCallShare(roomId).catch(() => {})
      return
    }
    applyServerCallState(st)
  } catch (e: unknown) {
    shareWanted = false
    callState.sharePending = false
    if (isSessionCurrent(room, roomId, ticketId)) {
      const err = e as { data?: { error?: string }; body?: { error?: string }; message?: string }
      shareConflictError = true
      callState.error = err?.data?.error || err?.body?.error || err?.message || 'Someone else is already showing.'
    }
    return
  }

  const screenCaptureOpts = {
    audio: CALL_MEDIA_LIMITS.screen.audio,
    resolution: {
      width: CALL_MEDIA_LIMITS.screen.width,
      height: CALL_MEDIA_LIMITS.screen.height,
      frameRate: CALL_MEDIA_LIMITS.screen.frameRate,
    },
    contentHint: 'detail',
  }
  const screenPublishOpts = {
    source: lk.Track.Source.ScreenShare,
    screenShareEncoding: {
      maxBitrate: CALL_MEDIA_LIMITS.screen.maxBitrate,
      maxFramerate: CALL_MEDIA_LIMITS.screen.frameRate,
    },
  }

  try {
    if (
      typeof lk.createLocalScreenTracks === 'function' &&
      typeof room.localParticipant.publishTrack === 'function'
    ) {
      const created = await lk.createLocalScreenTracks(screenCaptureOpts)
      if (!isSessionCurrent(room, roomId, ticketId) || !shareWanted) {
        stopMediaTracks(created)
        void api.stopCallShare(roomId).catch(() => {})
        return
      }
      try {
        for (const tr of created) {
          const src = tr.kind === 'audio'
            ? (lk.Track.Source.ScreenShareAudio ?? 'screen_share_audio')
            : lk.Track.Source.ScreenShare
          const pub = await room.localParticipant.publishTrack(tr, { ...screenPublishOpts, source: src })
          watchLocalTrackEnded(room, lk, roomId, pub)
        }
      } catch (pubErr) {
        stopMediaTracks(created)
        throw pubErr
      }
      if (!isSessionCurrent(room, roomId, ticketId) || !shareWanted) {
        stopMediaTracks(created)
        await unpublishAllOfSource(room, lk, lk.Track.Source.ScreenShare, 'screen_share')
        void api.stopCallShare(roomId).catch(() => {})
        return
      }
    } else {
      await room.localParticipant.setScreenShareEnabled(true, screenCaptureOpts, screenPublishOpts)
      if (!isSessionCurrent(room, roomId, ticketId) || !shareWanted) {
        await unpublishAllOfSource(room, lk, lk.Track.Source.ScreenShare, 'screen_share')
        void api.stopCallShare(roomId).catch(() => {})
        return
      }
    }
    syncRoomParticipants()
  } catch (e: unknown) {
    // Release server presenter slot immediately if browser picker was cancelled or failed.
    void api.stopCallShare(roomId).then(applyServerCallState).catch(() => {})
    if (isSessionCurrent(room, roomId, ticketId)) {
      shareWanted = false
      const name = (e as { name?: string } | null)?.name ?? ''
      if (name !== 'AbortError' && name !== 'NotAllowedError') {
        callState.error = friendlyMediaError('screen', e)
      }
      syncRoomParticipants()
    }
  } finally {
    if (isSessionCurrent(room, roomId, ticketId)) {
      callState.sharePending = false
    }
  }
}

export async function stopShare() {
  shareWanted = false
  const roomId = callState.roomId
  if (activeRoom && activeLK) {
    await unpublishAllOfSource(activeRoom, activeLK, activeLK.Track.Source.ScreenShare, 'screen_share')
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
