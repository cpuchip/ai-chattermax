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
  state.shipHasSeat = true
  state.shipPlaces = []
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

  it('validates ship:1 frame messages strictly and strips forged identity fields', () => {
    // Requires ship: 1 envelope.
    expect(validateShipMessageFromFrame({ word: 'ready' })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'ready' })).toEqual({ word: 'ready' })

    // Valid me strips forged id/name/seat and honors configured places.
    const valid = validateShipMessageFromFrame({
      ship: 1,
      word: 'me',
      id: 'u-bob',
      name: 'Impostor',
      seat: 2,
      at: 'nest',
      e: [1.5, -1.0, 0.25],
      y: 0.4,
      p: -0.1,
      front: true,
    })
    expect(valid).toEqual({
      word: 'me',
      at: 'nest',
      e: [1.5, -1.0, 0.25],
      y: 0.4,
      p: -0.1,
      front: true,
    })

    // Rejects NaN, 1e9, strings, bad place, unknown word, non-star table items in step 1.
    expect(validateShipMessageFromFrame({ ship: 1, word: 'me', at: 'seat', e: [Number.NaN, 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'me', at: 'seat', e: [1e9, 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'me', at: 'seat', e: ['bad', 0, 0], y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'me', at: 'seat', e: [0, 0, 0], y: 1e9, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'me', at: 'beside', e: null, y: 0, p: 0 })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'table', what: 'rocket' })).toBeNull()
    expect(validateShipMessageFromFrame({ ship: 1, word: 'eval', code: 'alert(1)' })).toBeNull()

    expect(validateShipMessageFromFrame({ ship: 1, word: 'table', what: 'star' })).toEqual({ word: 'table', what: 'star' })
    expect(validateShipMessageFromFrame({ ship: 1, word: 'table', what: 'heart' })).toEqual({ word: 'table', what: 'heart' })
    expect(validateShipMessageFromFrame({ ship: 1, word: 'table', what: 'lighthouse' })).toEqual({ word: 'table', what: 'lighthouse' })
    expect(validateShipMessageFromFrame({ ship: 1, word: 'table', what: null })).toEqual({ word: 'table', what: null })

    // Outbound picture contains ONLY v, you, crew, table (with byName), accepting star, heart, and lighthouse.
    for (const item of ['star', 'heart', 'lighthouse']) {
      const pic = sanitizeShipPictureForFrame({
        v: 1,
        you: 'u-alice',
        crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'seat', e: null, y: 0, p: 0 }],
        table: { what: item, by: 'u-alice', byName: 'Alice', when: 1700000000000 },
        extraSecret: 'must-not-leak',
      } as unknown as ShipState)
      expect(Object.keys(pic).sort()).toEqual(['crew', 'table', 'v', 'you'])
      expect(pic.table?.what).toBe(item)
      expect(pic.table?.byName).toBe('Alice')
    }
    const unknownPic = sanitizeShipPictureForFrame({
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'seat', e: null, y: 0, p: 0 }],
      table: { what: 'rocket', by: 'u-alice', byName: 'Alice', when: 1700000000000 },
    })
    expect(unknownPic.table).toBeNull()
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

  it('mounts sandboxed iframe without allow-same-origin or autoplay, waits for ready + own seat, ignores foreign sources, and cuts bridge on second load', async () => {
    state.shipOpen = true
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const meSpy = vi.spyOn(actions, 'sendShipMe').mockImplementation(() => {})
    const tableSpy = vi.spyOn(actions, 'sendShipTable').mockImplementation(() => {})
    const leaveSpy = vi.spyOn(actions, 'sendShipLeave').mockImplementation(() => {})

    const w = mount(ShipView)
    await flushPromises()

    expect(w.find('.cm-ship-loading').text()).toBe('Coming aboard')
    const iframe = w.find('iframe.cm-ship-frame')
    expect(iframe.exists()).toBe(true)
    expect(iframe.attributes('sandbox')).toBe('allow-scripts')
    expect(iframe.attributes('sandbox')).not.toContain('allow-same-origin')
    expect(iframe.attributes('allow')).toBeUndefined()
    expect(iframe.attributes('src')).toBe('/api/servers/s1/ship')

    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    // Frame sends ready BEFORE the iframe load event fires (inline script order):
    // must join, post picture once own seat arrives, stay mounted through 1st load,
    // and still cut the bridge on a 2nd load (navigation).
    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)

    // Picture WITHOUT own seat must NOT be posted into the frame!
    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-bob', name: 'Bob', kind: 'person', of: null, seat: 1, at: 'outside', e: null, y: 0, p: 0 }],
      table: null,
    }
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledTimes(0)

    // Picture WITH own seat posts { ship: 1, state } into the frame!
    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'outside', e: null, y: 0, p: 0 }],
      table: null,
    }
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledTimes(1)
    expect(framePostSpy.mock.calls[0][0]).toEqual({ ship: 1, state: state.shipState })

    // First DOM load event after inline ready MUST NOT cut the bridge!
    await iframe.trigger('load')
    await flushPromises()
    expect(w.find('iframe.cm-ship-frame').exists()).toBe(true)
    expect(w.find('.cm-ship-error').exists()).toBe(false)

    // Message from ANOTHER frame (wrong ev.source) is dropped without reply!
    window.dispatchEvent(new MessageEvent('message', {
      source: window,
      data: { ship: 1, word: 'me', at: 'window', e: [1, 2, 3], y: 0.1, p: 0.1, front: true },
    }))
    expect(meSpy).not.toHaveBeenCalled()

    // Valid ship:1 messages from exact frame window go through; invalid dropped.
    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { ship: 1, word: 'me', at: 'nest', e: [1, 0, 0], y: 0.2, p: 0, front: true },
    }))
    expect(meSpy).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { ship: 1, word: 'me', at: 'nest', e: [1e9, 0, 0], y: 0.2, p: 0 },
    }))
    expect(meSpy).toHaveBeenCalledTimes(1)

    window.dispatchEvent(new MessageEvent('message', {
      source: fakeFrameWin,
      data: { ship: 1, word: 'table', what: 'star' },
    }))
    expect(tableSpy).toHaveBeenCalledWith('star')

    // Second load event never talks to the reloaded frame; it replaces the iframe with a fresh one.
    const countBeforeReplace = framePostSpy.mock.calls.length
    const prevIframeEl = iframe.element
    await iframe.trigger('load')
    await flushPromises()
    expect(leaveSpy).toHaveBeenCalledTimes(0)
    const freshIframe = w.find('iframe.cm-ship-frame')
    expect(freshIframe.exists()).toBe(true)
    expect(freshIframe.element).not.toBe(prevIframeEl)

    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'seat', e: null, y: 0, p: 0 }],
      table: { what: 'star', by: 'u-alice', byName: 'Alice', when: 123 },
    }
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledTimes(countBeforeReplace)
    w.unmount()
  })

  it('shows plain sentence for unseated member, no WebGL, or 20s timeout, and sends ship:1 line on disconnect/reconnect', async () => {
    vi.useFakeTimers()
    // 1. Unseated member gets plain sentence instead of mounting iframe.
    state.shipHasSeat = false
    state.shipOpen = true
    const wUnseated = mount(ShipView)
    await flushPromises()
    expect(wUnseated.find('iframe').exists()).toBe(false)
    expect(wUnseated.find('.cm-ship-error').text()).toContain('chair')
    wUnseated.unmount()
    state.shipHasSeat = true

    // 2. No WebGL shows plain sentence without mounting iframe.
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(false)
    const wNoGL = mount(ShipView)
    await flushPromises()
    expect(wNoGL.find('iframe').exists()).toBe(false)
    expect(wNoGL.find('.cm-ship-error').text()).toContain('3D')
    wNoGL.unmount()

    // 3. 20s load timeout shows plain sentence + Back to the chat.
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(true)
    const wTimeout = mount(ShipView)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(20_050)
    await flushPromises()
    expect(wTimeout.find('iframe').exists()).toBe(false)
    expect(wTimeout.find('.cm-ship-error').text()).toContain('too long')
    wTimeout.unmount()

    // 4. Line down sends { ship: 1, line: false }; back on line sends { ship: 1, line: true } and rejoins same winId.
    state.shipOpen = true
    state.drafts.r1 = 'unfinished chat message'
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const sh = mount(Shell)
    await flushPromises()
    const iframe = sh.find('iframe.cm-ship-frame')
    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })
    await iframe.trigger('load')
    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    const firstWin = joinSpy.mock.calls[0][0]

    state.connected = false
    await flushPromises()
    expect(sh.find('.cm-ship-status').exists()).toBe(true)
    expect(framePostSpy).toHaveBeenCalledWith({ ship: 1, line: false }, '*')

    state.connected = true
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledWith({ ship: 1, line: true }, '*')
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

    actions.openShip()
    await flushPromises()
    expect(state.shipOpen).toBe(true)

    actions.applyRoomUnreadEventForTest?.('s1', 'r1', 'add', 11)
    state.messages.r1.push({
      id: 'm-11', num: 11, roomId: 'r1', senderId: 'u-bob', sender: 'Bob', senderKind: 'human', body: 'while aboard', ts: '2026-12-30T00:01:00Z',
    })
    await flushPromises()
    expect(state.roomUnread.r1).toBe(1)
    expect(markSpy).not.toHaveBeenCalled()

    actions.closeShip()
    await flushPromises()
    expect(markSpy).toHaveBeenCalledWith('r1', 'm-11', 11)
    sh.unmount()
  })

  it('defers prologue Escape so a ship that calls preventDefault stays open, while Back to the chat always closes', async () => {
    const fsSpec: string = 'node:fs'
    const fsMod = (await import(/* @vite-ignore */ fsSpec)) as { readFileSync(p: string, enc: string): string }
    const goSrc = fsMod.readFileSync('../internal/ship/ship.go', 'utf8')
    const m = goSrc.match(/const PrologueScript = `([^`]+)`/)
    expect(m).toBeTruthy()
    const prologue = m![1]

    const runCase = async (mode: 'nothing' | 'window' | 'document+stop') => {
      const iframe = document.createElement('iframe')
      document.body.appendChild(iframe)
      try {
        const win = iframe.contentWindow!
        const doc = iframe.contentDocument!
        const posted: unknown[] = []
        Object.defineProperty(win, 'parent', {
          configurable: true,
          value: { postMessage: (msg: unknown) => posted.push(msg) },
        })
        const input = doc.createElement('input')
        input.value = 'draft aboard'
        doc.body.appendChild(input)

        // Install the exact server-injected prologue first (capture phase on window).
        ;(win as unknown as { eval: (s: string) => void }).eval(prologue)

        // Then install the ship's own Escape listener (just like a real ship file).
        if (mode === 'window') {
          win.addEventListener('keydown', (e: KeyboardEvent) => {
            if (e.key === 'Escape') e.preventDefault()
          })
        } else if (mode === 'document+stop') {
          doc.addEventListener('keydown', (e: KeyboardEvent) => {
            if (e.key === 'Escape') {
              e.preventDefault()
              e.stopPropagation()
            }
          })
        }

        input.focus()
        const ev = new (win as unknown as { KeyboardEvent: typeof KeyboardEvent }).KeyboardEvent('keydown', {
          key: 'Escape',
          bubbles: true,
          cancelable: true,
        })
        input.dispatchEvent(ev)
        await new Promise((r) => setTimeout(r, 25))
        return { posted, text: input.value }
      } finally {
        iframe.remove()
      }
    }

    const nothingRes = await runCase('nothing')
    expect(nothingRes.posted).toEqual([{ ship: 1, word: 'escape' }])

    const winRes = await runCase('window')
    expect(winRes.posted).toEqual([])
    expect(winRes.text).toBe('draft aboard')

    const docRes = await runCase('document+stop')
    expect(docRes.posted).toEqual([])
    expect(docRes.text).toBe('draft aboard')

    // Even when a ship swallows every Escape, "Back to the chat" still closes ShipView.
    state.shipOpen = true
    const w = mount(ShipView)
    await flushPromises()
    await w.find('.cm-ship-back').trigger('click')
    await flushPromises()
    expect(state.shipOpen).toBe(false)
    w.unmount()
  })
})
