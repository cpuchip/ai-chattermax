import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import Shell from './Shell.vue'
import { state, actions } from '../store'
import { api } from '../api'
import * as photoPrep from '../lib/photoPrep'
import {
  voiceState,
  beginVoiceHold,
  endVoiceHold,
  resetVoiceSessionForTest,
} from '../lib/voiceSession'
import { saveVoiceModelApproved } from '../lib/voicePrefs'
import type { VoiceAudioCaptureSession, VoiceEnvironment, VoiceWorkerLike } from '../lib/voiceRecorder'

function seedBaseState() {
  localStorage.clear()
  state.me = { id: 'u-bob', displayName: 'Bob' }
  state.connected = true
  state.servers = [{ id: 's-1', slug: 's1', name: 'Bridge', ownerUserId: 'u-alice' }]
  state.currentServerId = 's-1'
  state.rooms = [
    { id: 'r-gen', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public' },
    { id: 'r-priv', serverId: 's-1', slug: 'secret', name: 'secret', visibility: 'private' },
  ]
  state.dms = [
    { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
  ]
  state.currentRoomId = 'r-gen'
  state.currentDMId = ''
  state.ui.view = 'chat'
  state.ui.drawer = false
  state.ui.rosterOpen = false
  state.messages = { 'r-gen': [], 'r-priv': [], 'dm-alice': [] }
  state.drafts = {}
  state.threadDrafts = {}
  state.pendingAttachments = {}
  state.expiredPictureNotice = {}
  state.activeThread = null
  state.threadRoots = {}
  state.threadMessages = {}
  state.filesEnabled = true
  state.filesAvailable = true
  state.voiceEnabled = false
  state.voiceHash = ''
  state.voiceAutoSend = false
  state.sendError = ''
  state.notifications = []
  state.personas = []
  state.registry = [
    { userId: 'u-alice', displayName: 'Alice', role: 'owner', personas: [] },
    { userId: 'u-bob', displayName: 'Bob', role: 'member', personas: [] },
  ]
  ;(state as unknown as Record<string, unknown>).closedPlace = null
}

function makeFakeVoiceEnv(transcriptText: string): VoiceEnvironment {
  const worker: VoiceWorkerLike = {
    onmessage: null,
    onerror: null,
    postMessage(raw: unknown) {
      const msg = raw as { type: string; id: number }
      if (msg.type === 'load') {
        queueMicrotask(() => worker.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 2 } } as MessageEvent))
      } else if (msg.type === 'transcribe') {
        queueMicrotask(() => worker.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: transcriptText, ms: 5 } } as MessageEvent))
      }
    },
    terminate() {},
  }
  return {
    createWorker: () => worker,
    openAudioCapture: async (_url, onFirstSound) => {
      setTimeout(() => onFirstSound(), 10)
      return {
        stop: () => new Float32Array(1600),
        abort: () => {},
      } as VoiceAudioCaptureSession
    },
    playReadyTone: () => {},
    now: () => Date.now(),
    trailingMs: 50,
    idleTerminateMs: 300_000,
  }
}

const shellStubs = {
  Sidebar: true,
  RosterPanel: true,
  SettingsView: true,
  AttachAgentView: true,
  AlertsView: true,
  WaitsForMeView: true,
  SharedPageView: true,
  BridgeView: true,
  ShipView: true,
  CallBar: true,
  CallButton: true,
  CallFaces: true,
  CallScreen: true,
  ScripturePanel: true,
  CharacterPanel: true,
  PicturePanel: true,
  SearchModal: true,
  QuickSwitcher: true,
  SceneRoomView: true,
  EmojiPicker: true,
  GifPicker: true,
  MakeTaskModal: true,
}

