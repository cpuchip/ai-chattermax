import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import BridgeView from './BridgeView.vue'
import BridgeAnswerPanel from './BridgeAnswerPanel.vue'
import RoomView from './RoomView.vue'
import SearchModal from './SearchModal.vue'
import { api, type CardView, type OpenBoard, type TaskView } from '../api'
import { bridgeDoorState, resetBridgeDoor } from '../lib/bridge'
import { actions, state } from '../store'

function makeCard(overrides: Partial<CardView> = {}): CardView {
  return {
    id: 'card-principles',
    serverId: 's1',
    roomId: 'r-gen',
    rev: 1,
    kind: 'question',
    title: 'Six design principles: do you both agree?',
    text: 'Please review:\n\n- **Principle 1**: low friction\n- **Principle 2**: stay in the room\n\n<script>window.__xss = 1</script>',
    choices: ['Yes, agree', 'Change one', 'Discuss first'],
    owner: 'Cora',
    waitingOnIds: ['u1', 'u2'],
    waitingOn: [
      { id: 'u1', name: 'Alice' },
      { id: 'u2', name: 'Bob' },
    ],
    level: 'needs_answer',
    state: 'open',
    answers: [],
    disclaimer: 'A tap decides about the work.',
    createdAt: '2026-12-29T01:00:00Z',
    updatedAt: '2026-12-29T01:00:00Z',
    ...overrides,
  }
}

function makeSecondCard(): CardView {
  return makeCard({
    id: 'card-lantern',
    title: 'Lantern brightness for evening watch',
    text: 'Keep warm gold or dim slightly?',
    choices: ['Keep warm gold', 'Dim slightly'],
    owner: 'Cora',
    waitingOnIds: ['u1'],
    waitingOn: [{ id: 'u1', name: 'Alice' }],
  })
}

function makeOpenBoard(cards: CardView[] = [makeCard(), makeSecondCard()], extraTasks: OpenBoard['waitsForYou'] = []): OpenBoard {
  const cardItems = cards.map((c) => ({
    id: c.id,
    kind: 'card' as const,
    group: 'waits_for_you' as const,
    serverId: 's1',
    serverName: 'Ship',
    roomId: c.roomId,
    roomName: 'General',
    roomVisibility: 'public',
    roomKind: 'people',
    roomStopped: false,
    title: c.title,
    needed: 'Waiting for your answer',
    who: c.owner,
    state: c.state,
    waiterCount: c.waitingOn.length,
    countsOnBadge: c.state === 'open' && c.waitingOnIds.includes('u1') && !c.answers.some((a) => a.byId === 'u1'),
    pendingUndo: Boolean(c.pendingUntil),
    sourceMessageId: 'm-' + c.id,
    createdAt: c.createdAt,
    updatedAt: c.updatedAt,
    card: c,
  }))
  const waitsForYou = [...cardItems, ...extraTasks]
  const waitingCount = waitsForYou.filter((i) => i.countsOnBadge).length
  return {
    serverId: 's1',
    waitingCount,
    waitsForYou,
    stuck: [],
    working: [],
    finishedWeek: [],
    generatedAt: '2026-12-29T02:00:00Z',
  }
}

function setupState() {
  resetBridgeDoor()
  state.me = { id: 'u1', displayName: 'Alice' }
  state.servers = [{ id: 's1', slug: 'ship', name: 'Ship', ownerUserId: 'u1' }]
  state.currentServerId = 's1'
  state.bridgeEnabled = true
  state.ui.view = 'bridge'
  state.rooms = [{ id: 'r-gen', serverId: 's1', slug: 'general', name: 'General', visibility: 'public' }]
  state.messages = { 'r-gen': [] }
  state.tasks = {}
  state.openScope = 'server'
  state.openBoard = null
  state.sendError = ''
  vi.spyOn(actions, 'ensureRoomSubscribed').mockImplementation(() => {})
}

