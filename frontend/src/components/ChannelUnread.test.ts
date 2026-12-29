import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import Shell from './Shell.vue'
import RoomView from './RoomView.vue'
import { actions, state } from '../store'
import { api, type Message } from '../api'

function makeMsg(num: number, roomId = 'r2', senderId = 'u-bob', sender = 'Bob'): Message {
  return {
    id: `m-${roomId}-${num}`,
    num,
    roomId,
    senderId,
    sender,
    senderKind: 'human',
    body: `Message #${num}`,
    ts: new Date(Date.UTC(2026, 11, 29, 12, 0, num)).toISOString(),
  }
}

function resetState() {
  localStorage.clear()
  state.loading = false
  state.me = { id: 'u-alice', displayName: 'Alice' }
  state.connected = true
  state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u-alice' }]
  state.currentServerId = 's1'
  state.rooms = [
    { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0 },
    { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0 },
  ]
  state.currentRoomId = 'r1'
  state.currentDMId = ''
  state.dms = []
  state.personas = []
  state.registry = []
  state.messages = { r1: [], r2: [] }
  state.tasks = {}
  state.cards = {}
  state.pins = {}
  state.drafts = {}
  state.viewingAround = {}
  state.hasOlder = {}
  state.notifications = []
  state.notificationsCapped = false
  state.notificationsCappedRooms = {}
  state.notificationsServerUnread = 0
  state.openBoard = null
  state.openAllWaitingCount = 0
  state.openWaitingByServer = {}
  state.bridgeEnabled = false
  state.sharedPageEnabled = false
  state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
  actions.resetRoomUnreadsForTest?.()
}

