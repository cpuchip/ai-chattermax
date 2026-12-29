import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { state, actions } from '../store'
import VoiceBanner from './VoiceBanner.vue'
import RoomView from './RoomView.vue'
import Sidebar from './Sidebar.vue'
import SettingsView from './SettingsView.vue'
import ThreadPanel from './ThreadPanel.vue'
import {
  voiceState,
  beginVoiceHold,
  endVoiceHold,
  approveAndDownloadVoiceModel,
  applySuggestion,
  sendCountdownNow,
  clearVoiceSessionOnLogout,
  resetVoiceSessionForTest,
} from '../lib/voiceSession'
import type { VoiceAudioCaptureSession, VoiceEnvironment, VoiceWorkerLike } from '../lib/voiceRecorder'

class MockWorker implements VoiceWorkerLike {
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: ErrorEvent) => void) | null = null
  nextText = 'Please check the build'
  transcribeDelayMs = 0
  postMessage(msg: any) {
    if (msg.type === 'load') {
      queueMicrotask(() => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 2 } } as MessageEvent))
    } else if (msg.type === 'transcribe') {
      const capturedText = this.nextText
      const reply = () => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: capturedText, ms: 5 } } as MessageEvent)
      if (this.transcribeDelayMs > 0) setTimeout(reply, this.transcribeDelayMs)
      else queueMicrotask(reply)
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
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    const settings = mount(SettingsView)
    try {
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

      // Clear draft, speak 12 words -> visible textarea shows them, counts down, and sends once with spoken: true!
      const ta = rv.find('textarea').element as HTMLTextAreaElement
      ta.value = ''
      await rv.find('textarea').trigger('input')
      state.drafts['room-1'] = ''
      worker.nextText = 'one two three four five six seven eight nine ten eleven twelve'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold()
      await vi.advanceTimersByTimeAsync(400)
      expect(ta.value).toBe('one two three four five six seven eight nine ten eleven twelve')
      expect(voiceState.countdownActive).toBe(true)

      vi.advanceTimersByTime(4200)
      expect(sendSpy).toHaveBeenCalledTimes(1)
      expect(sendSpy).toHaveBeenCalledWith(
        'one two three four five six seven eight nine ten eleven twelve',
        undefined,
        undefined,
        { spoken: true },
      )
      expect(ta.value).toBe('')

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
      expect(ta.value).toBe('short test line')
    } finally {
      settings.unmount()
      rv.unmount()
    }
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
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    const ta = rv.find('textarea').element as HTMLTextAreaElement
    try {
      for (const trigger of [
        () => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'b', bubbles: true })),
        () => window.dispatchEvent(new Event('pointerdown', { bubbles: true })),
        () => window.dispatchEvent(new Event('blur')),
        () => { state.connected = false },
      ]) {
        state.connected = true
        window.dispatchEvent(new Event('focus'))
        ta.value = ''
        await rv.find('textarea').trigger('input')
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
    } finally {
      rv.unmount()
    }
  })

  it('blocks room auto-send if a thread opens while transcribing, clears attachments on auto-send, and cancels ThreadPanel hold on unmount', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    const ta = rv.find('textarea').element as HTMLTextAreaElement
    try {
      // 1. Opening a thread while a room utterance is transcribing prevents room auto-send.
      ta.value = ''
      await rv.find('textarea').trigger('input')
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
      // and any pending attachment added during countdown stops countdown immediately!
      ta.value = ''
      await rv.find('textarea').trigger('input')
      state.drafts['room-1'] = ''
      state.pendingAttachments['room-1'] = [{ id: 'att-1', kind: 'image', name: 'pic.png' }]
      worker.nextText = 'picture caption'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold()
      await vi.advanceTimersByTimeAsync(450)
      expect(voiceState.countdownActive).toBe(false)
      expect(sendSpy).not.toHaveBeenCalled()

      // Attachment added (or file dragged in) during countdown stops countdown immediately!
      ta.value = ''
      await rv.find('textarea').trigger('input')
      state.drafts['room-1'] = ''
      delete state.pendingAttachments['room-1']
      worker.nextText = 'send with late attachment'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold()
      await vi.advanceTimersByTimeAsync(450)
      expect(voiceState.countdownActive).toBe(true)
      state.pendingAttachments['room-1'] = [{ id: 'att-2', kind: 'image', name: 'late.png' }]
      await nextTick()
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).not.toHaveBeenCalled()
      delete state.pendingAttachments['room-1']
    } finally {
      rv.unmount()
    }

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

  it('keeps Talk now visible when pressing Talk again during trailing/transcribing and blocks auto-send of both presses', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    worker.transcribeDelayMs = 250
    worker.nextText = 'first words'

    // Press 1 and release -> press 2 arrives 100 ms later DURING the 330 ms trailing window!
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(100)

    // Press 2 starts while Press 1 is still trailing (immediately kicks off Press 1 transcription + opens Press 2 mic)!
    beginVoiceHold({ channelId: 'room-1', existingDraftText: state.drafts['room-1'] ?? '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(activeTracks).toBe(1)
    expect(voiceState.phase).toBe('listening')

    // Press 1 finishes transcribing while Press 2 is STILL holding!
    await vi.advanceTimersByTimeAsync(260)
    expect(activeTracks).toBe(1)
    // Sign MUST stay listening / "Talk now." while mic is open!
    expect(voiceState.phase).toBe('listening')
    expect(voiceState.statusText).toBe('Talk now.')
    // Press 1's words become a draft; countdown MUST NOT start or send during Press 2!
    expect(state.drafts['room-1']).toBe('first words')
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()

    // Release Press 2 -> appends behind Press 1 and waits without auto-sending!
    worker.nextText = 'second words'
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(700)
    expect(activeTracks).toBe(0)
    expect(state.drafts['room-1']).toBe('first words second words')
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()
  })

  it('closes mic when Space is held on Talk and focus leaves button or keyup lands on window (RoomView and ThreadPanel)', async () => {
    await approveAndDownloadVoiceModel()
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    await nextTick()
    const talkBtn = rv.find('button.cm-voice-btn')
    await talkBtn.trigger('keydown', { key: ' ' })
    await vi.advanceTimersByTimeAsync(20)
    expect(activeTracks).toBe(1)

    // Focus moves away from button (e.g. to textarea) and Space is released on window
    await talkBtn.trigger('blur')
    window.dispatchEvent(new KeyboardEvent('keyup', { key: ' ', bubbles: true }))
    await vi.advanceTimersByTimeAsync(400)
    expect(activeTracks).toBe(0)
    rv.unmount()

    // Same for ThreadPanel
    state.activeThread = { roomId: 'room-1', rootId: 'root-msg-1' }
    state.threadRoots['root-msg-1'] = {
      id: 'root-msg-1', roomId: 'room-1', senderId: 'user-1', sender: 'Alice', senderKind: 'human', body: 'Root', ts: new Date().toISOString(),
    }
    state.threadMessages['root-msg-1'] = []
    const tp = mount(ThreadPanel, { attachTo: document.body })
    await nextTick()
    const tBtn = tp.find('button.cm-voice-btn')
    await tBtn.trigger('keydown', { key: ' ' })
    await vi.advanceTimersByTimeAsync(20)
    expect(activeTracks).toBe(1)

    await tBtn.trigger('blur')
    window.dispatchEvent(new KeyboardEvent('keyup', { key: ' ', bubbles: true }))
    await vi.advanceTimersByTimeAsync(400)
    expect(activeTracks).toBe(0)
    tp.unmount()
  })

  it('sends exactly once on Enter during countdown (field focused) and does not reopen mic (Talk focused)', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    await nextTick()

    // Case A: focus in composer textarea, press Enter during countdown -> sends ONCE with spoken: true!
    worker.nextText = 'check once'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    await nextTick()
    expect(voiceState.countdownActive).toBe(true)

    const ta = rv.find('textarea.cm-input').element as HTMLTextAreaElement
    ta.focus()
    ta.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await nextTick()
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(sendSpy).toHaveBeenCalledWith('check once', undefined, undefined, { spoken: true })

    // Case B: focus on Talk button, press Enter during countdown -> sends ONCE and does NOT open mic!
    sendSpy.mockClear()
    worker.nextText = 'check talk focus'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    await nextTick()
    expect(voiceState.countdownActive).toBe(true)

    const talkBtn = rv.find('button.cm-voice-btn').element as HTMLButtonElement
    talkBtn.focus()
    talkBtn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await vi.advanceTimersByTimeAsync(50)
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(activeTracks).toBe(0)

    // SMALL 10: dragging a file over RoomView stops active countdown immediately!
    sendSpy.mockClear()
    state.filesEnabled = true
    worker.nextText = 'drag stops me'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    await nextTick()
    expect(voiceState.countdownActive).toBe(true)
    const dragEv = new Event('dragenter', { bubbles: true }) as Event & { dataTransfer?: { types: string[] } }
    dragEv.dataTransfer = { types: ['Files'] }
    rv.find('section.cm-main').element.dispatchEvent(dragEv)
    await nextTick()
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(4500)
    expect(sendSpy).not.toHaveBeenCalled()
    rv.unmount()
  })

  it('blocks auto-send when typing during transcription, modifying draft, or setting a reply target', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)

    // Case A1: user types while words are still being transcribed
    worker.transcribeDelayMs = 200
    worker.nextText = 'spoken part'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(350)
    state.drafts['room-1'] = 'do not send this yet'
    await vi.advanceTimersByTimeAsync(250)
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()

    // Case A2: reply target is active when countdown would start or during countdown
    worker.transcribeDelayMs = 0
    state.drafts['room-1'] = ''
    state.replyTarget = { channel: 'room-1', id: 'm-1', sender: 'Bob', quote: 'hi' }
    worker.nextText = 'reply check'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()
    state.replyTarget = null
  })

  it('clears error card, retry audio, worker, and countdown on sign-out so next user never gets previous words', async () => {
    await approveAndDownloadVoiceModel()
    const origPost = worker.postMessage.bind(worker)
    worker.postMessage = (msg: any) => {
      if (msg.type === 'transcribe') {
        queueMicrotask(() => worker.onmessage?.({ data: { id: msg.id, ok: false, error: 'boom' } } as MessageEvent))
        return
      }
      origPost(msg)
    }

    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(voiceState.canRetry).toBe(true)
    expect(voiceState.errorText).toContain('still in memory')

    // User 1 signs out, User 2 signs in on the same page
    await actions.logout()
    await nextTick()
    state.me = { id: 'user-2', displayName: 'Bob' }
    await nextTick()
    expect(voiceState.canRetry).toBe(false)
    expect(voiceState.errorText).toBe('')
    expect(voiceState.phase).toBe('idle')

    // Also verify logout MID-TRANSCRIPTION does not re-populate error/retry state on microtask rejection!
    worker.postMessage = origPost
    worker.transcribeDelayMs = 500
    state.me = { id: 'user-1', displayName: 'Alice' }
    state.currentRoomId = 'room-1'
    await nextTick()
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(350)
    expect(voiceState.phase).toBe('transcribing')

    clearVoiceSessionOnLogout()
    await Promise.resolve()
    await Promise.resolve()
    await nextTick()
    expect(voiceState.phase).toBe('idle')
    expect(voiceState.errorText).toBe('')
    expect(voiceState.canRetry).toBe(false)
  })

  it('ignores synthetic Alt+V and blocks auto-send on untrusted press when userActivation is false', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []
    const origUA = (navigator as any).userActivation
    Object.defineProperty(navigator, 'userActivation', {
      configurable: true,
      value: { isActive: false, hasBeenActive: false },
    })

    const rv = mount(RoomView, { attachTo: document.body })
    await nextTick()
    try {
      // Synthetic Alt+V (isTrusted=false, userActivation.isActive=false)
      window.dispatchEvent(new KeyboardEvent('keydown', { altKey: true, code: 'KeyV', bubbles: true }))
      await vi.advanceTimersByTimeAsync(30)
      expect(activeTracks).toBe(0)
      window.dispatchEvent(new KeyboardEvent('keyup', { code: 'KeyV', bubbles: true }))
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).not.toHaveBeenCalled()

      // Synthetic untrusted button press also must NEVER auto-send
      const talkBtn = rv.find('button.cm-voice-btn')
      await talkBtn.trigger('keydown', { key: ' ' })
      await vi.advanceTimersByTimeAsync(20)
      await talkBtn.trigger('keyup', { key: ' ' })
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).not.toHaveBeenCalled()
    } finally {
      rv.unmount()
      Object.defineProperty(navigator, 'userActivation', { configurable: true, value: origUA })
    }
  })

  it('stops auto-send when turned off in another tab via localStorage', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    expect(state.voiceAutoSend).toBe(true)

    // Another tab turns the switch OFF in localStorage without updating this tab's state ref!
    localStorage.setItem('cm-voice-autosend:user-1', '0')

    worker.nextText = 'do not auto send'
    beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    endVoiceHold()
    await vi.advanceTimersByTimeAsync(450)
    expect(voiceState.countdownActive).toBe(false)
    await vi.advanceTimersByTimeAsync(5000)
    expect(sendSpy).not.toHaveBeenCalled()
  })

  it('deletes transformers-cache when voice is disabled and clears cache and consent from Settings Remove voice files', async () => {
    const deletedCaches: string[] = []
    const origCaches = (globalThis as any).caches
    ;(globalThis as any).caches = {
      delete: async (name: string) => { deletedCaches.push(name); return true },
      open: async () => ({ keys: async () => [], delete: async () => true }),
    }
    try {
      await approveAndDownloadVoiceModel()
      const settings = mount(SettingsView)
      const rmBtn = settings.find('[data-voice-remove-files]')
      expect(rmBtn.exists()).toBe(true)
      expect(rmBtn.text()).toContain('Remove voice files')
      await rmBtn.trigger('click')
      await vi.advanceTimersByTimeAsync(10)
      expect(deletedCaches).toContain('transformers-cache')
      // Consent approval was revoked so next press asks again!
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      expect(voiceState.needsConsent).toBe(true)
      settings.unmount()

      // When server turns voice off (VOICE=0), the whole store is deleted.
      deletedCaches.length = 0
      state.voiceEnabled = false
      await nextTick()
      expect(deletedCaches).toContain('transformers-cache')
    } finally {
      ;(globalThis as any).caches = origCaches
    }
  })

  it('shows spoken words in the focused composer, preserves typing and IME composition, and requires the visible field to match for auto-send', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []

    const rv = mount(RoomView, { attachTo: document.body })
    const ta = rv.find('textarea').element as HTMLTextAreaElement
    try {
      // 1. Cursor focused in empty field -> spoken words MUST appear in the visible textarea AND show during countdown!
      ta.focus()
      expect(document.activeElement).toBe(ta)
      worker.nextText = 'check the log'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(ta.value).toBe('check the log')
      expect(voiceState.countdownActive).toBe(true)

      // During the 4 s countdown, visible textarea holds the exact spoken words; then auto-sends once and clears!
      await vi.advanceTimersByTimeAsync(2000)
      expect(ta.value).toBe('check the log')
      await vi.advanceTimersByTimeAsync(2500)
      expect(sendSpy).toHaveBeenCalledTimes(1)
      expect(ta.value).toBe('')

      // 2. Typing while spoken words are being transcribed: append to live text, keep cursor, lose no letters, never auto-send!
      worker.transcribeDelayMs = 200
      worker.nextText = 'spoken tail'
      ta.focus()
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      // User starts typing before transcription returns!
      ta.value = 'typed first'
      ta.setSelectionRange(5, 5)
      await rv.find('textarea').trigger('input')
      await vi.advanceTimersByTimeAsync(600)
      await nextTick()
      expect(ta.value).toBe('typed first spoken tail')
      expect(ta.selectionStart).toBe(5)
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(5000)
      expect(sendSpy).toHaveBeenCalledTimes(1)

      // 3. IME composition open when spoken words arrive -> waits for compositionend, keeps both, never auto-sends!
      ta.value = ''
      await rv.find('textarea').trigger('input')
      state.drafts['room-1'] = ''
      worker.transcribeDelayMs = 150
      worker.nextText = 'spoken after ime'
      ta.focus()
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      await rv.find('textarea').trigger('compositionstart')
      ta.value = 'komp'
      await rv.find('textarea').trigger('input')
      await vi.advanceTimersByTimeAsync(550)
      await nextTick()
      // Still composing -> spoken words queued, NOT disrupting IME composition, NO auto-send!
      expect(ta.value).toBe('komp')
      expect(voiceState.countdownActive).toBe(false)
      ta.value = 'composed'
      await rv.find('textarea').trigger('compositionend')
      await nextTick()
      expect(ta.value).toBe('composed spoken after ime')
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(5000)
      expect(sendSpy).toHaveBeenCalledTimes(1)

      // 4. Auto-send NEVER fires if the visible field is not mounted (even when state.drafts has the spoken text).
      rv.unmount()
      state.drafts['room-1'] = ''
      worker.transcribeDelayMs = 0
      worker.nextText = 'orphan spoken text'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', userActivated: true })
      await vi.advanceTimersByTimeAsync(20)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(500)
      expect(state.drafts['room-1']).toBe('orphan spoken text')
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(5000)
      expect(sendSpy).toHaveBeenCalledTimes(1)
    } finally {
      rv.unmount()
    }
  })

  it('auto-sends after a >5 s hold when userActivation was active at press even if expired at release, and blocks when active at neither', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []
    const rv = mount(RoomView, { attachTo: document.body })
    try {
      // Case 1: Active at press (true), expired by release (false), both trusted -> counts down and sends!
      worker.nextText = 'long twelve word sentence spoken over six seconds'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(6500)
      endVoiceHold({ eventTrusted: true, userActivated: false })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(voiceState.countdownActive).toBe(true)
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).toHaveBeenCalledTimes(1)

      // Case 2: Inactive at press (false) AND inactive at release (false) -> words stay in field, NO countdown!
      state.drafts['room-1'] = ''
      worker.nextText = 'no activation at either end'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', eventTrusted: true, userActivated: false })
      await vi.advanceTimersByTimeAsync(100)
      endVoiceHold({ eventTrusted: true, userActivated: false })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(state.drafts['room-1']).toBe('no activation at either end')
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).toHaveBeenCalledTimes(1)

      // Case 3: Active at release only (touch gesture: press false, release true), both trusted -> counts down!
      state.drafts['room-1'] = ''
      const ta = rv.find('textarea').element as HTMLTextAreaElement
      ta.value = ''
      await rv.find('textarea').trigger('input')
      worker.nextText = 'touch release activation'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', eventTrusted: true, userActivated: false })
      await vi.advanceTimersByTimeAsync(100)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(voiceState.countdownActive).toBe(true)
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).toHaveBeenCalledTimes(2)

      // Case 4: Untrusted press or untrusted release NEVER counts down even if active.
      state.drafts['room-1'] = ''
      worker.nextText = 'untrusted release blocked'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(100)
      endVoiceHold({ eventTrusted: false, userActivated: true })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(voiceState.countdownActive).toBe(false)
      await vi.advanceTimersByTimeAsync(4500)
      expect(sendSpy).toHaveBeenCalledTimes(2)
    } finally {
      rv.unmount()
    }
  })

  it('keeps spoken draft intact when Send now is triggered right as the line goes offline', async () => {
    await approveAndDownloadVoiceModel()
    actions.setVoiceAutoSend(true)
    state.messages['room-1'] = []
    state.sendError = ''
    const rv = mount(RoomView, { attachTo: document.body })
    try {
      worker.nextText = 'Hold on do not lose this'
      beginVoiceHold({ channelId: 'room-1', existingDraftText: '', eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(100)
      endVoiceHold({ eventTrusted: true, userActivated: true })
      await vi.advanceTimersByTimeAsync(400)
      await nextTick()
      expect(voiceState.countdownActive).toBe(true)
      expect(state.drafts['room-1']).toBe('Hold on do not lose this')

      // Line drops right before user clicks Send now / presses Enter (before async watcher flushes).
      state.connected = false
      sendCountdownNow()
      await nextTick()

      expect(sendSpy).not.toHaveBeenCalled()
      expect(state.drafts['room-1']).toBe('Hold on do not lose this')
      expect((rv.find('textarea').element as HTMLTextAreaElement).value).toBe('Hold on do not lose this')
    } finally {
      rv.unmount()
    }
  })
})
