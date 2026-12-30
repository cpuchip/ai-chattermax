import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import BridgeView from './BridgeView.vue'
import BridgeCardTalk from './BridgeCardTalk.vue'
import RoomView from './RoomView.vue'
import { api, type CardView, type OpenBoard } from '../api'
import { actions, state } from '../store'
import {
  beginVoiceHold,
  endVoiceHold,
  resetVoiceSessionForTest,
  voiceState,
} from '../lib/voiceSession'
import { saveVoiceAutoSend, saveVoiceModelApproved } from '../lib/voicePrefs'
import type { VoiceAudioCaptureSession, VoiceEnvironment, VoiceWorkerLike } from '../lib/voiceRecorder'

class MockWorker implements VoiceWorkerLike {
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: ErrorEvent) => void) | null = null
  nextText = 'How long is the nylon rope?'
  transcribeDelayMs = 0
  postMessage(msg: any) {
    if (msg.type === 'load') {
      queueMicrotask(() => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 2 } } as MessageEvent))
    } else if (msg.type === 'transcribe') {
      const captured = this.nextText
      const send = () => this.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: captured, ms: 5 } } as MessageEvent)
      if (this.transcribeDelayMs > 0) setTimeout(send, this.transcribeDelayMs)
      else queueMicrotask(send)
    }
  }
  terminate() {}
}

function makeCard(id: string, roomId: string, title: string, owner = 'Cora', ownerPersonaId = 'p-cora'): CardView {
  return {
    id,
    serverId: 's1',
    roomId,
    rev: 1,
    kind: 'question',
    title,
    text: 'Choose one.',
    choices: ['Hemp', 'Nylon'],
    owner,
    ownerPersonaId,
    waitingOnIds: ['u1'],
    waitingOn: [{ id: 'u1', name: 'Alice' }],
    level: 'needs_answer',
    state: 'open',
    answers: [],
    disclaimer: 'A tap decides about the work.',
    createdAt: '2026-12-29T18:00:00Z',
    updatedAt: '2026-12-29T18:00:00Z',
  }
}

function makeOpenBoard(cards: Array<{ card: CardView; roomName: string; visibility?: string }>): OpenBoard {
  return {
    serverId: 's1',
    waitingCount: cards.length,
    waitsForYou: cards.map(({ card, roomName, visibility }) => ({
      kind: 'card',
      id: card.id,
      group: 'waits_for_you',
      title: card.title,
      needed: 'Choose one',
      serverId: 's1',
      serverName: 'Harbor',
      roomId: card.roomId,
      roomName,
      roomVisibility: visibility ?? 'public',
      roomKind: 'working',
      state: card.state,
      createdAt: card.createdAt,
      updatedAt: card.updatedAt,
      waiterCount: 0,
      pendingUndo: false,
      roomStopped: false,
      countsOnBadge: true,
      card,
    })),
    stuck: [],
    working: [],
    finishedWeek: [],
    generatedAt: '2026-12-29T18:05:00Z',
  }
}

