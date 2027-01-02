import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import { state, actions } from '../store'

class FakeWS {
  static OPEN = 1
  static CONNECTING = 0
  readyState = 1
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  onclose: (() => void) | null = null
  onerror: (() => void) | null = null
  send = vi.fn()
  close = vi.fn()
  constructor(_url: string) {
    liveWS = this
  }
}

let liveWS: FakeWS | null = null

describe('Server button shows a sign when something is new on another server', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    liveWS = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = FakeWS
    actions.resetRoomUnreadsForTest()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [
      { id: 's1', slug: 'alpha', name: 'Alpha Ship', ownerUserId: 'u-alice' },
      { id: 's2', slug: 'wp', name: 'Workshop Porch', ownerUserId: 'u-alice' },
    ]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 1, unreadCount: 0, countedToNum: 1 }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.notifications = []
    state.notificationsServerUnread = null
    state.openBoard = null
    state.openWaitingByServer = {}
    state.openAllWaitingCount = 0
    state.bridgeEnabled = false
  })

  it('shows a dot on another server for initial unreads, unread mentions, and live room.unread, and clears when read', async () => {
    let s2Unread = 3
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url === '/api/servers') return new Response(JSON.stringify(state.servers), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url === '/api/servers/s1/rooms') return new Response(JSON.stringify(state.rooms), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url === '/api/servers/s2/unread') {
        return new Response(JSON.stringify({
          rooms: [{ roomId: 'r-s2', hasReadMark: true, lastReadNum: 2, lastReadId: 'm-2', unreadCount: s2Unread, countedToNum: 5 }],
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url === '/api/servers/s1/unread') {
        return new Response(JSON.stringify({ rooms: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url === '/api/notifications') return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '0' } })
      if (url.startsWith('/api/me/open')) return new Response(JSON.stringify({ scope: 'server', waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/tasks')) return new Response(JSON.stringify({ tasks: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/cards')) return new Response(JSON.stringify({ cards: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url === '/api/config') return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: false }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    await actions.afterAuth()
    await flushPromises()
    const sb = mount(Sidebar)
    await flushPromises()

    const btns = () => sb.findAll('.cm-servers .cm-server:not(.add)')
    // 1. Initial load: s2 has 3 unread messages -> dot on s2, no dot on active s1
    expect(btns()[0].find('.cm-server-dot').exists()).toBe(false)
    expect(btns()[1].find('.cm-server-dot').exists()).toBe(true)

    // Another device reads r-s2 -> room.read clears s2's dot live
    s2Unread = 0
    liveWS!.onmessage?.({
      data: JSON.stringify({
        type: 'room.read',
        serverId: 's2',
        channel: 'r-s2',
        lastReadNum: 5,
        lastReadId: 'm-5',
        unreadCount: 0,
        countedToNum: 5,
      }),
    })
    await flushPromises()
    expect(btns()[1].find('.cm-server-dot').exists()).toBe(false)

    // 2. Unread mention notification on s2 lights up s2's dot even with 0 room unread
    state.notifications = [{
      id: 'n-m1',
      kind: 'mention',
      serverId: 's2',
      roomId: 'r-s2',
      roomName: 'porch',
      messageId: 'm-6',
      from: 'Bob',
      snippet: 'Hey @Alice',
      createdAt: '2027-01-02T09:30:00Z',
    }]
    await flushPromises()
    expect(btns()[1].find('.cm-server-dot').exists()).toBe(true)

    state.notifications[0].readAt = '2027-01-02T09:31:00Z'
    await flushPromises()
    expect(btns()[1].find('.cm-server-dot').exists()).toBe(false)

    // 3. Live room.unread op=add for s2 lights up s2's dot immediately
    liveWS!.onmessage?.({
      data: JSON.stringify({
        type: 'room.unread',
        serverId: 's2',
        channel: 'r-s2',
        op: 'add',
        messageNum: 6,
      }),
    })
    await flushPromises()
    expect(btns()[1].find('.cm-server-dot').exists()).toBe(true)

    sb.unmount()
  })
})
