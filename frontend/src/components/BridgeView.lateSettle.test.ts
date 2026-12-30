import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import BridgeView from './BridgeView.vue'
import { api, type CardView, type OpenBoard } from '../api'
import { resetBridgeDoor } from '../lib/bridge'
import { loadCardDraft, saveCardDraft } from '../lib/drafts'
import { actions, state } from '../store'

function makeCard(overrides: Partial<CardView> = {}): CardView {
  return {
    id: 'card-principles',
    serverId: 's1',
    roomId: 'r-gen',
    rev: 1,
    kind: 'question',
    title: 'Six design principles: do you both agree?',
    text: 'Please review.',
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

function makeOpenBoard(cards: CardView[]): OpenBoard {
  const waitsForYou = cards.map((c) => ({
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
  state.cards = {}
  state.tasks = {}
  state.openScope = 'server'
  state.openBoard = null
  state.sendError = ''
  vi.spyOn(actions, 'ensureRoomSubscribed').mockImplementation(() => {})
}

describe('Bridge undo errors, late lost replies, and entry-scoped feedback', () => {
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

  const li = (id: string, title: string) => ({
    id,
    title,
    level: 'needs_answer',
    stopped: '',
    text: 'x',
    owner: 'Cora',
    owner_slug: 'cora',
    owner_room_id: 'r-gen',
    waiting_on: 'Alice',
    updated_at: '2026-12-29T06:00:00Z',
  })
  const cfg = (items: unknown[]) => ({
    enabled: true,
    as_of: '2026-12-29T06:00:00Z',
    status: 'ok',
    has_more: false,
    me: 'Alice',
    items,
  }) as never
  const typeInto = (el: HTMLInputElement, more: string) => {
    el.value += more
    el.dispatchEvent(new Event('input', { bubbles: true }))
  }
  const q = (id: string, title: string, more: Partial<CardView> = {}) =>
    makeCard({ id, title, text: 'x', waitingOnIds: ['u1'], waitingOn: [{ id: 'u1', name: 'Alice' }], ...more })
  const ansd = (c: CardView, choice: string, note = '') => ({
    ...c,
    state: 'answered',
    waitingOn: [],
    pendingUntil: new Date(Date.now() + 50_000).toISOString(),
    answers: [{ by: 'Alice', byId: 'u1', choice, note, at: '2026-12-29T06:05:00Z' }],
  }) as CardView
  const phone = (on: boolean) =>
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({ matches: on, addEventListener() {}, removeEventListener() {} }),
    })
  const goTo = async (w: ReturnType<typeof mount>, to: unknown) => {
    await (w.vm as unknown as { $: { setupState: Record<string, (x: unknown) => Promise<void>> } }).$.setupState.go(to)
    await flushPromises()
  }

  for (const view of ['phone list', 'PC overview', 'PC chair'] as const) {
    for (const err of ['Failed to fetch', 'the minute to take back your answer has passed'] as const) {
      it(`shows failed Undo error inside the Noted bar on ${view} (${err})`, async () => {
        const A = q('card-a', 'Question A')
        const B = q('card-b', 'Question B')
        vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
        const open = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([A, B]))
        const done = ansd(A, 'Yes, agree')
        vi.spyOn(api, 'answerCard').mockResolvedValue(done)
        vi.spyOn(api, 'undoCardAnswer').mockRejectedValue(
          Object.assign(
            err === 'Failed to fetch' ? new TypeError(err) : new Error(err),
            err.startsWith('the') ? { status: 409, data: { error: err, card: done } } : {},
          ),
        )
        phone(view === 'phone list')

        const w = track(mount(BridgeView, { attachTo: document.body }))
        await flushPromises()
        if (view === 'PC chair') await goTo(w, { waiter: 'Alice', pop: true })

        open.mockResolvedValue(makeOpenBoard([done, B]))
        const box = view === 'PC chair' ? '.cm-bridge-panel' : '.cm-bridge-mobile-lead-card'
        vi.useFakeTimers()
        await w.find(`${box} .cm-qcard-choice`).trigger('click')
        await flushPromises()
        vi.advanceTimersByTime(1700)
        vi.useRealTimers()
        await flushPromises()

        const bar = w.find('.cm-bridge-panel-noted')
        expect(bar.exists()).toBe(true)
        await bar.find('.cm-bridge-noted-undo').trigger('click')
        await flushPromises()

        // The error MUST sit inside the Noted bar itself (never only inside a desktop-only overview block)
        const notedErr = w.find('.cm-bridge-panel-noted .cm-bridge-noted-err')
        expect(notedErr.exists()).toBe(true)
        if (err === 'Failed to fetch') {
          expect(notedErr.text()).not.toContain('Failed to fetch')
          expect(notedErr.text()).toMatch(/no answer from the server/i)
        } else {
          expect(notedErr.text()).toContain(err)
        }
        expect(w.find('.cm-bridge-overview-conflict').exists()).toBe(false)
      })
    }
  }

  it('clears failed Undo network notice when the next Undo try works, and when the undo window expires', async () => {
    // Part A: failed Undo -> plain sentence -> next try works -> error and Noted bar clear cleanly
    const A = q('card-a', 'Question A')
    const B = q('card-b', 'Question B')
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
    const open = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([A, B]))
    const done = ansd(A, 'Yes, agree')
    const restored: CardView = { ...A, rev: 3, answers: [] }
    vi.spyOn(api, 'answerCard').mockResolvedValue(done)
    const undoSpy = vi.spyOn(api, 'undoCardAnswer')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(restored)
    phone(false)

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    open.mockResolvedValue(makeOpenBoard([done, B]))

    vi.useFakeTimers()
    await w.find('.cm-bridge-mobile-lead-card .cm-qcard-choice').trigger('click')
    await flushPromises()
    vi.advanceTimersByTime(1700)
    vi.useRealTimers()
    await flushPromises()

    await w.find('.cm-bridge-panel-noted .cm-bridge-noted-undo').trigger('click')
    await flushPromises()
    const errEl = w.find('.cm-bridge-panel-noted .cm-bridge-noted-err')
    expect(errEl.exists()).toBe(true)
    expect(errEl.text()).not.toContain('Failed to fetch')
    expect(errEl.text()).toMatch(/no answer from the server/i)

    // Next Undo try succeeds -> error and Noted line go away
    open.mockResolvedValue(makeOpenBoard([restored, B]))
    await w.find('.cm-bridge-panel-noted .cm-bridge-noted-undo').trigger('click')
    await flushPromises()
    expect(undoSpy).toHaveBeenCalledTimes(2)
    expect(w.find('.cm-bridge-noted-err').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel-noted').exists()).toBe(false)

    // Part B: failed Undo -> undo window expires (notifiedAt arrives) -> stale network error does not stick forever
    const C = q('card-c', 'Question C')
    const doneC = ansd(C, 'No, wait')
    const notifiedC: CardView = { ...doneC, rev: 3, notifiedAt: new Date().toISOString(), pendingUntil: undefined }
    vi.spyOn(api, 'answerCard').mockResolvedValueOnce(doneC)
    undoSpy.mockRejectedValueOnce(new TypeError('Failed to fetch'))
    open.mockResolvedValueOnce(makeOpenBoard([C]))

    const w2 = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    open.mockResolvedValue(makeOpenBoard([doneC]))
    vi.useFakeTimers()
    await w2.find('.cm-bridge-mobile-lead-card .cm-qcard-choice').trigger('click')
    await flushPromises()
    vi.advanceTimersByTime(1700)
    vi.useRealTimers()
    await flushPromises()

    await w2.find('.cm-bridge-panel-noted .cm-bridge-noted-undo').trigger('click')
    await flushPromises()
    expect(w2.find('.cm-bridge-panel-noted .cm-bridge-noted-err').exists()).toBe(true)

    // Server delivers notifiedAt -> undo window over -> stale "try again" network error clears cleanly
    open.mockResolvedValue(makeOpenBoard([notifiedC]))
    state.openBoard = makeOpenBoard([notifiedC])
    await flushPromises()
    expect(w2.find('.cm-bridge-panel-noted').exists()).toBe(false)
    expect(w2.find('.cm-bridge-noted-err').exists()).toBe(false)
  })

  it('prefers the fresher board copy over an older same-rev room copy on lost reply', async () => {
    for (const stale of [false, true]) {
      const A = q('card-a', 'Question A')
      const B = q('card-b', 'Question B')
      state.cards = stale ? { 'r-gen': [A] } : {}
      vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
      const open = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([A, B]))
      vi.spyOn(api, 'answerCard').mockRejectedValue(new Error('Failed to fetch'))
      phone(true)

      const w = track(mount(BridgeView, { attachTo: document.body }))
      await flushPromises()
      const input = w.find('.cm-bridge-mobile-lead-card .cm-qcard-words-input').element as HTMLInputElement
      input.focus()
      typeInto(input, 'my words')
      await flushPromises()

      open.mockResolvedValue(makeOpenBoard([ansd(A, '', 'my words'), B]))
      input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
      await flushPromises()
      await flushPromises()

      const leadText = w.find('.cm-bridge-mobile-lead-card').text()
      expect(leadText, `stale room copy=${stale}`).toContain('Noted:')
      expect(leadText, `stale room copy=${stale}`).toContain('my words')
      expect(leadText, `stale room copy=${stale}`).not.toContain('answered on another device')
      w.unmount()
      localStorage.clear()
    }
  })

  it('settles a late lost reply on A quietly without taking B box, view, or focus away', async () => {
    const A = q('card-a', 'Question A')
    const B = q('card-b', 'Question B')
    saveCardDraft('u1', 'card-a', 'kept draft on A')
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
    const open = vi.spyOn(api, 'meOpen').mockRejectedValueOnce(new Error('x')).mockResolvedValue(makeOpenBoard([A, B]))
    const sent = vi.spyOn(api, 'answerCard').mockRejectedValue(new Error('Failed to fetch'))
    phone(false)

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    await goTo(w, { waiter: 'Alice', pop: true })

    await w.find('.cm-bridge-panel .cm-qcard-choice').trigger('click')
    await flushPromises()
    await w.find('.cm-bridge-panel [aria-label="Next card"]').trigger('click')
    await flushPromises()

    const input = w.find('.cm-bridge-panel .cm-qcard-words-input').element as HTMLInputElement
    expect(w.find('.cm-bridge-panel h2').text()).toBe('Question B')
    input.focus()
    typeInto(input, 'half a sen')
    await flushPromises()

    vi.useFakeTimers()
    const b2 = makeOpenBoard([ansd(A, 'Yes, agree', 'kept draft on A'), B])
    open.mockResolvedValue(b2)
    state.openBoard = b2
    await vi.advanceTimersByTimeAsync(0)
    await flushPromises()

    // B's box stays connected and focused; Noted appears quietly at top; A's draft is cleared
    expect(input.isConnected).toBe(true)
    expect(document.activeElement).toBe(input)
    expect(input.value).toBe('half a sen')
    expect(w.find('.cm-bridge-panel h2').text()).toBe('Question B')
    expect(w.find('.cm-bridge-panel-noted').text()).toContain('Yes, agree')
    expect(loadCardDraft('u1', 'card-a')).toBe('')

    // Even after 1.7s, B is still open with focus still on the text input (NOT on an answer button!)
    vi.advanceTimersByTime(1700)
    vi.useRealTimers()
    await flushPromises()
    expect(input.isConnected).toBe(true)
    expect(document.activeElement).toBe(input)
    expect(w.find('.cm-bridge-panel h2').text()).toBe('Question B')
    expect(sent).toHaveBeenCalledTimes(1)
  })

  it('keeps "Sent, waiting for the list." attached only to the entry that was sent', async () => {
    const conf = vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([li('T1', 'Entry one')]))
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))
    vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)
    phone(true)

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()
    const input = w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-input').element as HTMLInputElement
    input.focus()
    typeInto(input, 'my words')
    await flushPromises()

    conf.mockResolvedValue(cfg([li('T0', 'Entry zero'), li('T1', 'Entry one')]))
    window.dispatchEvent(new Event('focus'))
    await flushPromises()

    input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()

    const leadText = w.find('.cm-bridge-mobile-lead-card').text()
    expect(leadText).toContain('Entry zero')
    expect(leadText).not.toContain('Sent, waiting for the list.')
  })

  it('removes the Back button on the phone overview once an opened card is answered elsewhere', async () => {
    phone(true)
    const A = q('card-a', 'Question A')
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
    const open = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([A]))

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()

    // Open card directly (e.g. as happens after Undo on phone list view)
    await goTo(w, { item: 'open-card-card-a', pop: false })
    expect(w.findAll('.cm-bridge-panel > button').some((b) => b.text() === 'Back')).toBe(true)

    // Another device answers card A -> overview returns and Back must NOT stay on the overview
    const empty = makeOpenBoard([ansd(A, 'Yes, agree')])
    open.mockResolvedValue(empty)
    state.openBoard = empty
    await flushPromises()

    expect(w.find('.cm-bridge-panel h2').text()).toBe('All calm')
    expect(w.findAll('.cm-bridge-panel > button').some((b) => b.text() === 'Back' || b.text() === 'Step back')).toBe(false)
  })

  for (const late of [false, true]) {
    it(`keeps focus in the General talking strip when the next question opens (${late ? 'late answer' : 'normal answer'})`, async () => {
      const A = q('card-a', 'Question A')
      const B = q('card-b', 'Question B')
      vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([]))
      const open = vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([A, B]))
      const done = ansd(A, 'Yes, agree')
      const sent = vi.spyOn(api, 'answerCard')
      if (late) sent.mockRejectedValue(new Error('Failed to fetch'))
      else sent.mockResolvedValue(done)
      phone(false)

      const w = track(mount(BridgeView, { attachTo: document.body }))
      await flushPromises()
      await goTo(w, { waiter: 'Alice', pop: true })
      if (!late) open.mockResolvedValue(makeOpenBoard([done, B]))

      vi.useFakeTimers()
      await w.find('.cm-bridge-panel .cm-qcard-choice').trigger('click')
      await flushPromises()

      const talk = w.find('.cm-bridge-talk-input').element as HTMLInputElement
      talk.focus()
      typeInto(talk, 'good morn')
      await flushPromises()

      if (late) {
        const b2 = makeOpenBoard([done, B])
        open.mockResolvedValue(b2)
        state.openBoard = b2
        await vi.advanceTimersByTimeAsync(0)
        await flushPromises()
      }

      await vi.advanceTimersByTimeAsync(1800)
      vi.useRealTimers()
      await flushPromises()

      if (!late) expect(w.find('.cm-bridge-panel h2').text()).toBe('Question B')
      expect(document.activeElement).toBe(talk)
      expect(talk.value).toBe('good morn')
    })
  }

  it('waits for server echo before showing "Sent, waiting for the list." and shows "Not sent" on a dead line', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue(cfg([li('T1', 'Entry one')]))
    vi.spyOn(api, 'meOpen').mockResolvedValue(makeOpenBoard([]))
    state.messages['r-gen'] = []
    state.unsentIds = {}
    let nextLocal = 0
    vi.spyOn(actions, 'sendToRoom').mockImplementation((roomId, body) => {
      const localId = `local-test-${++nextLocal}`
      ;(state.messages[roomId] ||= []).push({
        id: localId,
        senderId: state.me!.id,
        sender: state.me!.displayName,
        senderKind: 'human',
        body,
        ts: new Date().toISOString(),
      })
      return true
    })
    phone(true)

    const w = track(mount(BridgeView, { attachTo: document.body }))
    await flushPromises()

    // 1. Submit reply while server has not echoed yet -> must say "Sending…", NOT "Sent, waiting for the list."
    const input = w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-input').element as HTMLInputElement
    typeInto(input, 'first reply')
    input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-note').text()).toBe('Sending…')
    expect(w.find('.cm-bridge-mobile-lead-card').text()).not.toContain('Sent, waiting for the list.')

    // Server confirms echo -> now shows "Sent, waiting for the list."
    state.messages['r-gen'] = [{
      id: 'srv-1',
      num: 10,
      senderId: state.me!.id,
      sender: state.me!.displayName,
      senderKind: 'human',
      body: '@cora, about "Entry one": first reply',
      ts: new Date().toISOString(),
    }]
    await flushPromises()
    expect(w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-note').text()).toBe('Sent, waiting for the list.')

    // 2. Half-open dead line: send fails -> words go back into the empty answer box, note says so, and the strip copy is removed
    typeInto(input, 'dead line reply')
    input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(input.value).toBe('')
    expect(w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-note').text()).toBe('Sending…')
    state.unsentIds['local-test-2'] = true
    await flushPromises()
    const failedNote = w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-note').text()
    expect(failedNote).toBe('Not sent. Your words are back in the box.')
    expect(failedNote).not.toContain('Sent, waiting for the list.')
    expect(input.value).toBe('dead line reply')
    expect(state.unsentIds['local-test-2']).toBeUndefined()
    expect(state.messages['r-gen'].some((m) => m.id === 'local-test-2')).toBe(false)

    // 3. Non-empty answer box when send fails -> keeps newly typed text in the box, shows unsent words underneath, and removes strip copy
    input.closest('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
    await flushPromises()
    expect(input.value).toBe('')
    typeInto(input, 'fresh replacement text')
    await flushPromises()
    state.unsentIds['local-test-3'] = true
    await flushPromises()
    expect(input.value).toBe('fresh replacement text')
    const kept = w.find('.cm-bridge-mobile-lead-card .cm-bridge-reply-kept')
    expect(kept.exists()).toBe(true)
    expect(kept.text()).toContain('dead line reply')
    expect(state.unsentIds['local-test-3']).toBeUndefined()
    expect(state.messages['r-gen'].some((m) => m.id === 'local-test-3')).toBe(false)
  })
})