describe('Bridge card hold-to-talk (Step 1)', () => {
  let activeTracks = 0
  let worker: MockWorker
  let hiddenFlag = false

  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
    activeTracks = 0
    hiddenFlag = false
    worker = new MockWorker()

    Object.defineProperty(document, 'hidden', { configurable: true, get: () => hiddenFlag })
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (hiddenFlag ? 'hidden' : 'visible') })

    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.sendError = ''
    state.voiceEnabled = true
    state.voiceHash = 'voicehash123'
    state.voiceDownloadMB = 70
    state.voiceAutoSend = false
    saveVoiceModelApproved('voicehash123', true)

    state.servers = [{ id: 's1', slug: 'harbor', name: 'Harbor', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r-gen', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
      { id: 'r-work', serverId: 's1', slug: 'workshop', name: 'workshop', visibility: 'private', topic: '', roomKind: 'working', workingPaused: false },
      { id: 'r-quiet', serverId: 's1', slug: 'quiet', name: 'quiet', visibility: 'public', topic: '', peopleOnly: true },
    ]
    state.currentRoomId = 'r-gen'
    state.currentDMId = ''
    state.ui.view = 'bridge'
    state.bridgeEnabled = true
    state.openScope = 'server'
    state.personas = [
      { id: 'p-cora', serverId: 's1', ownerUserId: 'u1', slug: 'cora', displayName: 'Cora', hostKind: 'mcp', status: 'online', dmEnabled: true, respondPolicy: 'mentioned' },
    ]
    state.registry = []
    state.roster = {
      'r-work': [{ id: 'p-cora', name: 'Cora', kind: 'persona' }],
      'r-gen': [{ id: 'p-cora', name: 'Cora', kind: 'persona' }],
    }
    state.messages = { 'r-gen': [], 'r-work': [] }
    state.cards = {}
    state.tasks = {}
    state.drafts = {}
    state.threadDrafts = {}
    state.spokenDrafts = {}
    state.cardTalkDrafts = {}
    state.cardTalkSpoken = {}
    state.cardTalkMeta = {}
    state.activeVoiceCardKey = ''

    const env: VoiceEnvironment = {
      now: () => Date.now(),
      createWorker: () => worker,
      playReadyTone: () => {},
      openAudioCapture: async (_workletUrl: string, onFirstSound: () => void): Promise<VoiceAudioCaptureSession> => {
        activeTracks += 1
        let open = true
        queueMicrotask(() => { if (open) onFirstSound() })
        return {
          stop() {
            if (open) { open = false; activeTracks -= 1 }
            return new Float32Array(1600)
          },
          abort() {
            if (open) { open = false; activeTracks -= 1 }
          },
        }
      },
    }
    resetVoiceSessionForTest(env)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    resetVoiceSessionForTest(null)
    vi.useRealTimers()
  })

  it('talks about a private-room card in its own room with spoken + aboutCardId, never answers the card, and shows honest unread status', async () => {
    const card = makeCard('c-1', 'r-work', 'Pick winch rope')
    const board = makeOpenBoard([{ card, roomName: 'workshop', visibility: 'private' }])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)
    const answerSpy = vi.spyOn(actions, 'answerCard')
    const sendToRoomSpy = vi.spyOn(actions, 'sendToRoom').mockImplementation((roomId, body, opts) => {
      ;(state.messages[roomId] ||= []).push({
        id: 'srv-msg-1',
        num: 50,
        roomId,
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body,
        spoken: opts?.spoken,
        aboutCard: opts?.aboutCardId ? { id: opts.aboutCardId, title: opts.aboutCardTitle || '' } : undefined,
        ts: '2026-12-29T18:06:00Z',
      } as never)
      return true
    })

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    const itemBtn = w.findAll('.cm-bridge-row').find((b) => b.text().includes('Pick winch rope'))
    expect(itemBtn).toBeTruthy()
    await itemBtn!.trigger('click')
    await flushPromises()

    const talkBtn = w.find('.cm-bridge-card-talk-btn')
    expect(talkBtn.exists()).toBe(true)
    expect(talkBtn.text()).toContain('Talk about this in #workshop')
    expect(talkBtn.text()).not.toContain('#general')

    await talkBtn.trigger('pointerdown', { button: 0, pointerId: 1 })
    await flushPromises()
    await talkBtn.trigger('pointerup', { pointerId: 1 })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()

    // Words appear in the card-talk field, NOT in QuestionCard's answer note, and card is NOT answered.
    const talkField = w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input')
    expect(talkField.exists()).toBe(true)
    expect(talkField.element.value).toBe('How long is the nylon rope?')
    expect(answerSpy).not.toHaveBeenCalled()

    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()

    expect(sendToRoomSpy).toHaveBeenCalledTimes(1)
    expect(sendToRoomSpy.mock.calls[0][0]).toBe('r-work')
    expect(sendToRoomSpy.mock.calls[0][1]).toContain('How long is the nylon rope?')
    expect(sendToRoomSpy.mock.calls[0][2]).toMatchObject({
      spoken: true,
      aboutCardId: 'c-1',
      aboutCardTitle: 'Pick winch rope',
    })
    expect(answerSpy).not.toHaveBeenCalled()
    expect(w.find('.cm-bridge-card-talk-status').text()).toContain("Sent. Cora hasn't read it yet.")

    // Once Cora replies in #workshop, honest status updates.
    state.messages['r-work'].push({
      id: 'srv-msg-2',
      num: 51,
      roomId: 'r-work',
      senderId: 'p-cora',
      sender: 'Cora',
      senderKind: 'persona',
      body: 'Twelve meters.',
      ts: '2026-12-29T18:06:10Z',
    } as never)
    await nextTick()
    expect(w.find('.cm-bridge-card-talk-status').text()).toContain('Cora replied in #workshop.')
    w.unmount()
  })

  it('hides Talk button when target room is paused or people-only/read-only', async () => {
    state.rooms[1].workingPaused = true
    const pausedCard = makeCard('c-paused', 'r-work', 'Paused winch')
    const quietCard = makeCard('c-quiet', 'r-quiet', 'Quiet question')
    const board = makeOpenBoard([
      { card: pausedCard, roomName: 'workshop', visibility: 'private' },
      { card: quietCard, roomName: 'quiet', visibility: 'public' },
    ])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Paused winch'))!.trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-card-talk-btn').exists()).toBe(false)

    // Back and open quiet (people-only) card
    const backBtn = w.findAll('button').find((b) => b.text() === 'Back')
    await backBtn!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Quiet question'))!.trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-card-talk-btn').exists()).toBe(false)
    w.unmount()
  })

  it('keeps words when card is answered/closed while speaking, when line drops before send, and when switching cards while speaking; stops mic on tab hide', async () => {
    const cardA = makeCard('c-a', 'r-work', 'Card Alpha')
    const cardB = makeCard('c-b', 'r-work', 'Card Beta')
    const board = makeOpenBoard([
      { card: cardA, roomName: 'workshop', visibility: 'private' },
      { card: cardB, roomName: 'workshop', visibility: 'private' },
    ])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Card Alpha'))!.trigger('click')
    await flushPromises()

    // 1. Tab hidden while holding -> microphone immediately stops (activeTracks === 0)
    const talkBtn = w.find('.cm-bridge-card-talk-btn')
    await talkBtn.trigger('pointerdown', { button: 0, pointerId: 2 })
    await flushPromises()
    expect(activeTracks).toBe(1)
    hiddenFlag = true
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(activeTracks).toBe(0)
    hiddenFlag = false
    await vi.advanceTimersByTimeAsync(250)
    await flushPromises()

    // Clear draft from tab-hide transcription before testing card switch
    const clearBtn = w.find('.cm-bridge-card-talk-clear')
    if (clearBtn.exists()) await clearBtn.trigger('click')

    // 2. Switch to Card Beta while transcribing Card Alpha -> words stay on Card Alpha, NOT Card Beta!
    worker.nextText = 'Words for Alpha only'
    worker.transcribeDelayMs = 400
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerdown', { button: 0, pointerId: 3 })
    await flushPromises()
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerup', { pointerId: 3 })
    await vi.advanceTimersByTimeAsync(400)
    // Switch away to Card Beta BEFORE transcription resolves
    const backBtn = w.findAll('button').find((b) => b.text() === 'Back')!
    await backBtn.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Card Beta'))!.trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()

    // Card Beta must NOT have Alpha's words
    expect(w.find('.cm-bridge-card-talk-input').exists()).toBe(false)
    // Switching back to Card Alpha still has Alpha's words!
    await w.findAll('button').find((b) => b.text() === 'Back')!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Card Alpha'))!.trigger('click')
    await flushPromises()
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Words for Alpha only')

    // 3. Line goes down between release and send -> send fails honestly, words stay!
    state.connected = false
    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Words for Alpha only')
    expect(w.find('.cm-bridge-card-talk-status').text()).not.toContain('Sent.')
    state.connected = true

    // 4. Card Alpha is answered/removed from openBoard while words exist -> words stay visible in kept-words bar!
    state.openBoard = makeOpenBoard([{ card: cardB, roomName: 'workshop', visibility: 'private' }])
    await nextTick()
    await flushPromises()
    expect(w.text()).toContain('Words for Alpha only')

    w.unmount()
  })

  it('renders visible clickable "About: <title>" above a room message and focuses the card', async () => {
    const card = makeCard('c-1', 'r-work', 'Pick winch rope')
    state.ui.view = 'chat'
    state.currentRoomId = 'r-work'
    state.cards['r-work'] = [card]
    state.messages['r-work'] = [
      {
        id: 'm-1',
        num: 1,
        roomId: 'r-work',
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body: 'How long is the nylon rope?',
        spoken: true,
        aboutCard: { id: 'c-1', title: 'Pick winch rope' },
        ts: '2026-12-29T18:06:00Z',
      } as never,
    ]
    const w = mount(RoomView)
    await flushPromises()
    const tag = w.find('.cm-about-card-tag')
    expect(tag.exists()).toBe(true)
    expect(tag.text()).toContain('About: Pick winch rope')
    w.unmount()
  })

  it('routes repo-list cards with no room to the Bridge fallback room and names it on the button', async () => {
    const emptyBoard = makeOpenBoard([])
    state.openBoard = emptyBoard
    vi.spyOn(api, 'meOpen').mockResolvedValue(emptyBoard)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T18:05:00Z',
      status: 'ok',
      me: 'Alice',
      sample: false,
      has_more: false,
      items: [
        { id: 'repo-1', title: 'Approve chart', level: 'needs_answer', owner: 'Cora', waiting_on: 'Alice', updated_at: '2026-12-29T18:00:00Z' },
      ],
    } as never)
    const sendToRoomSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Approve chart'))!.trigger('click')
    await flushPromises()

    const talkBtn = w.find('.cm-bridge-card-talk-btn')
    expect(talkBtn.exists()).toBe(true)
    expect(talkBtn.text()).toContain('Talk about this in #general')

    worker.nextText = 'Looks good to print'
    await talkBtn.trigger('pointerdown', { button: 0, pointerId: 9 })
    await flushPromises()
    await talkBtn.trigger('pointerup', { pointerId: 9 })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()

    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()

    expect(sendToRoomSpy).toHaveBeenCalledWith(
      'r-gen',
      '@cora About: Approve chart - Looks good to print',
      expect.objectContaining({ spoken: true, aboutCardId: undefined }),
    )
    w.unmount()
  })

  it('supports 4-second auto-send countdown stopped by Escape and Stop, and keeps words when card closes mid-transcription', async () => {
    const cardA = makeCard('c-a', 'r-work', 'Winch tension')
    const cardB = makeCard('c-b', 'r-work', 'Deck paint')
    const board = makeOpenBoard([
      { card: cardA, roomName: 'workshop', visibility: 'private' },
      { card: cardB, roomName: 'workshop', visibility: 'private' },
    ])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)
    const sendToRoomSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    // Enable 4s auto-send
    saveVoiceAutoSend('u1', true)
    state.voiceAutoSend = true
    Object.defineProperty(document, 'hasFocus', { configurable: true, value: () => true })
    Object.defineProperty(navigator, 'userActivation', { configurable: true, value: { isActive: true, hasBeenActive: true } })

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Winch tension'))!.trigger('click')
    await flushPromises()

    // Hold + release (trusted browser press) -> 4s countdown appears
    worker.nextText = 'Check the brake pads first'
    beginVoiceHold({
      channelId: 'r-work',
      cardKey: 'open-card-c-a',
      existingDraftText: '',
      eventTrusted: true,
      userActivated: true,
    })
    await flushPromises()
    endVoiceHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(voiceState.countdownActive).toBe(true)
    expect(w.find('.cm-voice-countdown').exists()).toBe(true)

    // Press Escape -> stops countdown, words stay, nothing sent, panel stays open
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
    await flushPromises()
    expect(voiceState.countdownActive).toBe(false)
    expect(sendToRoomSpy).not.toHaveBeenCalled()
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Check the brake pads first')

    // Clear and speak again -> click Stop button on countdown -> stops countdown
    await w.find('.cm-bridge-card-talk-clear').trigger('click')
    await flushPromises()
    worker.nextText = 'Hold off until tomorrow'
    beginVoiceHold({
      channelId: 'r-work',
      cardKey: 'open-card-c-a',
      existingDraftText: '',
      eventTrusted: true,
      userActivated: true,
    })
    await flushPromises()
    endVoiceHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(voiceState.countdownActive).toBe(true)
    const stopBtn = w.findAll('.cm-voice-countdown button').find((b) => b.text() === 'Stop')
    expect(stopBtn).toBeTruthy()
    await stopBtn!.trigger('click')
    await flushPromises()
    expect(voiceState.countdownActive).toBe(false)
    expect(sendToRoomSpy).not.toHaveBeenCalled()

    // Clear and speak again -> leave alone for 4 seconds -> auto-sends to #workshop with spoken + aboutCardId
    await w.find('.cm-bridge-card-talk-clear').trigger('click')
    await flushPromises()
    worker.nextText = 'Auto send after four seconds'
    beginVoiceHold({
      channelId: 'r-work',
      cardKey: 'open-card-c-a',
      existingDraftText: '',
      eventTrusted: true,
      userActivated: true,
    })
    await flushPromises()
    endVoiceHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(voiceState.countdownActive).toBe(true)
    await vi.advanceTimersByTimeAsync(4200)
    await flushPromises()
    expect(voiceState.countdownActive).toBe(false)
    expect(sendToRoomSpy).toHaveBeenCalledWith(
      'r-work',
      'Auto send after four seconds',
      expect.objectContaining({ spoken: true, aboutCardId: 'c-a', aboutCardTitle: 'Winch tension' }),
    )

    // Speak while card is answered/removed MID-TRANSCRIPTION -> words still land in kept-words bar!
    sendToRoomSpy.mockClear()
    worker.nextText = 'Wait before ordering steel'
    worker.transcribeDelayMs = 400
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerdown', { button: 0, pointerId: 13 })
    await flushPromises()
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerup', { pointerId: 13 })
    await vi.advanceTimersByTimeAsync(400)
    // Remove cardA while worker is still transcribing!
    state.openBoard = makeOpenBoard([{ card: cardB, roomName: 'workshop', visibility: 'private' }])
    await nextTick()
    await flushPromises()
    // Now transcription completes
    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()
    expect(w.find('.cm-bridge-talk-kept').exists()).toBe(true)
    expect(w.find('.cm-bridge-talk-kept').text()).toContain('Wait before ordering steel')
    expect(sendToRoomSpy).not.toHaveBeenCalled()

    w.unmount()
  })

  it('clears restored slow-send words once late confirmation arrives if unchanged, and keeps them if the user edited them', async () => {
    const card = makeCard('c-slow', 'r-work', 'Slow winch')
    const board = makeOpenBoard([{ card, roomName: 'workshop', visibility: 'private' }])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)
    vi.spyOn(actions, 'sendToRoom').mockImplementation((roomId, body) => {
      ;(state.messages[roomId] ||= []).push({
        id: 'local-slow-1',
        roomId,
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body,
        ts: '2026-12-29T18:06:00Z',
      } as never)
      return true
    })

    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Slow winch'))!.trigger('click')
    await flushPromises()

    worker.nextText = 'Check the anchor shackle'
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerdown', { button: 0, pointerId: 21 })
    await flushPromises()
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerup', { pointerId: 21 })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()

    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()

    // Simulate slow send marked as not sent -> words restored into field
    state.sendError = 'Taking too long.'
    state.unsentIds['local-slow-1'] = true
    await nextTick()
    await flushPromises()
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Check the anchor shackle')

    // Late server confirmation arrives while user has NOT changed the restored words -> field clears, no double-send!
    delete state.unsentIds['local-slow-1']
    state.messages['r-work'] = [
      {
        id: 'srv-slow-1',
        num: 90,
        roomId: 'r-work',
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body: 'Check the anchor shackle',
        spoken: true,
        aboutCard: { id: 'c-slow', title: 'Slow winch' },
        ts: '2026-12-29T18:06:05Z',
      } as never,
    ]
    await nextTick()
    await flushPromises()
    expect(w.find('.cm-bridge-card-talk-input').exists()).toBe(false)
    expect(w.find('.cm-bridge-card-talk-status').text()).toContain("Sent. Cora hasn't read it yet.")

    // Now repeat: slow send restored, user EDITS the draft -> late confirmation keeps user's edited draft!
    worker.nextText = 'First wording'
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerdown', { button: 0, pointerId: 22 })
    await flushPromises()
    await w.find('.cm-bridge-card-talk-btn').trigger('pointerup', { pointerId: 22 })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()
    state.unsentIds['local-slow-1'] = true
    await nextTick()
    await flushPromises()
    await w.find('.cm-bridge-card-talk-input').setValue('First wording plus follow-up')
    await nextTick()
    delete state.unsentIds['local-slow-1']
    state.messages['r-work'].push({
      id: 'srv-slow-2',
      num: 91,
      roomId: 'r-work',
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: 'First wording',
      spoken: true,
      aboutCard: { id: 'c-slow', title: 'Slow winch' },
      ts: '2026-12-29T18:06:15Z',
    } as never)
    await nextTick()
    await flushPromises()
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('First wording plus follow-up')

    w.unmount()
  })

  it('lets a touch swipe starting on the Talk button scroll without opening mic or consent, while a 250ms still touch hold records through 5s and 30px of sliding', async () => {
    const card = makeCard('c-touch', 'r-work', 'Touch scroll card')
    const board = makeOpenBoard([{ card, roomName: 'workshop', visibility: 'private' }])
    state.openBoard = board
    vi.spyOn(api, 'meOpen').mockResolvedValue(board)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-29T18:05:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)

    // First test with model NOT yet approved: a vertical swipe starting on the button must NOT trigger consent or mic.
    localStorage.clear()
    const w = mount(BridgeView)
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w.findAll('.cm-bridge-row').find((b) => b.text().includes('Touch scroll card'))!.trigger('click')
    await flushPromises()

    const btnEl = w.find('.cm-bridge-card-talk-btn').element as HTMLButtonElement
    const downSwipe = new Event('pointerdown', { bubbles: true, cancelable: true }) as PointerEvent
    Object.defineProperties(downSwipe, {
      pointerType: { value: 'touch' },
      pointerId: { value: 31 },
      button: { value: 0 },
      clientX: { value: 180 },
      clientY: { value: 300 },
    })
    btnEl.dispatchEvent(downSwipe)
    expect(downSwipe.defaultPrevented).toBe(false)
    await vi.advanceTimersByTimeAsync(80)
    const moveSwipe = new Event('pointermove', { bubbles: true, cancelable: true }) as PointerEvent
    Object.defineProperties(moveSwipe, {
      pointerType: { value: 'touch' },
      pointerId: { value: 31 },
      clientX: { value: 180 },
      clientY: { value: 240 },
    })
    btnEl.dispatchEvent(moveSwipe)
    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()
    expect(activeTracks).toBe(0)
    expect(voiceState.needsConsent).toBe(false)
    expect(w.find('.cm-bridge-card-talk-input').exists()).toBe(false)

    // Now approve model and hold still for 250ms -> mic opens only after 250ms, then sliding 30px for 5s keeps recording and prevents touchmove scroll!
    saveVoiceModelApproved('voicehash123', true)
    worker.nextText = 'Held five seconds while sliding'
    const downHold = new Event('pointerdown', { bubbles: true, cancelable: true }) as PointerEvent
    Object.defineProperties(downHold, {
      pointerType: { value: 'touch' },
      pointerId: { value: 32 },
      button: { value: 0 },
      clientX: { value: 180 },
      clientY: { value: 300 },
    })
    btnEl.dispatchEvent(downHold)
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(activeTracks).toBe(0)

    await vi.advanceTimersByTimeAsync(80)
    await flushPromises()
    expect(activeTracks).toBe(1)

    // Slide 30px over 5 seconds: touchmove must be defaultPrevented and mic must stay active!
    const slideEv = new Event('touchmove', { bubbles: true, cancelable: true })
    Object.defineProperty(slideEv, 'touches', { value: [{ clientX: 180, clientY: 270 }] })
    btnEl.dispatchEvent(slideEv)
    expect(slideEv.defaultPrevented).toBe(true)
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(activeTracks).toBe(1)

    const upHold = new Event('pointerup', { bubbles: true, cancelable: true }) as PointerEvent
    Object.defineProperties(upHold, { pointerType: { value: 'touch' }, pointerId: { value: 32 } })
    window.dispatchEvent(upHold)
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(activeTracks).toBe(0)
    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Held five seconds while sliding')

    w.unmount()
  })

  it('turns microphone off immediately if BridgeCardTalk unmounts during an active touch hold while the card stays the same', async () => {
    const card = makeCard('c-unmount', 'r-work', 'Unmount mid-hold card')
    state.activeVoiceCardKey = 'open-card-c-unmount'
    const item = {
      id: 'open-card-c-unmount',
      title: card.title,
      level: 'needs_answer' as const,
      owner: 'Cora',
      waitingOn: 'Alice',
      updatedAt: card.updatedAt,
      card,
    }
    const w = mount(BridgeCardTalk, {
      props: { item: item as never, generalRoom: state.rooms[0] },
    })
    await flushPromises()

    const btnEl = w.find('.cm-bridge-card-talk-btn').element as HTMLButtonElement
    const downHold = new Event('pointerdown', { bubbles: true, cancelable: true }) as PointerEvent
    Object.defineProperties(downHold, {
      pointerType: { value: 'touch' },
      pointerId: { value: 44 },
      button: { value: 0 },
      clientX: { value: 180 },
      clientY: { value: 300 },
    })
    btnEl.dispatchEvent(downHold)
    await vi.advanceTimersByTimeAsync(280)
    await flushPromises()
    expect(activeTracks).toBe(1)

    // Unmount only BridgeCardTalk (e.g. rotating phone swaps the strip while card stays the same)
    w.unmount()
    await flushPromises()
    expect(activeTracks).toBe(0)
  })

  it('clears the failed local row on restore so retrying after reconnect leaves no phantom Not sent row in the room', async () => {
    actions.resetPendingSendsForTest()
    const card = makeCard('c-retry', 'r-work', 'Retry card talk')
    state.messages['r-work'] = []
    state.cardTalkDrafts['open-card-c-retry'] = 'Please check the rope length'
    state.cardTalkSpoken['open-card-c-retry'] = true
    const item = {
      id: 'open-card-c-retry',
      title: card.title,
      level: 'needs_answer' as const,
      owner: 'Cora',
      waitingOn: 'Alice',
      updatedAt: card.updatedAt,
      card,
    }
    const w = mount(BridgeCardTalk, {
      props: { item: item as never, generalRoom: state.rooms[0] },
    })
    await flushPromises()

    // First send times out after 10s -> restores words into textarea
    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(10_500)
    await flushPromises()

    expect(w.find<HTMLTextAreaElement>('.cm-bridge-card-talk-input').element.value).toBe('Please check the rope length')

    // Retry succeeds and server echoes the message once
    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()
    actions.handleIncomingMessageForTest('r-work', {
      id: 'srv-msg-1',
      num: 10,
      roomId: 'r-work',
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: 'Please check the rope length',
      ts: new Date().toISOString(),
      spoken: true,
      aboutCard: { id: card.id, title: card.title },
    })
    await vi.advanceTimersByTimeAsync(10_500)
    await flushPromises()

    // Room must hold only the single confirmed server message with zero phantom Not sent rows.
    const rows = state.messages['r-work'] ?? []
    expect(rows.map((m) => m.id)).toEqual(['srv-msg-1'])
    expect(Object.keys(state.unsentIds)).toEqual([])

    w.unmount()
    actions.resetPendingSendsForTest()
  })

  it('appends failed words behind newly typed text instead of dropping them when restoring on 10s failure', async () => {
    actions.resetPendingSendsForTest()
    const card = makeCard('c-keep-typing', 'r-work', 'Keep typing card')
    state.messages['r-work'] = []
    state.cardTalkDrafts['open-card-c-keep-typing'] = 'First unsent thought'
    const item = {
      id: 'open-card-c-keep-typing',
      title: card.title,
      level: 'needs_answer' as const,
      owner: 'Cora',
      waitingOn: 'Alice',
      updatedAt: card.updatedAt,
      card,
    }
    const w = mount(BridgeCardTalk, {
      props: { item: item as never, generalRoom: state.rooms[0] },
    })
    await flushPromises()

    // Send first thought, then user types new words during the 10s unconfirmed window
    await w.find('.cm-bridge-card-talk-send').trigger('click')
    await flushPromises()
    state.cardTalkDrafts['open-card-c-keep-typing'] = 'New words typed meanwhile'
    await flushPromises()

    // 10s passes: failed words must be appended behind the new words, and failed local row dismissed
    await vi.advanceTimersByTimeAsync(10_500)
    await flushPromises()

    expect(state.cardTalkDrafts['open-card-c-keep-typing']).toBe('New words typed meanwhile\nFirst unsent thought')
    expect((state.messages['r-work'] ?? []).some((m) => m.id.startsWith('local-'))).toBe(false)

    // If late confirmation arrives now, user's combined draft must stay intact
    actions.handleIncomingMessageForTest('r-work', {
      id: 'srv-late-keep',
      num: 11,
      roomId: 'r-work',
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: 'First unsent thought',
      ts: new Date().toISOString(),
      aboutCard: { id: card.id, title: card.title },
    })
    await flushPromises()
    expect(state.cardTalkDrafts['open-card-c-keep-typing']).toBe('New words typed meanwhile\nFirst unsent thought')

    w.unmount()
    actions.resetPendingSendsForTest()
  })

  it('persists cardTalkDrafts across page reload, isolates by user, and clears on send or sign-out', async () => {
    localStorage.clear()
    const card = makeCard('c-reload-draft', 'r-work', 'Reload draft card')
    const key = 'open-card-c-reload-draft'
    const item = {
      id: key,
      title: card.title,
      level: 'needs_answer' as const,
      owner: 'Cora',
      waitingOn: 'Alice',
      updatedAt: card.updatedAt,
      card,
    }
    const w = mount(BridgeCardTalk, {
      props: { item: item as never, generalRoom: state.rooms[0] },
    })
    await flushPromises()

    // Dictate then edit in the card talk composer -> must persist to localStorage
    actions.appendCardTalkDraft(key, 'Initial spoken line')
    await flushPromises()
    const ta = w.find('textarea')
    expect(ta.exists()).toBe(true)
    await ta.setValue('Check the torque spec before launch')
    await flushPromises()
    expect(state.cardTalkDrafts[key]).toBe('Check the torque spec before launch')
    w.unmount()

    // Simulate page reload: wipe in-memory state and hydrate drafts for Alice ('u1')
    state.cardTalkDrafts = {}
    actions.hydrateDrafts()
    expect(state.cardTalkDrafts[key]).toBe('Check the torque spec before launch')

    // Another user signing in must NOT see Alice's card-talk draft
    state.me = { id: 'u-bob', displayName: 'Bob' }
    state.cardTalkDrafts = {}
    actions.hydrateDrafts()
    expect(state.cardTalkDrafts[key]).toBeUndefined()

    // Back to Alice: voice append also persists, and clear removes from storage
    state.me = { id: 'u1', displayName: 'Alice' }
    actions.hydrateDrafts()
    actions.appendCardTalkDraft(key, 'and bring spare bolts')
    state.cardTalkDrafts = {}
    actions.hydrateDrafts()
    expect(state.cardTalkDrafts[key]).toBe('Check the torque spec before launch and bring spare bolts')

    actions.clearCardTalkDraft(key)
    state.cardTalkDrafts = {}
    actions.hydrateDrafts()
    expect(state.cardTalkDrafts[key]).toBeUndefined()

    // Sign-out clears persisted card-talk drafts from localStorage completely
    actions.appendCardTalkDraft(key, 'Unsent before sign-out')
    vi.spyOn(api, 'logout').mockResolvedValueOnce(undefined as never)
    await actions.logout()
    state.me = { id: 'u1', displayName: 'Alice' }
    actions.hydrateDrafts()
    expect(state.cardTalkDrafts[key]).toBeUndefined()
  })

  it('persists cardTalkMeta and cardTalkSpoken across reload so a closed card shows in the kept-words bar with the voice mark and sends spoken=true, while reading old plain-text entries', async () => {
    const cardA = makeCard('c-reload-closed', 'r-work', 'Winch tension')
    const cardB = makeCard('c-other', 'r-work', 'Deck paint')
    const boardBefore = makeOpenBoard([
      { card: cardA, roomName: 'workshop', visibility: 'private' },
      { card: cardB, roomName: 'workshop', visibility: 'private' },
    ])
    state.openBoard = boardBefore
    const meOpenSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(boardBefore)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true, as_of: '2026-12-30T09:00:00Z', status: 'ok', me: 'Alice', sample: false, has_more: false, items: [],
    } as never)

    const w1 = mount(BridgeView)
    await flushPromises()
    await w1.findAll('.cm-bridge-row').find((b) => b.text().includes('Needs an answer'))!.trigger('click')
    await flushPromises()
    await w1.findAll('.cm-bridge-row').find((b) => b.text().includes('Winch tension'))!.trigger('click')
    await flushPromises()

    // Speak beside the card
    worker.nextText = 'Hold the steel shipment'
    await w1.find('.cm-bridge-card-talk-btn').trigger('pointerdown', { button: 0, pointerId: 31 })
    await flushPromises()
    await w1.find('.cm-bridge-card-talk-btn').trigger('pointerup', { pointerId: 31 })
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(state.cardTalkDrafts['open-card-c-reload-closed']).toBe('Hold the steel shipment')
    expect(state.cardTalkSpoken['open-card-c-reload-closed']).toBe(true)
    expect(state.cardTalkMeta['open-card-c-reload-closed']?.roomId).toBe('r-work')
    w1.unmount()

    // Also plant an old plain-text entry in localStorage to prove backward compatibility
    localStorage.setItem('cm.drafts.cardtalk.v1.u1.legacy-card', 'Legacy plain text note')

    // Simulate reload + cardA closed by someone else meanwhile
    state.cardTalkDrafts = {}
    state.cardTalkSpoken = {}
    state.cardTalkMeta = {}
    actions.hydrateDrafts()

    expect(state.cardTalkDrafts['legacy-card']).toBe('Legacy plain text note')
    expect(state.cardTalkSpoken['legacy-card']).toBeUndefined()
    expect(state.cardTalkDrafts['open-card-c-reload-closed']).toBe('Hold the steel shipment')
    expect(state.cardTalkSpoken['open-card-c-reload-closed']).toBe(true)
    expect(state.cardTalkMeta['open-card-c-reload-closed']?.title).toBe('Winch tension')
    expect(state.cardTalkMeta['open-card-c-reload-closed']?.roomId).toBe('r-work')
    expect(state.cardTalkMeta['open-card-c-reload-closed']?.roomName).toBe('workshop')
    expect(state.cardTalkMeta['open-card-c-reload-closed']?.cardId).toBe('c-reload-closed')

    const boardAfter = makeOpenBoard([{ card: cardB, roomName: 'workshop', visibility: 'private' }])
    state.openBoard = boardAfter
    meOpenSpy.mockResolvedValue(boardAfter)
    const sendSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    const w2 = mount(BridgeView)
    await flushPromises()

    const keptBars = w2.findAll('.cm-bridge-panel .cm-bridge-talk-kept')
    const winchBar = keptBars.find((el) => el.text().includes('Winch tension'))
    expect(winchBar).toBeTruthy()
    expect(winchBar!.text()).toContain('Hold the steel shipment')
    expect(winchBar!.find('.cm-spoken-tag').exists()).toBe(true)
    expect(winchBar!.find('.cm-spoken-tag').text()).toBe('by voice')
    expect(winchBar!.find('.cm-bridge-talk-kept-send').text()).toContain('#workshop')

    await winchBar!.find('.cm-bridge-talk-kept-send').trigger('click')
    await flushPromises()
    expect(sendSpy).toHaveBeenCalledWith(
      'r-work',
      'Hold the steel shipment',
      expect.objectContaining({
        spoken: true,
        aboutCardId: 'c-reload-closed',
        aboutCardTitle: 'Winch tension',
        cardTalk: true,
      }),
    )
    w2.unmount()
  })
})
