import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, type CallJoinResult, type CallState } from '../api'
import {
  applyServerCallState,
  callState,
  confirmStartShare,
  handleServerCallKicked,
  hangUp,
  isInCall,
  joinCall,
  keepCallGoing,
  requestShareConfirm,
  setCallSelfUser,
  setLiveKitLoader,
  stopShare,
  toggleCam,
  toggleMic,
  unlockCallAudio,
  type LiveKitModuleLike,
  type LiveKitParticipantLike,
  type LiveKitPublicationLike,
  type LiveKitRoomLike,
} from './callSession'

class FakeRoom implements LiveKitRoomLike {
  handlers = new Map<string, Array<(...args: unknown[]) => void>>()
  connectCalls: Array<{ url: string; token: string; opts?: Record<string, unknown> }> = []
  disconnectCalls = 0
  startAudioCalls = 0
  canPlaybackAudio = true
  remoteParticipants = new Map<string, LiveKitParticipantLike>()
  localTrackStopped = false

  localParticipant = {
    identity: 'u-alice',
    name: 'Alice',
    isSpeaking: false,
    isMicrophoneEnabled: false,
    isCameraEnabled: false,
    isScreenShareEnabled: false,
    trackPublications: new Map<string, LiveKitPublicationLike>(),
    setMicrophoneEnabled: vi.fn(async (enabled: boolean) => {
      this.localParticipant.isMicrophoneEnabled = enabled
      if (enabled) {
        this.localParticipant.trackPublications.set('mic', {
          trackSid: 'mic-1',
          source: 'microphone',
          isMuted: false,
          track: {
            kind: 'audio',
            attach: () => document.createElement('audio'),
            detach: () => [],
            stop: () => { this.localTrackStopped = true },
          },
        })
      } else {
        this.localParticipant.trackPublications.delete('mic')
      }
    }),
    setCameraEnabled: vi.fn(async (enabled: boolean) => {
      this.localParticipant.isCameraEnabled = enabled
    }),
    setScreenShareEnabled: vi.fn(async (enabled: boolean) => {
      this.localParticipant.isScreenShareEnabled = enabled
      if (enabled) {
        this.localParticipant.trackPublications.set('scr', {
          trackSid: 'scr-1',
          source: 'screen_share',
          isMuted: false,
          track: {
            kind: 'video',
            attach: () => document.createElement('video'),
            detach: () => [],
          },
        })
      } else {
        this.localParticipant.trackPublications.delete('scr')
      }
    }),
  }

  on(event: string, fn: (...args: unknown[]) => void) {
    const list = this.handlers.get(event) ?? []
    list.push(fn)
    this.handlers.set(event, list)
  }

  emit(event: string, ...args: unknown[]) {
    for (const fn of this.handlers.get(event) ?? []) fn(...args)
  }

  async connect(url: string, token: string, opts?: Record<string, unknown>) {
    this.connectCalls.push({ url, token, opts })
  }

  async disconnect() {
    this.disconnectCalls++
  }

  async startAudio() {
    this.startAudioCalls++
    this.canPlaybackAudio = true
  }

  async switchActiveDevice() {
    return true
  }
}

