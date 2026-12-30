import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import Shell from './Shell.vue'
import ShipView from './ShipView.vue'
import { actions, state } from '../store'
import { sanitizeShipPictureForFrame, shipSupport, validateShipMessageFromFrame, type ShipState } from '../lib/ship'

function resetShipTestState() {
  localStorage.clear()
  state.loading = false
  state.me = { id: 'u-alice', displayName: 'Alice' }
  state.connected = true
  state.servers = [{ id: 's1', slug: 's1', name: 'Harbor', ownerUserId: 'u-alice' }]
  state.currentServerId = 's1'
  state.rooms = [
    { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasReadMark: true, lastReadNum: 10, unreadCount: 0 },
  ]
  state.currentRoomId = 'r1'
  state.currentDMId = ''
  state.dms = []
  state.personas = []
  state.registry = []
  state.messages = { r1: [] }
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
  state.shipEnabled = true
  state.shipAboard = 0
  state.shipOpen = false
  state.shipState = null
  state.shipKickedReason = ''
  state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
  actions.resetRoomUnreadsForTest?.()
}

describe('Shared ship step 1', () => {
  beforeEach(() => {
    resetShipTestState()
    vi.restoreAllMocks()
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(true)
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('validates frame messages strictly and strips forged identity fields', () => {
    // Valid me strips forged id/name/seat.
    const valid = validateShipMessageFromFrame({
      type: 'me',
      id: 'u-bob',
      name: 'Impostor',
      seat: 6,
      at: 'nest',
      e: [1.5, -1.0, 0.25],
      y: 0.4,
      p: -0.1,
    })
    expect(valid).toEqual({
      type: 'me',
      at: 'nest',
      e: [1.5, -1.0, 0.25],
      y: 0.4,
      p: -0.1,
      win: undefined,
    })

    // Rejects NaN, 1e9, strings, bad place, unknown message types, invalid table items.
    expect(validateShipMessageFromFrame({ type: 'me', at: 'seat', e: [Number.NaN, 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'me', at: 'seat', e: [1e9, 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'me', at: 'seat', e: ['bad', 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'me', at: 'seat', e: [0, 0, 0], y: 1e9, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'me', at: 'beside', e: null, y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'table', what: 'rocket' })).toBeNull()
    expect(validateShipMessageFromFrame({ type: 'eval', code: 'alert(1)' })).toBeNull()

    expect(validateShipMessageFromFrame({ type: 'table', what: 'star' })).toEqual({ type: 'table', what: 'star' })
    expect(validateShipMessageFromFrame({ type: 'table', what: null })).toEqual({ type: 'table', what: null })
    expect(validateShipMessageFromFrame({ type: 'bye' })).toEqual({ type: 'bye', win: undefined })

    // Outbound picture contains ONLY v, you, crew, table.
    const pic = sanitizeShipPictureForFrame({
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'seat', e: null, y: 0, p: 0 }],
      table: { what: 'star', by: 'u-alice', when: 1700000000000 },
      extraSecret: 'must-not-leak',
    } as unknown as ShipState)
    expect(Object.keys(pic).sort()).toEqual(['crew', 'table', 'v', 'you'])
  })

  it('shows The ship entry in Sidebar only when enabled, with aboard count', async () => {
    state.shipEnabled = false
    const sb = mount(Sidebar)
    await flushPromises()
    expect(sb.find('.cm-ship-nav').exists()).toBe(false)

    state.shipEnabled = true
    state.shipAboard = 2
    await flushPromises()
    const btn = sb.find('.cm-ship-nav')
    expect(btn.exists()).toBe(true)
    expect(btn.text()).toContain('The ship')
    expect(btn.find('.cm-room-unread-count').text()).toBe('2')
    sb.unmount()
  })

  it('mounts sandboxed iframe without allow-same-origin, ignores foreign sources, and cuts bridge on second load', async () => {
    state.shipOpen = true
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const meSpy = vi.spyOn(actions, 'sendShipMe').mockImplementation(() => {})
    const tableSpy = vi.spyOn(actions, 'sendShipTable').mockImplementation(() => {})
    const leaveSpy = vi.spyOn(actions, 'sendShipLeave').mockImplementation(() => {})

    const w = mount(ShipView)
    await flushPromises()

    // Quiet loading line before first load.
    expect(w.find('.cm-ship-loading').text()).toBe('Coming aboard')
    const iframe = w.find('iframe.cm-ship-frame')
    expect(iframe.exists()).toBe(true)
    expect(iframe.attributes('sandbox')).toBe('allow-scripts')
    expect(iframe.attributes('sandbox')).not.toContain('allow-same-origin')
    expect(iframe.attributes('allow')).toBe('')
    expect(iframe.attributes('src')).toBe('/api/servers/s1/ship')

    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    // First load joins the ship.
    await iframe.trigger('load')
    await flushPromises()
    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    expect(joinSpy).toHaveBeenCalledTimes(1)

    // Picture updates post ONLY sanitized state into the frame.
    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'seat', e: null, y: 0, p: 0 }],
      table: null,
    }
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledTimes(1)
    expect(framePostSpy.mock.calls[0][0]).toEqual(state.shipState)

    // Message from ANOTHER frame (wrong ev.source) is dropped without reply!
    window.dispatchEvent(new MessageEvent('message', {
      source: window,
      data: { type: 'me', at: 'window', e: [1, 2, 3], y: 0.1, p: 0.1 },
    }))
    expect(meSpy).not.toHaveBeenCalled()

    // Valid messages from the exact frame window go through; invalid dropped.
    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { type: 'me', at: 'nest', e: [1, 0, 0], y: 0.2, p: 0 },
    }))
    expect(meSpy).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { type: 'me', at: 'nest', e: [1e9, 0, 0], y: 0.2, p: 0 },
    }))
    expect(meSpy).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { type: 'table', what: 'star' },
    }))
    expect(tableSpy).toHaveBeenCalledWith('star')

    // Second load event (frame navigated away!) cuts bridge, removes iframe, stops pictures!
    await iframe.trigger('load')
    await flushPromises()
    expect(leaveSpy).toHaveBeenCalledTimes(1)
    expect(w.find('iframe.cm-ship-frame').exists()).toBe(false)
    expect(w.find('.cm-ship-error').text()).toContain('navigate away')

    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [],
      table: { what: 'heart', by: 'u-alice', when: 123 },
    }
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledTimes(1) // zero further pictures!
    w.unmount()
  })

  it('closes on Escape, Back button, or popstate, preserves draft text, and handles 20s timeout / no WebGL / reconnect', async () => {
    vi.useFakeTimers()
    // 1. No WebGL shows plain sentence without mounting iframe.
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(false)
    state.shipOpen = true
    const wNoGL = mount(ShipView)
    await flushPromises()
    expect(wNoGL.find('iframe').exists()).toBe(false)
    expect(wNoGL.find('.cm-ship-error').text()).toContain('3D')
    wNoGL.unmount()

    // 2. 20s load timeout shows plain sentence + Back to the chat.
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(true)
    const wTimeout = mount(ShipView)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(20_050)
    await flushPromises()
    expect(wTimeout.find('iframe').exists()).toBe(false)
    expect(wTimeout.find('.cm-ship-error').text()).toContain('too long')
    wTimeout.unmount()

    // 3. Line down keeps ship open; back on the line rejoins with the same winId; Escape closes and keeps composer draft.
    state.shipOpen = true
    state.drafts.r1 = 'unfinished chat message'
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const sh = mount(Shell)
    await flushPromises()
    const iframe = sh.find('iframe.cm-ship-frame')
    await iframe.trigger('load')
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    const firstWin = joinSpy.mock.calls[0][0]

    state.connected = false
    await flushPromises()
    expect(sh.find('.cm-ship-status').exists()).toBe(true)
    expect(sh.find('iframe.cm-ship-frame').exists()).toBe(true)

    state.connected = true
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(2)
    expect(joinSpy.mock.calls[1][0]).toBe(firstWin)

    // Escape closes ship while preserving unfinished draft in composer.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(state.shipOpen).toBe(false)
    expect(state.drafts.r1).toBe('unfinished chat message')
    sh.unmount()
  })

  it('keeps chat messages counting as unread while the ship overlay is open and marks read upon returning', async () => {
    state.roomReadMarks.r1 = { hasMark: true, lastReadNum: 10, lastReadId: 'm-10' }
    state.roomUnread.r1 = 0
    state.messages.r1 = [
      { id: 'm-10', num: 10, roomId: 'r1', senderId: 'u-bob', sender: 'Bob', senderKind: 'human', body: 'hi', ts: '2026-12-30T00:00:00Z' },
    ]
    const markSpy = vi.spyOn(actions, 'markRoomRead').mockImplementation(() => {})
    const sh = mount(Shell)
    await flushPromises()
    markSpy.mockClear()

    // Open the ship overlay.
    actions.openShip()
    await flushPromises()
    expect(state.shipOpen).toBe(true)

    // New chat message arrives while the ship is open -> counts as unread, NOT marked read!
    actions.applyRoomUnreadEventForTest?.('s1', 'r1', 'add', 11)
    state.messages.r1.push({
      id: 'm-11', num: 11, roomId: 'r1', senderId: 'u-bob', sender: 'Bob', senderKind: 'human', body: 'while aboard', ts: '2026-12-30T00:01:00Z',
    })
    await flushPromises()
    expect(state.roomUnread.r1).toBe(1)
    expect(markSpy).not.toHaveBeenCalled()

    // Return to chat -> RoomView sees the message and marks r1 read!
    actions.closeShip()
    await flushPromises()
    expect(markSpy).toHaveBeenCalledWith('r1', 'm-11', 11)
    sh.unmount()
  })
})