describe('Channel list unread counts and read marks', () => {
  const origWS = globalThis.WebSocket

  beforeEach(() => {
    resetState()
    vi.restoreAllMocks()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class FakeWS {
      readyState = 1
      send() {}
      close() {}
    }
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = origWS
  })

  it('shows bold quiet unread count (capped at 99+), smaller beside loud badge (max 2 signs), and exact screen reader text', async () => {
    state.roomUnread.r2 = 4
    state.drafts.r2 = 'unsent draft'
    state.notifications = [{
      id: 'n1',
      kind: 'mention',
      serverId: 's1',
      roomId: 'r2',
      roomName: 'updates',
      messageId: 'm-r2-14',
      from: 'Bob',
      snippet: '@Alice look here',
      createdAt: '2026-12-29T12:01:00Z',
    }]

    const sb = mount(Sidebar)
    await flushPromises()
    const pills = sb.findAll('.cm-nav-scroll .cm-pill')
    const r1Pill = pills.find((p) => p.text().includes('general'))!
    const r2Pill = pills.find((p) => p.text().includes('updates'))!

    // Active room r1 with 0 unread shows no badge or quiet number.
    expect(r1Pill.classes()).not.toContain('has-unread')
    expect(r1Pill.find('.cm-room-unread-count').exists()).toBe(false)
    expect(r1Pill.find('.cm-room-calls-badge').exists()).toBe(false)

    // r2 has 4 quiet unread + 1 loud mention: bold name, smaller quiet number beside loud badge,
    // draft hidden so never more than 2 signs, and exact screen reader text "4 new messages, 1 for you".
    expect(r2Pill.classes()).toContain('has-unread')
    expect(r2Pill.find('.cm-room-unread-count').text()).toBe('4')
    expect(r2Pill.find('.cm-room-unread-count').classes()).toContain('beside-loud')
    expect(r2Pill.find('.cm-room-calls-badge').text()).toBe('1')
    expect(r2Pill.find('.cm-draft-badge').exists()).toBe(false)
    expect(r2Pill.find('.sr-only').text()).toBe('4 new messages, 1 for you')

    // 99 stays "99"; 100 and 101 display "99+".
    state.roomUnread.r2 = 99
    await flushPromises()
    expect(r2Pill.find('.cm-room-unread-count').text()).toBe('99')
    state.roomUnread.r2 = 100
    await flushPromises()
    expect(r2Pill.find('.cm-room-unread-count').text()).toBe('99+')
    state.roomUnread.r2 = 101
    await flushPromises()
    expect(r2Pill.find('.cm-room-unread-count').text()).toBe('99+')
    sb.unmount()
  })

  it('shows a quiet dot or loud number on the phone menu button when other channels have unread activity', async () => {
    const sh = mount(Shell)
    await flushPromises()
    const menuBtn = sh.find('button.cm-menu-btn')
    expect(menuBtn.exists()).toBe(true)
    expect(menuBtn.find('.cm-menu-dot').exists()).toBe(false)
    expect(menuBtn.find('.cm-menu-badge').exists()).toBe(false)

    // Quiet unread in r2 -> dot on menu button.
    state.roomUnread.r2 = 3
    await flushPromises()
    expect(menuBtn.find('.cm-menu-dot').exists()).toBe(true)
    expect(menuBtn.find('.cm-menu-badge').exists()).toBe(false)

    // Loud call in r2 -> loud badge number replaces quiet dot on menu button.
    state.notifications = [{
      id: 'n-call',
      kind: 'mention',
      serverId: 's1',
      roomId: 'r2',
      roomName: 'updates',
      messageId: 'm-r2-12',
      from: 'Bob',
      snippet: '@Alice ping',
      createdAt: '2026-12-29T12:02:00Z',
    }]
    await flushPromises()
    expect(menuBtn.find('.cm-menu-badge').text()).toBe('1')
    expect(menuBtn.find('.cm-menu-dot').exists()).toBe(false)
    expect(menuBtn.attributes('aria-label')).toContain('3 new messages, 1 for you')
    sh.unmount()
  })

  it('updates live on room.unread / room.read across two devices, never doubles on reconnect, and drops on unsubscribed', async () => {
    await actions.logout().catch(() => {})
    resetState()
    let liveWS: { onopen?: () => void; onclose?: () => void; onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class CapturingWS {
      readyState = 1
      onopen?: () => void
      onclose?: () => void
      onmessage?: (ev: { data: string }) => void
      constructor() { liveWS = this }
      send() {}
      close() {}
    }

    let serverUnreadR2 = 2
    vi.spyOn(api, 'servers').mockResolvedValue(state.servers)
    vi.spyOn(api, 'notifications').mockResolvedValue([])
    vi.spyOn(api, 'commands').mockResolvedValue([])
    vi.spyOn(api, 'personas').mockResolvedValue([])
    vi.spyOn(api, 'registry').mockResolvedValue([])
    vi.spyOn(api, 'listDMs').mockResolvedValue([])
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({ enabled: false })
    vi.spyOn(api, 'sharedPage').mockResolvedValue({ enabled: false, lines: [], stopped: false } as never)
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'meOpen').mockResolvedValue({ waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '' })
    vi.spyOn(api, 'rooms').mockImplementation(async () => [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0 },
      { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: serverUnreadR2 },
    ])

    await actions.afterAuth()
    await flushPromises()
    expect(state.roomUnread.r2).toBe(2)

    // Live message in r2 arrives while Alice stands in r1 -> bumps to 3.
    liveWS!.onopen?.()
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 13 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(3)

    // Duplicate messageNum 13 must not double-count.
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 13 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(3)

    // Reconnect after line drop: server authoritatively says 4 unread (NOT 3 + 4 = 7!).
    serverUnreadR2 = 4
    liveWS!.onclose?.()
    liveWS!.onopen?.()
    await flushPromises()
    expect(state.roomUnread.r2).toBe(4)

    // Reading on Alice's other device pushes room.read -> clears r2 to 0 live.
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.read', serverId: 's1', channel: 'r2', lastReadNum: 14, lastReadId: 'm-r2-14', unreadCount: 0 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(0)

    // Out-of-order older room.read must not rewind lastReadNum or re-add unread.
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.read', serverId: 's1', channel: 'r2', lastReadNum: 11, lastReadId: 'm-r2-11', unreadCount: 3 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(0)

    // Unsubscribed from private room clears its unread state completely.
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 15 }) })
    expect(state.roomUnread.r2).toBe(1)
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'unsubscribed', channel: 'r2' }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBeUndefined()
  })

  it('uses the server mark for the New messages divider, keeps unread when scrolled up, and throttles PUT /read to <= 2s + pagehide flush', async () => {
    vi.useFakeTimers()
    state.currentRoomId = 'r2'
    state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 10, lastReadId: 'm-r2-10' }
    state.roomUnread.r2 = 2
    state.messages.r2 = [makeMsg(9), makeMsg(10), makeMsg(11), makeMsg(12)]

    const markSpy = vi.spyOn(api, 'markRoomRead').mockImplementation(async (roomId, body) => ({
      roomId,
      hasReadMark: true,
      lastReadNum: body.messageNum ?? 12,
      lastReadId: body.messageId ?? 'm-r2-12',
      unreadCount: 0,
    }))

    const w = mount(RoomView)
    await flushPromises()
    // "New messages" divider stands above m-r2-11 (from the server mark lastReadNum=10!).
    const unreadLine = w.find('.cm-unread-line')
    expect(unreadLine.exists()).toBe(true)
    const rows = w.findAll('[data-msg-id]')
    expect(rows[2].attributes('data-msg-id')).toBe('m-r2-11')

    // First mark sent immediately upon seeing bottom of r2.
    expect(markSpy).toHaveBeenCalledTimes(1)
    expect(state.roomUnread.r2).toBe(0)

    // 3 rapid new messages while at bottom: throttled (still 1 call within 2 seconds).
    state.messages.r2.push(makeMsg(13))
    await flushPromises()
    state.messages.r2.push(makeMsg(14))
    await flushPromises()
    state.messages.r2.push(makeMsg(15))
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(1)

    // After 2 seconds, ONE throttled PUT sends the newest mark (m-r2-15).
    await vi.advanceTimersByTimeAsync(2050)
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(2)
    expect(markSpy.mock.calls[1][1].messageId).toBe('m-r2-15')

    // Now user scrolls up in r2: incoming message does NOT advance mark and keeps unread > 0.
    const scroller = w.find('.cm-msgs').element as HTMLElement
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, value: 2000 })
    Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: 600 })
    Object.defineProperty(scroller, 'scrollTop', { configurable: true, writable: true, value: 200 })
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()

    actions.applyRoomUnreadEventForTest?.('s1', 'r2', 'add', 16)
    state.messages.r2.push(makeMsg(16))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(2500)
    expect(markSpy).toHaveBeenCalledTimes(2)
    expect(state.roomUnread.r2).toBe(1)

    // Scroll back to bottom and push one more within 2s, then pagehide flushes immediately!
    scroller.scrollTop = 1400
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(3)

    state.messages.r2.push(makeMsg(17))
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(3)
    window.dispatchEvent(new Event('pagehide'))
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(4)
    expect(markSpy.mock.calls[3][1].messageId).toBe('m-r2-17')
    w.unmount()
  })

  it('migrates legacy browser localStorage mark once via POST /read-marks/init', async () => {
    localStorage.setItem('cm.lastRead.r2', 'm-r2-7')
    vi.spyOn(api, 'rooms').mockResolvedValue([
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: false, lastReadNum: 0, unreadCount: 0 },
      { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: false, lastReadNum: 0, unreadCount: 0 },
    ])
    vi.spyOn(api, 'personas').mockResolvedValue([])
    vi.spyOn(api, 'registry').mockResolvedValue([])
    vi.spyOn(api, 'listDMs').mockResolvedValue([])
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({ enabled: false })
    vi.spyOn(api, 'sharedPage').mockResolvedValue({ enabled: false, lines: [], stopped: false } as never)
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'meOpen').mockResolvedValue({ waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '' })
    const initSpy = vi.spyOn(api, 'initServerReadMarks').mockResolvedValue({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0 },
        { roomId: 'r2', hasReadMark: true, lastReadNum: 7, lastReadId: 'm-r2-7', unreadCount: 3 },
      ],
    })

    await actions.selectServer('s1')
    await flushPromises()
    expect(initSpy).toHaveBeenCalledTimes(1)
    expect(initSpy).toHaveBeenCalledWith('s1', { r2: 'm-r2-7' })
    expect(localStorage.getItem('cm.lastRead.r2')).toBeNull()
    expect(state.roomUnread.r2).toBe(3)
    expect(state.roomReadMarks.r2?.lastReadNum).toBe(7)
  })
})
