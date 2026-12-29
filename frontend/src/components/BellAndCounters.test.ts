import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Shell from './Shell.vue'
import Sidebar from './Sidebar.vue'
import RoomView from './RoomView.vue'
import QuestionCard from './QuestionCard.vue'
import { actions, state } from '../store'
import { api, type CardView, type Message, type Notification, type OpenBoard } from '../api'
import { resetAttentionForTest } from '../lib/attention'
import { useScripturePanel } from '../composables/useScripturePanel'

function resetBaseState() {
  state.loading = false
  state.me = { id: 'u-alice', displayName: 'Alice' }
  state.connected = true
  state.servers = [{ id: 's1', slug: 'srv-1', name: 'Alpha Server', ownerUserId: 'u-alice' }]
  state.currentServerId = 's1'
  state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
  state.currentRoomId = 'r1'
  state.dms = []
  state.currentDMId = ''
  state.personas = []
  state.registry = []
  state.messages = { r1: [] }
  state.notifications = []
  state.notificationsCapped = false
  state.notificationsCappedRooms = {}
  state.openBoard = null
  state.openAllWaitingCount = 0
  state.openScope = 'server'
  state.bridgeEnabled = false
  state.sharedPageEnabled = false
  state.ui = { drawer: false, rosterOpen: false, workPanelOpen: false, membersPanelOpen: false, searchOpen: false, switcherOpen: false, view: 'chat' }
}

