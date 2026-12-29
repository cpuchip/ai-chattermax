import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { state, actions } from '../store'
import VoiceBanner from './VoiceBanner.vue'
import Sidebar from './Sidebar.vue'
import SettingsView from './SettingsView.vue'
import ThreadPanel from './ThreadPanel.vue'
import {
  voiceState,
  beginVoiceHold,
  endVoiceHold,
  approveAndDownloadVoiceModel,
  applySuggestion,
  resetVoiceSessionForTest,
} from '../lib/voiceSession'
import type { VoiceAudioCaptureSession, VoiceEnvironment, VoiceWorkerLike } from '../lib/voiceRecorder'

class MockWorker implements VoiceWorkerLike {
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: ErrorEvent) => void) | null = null
  nextText = 'Please check the build'
  postMessage(msg: any) {
    if (msg.type === 'load') {
      queueMicrotask(() => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 2 } } as MessageEvent))
    } else if (msg.type === 'transcribe') {
      queueMicrotask(() => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: this.nextText, ms: 5 } } as MessageEvent))
    }
  }
  terminate() {}
}

describe('Hold to talk UI, consent, drafts, and never-auto-send guards', () => {
  let activeTracks = 0
  let worker: MockWorker
  let sendSpy: ReturnType<typeof vi.spyOn>
  let sendThreadSpy: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
    activeTracks = 0
    worker = new MockWorker()

    state.me = { id: 'user-1', displayName: 'Alice' }
    state.connected = true
    state.voiceEnabled = true
    state.voiceHash = 'deadbeef1234'
    state.voiceDownloadMB = 70
    state.voiceAutoSend = false
    state.servers = [{ id: 'srv-1', slug: 'ship', name: 'Ship', ownerUserId: 'user-1' }]
    state.currentServerId = 'srv-1'
    state.rooms = [
      { id: 'room-1', serverId: 'srv-1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'room-2', serverId: 'srv-1', slug: 'bridge', name: 'bridge', visibility: 'public' },
    ]
    state.currentRoomId = 'room-1'
    state.currentDMId = ''
    state.personas = [{ id: 'p-1', serverId: 'srv-1', ownerUserId: 'user-1', slug: 'Scout', displayName: 'Scout', hostKind: 'mcp', status: 'online', dmEnabled: true, respondPolicy: 'mentioned' }]
    state.registry = []
    state.roster = {}
    state.cast = {}
    state.drafts = {}
    state.threadDrafts = {}
    state.spokenDrafts = {}
    state.activeThread = null
    state.ui.view = 'chat'

    sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    sendThreadSpy = vi.spyOn(actions, 'sendThreadReply').mockImplementation(() => {})

    const env: VoiceEnvironment = {
      createWorker: () => worker,
      openAudioCapture: async (_url, onFirstSound) => {
        activeTracks += 1
        let closed = false
        const close = () => { if (!closed) { closed = true; activeTracks -= 1 } }
        setTimeout(() => onFirstSound(), 10)
        return {
          stop: () => { close(); return new Float32Array(1600) },
          abort: () => { close() },
        } as VoiceAudioCaptureSession
      },
      playReadyTone: () => {},
      now: () => Date.now(),
      trailingMs: 330,
      idleTerminateMs: 300_000,
    }
    resetVoiceSessionForTest(env)
  })

  afterEach(() => {
    resetVoiceSessionForTest(null)
    sendSpy.mockRestore()
    sendThreadSpy.mockRestore()
    vi.useRealTimers()
  })

  it('first press asks for download consent with exact MB, never says kept nowhere, and never opens mic', async () => {
    const w = mount(VoiceBanner, { props: { channelId: 'room-1' } })
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '' })
    await nextTick()

    expect(activeTracks).toBe(0)
    expect(w.text()).toContain('70 MB')
    expect(w.text()).toContain('The recording stays in your browser.')
    expect(w.text().toLowerCase()).not.toContain('kept nowhere')

    const ok = await approveAndDownloadVoiceModel()
    expect(ok).toBe(true)
    expect(voiceState.needsConsent).toBe(false)
    expect(activeTracks).toBe(0)
  })

  it('puts spoken words into the room they were spoken in behind existing draft and shows draft badge in Sidebar', async () => {
    await approveAndDownloadVoiceModel()
    state.drafts['room-1'] = 'Earlier note'
    worker.nextText = 'follow up sentence'

    beginVoiceHold({ channelId: 'room-1', existingDraftText: 'Earlier note', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(activeTracks).toBe(1)

    // Switch room while holding -> mic closes immediately, words still land in room-1!
    state.currentRoomId = 'room-2'
    await nextTick()
    expect(activeTracks).toBe(0)

    await vi.advanceTimersByTimeAsync(50)
    expect(state.drafts['room-1']).toBe('Earlier note follow up sentence')
    expect(state.drafts['room-2']).toBeUndefined()
    expect(sendSpy).not.toHaveBeenCalled()

    const sb = mount(Sidebar)
    await nextTick()
    expect(sb.find('.cm-draft-badge').exists()).toBe(true)
  })

  it('shows Did you mean chip without auto-sending, and tapping it replaces without starting countdown', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    worker.nextText = 'scout check the log'

    const w = mount(VoiceBanner, { props: { channelId: 'room-1' } })
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    await nextTick()

    expect(voiceState.countdownActive).toBe(false)
    expect(w.text()).toContain('Did you mean:')
    expect(w.text()).toContain('@Scout')

    applySuggestion(voiceState.suggestions[0].id)
    await vi.advanceTimersByTimeAsync(5000)
    expect(state.drafts['room-1']).toBe('@Scout check the log')
    expect(voiceState.countdownActive).toBe(false)
    expect(sendSpy).not.toHaveBeenCalled()
  })

  it('auto-send switch starts off in SettingsView; when on, sends 12 words once, waits on 13 words, and stops on Escape', async () => {
    await approveAndDownloadVoiceModel()
    const settings = mount(SettingsView)
    const cb = settings.find('input[type="checkbox"]')
    expect((cb.element as HTMLInputElement).checked).toBe(false)

    // Turn on via SettingsView
    await cb.setValue(true)
    expect(state.voiceAutoSend).toBe(true)

    // 13 words -> waits, no countdown
    worker.nextText = 'one two three four five six seven eight nine ten eleven twelve thirteen'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(false)
    vi.advanceTimersByTime(5000)
    expect(sendSpy).not.toHaveBeenCalled()

    // Clear draft, speak 12 words -> counts down and sends once with spoken: true!
    state.drafts['room-1'] = ''
    worker.nextText = 'one two three four five six seven eight nine ten eleven twelve'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(true)

    vi.advanceTimersByTime(4200)
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(sendSpy).toHaveBeenCalledWith(
      'one two three four five six seven eight nine ten eleven twelve',
      undefined,
      undefined,
      { spoken: true },
    )

    // Speak again, press Escape at second 1 -> stopped for good, words stay in field!
    state.drafts['room-1'] = ''
    worker.nextText = 'short test line'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(true)

    vi.advanceTimersByTime(1000)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    expect(voiceState.countdownActive).toBe(false)
    vi.advanceTimersByTime(5000)
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(state.drafts['room-1']).toBe('short test line')
  })

  it('never auto-sends slash commands or unactivated presses', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)

    worker.nextText = '/roll 1d20'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(false)
    vi.advanceTimersByTime(5000)
    expect(sendSpy).not.toHaveBeenCalled()

    state.drafts['room-1'] = ''
    worker.nextText = 'hello room'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: false })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(false)
    vi.advanceTimersByTime(5000)
    expect(sendSpy).not.toHaveBeenCalled()
  })

  it('stops countdown on B key, pointer touch, blur, or offline and never sends when reconnected', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)

    for (const trigger of [
      () => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'b', bubbles: true })),
      () => window.dispatchEvent(new Event('pointerdown', { bubbles: true })),
      () => window.dispatchEvent(new Event('blur')),
      () => { state.connected = false },
    ]) {
      state.connected = true
      window.dispatchEvent(new Event('focus'))
      state.drafts['room-1'] = ''
      worker.nextText = 'short check line'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold()
      await vi.advanceTimersByTimeAsync(400)
      expect(voiceState.countdownActive).toBe(true)

      await vi.advanceTimersByTimeAsync(1500)
      trigger()
      await nextTick()
      expect(voiceState.countdownActive).toBe(false)

      // Restoring focus/connection never resumes countdown.
      state.connected = true
      window.dispatchEvent(new Event('focus'))
      await vi.advanceTimersByTimeAsync(5000)
      expect(sendSpy).not.toHaveBeenCalled()
      expect(state.drafts['room-1']).toBe('short check line')
    }
  })

  it('blocks room auto-send if a thread opens while transcribing, clears attachments on auto-send, and cancels ThreadPanel hold on unmount', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)

    // 1. Opening a thread while a room utterance is transcribing prevents room auto-send.
    state.drafts['room-1'] = ''
    worker.nextText = 'short room check'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    // Open a thread during the trailing/transcribing phase!
    state.activeThread = { roomId: 'room-1', rootId: 'root-msg-1' }
    await vi.advanceTimersByTimeAsync(450)
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()
    expect(state.drafts['room-1']).toBe('short room check')
    state.activeThread = null

    // 2. Staged pending attachment counts as existing composer content (no auto-send),
    // and any pending attachment added during countdown is cleared cleanly on auto-send.
    state.drafts['room-1'] = ''
    state.pendingAttachments['room-1'] = [{ id: 'att-1', kind: 'image', name: 'pic.png' }]
    worker.nextText = 'picture caption'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(450)
    expect(voiceState.countdownActive).toBe(false)
    expect(sendSpy).not.toHaveBeenCalled()

    // Attachment added after countdown started is cleared when auto-send fires.
    state.drafts['room-1'] = ''
    delete state.pendingAttachments['room-1']
    worker.nextText = 'send with late attachment'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(450)
    expect(voiceState.countdownActive).toBe(true)
    state.pendingAttachments['room-1'] = [{ id: 'att-2', kind: 'image', name: 'late.png' }]
    await vi.advanceTimersByTimeAsync(4200)
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(state.pendingAttachments['room-1']).toBeUndefined()

    // 3. ThreadPanel cancels active hold on unmount and resets state cleanly.
    state.activeThread = { roomId: 'room-1', rootId: 'root-msg-1' }
    state.threadRoots['root-msg-1'] = {
      id: 'root-msg-1', roomId: 'room-1', senderId: 'user-1', sender: 'Alice', senderKind: 'human', body: 'Root', ts: new Date().toISOString(),
    }
    state.threadMessages['root-msg-1'] = []
    const tp = mount(ThreadPanel)
    await nextTick()
    const tBtn = tp.find('button.cm-voice-btn')
    expect(tBtn.exists()).toBe(true)
    await tBtn.trigger('keydown', { key: ' ' })
    await vi.advanceTimersByTimeAsync(20)
    expect(activeTracks).toBe(1)
    tp.unmount()
    expect(activeTracks).toBe(0)
  })
})