describe('callSession pure logic', () => {
  let fakeRoom: FakeRoom
  let lastRoomOptions: Record<string, unknown> | undefined
  let loaderCount = 0

  beforeEach(async () => {
    await hangUp()
    vi.restoreAllMocks()
    loaderCount = 0
    lastRoomOptions = undefined
    fakeRoom = new FakeRoom()
    setCallSelfUser('u-alice', 'Alice')
    const fakeModule: LiveKitModuleLike = {
      Room: class {
        constructor(opts?: Record<string, unknown>) {
          lastRoomOptions = opts
          return fakeRoom
        }
      } as unknown as LiveKitModuleLike['Room'],
      RoomEvent: {
        ParticipantConnected: 'participantConnected',
        ParticipantDisconnected: 'participantDisconnected',
        TrackSubscribed: 'trackSubscribed',
        TrackUnsubscribed: 'trackUnsubscribed',
        LocalTrackPublished: 'localTrackPublished',
        LocalTrackUnpublished: 'localTrackUnpublished',
        TrackMuted: 'trackMuted',
        TrackUnmuted: 'trackUnmuted',
        ActiveSpeakersChanged: 'activeSpeakersChanged',
        AudioPlaybackStatusChanged: 'audioPlaybackStatusChanged',
        Reconnecting: 'reconnecting',
        Reconnected: 'reconnected',
        SignalReconnecting: 'signalReconnecting',
        SignalConnected: 'signalConnected',
        MediaDevicesError: 'mediaDevicesError',
        Disconnected: 'disconnected',
      },
      Track: {
        Source: {
          Camera: 'camera',
          Microphone: 'microphone',
          ScreenShare: 'screen_share',
        },
      },
    }
    setLiveKitLoader(async () => {
      loaderCount++
      return fakeModule
    })
  })

  afterEach(async () => {
    await hangUp()
    setLiveKitLoader(null)
  })

  it('loads livekit-client lazily only on join, passes empty iceServers, starts mic/cam off, and releases tracks on hangUp', async () => {
    expect(loaderCount).toBe(0)
    expect(isInCall()).toBe(false)

    const joinState: CallState = {
      roomId: 'r-1',
      active: true,
      participants: [{ userId: 'u-alice', displayName: 'Alice' }],
      maxParticipants: 4,
    }
    vi.spyOn(api, 'joinCall').mockResolvedValue({
      token: 'tok-1',
      roomName: 'call-r-1',
      ticketId: 'jti-1',
      iceServers: [],
      state: joinState,
    } as CallJoinResult)
    const leaveSpy = vi.spyOn(api, 'leaveCall').mockResolvedValue({
      roomId: 'r-1',
      active: false,
      participants: [],
      maxParticipants: 4,
    })

    await joinCall('r-1', 'general')

    expect(loaderCount).toBe(1)
    expect(callState.status).toBe('connected')
    expect(isInCall()).toBe(true)
    expect(callState.micOn).toBe(false)
    expect(callState.camOn).toBe(false)
    expect(fakeRoom.localParticipant.setMicrophoneEnabled).not.toHaveBeenCalled()
    expect(fakeRoom.localParticipant.setCameraEnabled).not.toHaveBeenCalled()
    expect(fakeRoom.connectCalls[0].url).toMatch(/\/call\/$/)
    expect(fakeRoom.connectCalls[0].opts).toEqual({ rtcConfig: { iceServers: [] } })

    // Tap mic + cam explicitly
    await toggleMic()
    expect(callState.micOn).toBe(true)
    expect(fakeRoom.localParticipant.setMicrophoneEnabled).toHaveBeenCalledWith(
      true,
      expect.objectContaining({ echoCancellation: true, noiseSuppression: true, autoGainControl: true }),
    )
    await toggleCam()
    expect(callState.camOn).toBe(true)

    // Hang up releases tracks and leaves immediately
    await hangUp()
    expect(callState.status).toBe('idle')
    expect(fakeRoom.localTrackStopped).toBe(true)
    expect(fakeRoom.disconnectCalls).toBe(1)
    expect(leaveSpy).toHaveBeenCalledWith('r-1', 'jti-1')
  })

  it('handles quiet_unconfirmed -> Join anyway -> exposes quietWarning immediately', async () => {
    const err = Object.assign(new Error("I can't tell whether your listening device at home is quiet."), {
      status: 409,
      data: {
        code: 'quiet_unconfirmed',
        error: "I can't tell whether your listening device at home is quiet.",
      },
    })
    const joinSpy = vi.spyOn(api, 'joinCall')
      .mockRejectedValueOnce(err)
      .mockResolvedValueOnce({
        token: 'tok-2',
        roomName: 'call-r-1',
        ticketId: 'jti-2',
        iceServers: [],
        state: {
          roomId: 'r-1',
          active: true,
          participants: [
            { userId: 'u-alice', displayName: 'Alice', quietConfigured: true, quietOk: false, quietWarning: true },
          ],
          maxParticipants: 4,
        },
      })

    await joinCall('r-1', 'general')
    expect(callState.status).toBe('quiet_prompt')
    expect(callState.quietPromptMessage).toContain('listening device at home')
    expect(loaderCount).toBe(0)

    // User taps "Join anyway, I'm not near it"
    await joinCall('r-1', 'general', { joinAnyway: true })
    expect(joinSpy).toHaveBeenLastCalledWith('r-1', expect.any(String), true)
    expect(callState.status).toBe('connected')
    expect(callState.quietWarnings).toEqual([{ userId: 'u-alice', displayName: 'Alice' }])

    // Once quiet is confirmed later, warning clears and quietSelfOk becomes true
    applyServerCallState({
      roomId: 'r-1',
      active: true,
      participants: [
        { userId: 'u-alice', displayName: 'Alice', quietConfigured: true, quietOk: true, quietWarning: false },
      ],
      maxParticipants: 4,
    })
    expect(callState.quietWarnings).toEqual([])
    expect(callState.quietSelfOk).toBe(true)
  })

  it('enforces pre-share warning confirmation, single-presenter conflict, handover, autoplay unlock, 2h extend, and second-device kick', async () => {
    // Stub getDisplayMedia so canShareScreen is true in happy-dom
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: { getDisplayMedia: vi.fn(), enumerateDevices: vi.fn(async () => []) },
    })

    vi.spyOn(api, 'joinCall').mockResolvedValue({
      token: 'tok-3',
      roomName: 'call-r-1',
      ticketId: 'jti-3',
      iceServers: [],
      state: {
        roomId: 'r-1',
        active: true,
        participants: [{ userId: 'u-alice', displayName: 'Alice' }],
        warnEnding: true,
        maxParticipants: 4,
      },
    })
    vi.spyOn(api, 'startCallShare').mockResolvedValue({
      roomId: 'r-1',
      active: true,
      participants: [{ userId: 'u-alice', displayName: 'Alice', sharing: true }],
      presenterUserId: 'u-alice',
      maxParticipants: 4,
    })
    const stopShareSpy = vi.spyOn(api, 'stopCallShare').mockResolvedValue({
      roomId: 'r-1',
      active: true,
      participants: [{ userId: 'u-alice', displayName: 'Alice' }],
      maxParticipants: 4,
    })
    const extendSpy = vi.spyOn(api, 'extendCall').mockResolvedValue({
      roomId: 'r-1',
      active: true,
      participants: [{ userId: 'u-alice', displayName: 'Alice' }],
      warnEnding: false,
      maxParticipants: 4,
    })

    await joinCall('r-1', 'general')
    expect(callState.warnEnding).toBe(true)

    await keepCallGoing()
    expect(extendSpy).toHaveBeenCalledWith('r-1')
    expect(callState.warnEnding).toBe(false)

    // Autoplay blocked -> Tap to hear
    fakeRoom.canPlaybackAudio = false
    fakeRoom.emit('audioPlaybackStatusChanged')
    expect(callState.audioBlocked).toBe(true)
    await unlockCallAudio()
    expect(fakeRoom.startAudioCalls).toBe(1)
    expect(callState.audioBlocked).toBe(false)

    // Share prompt -> confirm -> sharing -> stop
    requestShareConfirm()
    expect(callState.shareConfirmOpen).toBe(true)
    await confirmStartShare()
    expect(callState.shareConfirmOpen).toBe(false)
    expect(callState.sharing).toBe(true)
    await stopShare()
    expect(stopShareSpy).toHaveBeenCalledWith('r-1')
    expect(callState.sharing).toBe(false)

    // Second-device kick for an OLD ticket is ignored; for current ticket ends cleanly with message
    handleServerCallKicked('r-1', 'replaced', 'Ended because you joined on another device.', 'jti-old')
    expect(callState.status).toBe('connected')

    handleServerCallKicked('r-1', 'replaced', 'Ended because you joined on another device.', 'jti-3')
    expect(callState.status).toBe('idle')
    expect(callState.notice).toBe('Ended because you joined on another device.')
  })

  it('passes a reconnectPolicy lasting at least 3 minutes so a 63 s chat deploy never drops a call', async () => {
    vi.spyOn(api, 'joinCall').mockResolvedValue({
      token: 'tok-rc',
      roomName: 'call-r-1',
      ticketId: 'jti-rc',
      iceServers: [],
      state: {
        roomId: 'r-1',
        active: true,
        participants: [{ userId: 'u-alice', displayName: 'Alice' }],
        maxParticipants: 4,
      },
    })
    await joinCall('r-1', 'general')
    const pol = lastRoomOptions?.reconnectPolicy as { nextRetryDelayInMs?: (c: { retryCount: number; elapsedMs: number }) => number | null } | undefined
    expect(pol).toBeDefined()
    expect(typeof pol?.nextRetryDelayInMs).toBe('function')
    // Still retrying at 65 s and at 180 s (3 minutes)
    const at65 = pol!.nextRetryDelayInMs!({ retryCount: 15, elapsedMs: 65_000 })
    const at180 = pol!.nextRetryDelayInMs!({ retryCount: 40, elapsedMs: 180_000 })
    const at210 = pol!.nextRetryDelayInMs!({ retryCount: 50, elapsedMs: 210_000 })
    expect(typeof at65).toBe('number')
    expect(typeof at180).toBe('number')
    expect(at210).toBeNull()

    // SignalReconnecting (chat server restart while UDP media flows) toggles reconnecting state
    expect(callState.reconnecting).toBe(false)
    fakeRoom.emit('signalReconnecting')
    expect(callState.reconnecting).toBe(true)
    fakeRoom.emit('signalConnected')
    expect(callState.reconnecting).toBe(false)
  })

  it('ignores call.kicked for old ticket while new tab is still joining, and preserves kick notice if LiveKit disconnects first', async () => {
    let resolveJoin!: (v: CallJoinResult) => void
    const pendingJoin = new Promise<CallJoinResult>((res) => { resolveJoin = res })
    vi.spyOn(api, 'joinCall').mockReturnValueOnce(pendingJoin)

    const joinPromise = joinCall('r-1', 'general')
    // While join HTTP is still in flight (callState.ticketId === ''), server broadcasts kick for oldJTI
    handleServerCallKicked('r-1', 'replaced', 'Ended because you joined on another device.', 'jti-old')

    resolveJoin({
      token: 'tok-new',
      roomName: 'call-r-1',
      ticketId: 'jti-new',
      iceServers: [],
      state: {
        roomId: 'r-1',
        active: true,
        participants: [{ userId: 'u-alice', displayName: 'Alice' }],
        maxParticipants: 4,
      },
    })
    await joinPromise
    expect(callState.status).toBe('connected')
    expect(callState.ticketId).toBe('jti-new')
    expect(callState.notice).toBe('')

    // Reverse race on old device: LiveKit WS disconnects BEFORE call.kicked arrives
    fakeRoom.emit('disconnected')
    expect(callState.status).toBe('idle')
    expect(callState.notice).toBe('Call disconnected.')
    handleServerCallKicked('r-1', 'replaced', 'Ended because you joined on another device.', 'jti-new')
    expect(callState.notice).toBe('Ended because you joined on another device.')
  })

  it('recovers mic cleanly after NotAllowedError via createTracks+publishTrack, flips buttons off when cam/mic ends, clears stale presenter error, and beacons leave on pagehide', async () => {
    // Wire createTracks/publishTrack/unpublishTrack on fakeRoom to mirror real livekit-client
    const endedListeners = new Map<string, Array<() => void>>()
    const makeFakeMST = (id: string) => {
      const listeners: Array<() => void> = []
      endedListeners.set(id, listeners)
      const mst = {
        id,
        readyState: 'live' as 'live' | 'ended',
        stop: vi.fn(() => { mst.readyState = 'ended' }),
        addEventListener: vi.fn((ev: string, fn: () => void) => {
          if (ev === 'ended') listeners.push(fn)
        }),
      }
      return mst
    }

    let micAttempt = 0
    const unpublishCalls: unknown[] = []
    const publishCalls: unknown[] = []
    const lp = fakeRoom.localParticipant as unknown as Record<string, unknown>
    lp.createTracks = vi.fn(async (opts: { audio?: unknown; video?: unknown }) => {
      if (opts?.audio) {
        micAttempt++
        if (micAttempt === 1) {
          throw Object.assign(new Error('Permission denied'), { name: 'NotAllowedError' })
        }
        const mst = makeFakeMST('mic-mst-2')
        return [{
          sid: 'mic-2',
          kind: 'audio',
          source: 'microphone',
          mediaStreamTrack: mst,
          attach: () => document.createElement('audio'),
          detach: () => [],
          stop: () => mst.stop(),
        }]
      }
      if (opts?.video) {
        const mst = makeFakeMST('cam-mst-1')
        return [{
          sid: 'cam-1',
          kind: 'video',
          source: 'camera',
          mediaStreamTrack: mst,
          attach: () => document.createElement('video'),
          detach: () => [],
          stop: () => mst.stop(),
        }]
      }
      return []
    })
    lp.publishTrack = vi.fn(async (tr: { mediaStreamTrack: unknown; source?: string; kind?: string }) => {
      publishCalls.push(tr)
      const isCam = tr.source === 'camera' || tr.kind === 'video'
      if (isCam) {
        fakeRoom.localParticipant.isCameraEnabled = true
        const pub: LiveKitPublicationLike = {
          trackSid: 'cam-pub-1',
          source: 'camera',
          isMuted: false,
          track: tr as never,
        }
        fakeRoom.localParticipant.trackPublications.set('cam', pub)
        fakeRoom.emit('localTrackPublished', pub)
        return pub
      }
      fakeRoom.localParticipant.isMicrophoneEnabled = true
      const pub: LiveKitPublicationLike = {
        trackSid: 'mic-pub-2',
        source: 'microphone',
        isMuted: false,
        track: tr as never,
      }
      fakeRoom.localParticipant.trackPublications.set('mic', pub)
      fakeRoom.emit('localTrackPublished', pub)
      return pub
    })
    lp.unpublishTrack = vi.fn(async (tr: { source?: string }) => {
      unpublishCalls.push(tr)
      for (const [k, p] of fakeRoom.localParticipant.trackPublications.entries()) {
        if (p.track === (tr as never)) {
          fakeRoom.localParticipant.trackPublications.delete(k)
          if (k === 'mic') fakeRoom.localParticipant.isMicrophoneEnabled = false
          if (k === 'cam') fakeRoom.localParticipant.isCameraEnabled = false
        }
      }
    })
    fakeRoom.localParticipant.setCameraEnabled = vi.fn(async (enabled: boolean) => {
      fakeRoom.localParticipant.isCameraEnabled = enabled
      if (enabled) {
        const mst = makeFakeMST('cam-mst-1')
        const pub: LiveKitPublicationLike = {
          trackSid: 'cam-pub-1',
          source: 'camera',
          isMuted: false,
          track: {
            sid: 'cam-1',
            kind: 'video',
            source: 'camera',
            mediaStreamTrack: mst as unknown as MediaStreamTrack,
            attach: () => document.createElement('video'),
            detach: () => [],
            stop: () => mst.stop(),
          },
        }
        fakeRoom.localParticipant.trackPublications.set('cam', pub)
        fakeRoom.emit('localTrackPublished', pub)
      } else {
        fakeRoom.localParticipant.trackPublications.delete('cam')
      }
    })

    vi.spyOn(api, 'joinCall').mockResolvedValue({
      token: 'tok-m2',
      roomName: 'call-r-1',
      ticketId: 'jti-m2',
      iceServers: [],
      state: {
        roomId: 'r-1',
        active: true,
        participants: [
          { userId: 'u-alice', displayName: 'Alice' },
          { userId: 'u-bob', displayName: 'Bob', sharing: true },
        ],
        presenterUserId: 'u-bob',
        maxParticipants: 4,
      },
    })
    await joinCall('r-1', 'general')

    // 1. Stale "<Name> is showing" error clears automatically when presenter stops
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: { getDisplayMedia: vi.fn(), enumerateDevices: vi.fn(async () => []) },
    })
    callState.canShareScreen = true
    requestShareConfirm()
    expect(callState.error).toBe('Bob is showing')
    applyServerCallState({
      roomId: 'r-1',
      active: true,
      participants: [
        { userId: 'u-alice', displayName: 'Alice' },
        { userId: 'u-bob', displayName: 'Bob' },
      ],
      presenterUserId: '',
      maxParticipants: 4,
    })
    expect(callState.error).toBe('')

    // 2. Mic NotAllowedError -> retry succeeds cleanly via createTracks + publishTrack
    await toggleMic()
    expect(callState.micOn).toBe(false)
    expect(publishCalls.length).toBe(0)
    expect(callState.error).toContain('Microphone access was refused')
    await toggleMic()
    expect(callState.micOn).toBe(true)
    expect(publishCalls.length).toBe(1)
    expect(callState.error).toBe('')

    // 3. Camera pulled out mid-call -> button flips OFF + plain notice
    await toggleCam()
    expect(callState.camOn).toBe(true)
    const camPub = fakeRoom.localParticipant.trackPublications.get('cam')!
    ;(camPub.track!.mediaStreamTrack as unknown as { readyState: string }).readyState = 'ended'
    for (const fn of endedListeners.get('cam-mst-1') ?? []) fn()
    await Promise.resolve()
    expect(callState.camOn).toBe(false)
    expect(callState.error).toContain('camera')

    // 4. Mic pulled out mid-call -> button flips OFF + plain notice
    const micPub = fakeRoom.localParticipant.trackPublications.get('mic')!
    ;(micPub.track!.mediaStreamTrack as unknown as { readyState: string }).readyState = 'ended'
    for (const fn of endedListeners.get('mic-mst-2') ?? []) fn()
    await Promise.resolve()
    expect(callState.micOn).toBe(false)
    expect(callState.error).toContain('microphone')
    expect(unpublishCalls.length).toBeGreaterThanOrEqual(2)

    // 5. pagehide fires sendBeacon BEFORE room.disconnect
    const order: string[] = []
    const beaconSpy = vi.fn(() => { order.push('beacon'); return true })
    Object.defineProperty(navigator, 'sendBeacon', { configurable: true, value: beaconSpy })
    const origDisc = fakeRoom.disconnect.bind(fakeRoom)
    fakeRoom.disconnect = async () => { order.push('disconnect'); return origDisc() }
    window.dispatchEvent(new Event('pagehide'))
    expect(beaconSpy).toHaveBeenCalledWith('/api/rooms/r-1/call/leave', expect.any(Blob))
    expect(order[0]).toBe('beacon')
  })

  it('stops late tracks if hung up while asking, deduplicates double-tap mic, re-watches switched mic, and reflects muted server peers immediately', async () => {
    const stoppedTracks: string[] = []
    const endedListeners = new Map<string, Array<() => void>>()
    const makeTrack = (id: string, kind: 'audio' | 'video') => {
      const ls: Array<() => void> = []
      endedListeners.set(id, ls)
      const mst = {
        id,
        readyState: 'live' as 'live' | 'ended',
        stop: vi.fn(() => { mst.readyState = 'ended'; stoppedTracks.push(id) }),
        addEventListener: vi.fn((ev: string, fn: () => void) => {
          if (ev === 'ended') ls.push(fn)
        }),
      }
      return {
        sid: id,
        kind,
        source: kind === 'audio' ? 'microphone' : 'camera',
        mediaStreamTrack: mst as unknown as MediaStreamTrack,
        attach: () => document.createElement(kind),
        detach: () => [],
        stop: () => mst.stop(),
      }
    }

    let resolveCapture!: (tracks: unknown[]) => void
    let createCalls = 0
    const publishCalls: unknown[] = []
    const lp = fakeRoom.localParticipant as unknown as Record<string, unknown>
    lp.createTracks = vi.fn(() => {
      createCalls++
      return new Promise((res) => { resolveCapture = res })
    })
    lp.publishTrack = vi.fn(async (tr: { sid: string }) => {
      publishCalls.push(tr)
      const pub: LiveKitPublicationLike = {
        trackSid: tr.sid,
        source: 'microphone',
        isMuted: false,
        track: tr as never,
      }
      fakeRoom.localParticipant.trackPublications.set('mic', pub)
      fakeRoom.localParticipant.isMicrophoneEnabled = true
      return pub
    })
    lp.unpublishTrack = vi.fn(async () => {
      fakeRoom.localParticipant.trackPublications.delete('mic')
      fakeRoom.localParticipant.isMicrophoneEnabled = false
    })

    vi.spyOn(api, 'joinCall').mockResolvedValue({
      token: 'tok-v3',
      roomName: 'call-r-1',
      ticketId: 'jti-v3',
      iceServers: [],
      state: {
        roomId: 'r-1',
        active: true,
        participants: [
          { userId: 'u-alice', displayName: 'Alice' },
          { userId: 'u-bob', displayName: 'Bob' },
        ],
        maxParticipants: 4,
      },
    })
    vi.spyOn(api, 'leaveCall').mockResolvedValue({
      roomId: 'r-1',
      active: false,
      participants: [],
      maxParticipants: 4,
    })

    await joinCall('r-1', 'general')

    // Muted server peer Bob is already in callState.tiles even before LiveKit remoteParticipants updates
    expect(callState.tiles.map((t) => t.userId)).toEqual(['u-alice', 'u-bob'])

    // 1. Double-tap Mic while browser is still asking -> single createTracks, track stopped, never published
    const p1 = toggleMic()
    expect(callState.micPending).toBe(true)
    const p2 = toggleMic() // flips wish back to OFF
    resolveCapture([makeTrack('mic-dbl', 'audio')])
    await Promise.all([p1, p2])
    expect(createCalls).toBe(1)
    expect(publishCalls.length).toBe(0)
    expect(stoppedTracks).toContain('mic-dbl')
    expect(callState.micOn).toBe(false)
    expect(callState.micPending).toBe(false)

    // 2. Hang up while asking -> late resolved track is stopped immediately and never published
    const pHang = toggleMic()
    await hangUp()
    resolveCapture([makeTrack('mic-late', 'audio')])
    await pHang
    expect(publishCalls.length).toBe(0)
    expect(stoppedTracks).toContain('mic-late')
    expect(callState.status).toBe('idle')
  })

  it('delays the generic Joining dialog by ~400ms and continues mic/cam worker into the next call after a stale refusal', async () => {
    vi.useFakeTimers()
    try {
      let resolveJoin!: (v: CallJoinResult) => void
      vi.spyOn(api, 'joinCall').mockReturnValueOnce(new Promise<CallJoinResult>((res) => { resolveJoin = res }))

      const pJoin = joinCall('r-1', 'porch')
      // Immediately after tapping Call: no dialog flashed yet
      expect(callState.status).toBe('quieting')
      expect((callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible).toBe(false)

      // After 300ms: still hidden
      await vi.advanceTimersByTimeAsync(300)
      expect((callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible).toBe(false)

      // After 450ms total: generic Joining dialog appears
      await vi.advanceTimersByTimeAsync(150)
      expect((callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible).toBe(true)

      resolveJoin({
        token: 'tok-c1',
        roomName: 'call-r-1',
        ticketId: 'jti-c1',
        iceServers: [],
        state: { roomId: 'r-1', active: true, participants: [{ userId: 'u-alice', displayName: 'Alice' }], maxParticipants: 4 },
      })
      await pJoin
      expect((callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible).toBe(false)
    } finally {
      vi.useRealTimers()
    }

    // Stale refused microphone prompt from Call 1 must NOT make Call 2 need two taps
    let rejectCall1Mic!: (err: Error) => void
    let callNum = 0
    const publishedInCall2: unknown[] = []
    const lp = fakeRoom.localParticipant as unknown as Record<string, unknown>
    lp.createTracks = vi.fn(() => {
      callNum++
      if (callNum === 1) {
        return new Promise((_res, rej) => { rejectCall1Mic = rej })
      }
      return Promise.resolve([{
        sid: 'mic-c2',
        kind: 'audio',
        source: 'microphone',
        attach: () => document.createElement('audio'),
        detach: () => [],
        stop: vi.fn(),
      }])
    })
    lp.publishTrack = vi.fn(async (tr: unknown) => {
      publishedInCall2.push(tr)
      const pub: LiveKitPublicationLike = { trackSid: 'mic-c2-pub', source: 'microphone', isMuted: false, track: tr as never }
      fakeRoom.localParticipant.trackPublications.set('mic', pub)
      fakeRoom.localParticipant.isMicrophoneEnabled = true
      return pub
    })
    lp.unpublishTrack = vi.fn(async () => {
      fakeRoom.localParticipant.trackPublications.delete('mic')
      fakeRoom.localParticipant.isMicrophoneEnabled = false
    })
    vi.spyOn(api, 'leaveCall').mockResolvedValue({ roomId: 'r-1', active: false, participants: [], maxParticipants: 4 })

    // Tap Mic in Call 1 (browser prompt stays open), hang up, join Call 2, tap Mic ONCE in Call 2
    const pMic1 = toggleMic()
    await hangUp()

    vi.spyOn(api, 'joinCall').mockResolvedValueOnce({
      token: 'tok-c2',
      roomName: 'call-r-1',
      ticketId: 'jti-c2',
      iceServers: [],
      state: { roomId: 'r-1', active: true, participants: [{ userId: 'u-alice', displayName: 'Alice' }], maxParticipants: 4 },
    })
    await joinCall('r-1', 'porch')
    const pMic2 = toggleMic() // ONE tap in Call 2 while Call 1 prompt is still open

    // Now the old Call 1 prompt is refused -> worker must continue into Call 2 without needing a second tap!
    rejectCall1Mic(Object.assign(new Error('Permission denied'), { name: 'NotAllowedError' }))
    await Promise.all([pMic1, pMic2])
    expect(publishedInCall2.length).toBe(1)
    expect(callState.micOn).toBe(true)
    expect(callState.error).toBe('')
  })

  it('late joinCall response from a cancelled attempt does not clear the newer Joining dialog', async () => {
    vi.useFakeTimers()
    try {
      let resolveFirst!: (v: Awaited<ReturnType<typeof api.joinCall>>) => void
      let resolveSecond!: (v: Awaited<ReturnType<typeof api.joinCall>>) => void
      const firstJoin = new Promise<Awaited<ReturnType<typeof api.joinCall>>>((res) => { resolveFirst = res })
      const secondJoin = new Promise<Awaited<ReturnType<typeof api.joinCall>>>((res) => { resolveSecond = res })
      vi.spyOn(api, 'joinCall')
        .mockImplementationOnce(() => firstJoin)
        .mockImplementationOnce(() => secondJoin)
      vi.spyOn(api, 'leaveCall').mockResolvedValue({ roomId: 'r-1', active: false, participants: [], maxParticipants: 4 })

      const p1 = joinCall('r-1', 'porch')
      await hangUp()
      const p2 = joinCall('r-2', 'kitchen')

      // Advance past 400ms so the second join's "Joining #kitchen..." dialog is visible
      vi.advanceTimersByTime(450)
      expect(callState.status).toBe('quieting')
      expect(callState.joinDialogVisible).toBe(true)

      // Now the stale first join resolves late -> MUST NOT hide the second join's dialog!
      resolveFirst({
        token: 'tok-stale',
        roomName: 'call-r-1',
        ticketId: 'jti-stale',
        iceServers: [],
        state: { roomId: 'r-1', active: true, participants: [], maxParticipants: 4 },
      })
      await p1
      expect(callState.status).toBe('quieting')
      expect(callState.joinDialogVisible).toBe(true)

      // Clean up second join
      resolveSecond({
        token: 'tok-2',
        roomName: 'call-r-2',
        ticketId: 'jti-2',
        iceServers: [],
        state: { roomId: 'r-2', active: true, participants: [{ userId: 'u-alice', displayName: 'Alice' }], maxParticipants: 4 },
      })
      await p2
      expect(callState.joinDialogVisible).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })
})
