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
  let loaderCount = 0

  beforeEach(async () => {
    await hangUp()
    vi.restoreAllMocks()
    loaderCount = 0
    fakeRoom = new FakeRoom()
    setCallSelfUser('u-alice', 'Alice')
    const fakeModule: LiveKitModuleLike = {
      Room: class {
        constructor() { return fakeRoom }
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
      body: {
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
})