describe('Closed place: never move keystrokes or in-flight actions to another channel', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    seedBaseState()
    resetVoiceSessionForTest(null)
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 25 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'listRoomCards').mockResolvedValue({ cards: [] })
    vi.spyOn(actions, 'loadRoomNotifPref').mockResolvedValue(undefined)
    vi.spyOn(api, 'roomMembers').mockResolvedValue({ roomId: 'r-priv', visibility: 'private', canManage: false, members: [], personas: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: 's-1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2027-01-02T10:00:00Z',
    })
  })

  afterEach(() => {
    resetVoiceSessionForTest(null)
    vi.useRealTimers()
  })

  it('keeps user on an empty notice with readable unsent text when a DM is deleted mid-typing', async () => {
    actions.selectDM('dm-alice')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    expect(ta.exists()).toBe(true)
    await ta.setValue('only for you: the key is under')
    await flushPromises()

    const sendSpy = vi.spyOn(actions, 'send')
    actions.applyDMDeleted('dm-alice')
    await flushPromises()

    // Must NOT jump to #general, must NOT render any message textarea.
    expect(state.currentDMId).toBe('')
    expect(state.currentRoomId).toBe('')
    expect(w.find('textarea').exists()).toBe(false)

    const closed = w.find('[data-testid="closed-place"]')
    expect(closed.exists()).toBe(true)
    expect(closed.text()).toContain('This conversation was deleted.')
    expect(w.find('[data-testid="closed-place-draft"]').text()).toContain('only for you: the key is under')
    expect(sendSpy).not.toHaveBeenCalled()

    // Only an explicit tap on the button leads on to #general.
    const goBtn = w.find('[data-testid="closed-place-go"]')
    expect(goBtn.exists()).toBe(true)
    await goBtn.trigger('click')
    await flushPromises()
    expect(state.currentRoomId).toBe('r-gen')
    expect(w.find('[data-testid="closed-place"]').exists()).toBe(false)
    expect(w.find('textarea.cm-input').exists()).toBe(true)

    w.unmount()
  })

  it('keeps user on an empty notice with readable unsent text when removed from a private room mid-typing', async () => {
    actions.selectRoom('r-priv')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    expect(ta.exists()).toBe(true)
    await ta.setValue('just for this room')
    await flushPromises()

    actions.handleUnsubscribedForTest('r-priv')
    await flushPromises()

    expect(state.currentRoomId).toBe('')
    expect(w.find('textarea').exists()).toBe(false)

    const closed = w.find('[data-testid="closed-place"]')
    expect(closed.exists()).toBe(true)
    expect(closed.text()).toContain("You're no longer in this channel.")
    expect(w.find('[data-testid="closed-place-draft"]').text()).toContain('just for this room')

    await w.find('[data-testid="closed-place-go"]').trigger('click')
    await flushPromises()
    expect(state.currentRoomId).toBe('r-gen')

    w.unmount()
  })

  it('stops a 4-second spoken countdown and never sends into another room when the channel disappears', async () => {
    vi.useFakeTimers()
    state.voiceEnabled = true
    state.voiceHash = 'vh-test-1'
    saveVoiceModelApproved('vh-test-1', true)
    actions.setVoiceAutoSend(true)
    resetVoiceSessionForTest(makeFakeVoiceEnv('secret for private room'))

    actions.selectRoom('r-priv')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    beginVoiceHold({
      channelId: 'r-priv',
      existingDraftText: '',
      eventTrusted: true,
      userActivated: true,
    })
    await vi.advanceTimersByTimeAsync(100)
    await flushPromises()
    endVoiceHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()

    expect(voiceState.countdownActive).toBe(true)
    expect(voiceState.countdownChannelId).toBe('r-priv')

    const sendSpy = vi.spyOn(actions, 'send')
    actions.handleUnsubscribedForTest('r-priv')
    await flushPromises()

    // Advance well past the 4-second countdown window.
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()

    expect(voiceState.countdownActive).toBe(false)
    expect(sendSpy).not.toHaveBeenCalled()
    expect(state.messages['r-gen']).toHaveLength(0)
    expect(state.currentRoomId).toBe('')
    const closed = w.find('[data-testid="closed-place"]')
    expect(closed.exists()).toBe(true)
    expect(closed.text()).toContain("You're no longer in this channel.")
    expect(w.find('[data-testid="closed-place-inflight"]').text().toLowerCase()).toContain('not sent')
    expect(w.find('[data-testid="closed-place-draft"]').text()).toContain('secret for private room')

    w.unmount()
  })

  it('discards an in-flight picture upload and notifies the user if removed from the room before upload finishes', async () => {
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    let resolveUpload!: (v: { attachments: Array<{ id: string; name: string; kind: 'image'; mime: string; size: number; url: string }> }) => void
    const uploadPromise = new Promise<{ attachments: Array<{ id: string; name: string; kind: 'image'; mime: string; size: number; url: string }> }>((res) => {
      resolveUpload = res
    })
    vi.spyOn(actions, 'uploadFiles').mockReturnValue(uploadPromise as unknown as ReturnType<typeof actions.uploadFiles>)
    const removeSpy = vi.spyOn(actions, 'removeFile').mockResolvedValue(undefined)

    actions.selectRoom('r-priv')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    const fileInput = w.find('input[type="file"]')
    expect(fileInput.exists()).toBe(true)
    const file = new File([new Uint8Array([137, 80, 78, 71])], 'secret.png', { type: 'image/png' })
    Object.defineProperty(fileInput.element, 'files', { value: [file], configurable: true })
    await fileInput.trigger('change')
    await flushPromises()

    // Removed from r-priv while upload is still in flight.
    actions.handleUnsubscribedForTest('r-priv')
    await flushPromises()

    // Now the HTTP upload finishes after removal.
    resolveUpload({
      attachments: [
        { id: 'att-secret-1', name: 'secret.png', kind: 'image', mime: 'image/png', size: 4, url: '/f/att-secret-1' },
      ],
    })
    await flushPromises()

    expect(state.pendingAttachments['r-priv'] ?? []).toHaveLength(0)
    expect(state.pendingAttachments['r-gen'] ?? []).toHaveLength(0)
    expect(removeSpy).toHaveBeenCalledWith('att-secret-1')
    expect(state.currentRoomId).toBe('')
    const closed = w.find('[data-testid="closed-place"]')
    expect(closed.exists()).toBe(true)
    expect(w.find('[data-testid="closed-place-inflight"]').text().toLowerCase()).toContain('not sent')

    w.unmount()
  })

  it('closes an open thread, preserves unsent thread text, and refuses thread sends when the room disappears', async () => {
    actions.selectRoom('r-priv')
    state.messages['r-priv'] = [
      { id: 'm-root', roomId: 'r-priv', senderId: 'u-alice', sender: 'Alice', senderKind: 'human', body: 'Root', ts: '2027-01-02T10:00:00Z' },
    ]
    state.threadRoots['m-root'] = state.messages['r-priv'][0]
    state.threadMessages['m-root'] = []
    state.activeThread = { roomId: 'r-priv', rootId: 'm-root' }

    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    const threadTa = w.find('textarea.cm-thread-input')
    expect(threadTa.exists()).toBe(true)
    await threadTa.setValue('private thread reply draft')
    await flushPromises()

    actions.handleUnsubscribedForTest('r-priv')
    await flushPromises()

    expect(state.activeThread).toBeNull()
    expect(state.currentRoomId).toBe('')
    expect(w.find('textarea').exists()).toBe(false)
    expect(w.find('[data-testid="closed-place"]').exists()).toBe(true)
    expect(w.find('[data-testid="closed-place-thread-draft"]').text()).toContain('private thread reply draft')

    // Late thread send attempt targeting the gone room must not queue or emit a message.
    actions.sendThreadReply('r-priv', 'm-root', 'late thread reply')
    expect(state.threadMessages['m-root']).toBeUndefined()

    w.unmount()
  })

  it('keeps an in-flight picture upload waiting in its own channel when switching to another server', async () => {
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    let resolveUpload!: (v: { attachments: Array<{ id: string; name: string; kind: 'image'; mime: string; size: number; url: string }> }) => void
    const uploadPromise = new Promise<{ attachments: Array<{ id: string; name: string; kind: 'image'; mime: string; size: number; url: string }> }>((res) => {
      resolveUpload = res
    })
    vi.spyOn(actions, 'uploadFiles').mockReturnValue(uploadPromise as unknown as ReturnType<typeof actions.uploadFiles>)
    const removeSpy = vi.spyOn(actions, 'removeFile').mockResolvedValue(undefined)

    actions.selectRoom('r-gen')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    const fileInput = w.find('input[type="file"]')
    const file = new File([new Uint8Array([137, 80, 78, 71])], 'stay.png', { type: 'image/png' })
    Object.defineProperty(fileInput.element, 'files', { value: [file], configurable: true })
    await fileInput.trigger('change')
    await flushPromises()

    // User switches to a second server while the picture is still uploading:
    // state.rooms now lists only the second server's rooms.
    state.servers.push({ id: 's-2', slug: 's2', name: 'Zwei', ownerUserId: 'u-alice' })
    state.currentServerId = 's-2'
    state.rooms = [{ id: 'r-other', serverId: 's-2', slug: 'there', name: 'there', visibility: 'public' }]
    actions.selectRoom('r-other')
    await flushPromises()

    // Upload finishes while viewing the other server.
    resolveUpload({
      attachments: [
        { id: 'att-stay-1', name: 'stay.png', kind: 'image', mime: 'image/png', size: 4, url: '/f/att-stay-1' },
      ],
    })
    await flushPromises()

    expect(removeSpy).not.toHaveBeenCalled()
    expect(state.sendError).toBe('')
    expect(state.closedPlace).toBeNull()
    expect(state.pendingAttachments['r-gen']?.map((a) => a.id)).toEqual(['att-stay-1'])
    expect(state.pendingAttachments['r-other'] ?? []).toHaveLength(0)

    w.unmount()
  })

  it('keeps transcribed spoken words in their origin channel when switching to another server during transcription', async () => {
    vi.useFakeTimers()
    state.voiceEnabled = true
    state.voiceHash = 'vh-test-2'
    saveVoiceModelApproved('vh-test-2', true)
    actions.setVoiceAutoSend(true)

    let deliverTranscript!: () => void
    const worker: VoiceWorkerLike = {
      onmessage: null,
      onerror: null,
      postMessage(raw: unknown) {
        const msg = raw as { type: string; id: number }
        if (msg.type === 'load') {
          queueMicrotask(() => worker.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 2 } } as MessageEvent))
        } else if (msg.type === 'transcribe') {
          deliverTranscript = () => {
            worker.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: 'remember for general', ms: 5 } } as MessageEvent)
          }
        }
      },
      terminate() {},
    }
    resetVoiceSessionForTest({
      createWorker: () => worker,
      openAudioCapture: async (_url, onFirstSound) => {
        setTimeout(() => onFirstSound(), 10)
        return { stop: () => new Float32Array(1600), abort: () => {} } as VoiceAudioCaptureSession
      },
      playReadyTone: () => {},
      now: () => Date.now(),
      trailingMs: 50,
      idleTerminateMs: 300_000,
    })

    actions.selectRoom('r-gen')
    const w = mount(Shell, { global: { stubs: shellStubs } })
    await flushPromises()

    beginVoiceHold({ channelId: 'r-gen', existingDraftText: '', eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(100)
    await flushPromises()
    endVoiceHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(100)
    await flushPromises()

    // Switch to another server while words are still being written down.
    state.servers.push({ id: 's-2', slug: 's2', name: 'Zwei', ownerUserId: 'u-alice' })
    state.currentServerId = 's-2'
    state.rooms = [{ id: 'r-other', serverId: 's-2', slug: 'there', name: 'there', visibility: 'public' }]
    actions.selectRoom('r-other')
    await flushPromises()

    const sendSpy = vi.spyOn(actions, 'send')
    deliverTranscript()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()

    expect(sendSpy).not.toHaveBeenCalled()
    expect(state.sendError).toBe('')
    expect(state.closedPlace).toBeNull()
    expect(state.drafts['r-gen']).toBe('remember for general')
    expect(state.drafts['r-other'] ?? '').toBe('')

    w.unmount()
  })

  it('ignores a transient 404 on refreshServerState when the server is still listed, and closes only when confirmed gone', async () => {
    actions.selectRoom('r-gen')
    state.drafts['r-gen'] = 'still typing here'
    const err404 = Object.assign(new Error('not found'), { status: 404 })
    vi.spyOn(api, 'rooms').mockRejectedValue(err404)
    vi.spyOn(api, 'personas').mockResolvedValue([])
    const serversSpy = vi.spyOn(api, 'servers').mockResolvedValue([
      { id: 's-1', slug: 's1', name: 'Bridge', ownerUserId: 'u-alice' },
    ])

    await actions.refreshServerState('s-1')
    expect(serversSpy).toHaveBeenCalledTimes(1)
    expect(state.closedPlace).toBeNull()
    expect(state.currentRoomId).toBe('r-gen')
    expect(state.drafts['r-gen']).toBe('still typing here')

    // Now the server list confirms s-1 is actually gone.
    serversSpy.mockResolvedValue([])
    await actions.refreshServerState('s-1')
    expect(state.currentRoomId).toBe('')
    expect(state.closedPlace?.kind).toBe('server-gone')
    expect(state.closedPlace?.message).toBe("You're no longer in this server.")
    expect(state.closedPlace?.unsentDraft).toBe('still typing here')
    expect(state.drafts['r-gen']).toBeUndefined()
  })
})