describe('Bell count after reload', () => {
  const origWS = globalThis.WebSocket
  beforeEach(() => {
    resetBaseState()
    vi.restoreAllMocks()
    // Minimal inert WebSocket stub so actions.afterAuth() runs cleanly in happy-dom.
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class FakeWS {
      readyState = 1
      send() {}
      close() {}
    }
  })

  afterEach(() => {
    vi.restoreAllMocks()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = origWS
  })

  it('never shows 50+ after reload when 50 notification rows include only 2 ringing unread alerts', async () => {
    // Mirrors the exact 50-row response from GET /api/notifications when 48 quiet/read rows
    // and 2 unread mentions are returned (with an unread row sitting at index 49).
    const rows: Notification[] = [
      {
        id: 'n-newest', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
        messageId: 'm-newest', from: 'Bob', snippet: '@Alice newest ping', createdAt: '2026-12-29T05:00:00Z',
      },
      ...Array.from({ length: 48 }, (_, i) => ({
        id: `n-quiet-${i}`, kind: 'room_resting', serverId: 's1', roomId: 'r1', roomName: 'general',
        messageId: '', from: 'Chattermax', snippet: `quiet rest ${i}`, quiet: true, createdAt: '2026-12-29T04:00:00Z',
      })),
      {
        id: 'n-oldest', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
        messageId: 'm-oldest', from: 'Bob', snippet: '@Alice oldest ping', createdAt: '2026-12-29T03:00:00Z',
      },
    ]

    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/notifications') {
        return new Response(JSON.stringify(rows), {
          status: 200,
          headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '2' },
        })
      }
      if (url === '/api/servers') {
        return new Response(JSON.stringify(state.servers), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url === '/api/commands') {
        return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.startsWith('/api/me/open')) {
        return new Response(JSON.stringify({ waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T05:00:00Z' }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url === '/api/config') {
        return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: false }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      if (url.includes('/rooms')) {
        return new Response(JSON.stringify(state.rooms), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    // Simulate reload hydration path
    await actions.afterAuth()
    await flushPromises()

    expect(actions.unreadCount()).toBe(2)
    expect(actions.unreadCountLabel()).toBe('2')

    const w = mount(Shell)
    await flushPromises()
    expect(w.find('.cm-bell .cm-bell-badge').text()).toBe('2')
    w.unmount()

    // When the server genuinely reports 52 unread ringing notifications, the bell shows 50+.
    fetchSpy.mockImplementation(async (input) => {
      const url = String(input)
      if (url === '/api/notifications') {
        const fifty: Notification[] = Array.from({ length: 50 }, (_, i) => ({
          id: `n-ring-${i}`, kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
          messageId: `m-ring-${i}`, from: 'Bob', snippet: `@Alice ping ${i}`, createdAt: '2026-12-29T05:00:00Z',
        }))
        return new Response(JSON.stringify(fifty), {
          status: 200,
          headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '52' },
        })
      }
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })
    await api.notifications()
    await actions.afterAuth()
    await flushPromises()
    expect(actions.unreadCountLabel()).toBe('50+')
  })

  it('shows a dot on another server icon when something waits there and refreshes Waits for me live on cross-server notification', async () => {
    vi.useFakeTimers()
    try {
      // Reset any prior gateway instance from earlier tests so CapturingWS is constructed fresh.
      await actions.logout().catch(() => {})
      state.me = { id: 'u-alice', displayName: 'Alice' }
      state.connected = true
      state.servers = [
        { id: 's1', slug: 'srv-1', name: 'Alpha Server', ownerUserId: 'u-alice' },
        { id: 's2', slug: 'srv-2', name: 'Beta Server', ownerUserId: 'u-alice' },
      ]
      state.currentServerId = 's1'
      state.openScope = 'server'

      // Capture the live WebSocket instance created by Gateway so we can deliver a real server notification frame.
      let liveWS: { onopen?: () => void; onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
      ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class CapturingWS {
        readyState = 1
        onopen?: () => void
        onmessage?: (ev: { data: string }) => void
        constructor() {
          liveWS = this
        }
        send() {}
        close() {}
      }

      let server2Waiting = false
      const makeBoard = (serverParam: string | null): OpenBoard => {
        if (server2Waiting && (!serverParam || serverParam === 's2')) {
          return {
            serverId: serverParam ?? undefined,
            waitingCount: 1,
            waitsForYou: [{
              id: 'c-other',
              kind: 'card',
              group: 'waits_for_you',
              serverId: 's2',
              serverName: 'Beta Server',
              roomId: 'r2',
              roomName: 'ops',
              roomVisibility: 'public',
              roomKind: 'working',
              roomStopped: false,
              title: 'Ship release?',
              needed: 'needs answer',
              state: 'open',
              waiterCount: 1,
              countsOnBadge: true,
              createdAt: '2026-12-29T06:00:00Z',
              updatedAt: '2026-12-29T06:00:00Z',
            }],
            stuck: [],
            working: [],
            finishedWeek: [],
            generatedAt: '2026-12-29T06:00:00Z',
          }
        }
        return {
          serverId: serverParam ?? undefined,
          waitingCount: 0,
          waitsForYou: [],
          stuck: [],
          working: [],
          finishedWeek: [],
          generatedAt: '2026-12-29T06:00:00Z',
        }
      }

      vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = String(input)
        if (url === '/api/servers') {
          return new Response(JSON.stringify(state.servers), { status: 200, headers: { 'Content-Type': 'application/json' } })
        }
        if (url === '/api/notifications') {
          return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '0' } })
        }
        if (url === '/api/commands') {
          return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
        }
        if (url.startsWith('/api/me/open')) {
          const parsed = new URL(url, 'http://localhost')
          const srv = parsed.searchParams.get('server')
          return new Response(JSON.stringify(makeBoard(srv)), { status: 200, headers: { 'Content-Type': 'application/json' } })
        }
        if (url === '/api/config') {
          return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: false }), { status: 200, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
      })

      await actions.afterAuth()
      await flushPromises()
      const sb = mount(Sidebar)
      await flushPromises()

      // Initially nothing waits on either server
      expect(sb.find('.cm-waits-nav .cm-room-calls-badge').exists()).toBe(false)
      expect(sb.findAll('.cm-server-dot').length).toBe(0)

      // A question card arrives on Beta Server (s2) while Alice stays on Alpha Server (s1)
      server2Waiting = true
      expect(liveWS).not.toBeNull()
      liveWS!.onmessage?.({
        data: JSON.stringify({
          type: 'notification',
          notification: {
            id: 'n-card-s2',
            kind: 'decision_card',
            serverId: 's2',
            roomId: 'r2',
            roomName: 'ops',
            cardId: 'c-other',
            cardTitle: 'Ship release?',
            messageId: '',
            from: 'Helper',
            snippet: 'A decision is waiting for you',
            createdAt: '2026-12-29T06:01:00Z',
          },
        }),
      })

      await vi.advanceTimersByTimeAsync(400)
      await flushPromises()

      // Waits for me badge must update live to 1 without reload
      expect(sb.find('.cm-waits-nav .cm-room-calls-badge').exists()).toBe(true)
      expect(sb.find('.cm-waits-nav .cm-room-calls-badge').text()).toBe('1')

      // Beta Server icon (not active) must display a waiting dot; active Alpha Server must not
      const serverBtns = sb.findAll('.cm-servers .cm-server:not(.add)')
      expect(serverBtns.length).toBe(2)
      expect(serverBtns[0].find('.cm-server-dot').exists()).toBe(false)
      expect(serverBtns[1].find('.cm-server-dot').exists()).toBe(true)

      sb.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('does not mark an unread call read while covering windows (Search, Switcher, Room alerts, Work/Members panels, Scripture panel) are open, and marks read once closed', async () => {
    vi.useFakeTimers()
    const origEfp = document.elementFromPoint
    const hasFocusSpy = vi.spyOn(document, 'hasFocus').mockReturnValue(true)
    const scripture = useScripturePanel()
    try {
      const readSpy = vi.spyOn(api, 'readNotifications').mockResolvedValue(undefined)
      const msg: Message = {
        id: 'm-call-1',
        senderId: 'u-bob',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Hey @Alice look here',
        ts: '2026-12-29T06:00:00Z',
        num: 1,
        callsMe: true,
      }
      state.messages.r1 = [msg]
      state.notifications = [{
        id: 'n-call-1',
        kind: 'mention',
        serverId: 's1',
        roomId: 'r1',
        roomName: 'general',
        messageId: 'm-call-1',
        from: 'Bob',
        snippet: 'Hey @Alice look here',
        createdAt: '2026-12-29T06:00:00Z',
      }]

      const rw = mount(RoomView)
      await flushPromises()
      resetAttentionForTest(Date.now())

      const scroller = rw.find('.cm-msgs').element as HTMLElement
      const msgEl = rw.find('[data-msg-id="m-call-1"]').element as HTMLElement
      scroller.getBoundingClientRect = () => ({ top: 0, bottom: 600, left: 0, right: 800, width: 800, height: 600, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect
      msgEl.getBoundingClientRect = () => ({ top: 100, bottom: 160, left: 20, right: 760, width: 740, height: 60, x: 20, y: 100, toJSON: () => ({}) }) as DOMRect

      // Even if a message peeks through elementFromPoint, modal/covering windows must prevent auto-read.
      document.elementFromPoint = () => msgEl

      // Test each covering window missing from the watch list
      const windows: Array<{ name: string; open: () => void; close: () => void }> = [
        { name: 'SearchModal', open: () => { state.ui.searchOpen = true }, close: () => { state.ui.searchOpen = false } },
        { name: 'QuickSwitcher', open: () => { state.ui.switcherOpen = true }, close: () => { state.ui.switcherOpen = false } },
        { name: 'RoomNotifSheet', open: () => { state.roomNotifOpen = true }, close: () => { state.roomNotifOpen = false } },
        { name: 'WorkPanel', open: () => { state.ui.workPanelOpen = true }, close: () => { state.ui.workPanelOpen = false } },
        { name: 'MembersPanel', open: () => { state.ui.membersPanelOpen = true }, close: () => { state.ui.membersPanelOpen = false } },
      ]

      for (const win of windows) {
        readSpy.mockClear()
        state.notifications[0].readAt = undefined
        win.open()
        await flushPromises()
        await vi.advanceTimersByTimeAsync(500)
        await flushPromises()
        expect(readSpy, `${win.name} open must not mark message read`).not.toHaveBeenCalled()
        win.close()
        await flushPromises()
        await vi.advanceTimersByTimeAsync(500)
        await flushPromises()
        expect(readSpy, `closing ${win.name} must mark uncovered message read`).toHaveBeenCalledWith(['n-call-1'])
      }

      // Floating ScripturePanel: when covering elementFromPoint, stays unread; closing it triggers watch & marks read.
      readSpy.mockClear()
      state.notifications[0].readAt = undefined
      const coverEl = document.createElement('div')
      document.elementFromPoint = () => coverEl
      scripture.openDirect({ url: 'https://www.churchofjesuschrist.org/study/scriptures/bofm/1-ne/1?lang=eng', reference: '1 Nephi 1' })
      await flushPromises()
      await vi.advanceTimersByTimeAsync(500)
      await flushPromises()
      expect(readSpy, 'covered by ScripturePanel must stay unread').not.toHaveBeenCalled()

      document.elementFromPoint = () => msgEl
      scripture.close()
      await flushPromises()
      await vi.advanceTimersByTimeAsync(500)
      await flushPromises()
      expect(readSpy, 'closing ScripturePanel must re-check and mark message read').toHaveBeenCalledWith(['n-call-1'])

      rw.unmount()
    } finally {
      scripture.close()
      document.elementFromPoint = origEfp
      hasFocusSpy.mockRestore()
      vi.useRealTimers()
    }
  })

  it('updates bell count and Waits for me live when another device answers or undoes a card', async () => {
    vi.useFakeTimers()
    try {
      await actions.logout().catch(() => {})
      state.me = { id: 'u-alice', displayName: 'Alice' }
      state.connected = true
      state.servers = [{ id: 's1', slug: 'srv-1', name: 'Alpha Server', ownerUserId: 'u-alice' }]
      state.currentServerId = 's1'
      state.openScope = 'server'

      let liveWS: { onmessage?: (ev: { data: string }) => void; send: () => void; close: () => void; readyState: number } | null = null
      ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class CapturingWS {
        readyState = 1
        onmessage?: (ev: { data: string }) => void
        constructor() { liveWS = this }
        send() {}
        close() {}
      }

      let answeredOnPhone = false
      const makeOpen = (): OpenBoard => ({
        serverId: 's1',
        waitingCount: answeredOnPhone ? 0 : 1,
        waitsForYou: answeredOnPhone ? [] : [{
          id: 'c-sync',
          kind: 'card',
          group: 'waits_for_you',
          serverId: 's1',
          serverName: 'Alpha Server',
          roomId: 'r1',
          roomName: 'general',
          roomVisibility: 'public',
          roomKind: 'working',
          roomStopped: false,
          title: 'Pick color',
          needed: 'needs answer',
          state: 'open',
          waiterCount: 1,
          countsOnBadge: true,
          createdAt: '2026-12-29T06:00:00Z',
          updatedAt: '2026-12-29T06:00:00Z',
        }],
        stuck: [],
        working: [],
        finishedWeek: [],
        generatedAt: '2026-12-29T06:00:00Z',
      })

      vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const url = String(input)
        if (url === '/api/servers') return new Response(JSON.stringify(state.servers), { status: 200, headers: { 'Content-Type': 'application/json' } })
        if (url === '/api/notifications') {
          const list: Notification[] = [{
            id: 'n-card-sync',
            kind: 'decision_card',
            serverId: 's1',
            roomId: 'r1',
            roomName: 'general',
            cardId: 'c-sync',
            cardTitle: 'Pick color',
            messageId: '',
            from: 'Helper',
            snippet: 'A decision is waiting for you',
            createdAt: '2026-12-29T06:00:00Z',
            ...(answeredOnPhone ? { readAt: '2026-12-29T06:01:00Z' } : {}),
          }]
          return new Response(JSON.stringify(list), {
            status: 200,
            headers: { 'Content-Type': 'application/json', 'X-Unread-Count': answeredOnPhone ? '0' : '1' },
          })
        }
        if (url.startsWith('/api/me/open')) return new Response(JSON.stringify(makeOpen()), { status: 200, headers: { 'Content-Type': 'application/json' } })
        if (url === '/api/commands') return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
        if (url === '/api/config') return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: false }), { status: 200, headers: { 'Content-Type': 'application/json' } })
        return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
      })

      await actions.afterAuth()
      await flushPromises()
      expect(actions.unreadCount()).toBe(1)
      expect(state.openAllWaitingCount).toBe(1)

      // Phone answers the card -> server pushes card.changed to this computer
      answeredOnPhone = true
      liveWS!.onmessage?.({
        data: JSON.stringify({
          type: 'card.changed',
          channel: 'r1',
          card: {
            id: 'c-sync',
            serverId: 's1',
            roomId: 'r1',
            rev: 1,
            kind: 'question',
            title: 'Pick color',
            text: 'Which color?',
            choices: ['Blue', 'Green'],
            owner: 'Helper',
            waitingOnIds: ['u-alice'],
            waitingOn: [{ id: 'u-alice', name: 'Alice' }],
            level: 'needs_answer',
            state: 'answered',
            answers: [{ byId: 'u-alice', by: 'Alice', choice: 'Blue', note: 'from phone', at: '2026-12-29T06:01:00Z' }],
            createdAt: '2026-12-29T06:00:00Z',
            updatedAt: '2026-12-29T06:01:00Z',
          },
        }),
      })
      await vi.advanceTimersByTimeAsync(100)
      await flushPromises()

      // Immediately: bell drops to 0 and Waits for me count drops to 0 without reload
      expect(actions.unreadCount()).toBe(0)
      expect(state.openAllWaitingCount).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  })

  it('shows "You already answered this on another device: <choice>" on 409 conflict and requires a deliberate Change tap', async () => {
    const baseCard: CardView = {
      id: 'c-conflict',
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'question',
      title: 'Deploy window?',
      text: 'Pick a time',
      choices: ['Morning', 'Evening'],
      owner: 'Helper',
      waitingOnIds: ['u-alice'],
      waitingOn: [{ id: 'u-alice', name: 'Alice' }],
      level: 'needs_answer',
      state: 'open',
      answers: [],
      disclaimer: '',
      createdAt: '2026-12-29T06:00:00Z',
      updatedAt: '2026-12-29T06:00:00Z',
    }
    const phoneCard: CardView = {
      ...baseCard,
      state: 'answered',
      pendingUntil: new Date(Date.now() + 55_000).toISOString(),
      answers: [{ byId: 'u-alice', by: 'Alice', choice: 'Morning', note: 'phone note', at: '2026-12-29T06:01:00.123456Z' }],
    }
    const changedCard: CardView = {
      ...baseCard,
      state: 'answered',
      pendingUntil: new Date(Date.now() + 58_000).toISOString(),
      answers: [{ byId: 'u-alice', by: 'Alice', choice: 'Evening', note: '', at: '2026-12-29T06:01:05.000000Z' }],
    }

    const calls: Array<{ body: Record<string, unknown> }> = []
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if (url === '/api/cards/c-conflict/answer' && init?.method === 'POST') {
        const body = JSON.parse(String(init.body || '{}')) as Record<string, unknown>
        calls.push({ body })
        if (calls.length === 1) {
          return new Response(JSON.stringify({
            error: 'You already answered this on another device',
            code: 'answer_changed',
            card: phoneCard,
          }), { status: 409, headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify(changedCard), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    const w = mount(QuestionCard, {
      props: { card: baseCard, me: state.me },
    })
    await flushPromises()

    // Tap "Evening" on stale page -> 409 conflict
    const eveningBtn = w.findAll('.cm-qcard-choice').find((b) => b.text().includes('Evening'))!
    await eveningBtn.trigger('click')
    await flushPromises()

    expect(calls.length).toBe(1)
    expect(calls[0].body.seenAnswerAt).toBe('')
    const banner = w.find('.cm-qcard-conflict')
    expect(banner.exists()).toBe(true)
    expect(banner.text()).toContain('You already answered this on another device: Morning')
    const changeBtn = banner.find('button.cm-qcard-conflict-change')
    expect(changeBtn.exists()).toBe(true)
    expect(changeBtn.text()).toBe('Change')

    // Second, deliberate tap on Change sends seenAnswerAt matching phoneCard's answer timestamp
    await changeBtn.trigger('click')
    await flushPromises()

    expect(calls.length).toBe(2)
    expect(calls[1].body.seenAnswerAt).toBe('2026-12-29T06:01:00.123456Z')
    expect(calls[1].body.choice).toBe('Evening')
    expect(w.find('.cm-qcard-conflict').exists()).toBe(false)
    w.unmount()
  })

  it('decrements the server-backed bell unread count when opening an unread alert directly', async () => {
    const n1 = {
      id: 'n-open-1',
      kind: 'decision_card',
      serverId: 's1',
      roomId: 'r1',
      roomName: 'general',
      cardId: 'c1',
      cardTitle: 'Pick a time?',
      messageId: '',
      from: 'Helper',
      snippet: 'A decision is waiting for you',
      createdAt: '2026-12-29T10:00:00Z',
    }
    const n2 = {
      id: 'n-open-2',
      kind: 'mention',
      serverId: 's1',
      roomId: 'r2',
      roomName: 'workshop',
      messageId: 'm2',
      from: 'Bob',
      snippet: 'hi @Alice',
      createdAt: '2026-12-29T10:01:00Z',
    }
    state.notifications = [n1, n2]
    state.notificationsServerUnread = 2
    state.notificationsCapped = false
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
      { id: 'r2', serverId: 's1', slug: 'workshop', name: 'workshop', visibility: 'public', topic: '' },
    ]
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input)
      if (url.startsWith('/api/me/open')) {
        return new Response(JSON.stringify({
          waitingCount: 0,
          waitsForYou: [],
          stuck: [],
          working: [],
          finishedWeek: [],
          generatedAt: '2026-12-29T10:02:00Z',
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    expect(actions.unreadCount()).toBe(2)
    await actions.openNotification(n1)
    expect(actions.unreadCount()).toBe(1)
    expect(state.notificationsServerUnread).toBe(1)

    await actions.openNotification(n2)
    expect(actions.unreadCount()).toBe(0)
    expect(state.notificationsServerUnread).toBe(0)
  })

  it('decrements the server-backed bell unread count when unsubscribed from a private room', async () => {
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
      { id: 'r-priv', serverId: 's1', slug: 'backroom', name: 'backroom', visibility: 'private', topic: '' },
    ]
    state.currentRoomId = 'r1'
    state.notifications = [
      {
        id: 'n-priv-1',
        kind: 'mention',
        serverId: 's1',
        roomId: 'r-priv',
        roomName: 'backroom',
        messageId: 'm1',
        from: 'Bob',
        snippet: 'private ping 1 @Alice',
        createdAt: '2026-12-29T10:00:00Z',
      },
      {
        id: 'n-priv-2',
        kind: 'mention',
        serverId: 's1',
        roomId: 'r-priv',
        roomName: 'backroom',
        messageId: 'm2',
        from: 'Bob',
        snippet: 'private ping 2 @Alice',
        createdAt: '2026-12-29T10:01:00Z',
      },
    ]
    state.notificationsServerUnread = 2
    state.notificationsCapped = false
    state.notificationsCappedRooms = { 'r-priv': true }

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input)
      if (url === '/api/rooms/r-priv/members/u-alice' && init?.method === 'DELETE') {
        return new Response(null, { status: 204 })
      }
      if (url === '/api/notifications') {
        return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '0' } })
      }
      if (url.startsWith('/api/me/open')) {
        return new Response(JSON.stringify({
          waitingCount: 0,
          waitsForYou: [],
          stuck: [],
          working: [],
          finishedWeek: [],
          generatedAt: '2026-12-29T10:02:00Z',
        }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    expect(actions.unreadCount()).toBe(2)
    await actions.removeRoomMember('r-priv', 'u-alice')
    expect(actions.unreadCount()).toBe(0)
    expect(state.notificationsServerUnread).toBe(0)
    expect(state.notificationsCappedRooms['r-priv']).toBeUndefined()
  })
})
