import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { api, type Message } from '../api'

function makeMsg(n: number): Message {
  return {
    id: `m-${n}`,
    num: n,
    roomId: 'r1',
    senderId: n % 2 === 0 ? 'u2' : 'u3',
    sender: n % 2 === 0 ? 'Bob' : 'Cora',
    senderKind: 'human',
    body: `Line #${n}`,
    ts: new Date(Date.UTC(2026, 11, 29, 10, 0, n)).toISOString(),
  }
}

function stubScroller(el: HTMLElement, init: { scrollHeight: number; clientHeight: number; scrollTop: number }) {
  let height = init.scrollHeight
  let client = init.clientHeight
  let top = init.scrollTop
  Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => height })
  Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => client })
  Object.defineProperty(el, 'scrollTop', {
    configurable: true,
    get: () => top,
    set: (v: number) => { top = v },
  })
  return {
    setHeight(h: number) { height = h },
    getTop() { return top },
    setTop(t: number) { top = t },
  }
}

describe('RoomView live bottom window, scroll-up load older, and jump-to-old', () => {
  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Evening Hall', ownerUserId: 'u2' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
    ]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.messages = { r1: [] }
    state.pins = {}
    state.tasks = {}
    state.cards = {}
    state.notifications = []
    state.viewingAround = {}
    state.highlightMessageId = ''
    state.highlightChannelId = ''
    state.drafts = {}
    state.filesEnabled = false
    state.filesAvailable = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('caps the live bottom window at 300 messages while at the bottom and never trims while scrolled up', async () => {
    state.messages.r1 = Array.from({ length: 295 }, (_, i) => makeMsg(i + 1))
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScroller(scroller, { scrollHeight: 15000, clientHeight: 600, scrollTop: 14400 })

    // Push 30 messages while pinned at the bottom -> must trim to 300!
    for (let i = 296; i <= 325; i++) {
      state.messages.r1.push(makeMsg(i))
    }
    await flushPromises()
    expect(state.messages.r1.length).toBe(300)
    expect(state.messages.r1[0].id).toBe('m-26')
    expect(state.messages.r1[299].id).toBe('m-325')

    // Now user scrolls up to read older lines -> must NEVER trim when new messages arrive!
    m.setTop(2000)
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    for (let i = 326; i <= 345; i++) {
      state.messages.r1.push(makeMsg(i))
    }
    await flushPromises()
    expect(state.messages.r1.length).toBe(320)
    expect(state.messages.r1[0].id).toBe('m-26')
    expect(m.getTop()).toBe(2000)
    expect(w.find('.cm-unread-line').exists()).toBe(true)
    expect(w.find('.cm-jump-btn').text()).toContain('20 new')

    // Clicking "Jump to newest" trims back to 300 and pins to bottom.
    await w.find('.cm-jump-btn').trigger('click')
    await flushPromises()
    expect(state.messages.r1.length).toBe(300)
    expect(state.messages.r1[0].id).toBe('m-46')
    expect(state.messages.r1[299].id).toBe('m-345')
    expect(m.getTop()).toBe(15000)
    w.unmount()
  })

  it('loads older messages when scrolling near the top, preserves scrollTop, and does not corrupt unreadBelow', async () => {
    state.messages.r1 = Array.from({ length: 300 }, (_, i) => makeMsg(i + 51))
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    let top = 14400
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, get: () => 600 })
    Object.defineProperty(scroller, 'scrollHeight', {
      configurable: true,
      get: () => 15000 + Math.max(0, scroller.querySelectorAll('[data-msg-id]').length - 300) * 48,
    })
    Object.defineProperty(scroller, 'scrollTop', {
      configurable: true,
      get: () => top,
      set: (v: number) => { top = v },
    })

    // Trigger one more message at bottom so trim marks hasOlder = true
    state.messages.r1.push(makeMsg(351))
    await flushPromises()
    expect(state.messages.r1[0].id).toBe('m-52')

    const aroundSpy = vi.spyOn(api, 'roomMessagesAround').mockImplementation(async (_roomId, msgId) => {
      expect(msgId).toBe('m-52')
      return {
        messages: [
          ...Array.from({ length: 50 }, (_, i) => makeMsg(i + 2)),
          makeMsg(52),
        ],
        targetId: 'm-52',
        hasOlder: true,
        hasNewer: true,
        changeSeq: 0,
      }
    })

    // User scrolls near the top (scrollTop = 40)
    top = 40
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    expect(aroundSpy).toHaveBeenCalledTimes(1)
    expect(state.messages.r1.length).toBe(350)
    expect(state.messages.r1[0].id).toBe('m-2')
    // Scroll position must stay anchored (+2400px delta) and unreadBelow must stay 0!
    expect(top).toBe(2440)
    expect(w.find('.cm-unread-line').exists()).toBe(false)
    expect(w.find('.cm-jump-btn').text()).toBe('↓ Jump to newest')
    w.unmount()
  })

  it('jumps to a trimmed older message via reply quote click and highlights it', async () => {
    const msgs = Array.from({ length: 300 }, (_, i) => makeMsg(i + 51))
    msgs[299].replyTo = { id: 'm-10', num: 10, sender: 'Bob', senderKind: 'human', quote: 'Line #10' }
    state.messages.r1 = msgs

    const aroundSpy = vi.spyOn(api, 'roomMessagesAround').mockResolvedValue({
      messages: Array.from({ length: 20 }, (_, i) => makeMsg(i + 1)),
      targetId: 'm-10',
      hasOlder: false,
      hasNewer: true,
      changeSeq: 0,
    })

    const w = mount(RoomView)
    await flushPromises()

    // Click the reply quote referencing trimmed m-10
    await w.find('[data-msg-id="m-350"] .cm-quote').trigger('click')
    await flushPromises()

    expect(aroundSpy).toHaveBeenCalledWith('r1', 'm-10')
    expect(state.viewingAround.r1).toBe(true)
    const landed = w.find('[data-msg-id="m-10"]')
    expect(landed.exists()).toBe(true)
    expect(landed.classes()).toContain('cm-flash')
    w.unmount()
  })

  it('preserves task From #num jump button after its source message is trimmed from the 300-message window', async () => {
    state.messages.r1 = Array.from({ length: 300 }, (_, i) => makeMsg(i + 1))
    state.tasks.r1 = [{
      id: 't-old',
      roomId: 'r1',
      serverId: 's1',
      rev: 1,
      kind: 'task',
      sourceMessageId: 'm-10',
      title: 'Follow up on line 10',
      state: 'waiting',
      waitingFor: 'promise',
      waitingSummary: 'Waiting for somebody to promise',
      goalVersion: 1,
      handinVersion: 0,
      checks: [],
      back: [],
      builders: [],
      use: 'live',
      createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
      createdAt: new Date(Date.UTC(2026, 11, 29, 10, 5, 0)).toISOString(),
      updatedAt: new Date(Date.UTC(2026, 11, 29, 10, 5, 0)).toISOString(),
    }]
    const aroundSpy = vi.spyOn(api, 'roomMessagesAround').mockResolvedValue({
      messages: Array.from({ length: 20 }, (_, i) => makeMsg(i + 1)),
      targetId: 'm-10',
      hasOlder: false,
      hasNewer: true,
      changeSeq: 0,
    })
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    stubScroller(scroller, { scrollHeight: 15000, clientHeight: 600, scrollTop: 14400 })

    // Push 20 newer messages while at bottom so m-10 is trimmed out of state.messages.r1.
    for (let i = 301; i <= 320; i++) state.messages.r1.push(makeMsg(i))
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id === 'm-10')).toBe(false)

    // Flip the TaskCard over and verify it retains "From #10" and jumps back to m-10.
    await w.find('.cm-task-flip-btn').trigger('click')
    await new Promise((r) => setTimeout(r, 200))
    await flushPromises()
    const srcBtn = w.find('.cm-task-src-btn')
    expect(srcBtn.exists()).toBe(true)
    expect(srcBtn.text()).toContain('From #10')
    await srcBtn.trigger('click')
    await flushPromises()

    expect(aroundSpy).toHaveBeenCalledWith('r1', 'm-10')
    expect(w.find('[data-msg-id="m-10"]').classes()).toContain('cm-flash')
    w.unmount()
  })

  it('keeps About: card tag working in RoomMessageRow and scrolls/flashes the card after trimming', async () => {
    state.cards.r1 = [{
      id: 'c-old',
      roomId: 'r1',
      serverId: 's1',
      rev: 1,
      kind: 'question',
      owner: 'Nova',
      title: 'Keep the lantern lit?',
      text: 'Choose one.',
      choices: ['Yes', 'No'],
      state: 'open',
      waitingOn: [],
      waitingOnIds: [],
      answers: [],
      level: 'normal',
      disclaimer: '',
      createdAt: new Date(Date.UTC(2026, 11, 29, 10, 0, 5)).toISOString(),
      updatedAt: new Date(Date.UTC(2026, 11, 29, 10, 0, 5)).toISOString(),
    }]
    const msgs = Array.from({ length: 300 }, (_, i) => makeMsg(i + 1))
    msgs[299].aboutCard = { id: 'c-old', title: 'Keep the lantern lit?' }
    state.messages.r1 = msgs

    const w = mount(RoomView)
    await flushPromises()
    const tag = w.find('[data-msg-id="m-300"] .cm-about-card-tag')
    expect(tag.exists()).toBe(true)
    expect(tag.text()).toContain('About: Keep the lantern lit?')

    await tag.trigger('click')
    await flushPromises()
    const cardSlot = w.find('.cm-card-slot[data-card-id="c-old"]')
    expect(cardSlot.exists()).toBe(true)
    expect(cardSlot.classes()).toContain('cm-card-flash')
    w.unmount()
  })

  it('tracks live messages arriving while loadOlderMessages is in flight without dropping unreadBelow', async () => {
    state.messages.r1 = Array.from({ length: 300 }, (_, i) => makeMsg(i + 51))
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScroller(scroller, { scrollHeight: 15000, clientHeight: 600, scrollTop: 14400 })
    state.messages.r1.push(makeMsg(351))
    await flushPromises()

    let resolveAround!: (val: Awaited<ReturnType<typeof api.roomMessagesAround>>) => void
    vi.spyOn(api, 'roomMessagesAround').mockImplementation(() => new Promise((r) => { resolveAround = r }))

    // Scroll near top to trigger loadOlderMessages (in flight).
    m.setTop(40)
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    // While HTTP fetch is in flight, 2 new live messages arrive at the bottom!
    state.messages.r1.push(makeMsg(352), makeMsg(353))
    await flushPromises()

    // Resolve the in-flight older fetch.
    m.setHeight(16200)
    resolveAround({
      messages: [...Array.from({ length: 20 }, (_, i) => makeMsg(i + 32)), makeMsg(52)],
      targetId: 'm-52',
      hasOlder: true,
      hasNewer: true,
      changeSeq: 0,
    })
    await flushPromises()

    expect(w.find('.cm-unread-line').exists()).toBe(true)
    expect(w.find('.cm-jump-btn').text()).toContain('2 new')
    w.unmount()
  })

  it('does not yank scroll back up if user scrolls down or jumps to newest while loadOlderMessages is in flight', async () => {
    // Case A: user scrolls partway down (40 -> 800) while fetch is in flight.
    state.messages.r1 = Array.from({ length: 50 }, (_, i) => makeMsg(i + 51))
    state.hasOlder.r1 = true
    const w1 = mount(RoomView)
    await flushPromises()
    const scroller1 = w1.find('.cm-msgs').element as HTMLElement
    let top1 = 1900
    Object.defineProperty(scroller1, 'clientHeight', { configurable: true, get: () => 600 })
    Object.defineProperty(scroller1, 'scrollHeight', {
      configurable: true,
      get: () => 2500 + Math.max(0, scroller1.querySelectorAll('[data-msg-id]').length - 50) * 60,
    })
    Object.defineProperty(scroller1, 'scrollTop', {
      configurable: true,
      get: () => top1,
      set: (v: number) => { top1 = v },
    })

    let resolveA!: (val: Awaited<ReturnType<typeof api.roomMessagesAround>>) => void
    vi.spyOn(api, 'roomMessagesAround').mockImplementationOnce(() => new Promise((r) => { resolveA = r }))

    top1 = 40
    await w1.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    // User scrolls down to 800 before fetch finishes.
    top1 = 800
    await w1.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    // Fetch resolves adding 20 older rows (+1200px above).
    resolveA({
      messages: [...Array.from({ length: 20 }, (_, i) => makeMsg(i + 31)), makeMsg(51)],
      targetId: 'm-51',
      hasOlder: true,
      hasNewer: true,
      changeSeq: 0,
    })
    await flushPromises()
    expect(top1).toBe(2000)
    w1.unmount()

    // Case B: user taps "Jump to newest" while fetch is in flight -> stays pinned at bottom!
    state.messages.r1 = Array.from({ length: 50 }, (_, i) => makeMsg(i + 51))
    state.hasOlder.r1 = true
    const w2 = mount(RoomView)
    await flushPromises()
    const scroller2 = w2.find('.cm-msgs').element as HTMLElement
    let top2 = 1900
    Object.defineProperty(scroller2, 'clientHeight', { configurable: true, get: () => 600 })
    Object.defineProperty(scroller2, 'scrollHeight', {
      configurable: true,
      get: () => 2500 + Math.max(0, scroller2.querySelectorAll('[data-msg-id]').length - 50) * 60,
    })
    Object.defineProperty(scroller2, 'scrollTop', {
      configurable: true,
      get: () => top2,
      set: (v: number) => { top2 = v },
    })

    let resolveB!: (val: Awaited<ReturnType<typeof api.roomMessagesAround>>) => void
    vi.spyOn(api, 'roomMessagesAround').mockImplementationOnce(() => new Promise((r) => { resolveB = r }))

    top2 = 40
    await w2.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    await w2.find('.cm-jump-btn').trigger('click')
    await flushPromises()
    expect(top2).toBe(2500)

    resolveB({
      messages: [...Array.from({ length: 20 }, (_, i) => makeMsg(i + 31)), makeMsg(51)],
      targetId: 'm-51',
      hasOlder: true,
      hasNewer: true,
      changeSeq: 0,
    })
    await flushPromises()
    // Must stay pinned at bottom (never yanked back up) and keep hasOlder true.
    expect(top2).toBe(2500)
    expect(state.messages.r1.length).toBe(50)
    expect(state.hasOlder.r1).toBe(true)
    w2.unmount()
  })

  it('unmounts the loading-older banner before measuring final scrollHeight so scrollTop has zero banner-height shift', async () => {
    state.messages.r1 = Array.from({ length: 50 }, (_, i) => makeMsg(i + 51))
    state.hasOlder.r1 = true
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    let top = 1900
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, get: () => 600 })
    // Model a real 36px .cm-loading-older banner plus 60px per prepended row.
    Object.defineProperty(scroller, 'scrollHeight', {
      configurable: true,
      get: () =>
        2500
        + Math.max(0, scroller.querySelectorAll('[data-msg-id]').length - 50) * 60
        + (scroller.querySelector('.cm-loading-older') ? 36 : 0),
    })
    Object.defineProperty(scroller, 'scrollTop', {
      configurable: true,
      get: () => top,
      set: (v: number) => { top = v },
    })

    let resolveAround!: (val: Awaited<ReturnType<typeof api.roomMessagesAround>>) => void
    vi.spyOn(api, 'roomMessagesAround').mockImplementationOnce(() => new Promise((r) => { resolveAround = r }))

    top = 40
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()
    expect(scroller.querySelector('.cm-loading-older')).not.toBeNull()
    expect(scroller.scrollHeight).toBe(2536)

    // Prepending 20 older rows adds 1200px of message content while banner (-36px) unmounts.
    resolveAround({
      messages: [...Array.from({ length: 20 }, (_, i) => makeMsg(i + 31)), makeMsg(51)],
      targetId: 'm-51',
      hasOlder: true,
      hasNewer: true,
      changeSeq: 0,
    })
    await flushPromises()
    expect(scroller.querySelector('.cm-loading-older')).toBeNull()
    // Before flush: top=40 with 36px banner (4px into m-51). After flush: banner gone, +1200px above m-51 -> m-51 at 1200 -> 4px into m-51 = 1204!
    expect(top).toBe(1204)
    w.unmount()
  })

  it('still loads older messages when scrolling up after jumping to an older viewingAround window', async () => {
    state.messages.r1 = Array.from({ length: 51 }, (_, i) => makeMsg(i + 25))
    state.viewingAround.r1 = true
    state.hasOlder.r1 = true
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    let top = 1200
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, get: () => 600 })
    Object.defineProperty(scroller, 'scrollHeight', {
      configurable: true,
      get: () => 2500 + Math.max(0, scroller.querySelectorAll('[data-msg-id]').length - 51) * 50,
    })
    Object.defineProperty(scroller, 'scrollTop', {
      configurable: true,
      get: () => top,
      set: (v: number) => { top = v },
    })

    const aroundSpy = vi.spyOn(api, 'roomMessagesAround').mockResolvedValueOnce({
      messages: [
        ...Array.from({ length: 24 }, (_, i) => makeMsg(i + 1)),
        makeMsg(25),
      ],
      targetId: 'm-25',
      hasOlder: false,
      hasNewer: true,
      changeSeq: 0,
    })

    top = 40
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    expect(aroundSpy).toHaveBeenCalledWith('r1', 'm-25')
    expect(state.messages.r1[0].id).toBe('m-1')
    expect(state.messages.r1.length).toBe(75)
    expect(state.hasOlder.r1).toBe(false)
    expect(top).toBe(1240)
    w.unmount()
  })
})
