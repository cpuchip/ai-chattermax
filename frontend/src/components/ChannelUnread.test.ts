import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import Shell from './Shell.vue'
import RoomView from './RoomView.vue'
import { actions, state } from '../store'
import { api, type ApiError, type Message, type Room } from '../api'
import { defaultRoomScene } from '../lib/sceneDefaults'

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

  it('triggers initServerReadMarks from real GET /api/servers/{id}/rooms JSON shape when hasReadMark is false', async () => {
    localStorage.setItem('cm.lastRead.r2', 'm-r2-7')
    // Exact JSON produced by real Go server GET /api/servers/{id}/rooms for a user with no mark yet.
    const rawServerJSON = JSON.stringify([
      {
        id: 'r1',
        serverId: 's1',
        slug: 'general',
        name: 'general',
        visibility: 'public',
        roomKind: 'people',
        hasReadMark: false,
        lastReadNum: 0,
        unreadCount: 0,
        countedToNum: 0,
        createdAt: '2026-12-29T12:00:00Z',
      },
      {
        id: 'r2',
        serverId: 's1',
        slug: 'updates',
        name: 'updates',
        visibility: 'public',
        roomKind: 'people',
        hasReadMark: false,
        lastReadNum: 0,
        unreadCount: 0,
        countedToNum: 0,
        createdAt: '2026-12-29T12:00:01Z',
      },
    ])
    vi.spyOn(api, 'rooms').mockResolvedValue(JSON.parse(rawServerJSON) as Room[])
    vi.spyOn(api, 'personas').mockResolvedValue([])
    vi.spyOn(api, 'registry').mockResolvedValue([])
    vi.spyOn(api, 'listDMs').mockResolvedValue([])
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({ enabled: false })
    vi.spyOn(api, 'sharedPage').mockResolvedValue({ enabled: false, lines: [], stopped: false } as never)
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'meOpen').mockResolvedValue({ waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '' })
    const initSpy = vi.spyOn(api, 'initServerReadMarks').mockResolvedValue({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 } as never,
        { roomId: 'r2', hasReadMark: true, lastReadNum: 7, lastReadId: 'm-r2-7', unreadCount: 3, countedToNum: 10 } as never,
      ],
    })

    await actions.selectServer('s1')
    await flushPromises()
    expect(initSpy).toHaveBeenCalledTimes(1)
    expect(initSpy).toHaveBeenCalledWith('s1', { r2: 'm-r2-7' })
    expect(state.roomUnread.r2).toBe(3)
  })

  it('keeps single gold .cm-room-calls-badge rule in ship.css and declares RoomUnread once in api.ts', async () => {
    const fsMod = (await import(/* @vite-ignore */ ('node:fs' as string))) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(shipCss).not.toContain('.cm-pill.active .cm-pill.has-unread')
    const topLevelCallsBadgeMatches = shipCss.match(/^\.cm-room-calls-badge\s*\{/gm) ?? []
    expect(topLevelCallsBadgeMatches.length).toBe(1)

    const apiSrc = fsMod.readFileSync('src/api.ts', 'utf8')
    const roomUnreadDecls = apiSrc.match(/export interface RoomUnread\b/g) ?? []
    expect(roomUnreadDecls.length).toBe(1)
    const grantBlock = apiSrc.match(/export interface PersonaRoomGrant \{[\s\S]*?\n\}/)?.[0] ?? ''
    expect(grantBlock).not.toContain('hasReadMark')
    expect(grantBlock).not.toContain('unreadCount')
  })

  it('retries failed PUT /read with exponential backoff up to 60s, retries on reconnect, and skips 404', async () => {
    vi.useFakeTimers()
    await actions.logout().catch(() => {})
    resetState()
    let liveWS: { onopen?: () => void; onclose?: () => void; onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class RetryWS {
      readyState = 1
      onopen?: () => void
      onclose?: () => void
      onmessage?: (ev: { data: string }) => void
      constructor() { liveWS = this }
      send() {}
      close() {}
    }

    let serverHasSavedMark = false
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
      { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: true, lastReadNum: serverHasSavedMark ? 12 : 10, unreadCount: serverHasSavedMark ? 0 : 2 },
    ])

    await actions.afterAuth()
    await flushPromises()
    liveWS!.onopen?.()
    expect(state.roomUnread.r2).toBe(2)

    // 1. Network error then 503 then success -> exponential backoff (4s, 8s), then saved!
    let calls = 0
    const markSpy = vi.spyOn(api, 'markRoomRead').mockImplementation(async (roomId, body) => {
      calls++
      if (calls === 1) throw new TypeError('Failed to fetch')
      if (calls === 2) {
        const err = new Error('service unavailable') as ApiError
        err.status = 503
        throw err
      }
      serverHasSavedMark = true
      return {
        roomId,
        hasReadMark: true,
        lastReadNum: body.messageNum ?? 12,
        lastReadId: body.messageId ?? 'm-r2-12',
        unreadCount: 0,
        countedToNum: body.messageNum ?? 12,
      } as never
    })

    actions.markRoomRead('r2', 'm-r2-12', 12)
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(1)
    expect(state.roomUnread.r2).toBe(0)

    // First retry after 4s (fails 503).
    await vi.advanceTimersByTimeAsync(4050)
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(2)

    // Not retried after another 4s (backoff doubled to 8s).
    await vi.advanceTimersByTimeAsync(4000)
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(2)

    // Second retry at 8s succeeds -> server mark saved!
    await vi.advanceTimersByTimeAsync(4100)
    await flushPromises()
    expect(markSpy).toHaveBeenCalledTimes(3)
    expect(serverHasSavedMark).toBe(true)

    // 2. Failure followed by WS reconnect -> retries immediately at reconnect without waiting for timer!
    serverHasSavedMark = false
    let rcCalls = 0
    markSpy.mockImplementation(async (roomId, body) => {
      rcCalls++
      if (rcCalls === 1) {
        const err = new Error('bad gateway') as ApiError
        err.status = 502
        throw err
      }
      serverHasSavedMark = true
      return {
        roomId,
        hasReadMark: true,
        lastReadNum: body.messageNum ?? 15,
        lastReadId: body.messageId ?? 'm-r2-15',
        unreadCount: 0,
        countedToNum: body.messageNum ?? 15,
      } as never
    })
    await vi.advanceTimersByTimeAsync(2500)
    actions.markRoomRead('r2', 'm-r2-15', 15)
    await flushPromises()
    expect(rcCalls).toBe(1)

    liveWS!.onclose?.()
    liveWS!.onopen?.()
    await flushPromises()
    expect(rcCalls).toBe(2)
    expect(serverHasSavedMark).toBe(true)
    expect(state.roomUnread.r2).toBe(0)

    // 3. 404 is permanent (no access / gone): MUST NOT retry!
    let notFoundCalls = 0
    markSpy.mockImplementation(async () => {
      notFoundCalls++
      const err = new Error('room not found') as ApiError
      err.status = 404
      throw err
    })
    await vi.advanceTimersByTimeAsync(2500)
    actions.markRoomRead('r2', 'm-r2-16', 16)
    await flushPromises()
    expect(notFoundCalls).toBe(1)
    await vi.advanceTimersByTimeAsync(65000)
    await flushPromises()
    expect(notFoundCalls).toBe(1)
  })

  it('reconciles PUT /read answer and live room.unread add crossing in both arrival orders', async () => {
    await actions.logout().catch(() => {})
    resetState()
    let liveWS: { onopen?: () => void; onclose?: () => void; onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class CrossWS {
      readyState = 1
      onopen?: () => void
      onclose?: () => void
      onmessage?: (ev: { data: string }) => void
      constructor() { liveWS = this }
      send() {}
      close() {}
    }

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
    vi.spyOn(api, 'rooms').mockResolvedValue([
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0, countedToNum: 10 } as Room,
      { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0, countedToNum: 10 } as Room,
    ])
    await actions.afterAuth()
    await flushPromises()
    liveWS!.onopen?.()

    // Order A: PUT /read answer already counted #11 (unreadCount=1, countedToNum=11), THEN live add #11 arrives.
    // Result MUST stay 1 (NOT 2)!
    vi.spyOn(api, 'markRoomRead').mockResolvedValueOnce({
      roomId: 'r2',
      hasReadMark: true,
      lastReadNum: 10,
      lastReadId: 'm-r2-10',
      unreadCount: 1,
      countedToNum: 11,
    } as never)
    state.roomUnread.r2 = 1
    actions.markRoomRead('r2', 'm-r2-10', 10)
    await flushPromises()
    expect(state.roomUnread.r2).toBe(1)

    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 11 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(1)

    // Order B: Live add #12 and #13 arrive FIRST while PUT /read for #10 (snapshot only counted to #12, unreadCount=1) is in flight.
    // Result MUST be 2 (1 from server snapshot + #13 above countedToNum=12, NOT 1 and NOT 3)!
    let resolvePut!: (v: unknown) => void
    vi.spyOn(api, 'markRoomRead').mockImplementationOnce(() => new Promise((r) => { resolvePut = r }) as never)
    state.roomReadMarks.r1 = { hasMark: true, lastReadNum: 9, lastReadId: 'm-r1-9' }
    state.roomUnread.r1 = 1
    actions.markRoomRead('r1', 'm-r1-10', 10)
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r1', op: 'add', messageNum: 12 }) })
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r1', op: 'add', messageNum: 13 }) })
    await flushPromises()
    expect(state.roomUnread.r1).toBe(2)

    resolvePut({
      roomId: 'r1',
      hasReadMark: true,
      lastReadNum: 10,
      lastReadId: 'm-r1-10',
      unreadCount: 1,
      countedToNum: 12,
    })
    await flushPromises()
    expect(state.roomUnread.r1).toBe(2)
  })

  it('does not undercount when a room.unread remove crosses a fresh count in either order, and decrements live post-snapshot adds directly', async () => {
    await actions.logout().catch(() => {})
    resetState()
    let liveWS: { onopen?: () => void; onclose?: () => void; onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class RemoveCrossWS {
      readyState = 1
      onopen?: () => void
      onclose?: () => void
      onmessage?: (ev: { data: string }) => void
      constructor() { liveWS = this }
      send() {}
      close() {}
    }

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
    // Fresh snapshot already excludes deleted #12 (only #11 and #13 remain unread, countedToNum=13).
    vi.spyOn(api, 'rooms').mockResolvedValue([
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0, countedToNum: 10 } as Room,
      { id: 'r2', serverId: 's1', slug: 'updates', name: 'updates', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 2, countedToNum: 13 } as Room,
    ])
    const unreadsSpy = vi.spyOn(api, 'serverUnreads').mockResolvedValue({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
        { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 2, countedToNum: 13 },
      ],
    })

    await actions.afterAuth()
    await flushPromises()
    liveWS!.onopen?.()
    expect(state.roomUnread.r2).toBe(2)

    // Order A: delayed room.unread remove for #12 arrives AFTER the fresh count that already excluded #12.
    // Count must NEVER drop to 1!
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'remove', messageNum: 12 }) })
    expect(state.roomUnread.r2).toBe(2)
    await flushPromises()
    expect(state.roomUnread.r2).toBe(2)
    expect(unreadsSpy).toHaveBeenCalledTimes(1)

    // Order B: deleting an older message that WAS included in the snapshot reconciles to server truth (2 -> 1).
    unreadsSpy.mockResolvedValueOnce({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
        { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 1, countedToNum: 13 },
      ],
    })
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'remove', messageNum: 11 }) })
    await flushPromises()
    expect(state.roomUnread.r2).toBe(1)

    // Order C: delete arrives WHILE a refreshServerUnreads call is already in flight with stale pre-delete count (2).
    // The stale response is discarded and a follow-up fetch settles on the post-delete truth (0).
    let resolveStale!: (v: { rooms: Array<{ roomId: string; hasReadMark: boolean; lastReadNum: number; lastReadId: string; unreadCount: number; countedToNum: number }> }) => void
    unreadsSpy
      .mockImplementationOnce(() => new Promise((r) => { resolveStale = r }))
      .mockResolvedValueOnce({
        rooms: [
          { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
          { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 0, countedToNum: 13 },
        ],
      })
    const inflight = actions.refreshServerUnreads('s1')
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'remove', messageNum: 13 }) })
    resolveStale({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
        { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 1, countedToNum: 13 },
      ],
    })
    await inflight
    await flushPromises()
    expect(state.roomUnread.r2).toBe(0)

    // Order D: live post-snapshot add (#14) followed by remove (#14) decrements directly without an HTTP refresh.
    const callsBeforeLive = unreadsSpy.mock.calls.length
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 14 }) })
    expect(state.roomUnread.r2).toBe(1)
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'remove', messageNum: 14 }) })
    expect(state.roomUnread.r2).toBe(0)
    expect(unreadsSpy.mock.calls.length).toBe(callsBeforeLive)

    // Order E: live post-snapshot add (#15) is deleted while a fresh count (read before the delete) is held in flight.
    // The held pre-delete response (unreadCount=1) must be discarded and re-fetched so the count settles at 0, not 1.
    let resolveHeld!: (v: { rooms: Array<{ roomId: string; hasReadMark: boolean; lastReadNum: number; lastReadId: string; unreadCount: number; countedToNum: number }> }) => void
    unreadsSpy
      .mockImplementationOnce(() => new Promise((r) => { resolveHeld = r }))
      .mockResolvedValueOnce({
        rooms: [
          { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
          { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 0, countedToNum: 13 },
        ],
      })
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'add', messageNum: 15 }) })
    expect(state.roomUnread.r2).toBe(1)
    const heldRefresh = actions.refreshServerUnreads('s1')
    liveWS!.onmessage?.({ data: JSON.stringify({ type: 'room.unread', serverId: 's1', channel: 'r2', op: 'remove', messageNum: 15 }) })
    expect(state.roomUnread.r2).toBe(0)
    resolveHeld({
      rooms: [
        { roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r1-10', unreadCount: 0, countedToNum: 10 },
        { roomId: 'r2', hasReadMark: true, lastReadNum: 10, lastReadId: 'm-r2-10', unreadCount: 1, countedToNum: 15 },
      ],
    })
    await heldRefresh
    await flushPromises()
    expect(state.roomUnread.r2).toBe(0)
  })

  it('shows the New messages divider in a brand-new channel with unread messages and omits it when opened empty', async () => {
    vi.spyOn(api, 'markRoomRead').mockImplementation(async (roomId, body) => ({
      roomId,
      hasReadMark: true,
      lastReadNum: body.messageNum ?? 102,
      lastReadId: body.messageId ?? 'm-r2-102',
      unreadCount: 0,
      countedToNum: body.messageNum ?? 102,
    }))

    // Case 1: brand-new channel (lastReadNum=0, lastReadId='') with 2 unread messages; history arrives after opening.
    state.currentRoomId = 'r2'
    state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 0, lastReadId: '' }
    state.roomUnread.r2 = 2
    state.messages.r2 = []

    const w1 = mount(RoomView)
    await flushPromises()
    state.messages.r2 = [makeMsg(101), makeMsg(102)]
    await flushPromises()
    expect(w1.find('.cm-unread-line').exists()).toBe(true)
    const rows1 = w1.findAll('[data-msg-id]')
    expect(rows1[0].attributes('data-msg-id')).toBe('m-r2-101')
    expect(rows1[0].find('.cm-unread-line').exists() || w1.html().indexOf('cm-unread-line') < w1.html().indexOf('m-r2-101')).toBe(true)
    w1.unmount()

    // Case 2: brand-new channel with own message + unread messages already in state.messages.
    resetState()
    state.currentRoomId = 'r2'
    state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 0, lastReadId: '' }
    state.roomUnread.r2 = 2
    state.messages.r2 = [
      makeMsg(100, 'r2', 'u-alice', 'Alice'),
      makeMsg(101),
      makeMsg(102),
    ]
    const w2 = mount(RoomView)
    await flushPromises()
    expect(w2.find('.cm-unread-line').exists()).toBe(true)
    expect(w2.html().indexOf('m-r2-100')).toBeLessThan(w2.html().indexOf('cm-unread-line'))
    expect(w2.html().indexOf('cm-unread-line')).toBeLessThan(w2.html().indexOf('m-r2-101'))
    w2.unmount()

    // Case 3: brand-new channel opened while genuinely empty (roomUnread=0); live message arrives while watching -> no false divider.
    resetState()
    state.currentRoomId = 'r2'
    state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 0, lastReadId: '' }
    state.roomUnread.r2 = 0
    state.messages.r2 = []
    const w3 = mount(RoomView)
    await flushPromises()
    state.messages.r2 = [makeMsg(101)]
    await flushPromises()
    expect(w3.find('.cm-unread-line').exists()).toBe(false)
    w3.unmount()
  })

  it('clears every cm.lastRead.* entry from localStorage on sign-out while keeping unrelated keys', async () => {
    localStorage.setItem('cm.lastRead.r1', 'm-1')
    localStorage.setItem('cm.lastRead.r2', 'm-2')
    localStorage.setItem('cm.theme', 'bridge')
    vi.spyOn(api, 'logout').mockResolvedValueOnce(undefined as never)

    await actions.logout()
    expect(localStorage.getItem('cm.lastRead.r1')).toBeNull()
    expect(localStorage.getItem('cm.lastRead.r2')).toBeNull()
    expect(localStorage.getItem('cm.theme')).toBe('bridge')
  })

  it('marks incoming active-channel messages read while viewing the channel gray room, and holds unread when hidden or drawer open', async () => {
    vi.useFakeTimers()
    try {
      const markSpy = vi.spyOn(api, 'markRoomRead').mockImplementation(async (roomId, body) => ({
        roomId,
        hasReadMark: true,
        lastReadNum: body.messageNum ?? 11,
        lastReadId: body.messageId ?? 'm-r1-11',
        unreadCount: 0,
        countedToNum: body.messageNum ?? 11,
      }))
      vi.spyOn(api, 'getRoomScene').mockResolvedValue({
        exists: true,
        roomId: 'r1',
        scene: defaultRoomScene(),
      } as never)

      // Enable gray room on r1 (#general / #porch) and open it in scene mode
      state.rooms[0].hasScene = true
      state.roomViewMode = { r1: 'scene' }
      state.currentRoomId = 'r1'
      state.roomReadMarks.r1 = { hasMark: true, lastReadNum: 10, lastReadId: 'm-r1-10' }
      state.roomUnread.r1 = 0
      state.messages.r1 = [makeMsg(10, 'r1')]

      const w = mount(RoomView)
      await flushPromises()
      expect(w.find('[data-testid="scene-chatbar"]').exists()).toBe(true)
      markSpy.mockClear()

      // Live message arrives while sitting in the gray room (live bottom strip shows it)
      state.roomUnread.r1 = 1
      state.messages.r1 = [...state.messages.r1, makeMsg(11, 'r1', 'u-bob', 'Bob')]
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r1).toBe(0)
      expect(markSpy).toHaveBeenCalledWith('r1', { messageId: 'm-r1-11', messageNum: 11 }, expect.any(Object))

      // When the mobile drawer is open over the gray room, incoming messages must NOT be marked read
      markSpy.mockClear()
      state.ui.drawer = true
      state.roomUnread.r1 = 1
      state.messages.r1 = [...state.messages.r1, makeMsg(12, 'r1', 'u-bob', 'Bob')]
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r1).toBe(1)
      expect(markSpy).not.toHaveBeenCalled()

      // Closing the drawer while still in the gray room marks the room read immediately
      state.ui.drawer = false
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r1).toBe(0)
      expect(markSpy).toHaveBeenCalledWith('r1', { messageId: 'm-r1-12', messageNum: 12 }, expect.any(Object))

      w.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps existing unread messages unread when entering a gray room and when two messages arrive in one go', async () => {
    vi.useFakeTimers()
    try {
      const markSpy = vi.spyOn(api, 'markRoomRead').mockImplementation(async (roomId, body) => ({
        roomId,
        hasReadMark: true,
        lastReadNum: body.messageNum ?? 0,
        lastReadId: body.messageId ?? '',
        unreadCount: 0,
        countedToNum: body.messageNum ?? 0,
      }))
      vi.spyOn(api, 'getRoomScene').mockResolvedValue({
        exists: true,
        roomId: 'r2',
        scene: defaultRoomScene(),
      } as never)

      // 1. Entering a gray room with 5 unread messages (only the 5th sits in the one-line strip)
      state.rooms[1].hasScene = true
      state.roomViewMode = { r2: 'scene' }
      state.currentRoomId = 'r1'
      state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 10, lastReadId: 'm-r2-10' }
      state.roomUnread.r2 = 5
      state.messages.r1 = [makeMsg(1, 'r1')]
      state.messages.r2 = [10, 11, 12, 13, 14, 15].map((n) => makeMsg(n, 'r2'))
      state.currentRoomId = 'r2'

      const w = mount(RoomView)
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(w.find('[data-testid="scene-chatbar"]').exists()).toBe(true)
      expect(state.roomUnread.r2).toBe(5)
      expect(markSpy).not.toHaveBeenCalled()

      // A 6th message arrives while still in the gray room: stays unread and keeps counting
      state.roomUnread.r2 = 6
      state.messages.r2 = [...state.messages.r2, makeMsg(16, 'r2', 'u-bob', 'Bob')]
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r2).toBe(6)
      expect(markSpy).not.toHaveBeenCalled()

      // Opening Chat shows the full feed and marks up to #16 read
      state.roomViewMode = { r2: 'chat' }
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r2).toBe(0)
      expect(markSpy).toHaveBeenCalledWith('r2', { messageId: 'm-r2-16', messageNum: 16 }, expect.any(Object))
      w.unmount()

      // 2. In a gray room with 0 unread, two messages arrive in one go: only #18 is shown, so stays unread
      markSpy.mockClear()
      state.roomViewMode = { r2: 'scene' }
      state.roomReadMarks.r2 = { hasMark: true, lastReadNum: 16, lastReadId: 'm-r2-16' }
      state.roomUnread.r2 = 0
      const w2 = mount(RoomView)
      await flushPromises()
      markSpy.mockClear()
      state.roomUnread.r2 = 2
      state.messages.r2 = [
        ...state.messages.r2,
        makeMsg(17, 'r2', 'u-bob', 'Bob'),
        makeMsg(18, 'r2', 'u-bob', 'Bob'),
      ]
      await flushPromises()
      vi.advanceTimersByTime(2500)
      await flushPromises()
      expect(state.roomUnread.r2).toBe(2)
      expect(markSpy).not.toHaveBeenCalled()

      w2.unmount()
    } finally {
      vi.useRealTimers()
    }
  })
})