describe('Bridge inline answering (question cards, tasks, shared list)', () => {
  const mounted: ReturnType<typeof mount>[] = []
  const track = <T extends ReturnType<typeof mount>>(w: T): T => {
    mounted.push(w)
    return w
  }

  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    setupState()
  })

  afterEach(() => {
    while (mounted.length) mounted.pop()?.unmount()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('answers a question card right on the Bridge, keeps view on Bridge, drops my count (not Bob), shows Noted + Undo, auto-advances after 1.5s, and Undo restores count', async () => {
    vi.useFakeTimers()
    const card1 = makeCard()
    const card2 = makeSecondCard()
    let currentBoard = makeOpenBoard([card1, card2])

    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockImplementation(async () => currentBoard)

    const answeredCard1: CardView = {
      ...card1,
      rev: 2,
      state: 'open', // still waiting on Bob (u2)
      waitingOnIds: ['u2'],
      waitingOn: [{ id: 'u2', name: 'Bob' }],
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', at: '2026-12-29T02:05:00Z' }],
      pendingUntil: new Date(Date.now() + 60_000).toISOString(),
    }

    const ansSpy = vi.spyOn(api, 'answerCard').mockImplementation(async () => {
      currentBoard = makeOpenBoard([answeredCard1, card2])
      return answeredCard1
    })
    const undoSpy = vi.spyOn(api, 'undoCardAnswer').mockImplementation(async () => {
      currentBoard = makeOpenBoard([card1, card2])
      return card1
    })

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()

    // Initial counts: 2 waiting for Alice, 1 waiting for Bob
    state.openAllWaitingCount = 2
    expect(bridgeDoorState.waitingCount).toBe(2)
    expect(w.find('[data-chair="Alice"]').exists()).toBe(true)
    expect(w.find('[data-chair="Bob"]').exists()).toBe(true)

    // Click Alice's chair -> opens card 1
    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()
    vi.advanceTimersByTime(50)

    // Desktop (> 700px): opens in the right column without covering the room picture
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    const panel = w.find('.cm-bridge-panel')
    expect(panel.exists()).toBe(true)
    expect(panel.text()).toContain('Six design principles: do you both agree?')

    // Markdown bold & list rendered, script stays text (zero <script> tags)
    expect(panel.find('strong').exists()).toBe(true)
    expect(panel.findAll('li').length).toBe(2)
    expect(panel.find('script').exists()).toBe(false)
    expect(panel.text()).toContain('<script>window.__xss = 1</script>')

    // Click "Yes, agree"
    const yesBtn = panel.findAll('.cm-qcard-choice').find((b) => b.text().includes('Yes, agree'))
    expect(yesBtn?.exists()).toBe(true)
    await yesBtn!.trigger('click')
    await flushPromises()

    // View stays on Bridge
    expect(state.ui.view).toBe('bridge')
    expect(ansSpy).toHaveBeenCalledWith('card-principles', 1, 'Yes, agree', '')

    // Count drops immediately for Alice (2 -> 1) on Bridge AND Waits for me, NOT for Bob (still 1)
    expect(bridgeDoorState.waitingCount).toBe(1)
    expect(state.openAllWaitingCount).toBe(1)
    expect(w.text()).toContain('you · 1')
    expect(w.find('[data-chair="Bob"]').exists()).toBe(true)

    // Short "Noted" confirmation with what I answered, who hears it, and Undo
    expect(w.find('.cm-bridge-noted').exists()).toBe(true)
    expect(w.find('.cm-bridge-noted').text()).toContain('Noted')
    expect(w.find('.cm-bridge-noted').text()).toContain('Yes, agree')
    expect(w.find('.cm-bridge-noted').text()).toContain('Cora')
    expect(w.find('.cm-bridge-noted-undo').exists()).toBe(true)

    // After ~1.5s, advances to next question in the right column while Undo stays reachable above it
    vi.advanceTimersByTime(1600)
    await flushPromises()
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('Lantern brightness for evening watch')
    expect(w.find('.cm-bridge-noted-undo').exists()).toBe(true)

    // Undo brings the number right back (1 -> 2) on both Bridge and Waits for me
    await w.find('.cm-bridge-noted-undo').trigger('click')
    await flushPromises()
    expect(undoSpy).toHaveBeenCalledWith('card-principles', 2, '2026-12-29T02:05:00Z')
    expect(bridgeDoorState.waitingCount).toBe(2)
    expect(state.openAllWaitingCount).toBe(2)
    expect(w.text()).toContain('you · 2')

    w.unmount()
  })

  it('shows NO answer buttons to somebody the question is not waiting for (twin: right person sees them)', async () => {
    const cardForBobOnly = makeCard({
      waitingOnIds: ['u2'],
      waitingOn: [{ id: 'u2', name: 'Bob' }],
    })
    const wOther = mount(BridgeAnswerPanel, {
      props: {
        item: {
          id: 'open-card-1',
          title: cardForBobOnly.title,
          level: 'needs_answer',
          stopped: '',
          text: cardForBobOnly.text,
          shortened: false,
          owner: cardForBobOnly.owner,
          ownerSlug: '',
          ownerRoomId: 'r-gen',
          waitingOn: 'Bob',
          waitingKnown: true,
          link: '',
          updatedAt: cardForBobOnly.updatedAt,
          card: cardForBobOnly,
        },
        me: { id: 'u1', displayName: 'Alice' },
        generalRoom: state.rooms[0],
        canReplyList: false,
        remainingCount: 0,
      },
    })
    expect(wOther.findAll('.cm-qcard-choice')).toHaveLength(0)
    expect(wOther.find('.cm-qcard-words-input').exists()).toBe(false)

    // Twin: Bob (u2) DOES see the choice buttons and own-words input
    const wWaiter = mount(BridgeAnswerPanel, {
      props: {
        item: {
          id: 'open-card-1',
          title: cardForBobOnly.title,
          level: 'needs_answer',
          stopped: '',
          text: cardForBobOnly.text,
          shortened: false,
          owner: cardForBobOnly.owner,
          ownerSlug: '',
          ownerRoomId: 'r-gen',
          waitingOn: 'Bob',
          waitingKnown: true,
          link: '',
          updatedAt: cardForBobOnly.updatedAt,
          card: cardForBobOnly,
        },
        me: { id: 'u2', displayName: 'Bob' },
        generalRoom: state.rooms[0],
        canReplyList: false,
        remainingCount: 0,
      },
    })
    expect(wWaiter.findAll('.cm-qcard-choice')).toHaveLength(3)
    expect(wWaiter.find('.cm-qcard-words-input').exists()).toBe(true)
  })

  it('Later sends nothing; empty choices never invent choices and allow own-words answer; pure panel makes zero network calls', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch')
    const ansSpy = vi.spyOn(api, 'answerCard')
    const noChoiceCard = makeCard({ choices: [] })

    const w = mount(BridgeAnswerPanel, {
      props: {
        item: {
          id: 'open-card-free',
          title: noChoiceCard.title,
          level: 'needs_answer',
          stopped: '',
          text: noChoiceCard.text,
          shortened: false,
          owner: noChoiceCard.owner,
          ownerSlug: '',
          ownerRoomId: 'r-gen',
          waitingOn: 'Alice',
          waitingKnown: true,
          link: '',
          updatedAt: noChoiceCard.updatedAt,
          card: noChoiceCard,
        },
        me: { id: 'u1', displayName: 'Alice' },
        generalRoom: state.rooms[0],
        canReplyList: false,
        remainingCount: 0,
      },
    })

    // Never invents choices
    expect(w.findAll('.cm-qcard-choice')).toHaveLength(0)

    // Clicking Later emits later and sends NOTHING
    await w.find('.cm-qcard-later').trigger('click')
    expect(w.emitted('later')).toBeTruthy()
    expect(ansSpy).not.toHaveBeenCalled()
    expect(fetchSpy).not.toHaveBeenCalled()

    // Own words alone emits answer with choice='' and note='Ship it tomorrow'
    await w.find('.cm-qcard-words-input').setValue('Ship it tomorrow')
    await w.find('.cm-qcard-words-row').trigger('submit')
    expect(w.emitted('answer')?.[0]).toEqual([{ card: noChoiceCard, choice: '', note: 'Ship it tomorrow', done: expect.any(Function) }])
    expect(ansSpy).not.toHaveBeenCalled()
    expect(fetchSpy).not.toHaveBeenCalled()
  })

  it('shared-list entry without a card says "goes to <owner> in #General" before tap and "sent, waiting for the list" after, NEVER "answered"', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [
        {
          id: '91',
          title: 'Trim the sail',
          level: 'needs_answer',
          text: '**Check** the lines',
          owner: 'Cora',
          owner_slug: 'cora',
          owner_room_id: 'r-gen',
          waiting_on: 'Alice',
          waiting_known: true,
          updated_at: '2026-12-29T01:55:00Z',
        },
      ],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))
    const sendSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    const w = track(mount(BridgeView))
    await flushPromises()

    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()

    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    const panel = w.find('.cm-bridge-panel')
    expect(panel.text().toLowerCase()).toContain('goes to cora in #general')
    expect(panel.text().toLowerCase()).not.toContain('answered')

    await panel.find('.cm-bridge-reply-input').setValue('Looks good to me')
    await panel.find('.cm-bridge-reply-form').trigger('submit.prevent')
    await flushPromises()

    expect(sendSpy).toHaveBeenCalledWith('r-gen', '@cora, about "Trim the sail": Looks good to me')
    expect(panel.text()).toContain('Sending…')
    expect(panel.text().toLowerCase()).not.toContain('sent, waiting for the list')
    expect(panel.text().toLowerCase()).not.toContain('answered')

    state.messages['r-gen'] = [{
      id: 'srv-list-1',
      num: 1,
      senderId: state.me!.id,
      sender: state.me!.displayName,
      senderKind: 'human',
      body: '@cora, about "Trim the sail": Looks good to me',
      ts: new Date().toISOString(),
    }]
    await flushPromises()
    expect(panel.text().toLowerCase()).toContain('sent, waiting for the list')
    expect(panel.text().toLowerCase()).not.toContain('answered')
    w.unmount()
  })

  it('renders TaskCard on the Bridge for open tasks with same rights as in the room', async () => {
    const taskView: TaskView = {
      id: 't-1',
      serverId: 's1',
      roomId: 'r-gen',
      rev: 1,
      kind: 'task',
      title: 'Check lantern lens',
      state: 'waiting',
      waitingFor: 'person_check',
      waitingSummary: 'Waiting for your check',
      goalVersion: 1,
      goal: {
        version: 1,
        outcome: 'Lens is clean',
        writtenBy: { kind: 'user', id: 'u1', name: 'Alice' },
        createdAt: '2026-12-29T01:00:00Z',
        criteria: [{ id: 'cr1', position: 1, name: 'clean', text: 'No smudges', personDecides: true, passed: false }],
      },
      handinVersion: 1,
      handin: {
        version: 1,
        goalVersion: 1,
        by: { kind: 'persona', id: 'p1', name: 'Cora' },
        summary: 'Polished',
        answers: [{ criterionId: 'cr1', criterionName: 'clean', answer: 'Checked', evidence: 'Photo' }],
        createdAt: '2026-12-29T01:30:00Z',
      },
      checks: [],
      back: [],
      builders: [{ kind: 'persona', id: 'p1', name: 'Cora' }],
      use: 'used_today',
      createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
      createdAt: '2026-12-29T01:00:00Z',
      updatedAt: '2026-12-29T01:30:00Z',
    }
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(
      makeOpenBoard([], [
        {
          id: 't-1',
          kind: 'task',
          group: 'waits_for_you',
          serverId: 's1',
          serverName: 'Ship',
          roomId: 'r-gen',
          roomName: 'General',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: 'Check lantern lens',
          needed: 'Waiting for your check',
          who: 'Cora',
          state: 'waiting',
          waitingFor: 'person_check',
          waiterCount: 0,
          countsOnBadge: true,
          sourceMessageId: 'm-t1',
          createdAt: '2026-12-29T01:00:00Z',
          updatedAt: '2026-12-29T01:30:00Z',
        },
      ]),
    )
    vi.spyOn(api, 'getTask').mockResolvedValue(taskView)

    const w = track(mount(BridgeView))
    await flushPromises()

    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()

    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    const panel = w.find('.cm-bridge-panel')
    expect(panel.find('.cm-task-card').exists()).toBe(true)
    expect(panel.text()).toContain('Pass')
    expect(panel.text()).toContain('Hand back')
    expect(panel.text()).toContain('See it in the chat')
    w.unmount()
  })

  it('keyboard 1-4 picks, Enter sends, Esc closes ONLY while panel has focus, and opening press does not answer', async () => {
    vi.useFakeTimers()
    const card1 = makeCard()
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([card1]))
    const ansSpy = vi.spyOn(api, 'answerCard').mockResolvedValue({
      ...card1,
      rev: 2,
      state: 'answered',
      waitingOnIds: [],
      waitingOn: [],
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Change one', at: '2026-12-29T02:05:00Z' }],
      pendingUntil: new Date(Date.now() + 60_000).toISOString(),
    })

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()

    // Open chair
    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(50)
    await flushPromises()

    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    const panel = w.find('.cm-bridge-panel')
    // Focus landed on first choice button, nothing answered yet
    const choices = panel.findAll('.cm-qcard-choice')
    expect(document.activeElement).toBe(choices[0].element)
    expect(ansSpy).not.toHaveBeenCalled()

    // Key '2' outside the panel does NOTHING
    document.body.dispatchEvent(new KeyboardEvent('keydown', { key: '2', bubbles: true }))
    document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(ansSpy).not.toHaveBeenCalled()

    // Key '2' inside the focused panel picks choice 2 ("Change one"), Enter sends it
    await panel.trigger('keydown', { key: '2' })
    expect(choices[1].classes()).toContain('picked')
    expect(ansSpy).not.toHaveBeenCalled()

    await panel.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(ansSpy).toHaveBeenCalledWith('card-principles', 1, 'Change one', '')

    w.unmount()
  })

  it('refreshes on window focus and every 30 s while open', async () => {
    vi.useFakeTimers()
    const bridgeSpy = vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    const openSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))

    const w = track(mount(BridgeView))
    await flushPromises()
    expect(bridgeSpy).toHaveBeenCalledTimes(1)
    expect(openSpy).toHaveBeenCalledTimes(1)

    // Window focus triggers refresh
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(bridgeSpy).toHaveBeenCalledTimes(2)
    expect(openSpy).toHaveBeenCalledTimes(2)

    // 30 s tick triggers refresh
    vi.advanceTimersByTime(30_000)
    await flushPromises()
    expect(bridgeSpy).toHaveBeenCalledTimes(3)
    expect(openSpy).toHaveBeenCalledTimes(3)

    w.unmount()
  })

  it('opens phone essentials list first with one-tap Waiting for you, working Stop button, and Show room toggle', async () => {
    const card1 = makeCard()
    state.rooms = [
      { id: 'r-gen', serverId: 's1', slug: 'general', name: 'General', visibility: 'public', roomKind: 'working', workingPaused: false },
    ]
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([card1]))
    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockResolvedValue({
      ...state.rooms[0],
      workingPaused: true,
    })

    const w = track(mount(BridgeView))
    await flushPromises()

    // Essentials list is active by default (mobile-room class NOT set)
    expect(w.find('.cm-bridge-grid').classes()).not.toContain('mobile-room')
    expect(w.find('.cm-bridge-mobile-lead').text()).toContain('Six design principles: do you both agree?')
    expect(w.find('.cm-bridge-mobile-toggle').text()).toBe('Show room')

    // Stop button triggers workingPaused: true
    await w.find('.cm-bridge-stop-btn').trigger('click')
    await flushPromises()
    expect(workSpy).toHaveBeenCalledWith('r-gen', { workingPaused: true })

    // Toggling Show room switches to room view and back to list
    await w.find('.cm-bridge-mobile-toggle').trigger('click')
    expect(w.find('.cm-bridge-grid').classes()).toContain('mobile-room')
    expect(w.find('.cm-bridge-mobile-toggle').text()).toBe('Back to list')
  })

  it('keeps phone lead card in place as Noted during the 1.5s pause without jumping to the places list', async () => {
    vi.useFakeTimers()
    const card1 = makeCard({ id: 'card-a', title: 'First phone question' })
    const card2 = makeCard({ id: 'card-b', title: 'Second phone question', choices: ['Option 1', 'Option 2'] })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    let currentCards = [card1, card2]
    vi.spyOn(api, 'meOpen').mockImplementation(async () => makeOpenBoard(currentCards))
    vi.spyOn(api, 'answerCard').mockImplementation(async () => {
      const updated = {
        ...card1,
        rev: 2,
        state: 'answered',
        waitingOnIds: [],
        waitingOn: [],
        answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', at: '2026-12-29T02:05:00Z' }],
        pendingUntil: new Date(Date.now() + 60_000).toISOString(),
      }
      currentCards = [updated, card2]
      return updated
    })

    const w = track(mount(BridgeView))
    await flushPromises()

    const leadBefore = w.find('.cm-bridge-mobile-lead-card')
    expect(leadBefore.exists()).toBe(true)
    expect(leadBefore.text()).toContain('First phone question')

    // Tap first choice in the phone lead card
    const yesBtn = leadBefore.findAll('.cm-qcard-choice').find((b) => b.text().includes('Yes, agree'))
    expect(yesBtn?.exists()).toBe(true)
    await yesBtn!.trigger('click')
    await flushPromises()

    // Lead container MUST stay mounted in the exact same spot with Noted + Undo + Next
    const leadDuringPause = w.find('.cm-bridge-mobile-lead-card')
    expect(leadDuringPause.exists()).toBe(true)
    expect(leadDuringPause.find('.cm-bridge-noted').exists()).toBe(true)
    expect(leadDuringPause.text()).toContain('Noted')
    expect(leadDuringPause.text()).toContain('Yes, agree')
    // No duplicate top noted banner while inside the lead card
    expect(w.findAll('.cm-bridge-panel .cm-bridge-noted')).toHaveLength(1)

    // After 1.5s, the next question enters the same spot
    vi.advanceTimersByTime(1600)
    await flushPromises()
    expect(w.find('.cm-bridge-mobile-lead-card').text()).toContain('Second phone question')
    w.unmount()
  })

  it('draws QuestionCard in the room feed (RoomView) using the same component', async () => {
    const card = makeCard({ id: 'card-room-1', roomId: 'r-gen', title: 'Room question card' })
    state.currentRoomId = 'r-gen'
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.messages = {
      'r-gen': [
        {
          id: 'm-1',
          roomId: 'r-gen',
          senderId: 'p1',
          sender: 'Cora',
          senderKind: 'persona',
          body: 'Posted a question below',
          ts: '2026-12-29T01:40:00Z',
        },
      ],
    }
    state.cards = { 'r-gen': [card] }
    state.tasks = { 'r-gen': [] }

    const w = track(mount(RoomView))
    await flushPromises()

    const slot = w.find('[data-card-id="card-room-1"]')
    expect(slot.exists()).toBe(true)
    expect(slot.find('.cm-qcard').exists()).toBe(true)
    expect(slot.text()).toContain('Room question card')
    expect(slot.findAll('.cm-qcard-choice')).toHaveLength(3)
    expect(slot.find('.cm-qcard-words-input').attributes('placeholder')).toBe('Or in your own words')
    w.unmount()
  })

  it('renders bold and lists safely in SearchModal hits while keeping scripts as plain text', async () => {
    state.ui.searchOpen = true
    vi.spyOn(api, 'searchServer').mockResolvedValue({
      hits: [
        {
          id: 'm1',
          roomId: 'r-gen',
          roomName: 'General',
          roomVisibility: 'public',
          senderId: 'u2',
          sender: 'Cora',
          senderKind: 'persona',
          body: '- **Bold hit**\n- Second item\n\n<script>window.__bad = 1</script>',
          ts: '2026-12-29T02:00:00Z',
        },
      ],
    })
    const w = track(mount(SearchModal))
    await w.find('input.cm-search-input').setValue('Bold')
    await w.find('form.cm-search-form').trigger('submit')
    await flushPromises()
    const snip = w.find('.cm-search-snippet')
    expect(snip.find('strong').text()).toBe('Bold hit')
    expect(snip.findAll('li').length).toBe(2)
    expect(snip.find('script').exists()).toBe(false)
    expect(snip.text()).toContain('<script>window.__bad = 1</script>')
    state.ui.searchOpen = false
  })

  it('keeps typed own-words on 503, 409, and cut line (card + list reply) and clears only after server yes', async () => {
    const card = makeCard({ id: 'card-keep', title: 'Keep typed words test' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [
        {
          id: 'list-keep',
          title: 'Shared list item',
          level: 'needs_answer',
          stopped: '',
          text: 'Need a quick note.',
          shortened: false,
          owner: 'Cora',
          owner_slug: 'cora',
          owner_room_id: 'r-gen',
          waiting_on: 'Alice',
          waiting_known: true,
          link: '',
          updated_at: '2026-12-29T02:00:00Z',
        },
      ],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([card]))

    const ansSpy = vi.spyOn(api, 'answerCard')
      .mockRejectedValueOnce(new Error('503 service unavailable'))
      .mockRejectedValueOnce(new Error('409 question changed'))
      .mockResolvedValueOnce({
        ...card,
        rev: 2,
        state: 'answered',
        waitingOnIds: [],
        waitingOn: [],
        answers: [{ by: 'Alice', byId: 'u1', choice: '', note: 'Hold until morning', at: '2026-12-29T02:05:00Z' }],
      })

    const w = track(mount(BridgeView))
    await flushPromises()

    const input = w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input')
    await input.setValue('Hold until morning')

    // 1. 503 failure keeps typed words
    await w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-row').trigger('submit')
    await flushPromises()
    expect((w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement).value).toBe('Hold until morning')

    // 2. 409 conflict keeps typed words
    await w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-row').trigger('submit')
    await flushPromises()
    expect((w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement).value).toBe('Hold until morning')

    // 3. Server yes clears and marks Noted
    await w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-row').trigger('submit')
    await flushPromises()
    expect(ansSpy).toHaveBeenCalledTimes(3)
    expect(w.find('.cm-bridge-noted').text()).toContain('Hold until morning')

    // 4. Shared-list reply keeps typed words when line is cut (sendToRoom returns false), clears on true
    const sendSpy = vi.spyOn(actions, 'sendToRoom')
      .mockReturnValueOnce(false)
      .mockReturnValueOnce(true)
    const listRow = w.findAll('.cm-bridge-row').find((r) => r.text().includes('Shared list item'))
    expect(listRow?.exists()).toBe(true)
    await listRow!.trigger('click')
    await flushPromises()

    const listInput = w.find('.cm-bridge-reply-input')
    await listInput.setValue('Check the dock log')
    await w.find('.cm-bridge-reply-form').trigger('submit')
    await flushPromises()
    expect((w.find('.cm-bridge-reply-input').element as HTMLInputElement).value).toBe('Check the dock log')

    await w.find('.cm-bridge-reply-form').trigger('submit')
    await flushPromises()
    expect(sendSpy).toHaveBeenCalledTimes(2)
    expect((w.find('.cm-bridge-reply-input').element as HTMLInputElement).value).toBe('')
    w.unmount()
  })

  it('Bridge Stop stops all working rooms, reports count, names failures, stays stopped on rapid double-taps, resumes per room, and supports Stop too for another person', async () => {
    vi.useFakeTimers()
    state.rooms = [
      { id: 'r-gen', serverId: 's1', slug: 'general', name: 'General', visibility: 'public', roomKind: 'working', workingPaused: false, stops: [] },
      { id: 'r-work', serverId: 's1', slug: 'workshop', name: 'Workshop', visibility: 'public', roomKind: 'working', workingPaused: false, stops: [] },
    ]
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T02:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))

    // First attempt: Workshop returns 503 -> names Workshop, keeps Stop button
    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockImplementation(async (roomId, patch) => {
      if (roomId === 'r-work' && patch.workingPaused && workSpy.mock.calls.length <= 2) {
        throw new Error('503 busy')
      }
      const r = state.rooms.find((x) => x.id === roomId)!
      const me = state.me!
      if (patch.workingPaused === true) {
        r.workingPaused = true
        const list = r.stops ?? []
        if (!list.some((s) => s.userId === me.id)) {
          r.stops = [...list, { userId: me.id, name: me.displayName, stoppedAt: '2026-12-29T02:00:00Z' }]
        }
      } else if (patch.workingPaused === false) {
        r.stops = (r.stops ?? []).filter((s) => s.userId !== me.id)
        r.workingPaused = r.stops.length > 0
      }
      return r
    })

    const w = track(mount(BridgeView))
    await flushPromises()

    await w.find('.cm-bridge-stop-btn').trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-stopped-strip').text()).toContain('Agents stopped in #General')
    expect(w.find('.cm-bridge-stopped-strip').text()).toContain('#Workshop')
    expect(w.find('.cm-bridge-stop-btn').exists()).toBe(true)

    // Retry stops remaining Workshop; now both stopped, Stop button cannot unpause even across 120/350/700/1500ms taps
    await w.find('.cm-bridge-stop-btn').trigger('click')
    await flushPromises()
    expect(state.rooms.every((r) => r.workingPaused)).toBe(true)
    expect(w.find('.cm-bridge-stopped-strip').text()).toContain('Agents stopped in 2 rooms')

    for (const ms of [120, 350, 700, 1500]) {
      vi.advanceTimersByTime(ms)
      if (w.find('.cm-bridge-stop-btn').exists()) {
        await w.find('.cm-bridge-stop-btn').trigger('click')
        await flushPromises()
      }
      expect(state.rooms.every((r) => r.workingPaused)).toBe(true)
    }

    // Per-room Resume buttons live in the separate strip below header: resuming #General leaves #Workshop stopped
    const resumeGen = w.find('.cm-bridge-stopped-strip .cm-bridge-resume-btn[data-room-id="r-gen"]')
    const resumeWork = w.find('.cm-bridge-stopped-strip .cm-bridge-resume-btn[data-room-id="r-work"]')
    expect(resumeGen.text()).toBe('Resume #General')
    expect(resumeWork.text()).toBe('Resume #Workshop')
    await resumeGen.trigger('click')
    await flushPromises()
    expect(state.rooms.find((r) => r.id === 'r-gen')!.workingPaused).toBe(false)
    expect(state.rooms.find((r) => r.id === 'r-work')!.workingPaused).toBe(true)

    // Another person (Bob) stopped #General: Alice sees "#General stopped by Bob" with NO Resume button for #General,
    // and Bridge Stop stays visible as "Stop too" so Alice can add her own stop
    state.rooms[0].workingPaused = true
    state.rooms[0].stops = [{ userId: 'u2', name: 'Bob', stoppedAt: '2026-12-29T02:01:00Z' }]
    await flushPromises()
    expect(w.find('.cm-bridge-stopped-strip .cm-bridge-resume-btn[data-room-id="r-gen"]').exists()).toBe(false)
    expect(w.find('.cm-bridge-stopped-strip').text()).toContain('#General stopped by Bob')
    expect(w.find('.cm-bridge-stop-btn').exists()).toBe(true)
    expect(w.find('.cm-bridge-stop-btn').text()).toBe('Stop too')
    await w.find('.cm-bridge-stop-btn').trigger('click')
    await flushPromises()
    expect(state.rooms[0].stops?.some((s) => s.userId === 'u1')).toBe(true)
    w.unmount()
  })

  it('RoomView Stop is one-way and puts Resume in the separate stop bar below the header', async () => {
    state.currentRoomId = 'r-gen'
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.rooms = [
      { id: 'r-gen', serverId: 's1', slug: 'general', name: 'General', visibility: 'public', roomKind: 'working', workingPaused: false },
    ]
    state.messages = { 'r-gen': [] }
    state.cards = { 'r-gen': [] }
    state.tasks = { 'r-gen': [] }

    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockImplementation(async (roomId, patch) => {
      const r = state.rooms.find((x) => x.id === roomId)!
      if (patch.workingPaused !== undefined) r.workingPaused = patch.workingPaused
      return r
    })

    const w = track(mount(RoomView))
    await flushPromises()

    expect(w.find('.cm-work-stop-btn').exists()).toBe(true)
    await w.find('.cm-work-stop-btn').trigger('click')
    await flushPromises()

    expect(workSpy).toHaveBeenCalledWith('r-gen', { workingPaused: true })
    expect(state.rooms[0].workingPaused).toBe(true)
    // Header Stop button is gone so a second tap in the same spot never unpauses
    expect(w.find('.cm-work-stop-btn').exists()).toBe(false)
    // Resume is in the separate stop bar below the header
    expect(w.find('.cm-stop-bar .cm-work-resume-btn').exists()).toBe(true)
    await w.find('.cm-stop-bar .cm-work-resume-btn').trigger('click')
    await flushPromises()
    expect(state.rooms[0].workingPaused).toBe(false)
    w.unmount()
  })

  it('BridgeView never says All calm when /api/me/open fails (503) with an empty ticket list', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen').mockRejectedValue(new Error('503 service unavailable'))

    const w = track(mount(BridgeView))
    await flushPromises()
    expect(w.text()).not.toContain('All calm')
    expect(w.text()).toContain("We can't read the list")
    w.unmount()
  })

  it('keeps an open card and typed words when a follow-up /api/me/open poll fails, without saying All calm', async () => {
    vi.useFakeTimers()
    const card = makeCard({ id: 'card-blip', title: 'Stay put during a 503 blip' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    const openSpy = vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([card]))
      .mockRejectedValueOnce(new Error('503 service unavailable'))

    const w = track(mount(BridgeView))
    await flushPromises()

    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()
    const input = w.find('.cm-bridge-panel .cm-qcard-words-input')
    expect(input.exists()).toBe(true)
    await input.setValue('My half-typed answer')

    // Trigger the next 30s poll -> /api/me/open fails with 503
    vi.advanceTimersByTime(30_000)
    await flushPromises()
    expect(openSpy).toHaveBeenCalledTimes(2)

    // Card and typed words MUST stay mounted, and the Bridge must NOT say "All calm"
    expect(w.find('.cm-bridge-panel .cm-qcard-words-input').exists()).toBe(true)
    expect((w.find('.cm-bridge-panel .cm-qcard-words-input').element as HTMLInputElement).value).toBe('My half-typed answer')
    expect(w.text()).not.toContain('All calm')
    w.unmount()
  })

  it('persists typed Bridge answer words per card and person across a page reload, and clears them once sent or closed', async () => {
    localStorage.clear()
    const cardA = makeCard({ id: 'card-draft-a', title: 'Keep across reload' })
    const cardB = makeCard({ id: 'card-draft-b', title: 'Clears when closed' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [
        {
          id: 'list-draft-1',
          title: 'Shared list item draft',
          level: 'needs_answer',
          stopped: '',
          text: 'Write a short note.',
          owner: 'Cora',
          owner_slug: 'cora',
          owner_room_id: 'r-gen',
          waiting_on: 'Alice',
          updated_at: '2026-12-29T06:00:00Z',
        },
      ],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([cardA, cardB]))

    // 1. Alice types words on Card A and on the shared-list item.
    const w1 = track(mount(BridgeView))
    await flushPromises()
    await w1.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').setValue('Keep these words after reload')

    const listRow1 = w1.findAll('.cm-bridge-row').find((r) => r.text().includes('Shared list item draft'))
    expect(listRow1?.exists()).toBe(true)
    await listRow1!.trigger('click')
    await flushPromises()
    await w1.find('.cm-bridge-reply-input').setValue('List words survive reload')
    w1.unmount()

    // 2. Simulate full reload (fresh mount of BridgeView for Alice): both drafts are restored.
    const w2 = track(mount(BridgeView))
    await flushPromises()
    expect((w2.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement).value).toBe('Keep these words after reload')

    // 3. Another person (Bob) opening the same card does NOT see Alice's draft.
    state.me = { id: 'u2', displayName: 'Bob' }
    const wBob = track(mount(BridgeView))
    await flushPromises()
    const cardRowBob = wBob.findAll('.cm-bridge-row').find((r) => r.text().includes('Keep across reload'))
    if (cardRowBob?.exists()) {
      await cardRowBob.trigger('click')
      await flushPromises()
    }
    const bobInput = wBob.find('.cm-qcard-words-input')
    if (bobInput.exists()) {
      expect((bobInput.element as HTMLInputElement).value).toBe('')
    }
    wBob.unmount()
    state.me = { id: 'u1', displayName: 'Alice' }

    // 4. Alice sends Card A's answer -> draft is cleared from storage.
    vi.spyOn(api, 'answerCard').mockResolvedValueOnce({
      ...cardA,
      rev: 2,
      state: 'answered',
      waitingOnIds: [],
      waitingOn: [],
      answers: [{ by: 'Alice', byId: 'u1', choice: '', note: 'Keep these words after reload', at: '2026-12-29T06:05:00Z' }],
    })
    await w2.find('.cm-bridge-mobile-lead-card .cm-qcard-words-row').trigger('submit')
    await flushPromises()

    // Check shared-list draft was restored too, then send clears it.
    const sendSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)
    const listRow2 = w2.findAll('.cm-bridge-row').find((r) => r.text().includes('Shared list item draft'))
    await listRow2!.trigger('click')
    await flushPromises()
    expect((w2.find('.cm-bridge-reply-input').element as HTMLInputElement).value).toBe('List words survive reload')
    await w2.find('.cm-bridge-reply-form').trigger('submit')
    await flushPromises()
    expect(sendSpy).toHaveBeenCalledTimes(1)
    w2.unmount()

    // 5. Remounting after send: both Card A and list item drafts are gone.
    const w3 = track(mount(BridgeView))
    await flushPromises()
    const listRow3 = w3.findAll('.cm-bridge-row').find((r) => r.text().includes('Shared list item draft'))
    await listRow3!.trigger('click')
    await flushPromises()
    expect((w3.find('.cm-bridge-reply-input').element as HTMLInputElement).value).toBe('')
    w3.unmount()

    // 6. Typing into Card B, then Card B closes (withdrawn): draft is cleared from localStorage.
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([cardB]))
    const w4 = track(mount(BridgeView))
    await flushPromises()
    await w4.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').setValue('Draft on closing card')
    expect(Object.keys(localStorage).some((k) => k.includes('card-draft-b'))).toBe(true)
    w4.unmount()

    // Closed card mounted or received -> clears draft.
    const closedB = makeCard({ id: 'card-draft-b', title: 'Clears when closed', state: 'withdrawn' })
    const wClosed = track(mount(BridgeView))
    await flushPromises()
    // Simulate card closing via QuestionCard rendering closed card state
    state.cards['r-gen'] = [closedB]
    const qc = track(mount((await import('./QuestionCard.vue')).default, {
      props: { card: closedB, me: state.me, directInput: true, emitOnly: true },
    }))
    await flushPromises()
    expect(Object.keys(localStorage).some((k) => k.includes('card-draft-b'))).toBe(false)
    qc.unmount()
    wClosed.unmount()
  })

  it('shows the 409 conflict prompt and deliberate Change button on both 360px phone lead card and desktop popover even when the answered card drops off /api/me/open', async () => {
    const card = makeCard({ id: 'card-phone-409', title: 'Phone lead conflict?' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    const freshCard = {
      ...card,
      rev: 1,
      state: 'answered' as const,
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Keep it', note: 'from desktop', at: '2026-12-29T06:01:00Z' }],
    }
    const conflictErr = Object.assign(new Error('already answered'), {
      status: 409,
      data: { code: 'answer_changed', card: freshCard },
    })
    const changedCard = {
      ...card,
      rev: 1,
      state: 'answered' as const,
      waitingOnIds: [],
      waitingOn: [],
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Change one', note: '', at: '2026-12-29T06:02:00Z' }],
    }

    // (a) 360px phone lead card (!cardOpen): after 409, /api/me/open drops the answered card
    const openSpy1 = vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([card]))
      .mockResolvedValue(makeOpenBoard([]))
    const ansSpy1 = vi.spyOn(api, 'answerCard')
      .mockRejectedValueOnce(conflictErr)
      .mockResolvedValueOnce(changedCard)

    const w1 = track(mount(BridgeView))
    await flushPromises()

    const leadChoice = w1.findAll('.cm-bridge-mobile-lead-card .cm-qcard-choice').find((b) => b.text().includes('Change one'))
    expect(leadChoice?.exists()).toBe(true)
    await leadChoice!.trigger('click')
    await flushPromises()
    expect(openSpy1.mock.calls.length).toBeGreaterThanOrEqual(2)

    const phoneBanner = w1.find('.cm-bridge-mobile-lead-card .cm-qcard-conflict')
    expect(phoneBanner.exists()).toBe(true)
    expect(phoneBanner.text()).toContain('You already answered this on another device: Keep it ("from desktop")')

    await phoneBanner.find('.cm-qcard-conflict-change').trigger('click')
    await flushPromises()
    expect(ansSpy1).toHaveBeenCalledTimes(2)
    expect(ansSpy1).toHaveBeenLastCalledWith('card-phone-409', 1, 'Change one', '', '2026-12-29T06:01:00Z')
    w1.unmount()

    // (b) 1280px desktop Bridge popover (cardOpen): after 409, /api/me/open drops the answered card
    Object.defineProperty(window, 'innerWidth', { value: 1280, configurable: true })
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([card]))
      .mockResolvedValue(makeOpenBoard([]))
    const ansSpy2 = vi.spyOn(api, 'answerCard')
      .mockRejectedValueOnce(conflictErr)
      .mockResolvedValueOnce(changedCard)

    const w2 = track(mount(BridgeView))
    await flushPromises()
    await w2.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()

    const popChoice = w2.findAll('.cm-bridge-panel .cm-qcard-choice').find((b) => b.text().includes('Change one'))
    expect(popChoice?.exists()).toBe(true)
    await popChoice!.trigger('click')
    await flushPromises()

    const popBanner = w2.find('.cm-bridge-panel .cm-qcard-conflict')
    expect(popBanner.exists()).toBe(true)
    expect(popBanner.text()).toContain('You already answered this on another device: Keep it ("from desktop")')

    await popBanner.find('.cm-qcard-conflict-change').trigger('click')
    await flushPromises()
    expect(ansSpy2).toHaveBeenCalledTimes(2)
    expect(ansSpy2).toHaveBeenLastCalledWith('card-phone-409', 1, 'Change one', '', '2026-12-29T06:01:00Z')
    w2.unmount()
  })

  it('holds the shown card by id while typing so a list change never sends typed words to a different card, and names the card / taken-back state clearly', async () => {
    const typeInto = (el: HTMLInputElement, more: string) => {
      el.value += more
      el.dispatchEvent(new Event('input', { bubbles: true }))
    }
    const makePair = () => ({
      A: makeCard({ id: 'card-a', title: 'Question A', waitingOnIds: ['u1'], waitingOn: [{ id: 'u1', name: 'Alice' }] }),
      B: makeCard({ id: 'card-b', title: 'Question B', waitingOnIds: ['u1'], waitingOn: [{ id: 'u1', name: 'Alice' }] }),
    })

    for (const how of ['A answered on another device', 'new question B arrives in front'] as const) {
      for (const where of ['lead', 'chair-popover', 'right-panel'] as const) {
        vi.restoreAllMocks()
        localStorage.clear()
        setupState()
        const { A, B } = makePair()
        const first = how.startsWith('A') ? [A, B] : [A]
        const then = how.startsWith('A') ? [B] : [B, A]
        vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
          enabled: true,
          as_of: '2026-12-29T06:00:00Z',
          status: 'ok',
          has_more: false,
          me: 'Alice',
          items: [],
        })
        const openSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard(first))
        const sentSpy = vi.spyOn(api, 'answerCard').mockRejectedValue(new Error('stop here'))
        Object.defineProperty(window, 'matchMedia', {
          configurable: true,
          value: () => ({ matches: where === 'chair-popover', addEventListener() {}, removeEventListener() {} }),
        })

        const w = track(mount(BridgeView, { attachTo: document.body }))
        await flushPromises()
        let box = '.cm-bridge-mobile-lead-card'
        if (where !== 'lead') {
          if (where === 'chair-popover') {
            await w.find('.cm-bridge-mobile-toggle').trigger('click')
          }
          const vm = w.vm as unknown as { $: { setupState: Record<string, (x: unknown) => Promise<void>> } }
          await vm.$.setupState.go({ waiter: 'Alice', pop: true })
          await flushPromises()
          box = where === 'chair-popover' ? '.cm-bridge-pop' : '.cm-bridge-panel'
        }
        const inputWrap = w.find(`${box} .cm-qcard-words-input`)
        expect(inputWrap.exists(), `${where}/${how}: input should exist`).toBe(true)
        const input = inputWrap.element as HTMLInputElement
        input.focus()
        typeInto(input, 'No, because of ')
        await flushPromises()

        // List changes live (either A answered elsewhere or B arrives in front).
        openSpy.mockResolvedValue(makeOpenBoard(then))
        state.openBoard = makeOpenBoard(then)
        await flushPromises()

        expect(input.isConnected, `${where}/${how}: input must stay connected`).toBe(true)
        expect(document.activeElement, `${where}/${how}: input must keep focus`).toBe(input)
        expect(input.value, `${where}/${how}: typed words must stay in the same box`).toBe('No, because of ')
        if (how.startsWith('A')) {
          expect(w.find(box).text(), `${where}/${how}: must say card was answered elsewhere`).toContain('answered on another device')
        }

        // User finishes typing and presses Enter: MUST submit to card-a, NEVER card-b!
        typeInto(input, 'the cost')
        await flushPromises()
        const form = input.closest('form')
        expect(form).not.toBeNull()
        form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
        await flushPromises()

        const calls = sentSpy.mock.calls.map((c) => [c[0], c[3]])
        expect(calls, `${where}/${how}: words must go to card-a, never card-b`).toEqual([['card-a', 'No, because of the cost']])
        w.unmount()
      }
    }

    // Wording checks: Bridge 409 banner names the card, and taken-back answer says taken back (never "another choice").
    vi.restoreAllMocks()
    localStorage.clear()
    setupState()
    const card = makeCard({ id: 'card-wording', title: 'Watch lantern color?' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([card]))
      .mockResolvedValue(makeOpenBoard([]))
    const takenBackErr = Object.assign(new Error('answer changed'), {
      status: 409,
      data: { code: 'answer_changed', card: { ...card, answers: [] } },
    })
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(takenBackErr)

    const wWording = track(mount(BridgeView))
    await flushPromises()
    const btn = wWording.findAll('.cm-bridge-mobile-lead-card .cm-qcard-choice')[0]
    await btn.trigger('click')
    await flushPromises()
    const bannerText = wWording.find('.cm-bridge-mobile-lead-card .cm-qcard-conflict').text()
    expect(bannerText).toContain('Watch lantern color?')
    expect(bannerText).toContain('taken back on another device')
    expect(bannerText).not.toContain('another choice')
    wWording.unmount()
  })

  it('keeps phone list-view Undo out of a dead end with answer choices and Back reachable', async () => {
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({ matches: true, addEventListener() {}, removeEventListener() {} }),
    })
    const openCard = makeCard({ id: 'card-phone-undo', title: 'Phone undo question' })
    const answeredCard = {
      ...openCard,
      rev: 1,
      state: 'answered' as const,
      waitingOnIds: [],
      waitingOn: [],
      pendingUntil: new Date(Date.now() + 55_000).toISOString(),
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', note: '', at: '2026-12-29T12:00:00Z' }],
    }
    const restoredCard = { ...openCard, rev: 2 }

    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    const openSpy = vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([openCard]))
      .mockResolvedValue(makeOpenBoard([]))
    vi.spyOn(api, 'answerCard').mockResolvedValueOnce(answeredCard)
    vi.spyOn(api, 'undoCardAnswer').mockResolvedValueOnce(restoredCard)

    const w = track(mount(BridgeView))
    await flushPromises()

    // Answer on the phone list view (room is hidden)
    const choice = w.findAll('.cm-bridge-mobile-lead-card .cm-qcard-choice')[0]
    expect(choice.exists()).toBe(true)
    await choice.trigger('click')
    await flushPromises()

    // Tap Undo right from the Noted banner
    const undoBtn = w.find('.cm-bridge-mobile-lead-card .cm-bridge-noted-undo')
    expect(undoBtn.exists()).toBe(true)
    openSpy.mockResolvedValue(makeOpenBoard([restoredCard]))
    await undoBtn.trigger('click')
    await flushPromises()
    expect(openSpy.mock.calls.length).toBeGreaterThanOrEqual(3)

    // The panel MUST show answer choices (not hidden by cardOpen) AND a Back button
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    expect(w.findAll('.cm-bridge-panel .cm-qcard-choice').length).toBe(3)
    const backBtn = w.findAll('.cm-bridge-panel > button').find((b) => b.text() === 'Back')
    expect(backBtn?.exists()).toBe(true)

    await backBtn!.trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-mobile-lead-card').exists()).toBe(true)
  })

  it('shows refused Undo visibly on desktop overview and removes stale Noted when the answer changes', async () => {
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    })
    Object.defineProperty(window, 'innerWidth', { value: 1280, configurable: true })

    const openCard = makeCard({ id: 'card-pc-undo', title: 'Six principles check' })
    const answeredCard = {
      ...openCard,
      rev: 1,
      state: 'answered' as const,
      waitingOnIds: [],
      waitingOn: [],
      pendingUntil: new Date(Date.now() + 55_000).toISOString(),
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', note: '', at: '2026-12-29T12:00:00Z' }],
    }
    const otherDeviceCard = {
      ...answeredCard,
      rev: 2,
      answers: [{ by: 'Alice', byId: 'u1', choice: 'No, hold', note: '', at: '2026-12-29T12:00:10Z' }],
    }

    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([openCard]))
      .mockResolvedValue(makeOpenBoard([]))
    vi.spyOn(api, 'answerCard').mockResolvedValueOnce(answeredCard)
    vi.spyOn(api, 'undoCardAnswer').mockRejectedValueOnce(
      Object.assign(new Error('answer changed'), {
        status: 409,
        data: { code: 'answer_changed', card: otherDeviceCard },
      }),
    )

    const w = track(mount(BridgeView))
    await flushPromises()

    // Open chair on desktop, answer, and return to overview after the Noted pause
    await w.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()
    vi.useFakeTimers()
    await w.findAll('.cm-bridge-panel .cm-qcard-choice')[0].trigger('click')
    await flushPromises()
    vi.advanceTimersByTime(1600)
    vi.useRealTimers()
    await flushPromises()

    // Overview shows the panel-level Noted banner with Undo
    const notedBar = w.find('.cm-bridge-panel-noted')
    expect(notedBar.exists()).toBe(true)
    expect(notedBar.text()).toContain('Yes, agree')

    // Click Undo -> 409 refused
    await notedBar.find('.cm-bridge-noted-undo').trigger('click')
    await flushPromises()

    // Desktop overview conflict banner must be visible OUTSIDE the phone-only block, and stale Noted must be gone
    const overviewConflict = w.find('.cm-bridge-overview-conflict')
    expect(overviewConflict.exists()).toBe(true)
    expect(overviewConflict.text()).toContain('Six principles check')
    expect(overviewConflict.text()).toContain('No, hold')
    expect(w.find('.cm-bridge-panel-noted').exists()).toBe(false)
    w.unmount()

    // Live update from another device also clears stale Noted without even clicking Undo
    vi.restoreAllMocks()
    localStorage.clear()
    setupState()
    state.cards = {}
    const liveCard = makeCard({ id: 'card-pc-undo-live', title: 'Live clear check' })
    const liveAnswered = {
      ...liveCard,
      rev: 1,
      state: 'answered' as const,
      waitingOnIds: [],
      waitingOn: [],
      pendingUntil: new Date(Date.now() + 55_000).toISOString(),
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', note: '', at: '2026-12-29T12:00:00Z' }],
    }
    const liveChanged = {
      ...liveAnswered,
      rev: 2,
      answers: [{ by: 'Alice', byId: 'u1', choice: 'No, hold', note: '', at: '2026-12-29T12:00:10Z' }],
    }
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([liveCard]))
      .mockResolvedValue(makeOpenBoard([]))
    vi.spyOn(api, 'answerCard').mockResolvedValueOnce(liveAnswered)
    const wLive = track(mount(BridgeView))
    await flushPromises()
    await wLive.find('[data-chair="Alice"]').trigger('click')
    await flushPromises()
    vi.useFakeTimers()
    await wLive.findAll('.cm-bridge-panel .cm-qcard-choice')[0].trigger('click')
    await flushPromises()
    vi.advanceTimersByTime(1600)
    vi.useRealTimers()
    await flushPromises()
    expect(wLive.find('.cm-bridge-panel-noted').text()).toContain('Yes, agree')
    state.cards['r-gen'] = [liveChanged]
    await flushPromises()
    expect(wLive.find('.cm-bridge-panel-noted').exists()).toBe(false)
    wLive.unmount()
  })

  it('scopes answer errors to the card they happened on so Move on clears Failed to fetch', async () => {
    const cardA = makeCard({ id: 'card-err-a', title: 'Question A' })
    const cardB = makeCard({ id: 'card-err-b', title: 'Question B' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    const openSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([cardA, cardB]))
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()

    const input = w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement
    input.focus()
    input.value = 'Draft on A'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(w.find('.cm-bridge-mobile-lead-card').text()).toContain('Failed to fetch')

    // Card A is answered elsewhere -> Move on appears -> click Move on -> Card B is shown WITHOUT Failed to fetch
    openSpy.mockResolvedValue(makeOpenBoard([cardB]))
    state.openBoard = makeOpenBoard([cardB])
    await flushPromises()

    const moveOn = w.findAll('.cm-bridge-mobile-lead-card button').find((b) => b.text() === 'Move on')
    expect(moveOn?.exists()).toBe(true)
    await moveOn!.trigger('click')
    await flushPromises()

    expect(w.find('.cm-bridge-mobile-lead-card').text()).toContain('Question B')
    expect(w.find('.cm-bridge-mobile-lead-card').text()).not.toContain('Failed to fetch')
    w.unmount()
  })

  it('treats a lost reply whose saved words match the typed words as Noted instead of answered on another device', async () => {
    const cardA = makeCard({ id: 'card-lost-a', title: 'Lost reply question' })
    const savedCard = {
      ...cardA,
      rev: 1,
      state: 'answered' as const,
      waitingOnIds: [],
      waitingOn: [],
      pendingUntil: new Date(Date.now() + 55_000).toISOString(),
      answers: [{ by: 'Alice', byId: 'u1', choice: '', note: 'Ship Friday morning', at: '2026-12-29T12:01:00Z' }],
    }
    const boardAfterSave: OpenBoard = {
      ...makeOpenBoard([]),
      finishedWeek: [
        {
          id: savedCard.id,
          kind: 'card',
          group: 'finished_week',
          serverId: 's1',
          serverName: 'Alpha',
          roomId: 'r1',
          roomName: 'general',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: savedCard.title,
          needed: '',
          who: savedCard.owner,
          state: 'answered',
          waiterCount: 0,
          countsOnBadge: false,
          pendingUndo: true,
          createdAt: savedCard.createdAt,
          updatedAt: savedCard.updatedAt,
          card: savedCard,
        },
      ],
    }

    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    // (a) Lost HTTP reply followed by meOpen returning the saved answer matching our typed words
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([cardA]))
      .mockResolvedValue(boardAfterSave)
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w1 = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    const input1 = w1.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement
    input1.focus()
    input1.value = 'Ship Friday morning'
    input1.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    input1.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()

    const lead1 = w1.find('.cm-bridge-mobile-lead-card')
    expect(lead1.text()).toContain('Noted:')
    expect(lead1.text()).toContain('Ship Friday morning')
    expect(lead1.text()).not.toContain('answered on another device')
    expect(lead1.text()).not.toContain('Failed to fetch')
    w1.unmount()

    // (b) Retry after lost reply gets 409 whose saved answer matches the typed words -> Noted, not conflict
    vi.restoreAllMocks()
    localStorage.clear()
    setupState()
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [],
    })
    vi.spyOn(api, 'meOpen')
      .mockResolvedValueOnce(makeOpenBoard([cardA]))
      .mockResolvedValue(boardAfterSave)
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(
      Object.assign(new Error('answer changed'), {
        status: 409,
        data: { code: 'answer_changed', card: savedCard },
      }),
    )

    const w2 = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    const input2 = w2.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement
    input2.focus()
    input2.value = 'Ship Friday morning'
    input2.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    input2.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()

    const lead2 = w2.find('.cm-bridge-mobile-lead-card')
    expect(lead2.text()).toContain('Noted:')
    expect(lead2.text()).toContain('Ship Friday morning')
    expect(lead2.find('.cm-qcard-conflict').exists()).toBe(false)
    w2.unmount()
  })

  it('labels self-assigned tasks as "Your task", releases held list entries after sending, and keeps words on two-person questions', async () => {
    // (a) Self-assigned task label says "Your task" to Alice, never "Alice asks you"
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok',
      has_more: false,
      me: 'Alice',
      items: [
        {
          id: 'self-task',
          title: 'Review release notes',
          level: 'needs_answer',
          text: 'Check before noon',
          owner: 'Alice',
          owner_slug: 'alice',
          owner_room_id: 'r1',
          waiting_on: 'Alice',
          waiting_known: true,
          updated_at: '2026-12-29T12:00:00Z',
        },
        {
          id: 'mira-item',
          title: 'Pick theme color',
          level: 'needs_answer',
          text: 'Blue or gold?',
          owner: 'Mira',
          owner_slug: 'mira',
          owner_room_id: 'r1',
          waiting_on: 'Alice',
          waiting_known: true,
          updated_at: '2026-12-29T12:00:00Z',
        },
      ],
    })
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))

    const wSelf = track(mount(BridgeView))
    await flushPromises()
    const labels = wSelf.findAll('.cm-bridge-name').map((n) => n.text())
    expect(labels).toContain('Your task')
    expect(labels).toContain('Mira asks you')
    expect(labels).not.toContain('Alice asks you')
    wSelf.unmount()

    // (b) List entry reply releases pinnedEdit when sent so dropping it while focused never says "answered on another device"
    vi.restoreAllMocks()
    localStorage.clear()
    setupState()
    const listResp = {
      enabled: true,
      as_of: '2026-12-29T12:00:00Z',
      status: 'ok' as const,
      has_more: false,
      me: 'Alice',
      items: [
        {
          id: 'list-42',
          title: 'Approve build step',
          level: 'needs_answer',
          text: 'Ready to go?',
          owner: 'Mira',
          owner_slug: 'mira',
          owner_room_id: 'r1',
          waiting_on: 'Alice',
          waiting_known: true,
          updated_at: '2026-12-29T12:00:00Z',
        },
      ],
    }
    const cfgSpy = vi.spyOn(api, 'bridgeConfig').mockResolvedValue(listResp)
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))
    vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    const wList = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    const listInput = wList.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-input').element as HTMLInputElement
    listInput.focus()
    listInput.value = 'Go ahead'
    listInput.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    listInput.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()

    // Entry leaves the list while the box still had focus
    cfgSpy.mockResolvedValue({ ...listResp, items: [] })
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(wList.text()).not.toContain('answered on another device')
    wList.unmount()

    // (c) Two-person question answered by Alice elsewhere while typing: PC right-hand panel AND crew popover keep words in sight
    for (const surface of ['right-panel', 'crew-popover'] as const) {
      vi.restoreAllMocks()
      localStorage.clear()
      setupState()
      const twoPersonOpen = makeCard({
        id: 'card-two',
        title: 'Two-person decision',
        owner: 'Mira',
        waitingOnIds: ['u1', 'u2'],
        waitingOn: [{ id: 'u1', name: 'Alice' }, { id: 'u2', name: 'Bob' }],
      })
      const twoPersonAliceAnswered = {
        ...twoPersonOpen,
        rev: 1,
        state: 'open' as const,
        answers: [{ by: 'Alice', byId: 'u1', choice: 'Yes, agree', note: '', at: '2026-12-29T12:02:00Z' }],
      }
      vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
        enabled: true,
        as_of: '2026-12-29T12:00:00Z',
        status: 'ok',
        has_more: false,
        me: 'Alice',
        items: [],
      })
      const openSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([twoPersonOpen]))
      Object.defineProperty(window, 'matchMedia', {
        configurable: true,
        value: () => ({ matches: surface === 'crew-popover', addEventListener() {}, removeEventListener() {} }),
      })

      const wTwo = track(mount(BridgeView, { attachTo: document.body }))
      await flushPromises()
      if (surface === 'crew-popover') {
        await wTwo.find('.cm-bridge-mobile-toggle').trigger('click')
      }
      const vm = wTwo.vm as unknown as { $: { setupState: Record<string, (x: unknown) => Promise<void>> } }
      await vm.$.setupState.go({ crew: 'Mira', pop: true })
      await flushPromises()

      const box = surface === 'crew-popover' ? '.cm-bridge-pop' : '.cm-bridge-panel'
      const inp = wTwo.find(`${box} .cm-qcard-words-input`).element as HTMLInputElement
      inp.focus()
      inp.value = 'Half typed thought'
      inp.dispatchEvent(new Event('input', { bubbles: true }))
      await flushPromises()

      // Alice answers on another device; card stays OPEN because Bob still hasn't answered
      openSpy.mockResolvedValue(makeOpenBoard([twoPersonAliceAnswered]))
      state.openBoard = makeOpenBoard([twoPersonAliceAnswered])
      await flushPromises()

      expect(inp.isConnected, `${surface}: input must stay mounted`).toBe(true)
      expect(inp.value, `${surface}: half-typed words must stay in sight`).toBe('Half typed thought')
      expect(wTwo.find(box).text(), `${surface}: must explain answered elsewhere`).toContain('answered on another device')
      wTwo.unmount()
    }
  })
})
