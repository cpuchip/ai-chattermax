import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { Gateway } from '../gateway'
import { actions, state } from '../store'
import { shipSupport } from '../lib/ship'
import ShipView from './ShipView.vue'

describe('Shared ship step 1 mend round 1', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.useFakeTimers()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.connected = true
    state.currentServerId = 's1'
    state.shipEnabled = true
    state.shipAboard = 0
    state.shipHasSeat = true
    state.shipPlaces = ['seat', 'table', 'window', 'outside']
    state.shipOpen = true
    state.shipState = null
    state.shipKickedReason = ''
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(true)
  })

  afterEach(() => {
    state.shipOpen = false
    state.shipKickedReason = ''
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('keeps loadTimer armed and loading cover up on DOM load without ready (404/500 error page), then times out at 20s', async () => {
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    expect(iframe.exists()).toBe(true)

    // Simulate a 404/500 error document firing DOM load without ever sending { ship: 1, word: 'ready' }.
    await iframe.trigger('load')
    await flushPromises()
    expect(w.find('.cm-ship-loading').exists()).toBe(true)
    expect(iframe.classes()).not.toContain('ready')

    // Must still time out cleanly at 20s and unmount the iframe.
    await vi.advanceTimersByTimeAsync(20_050)
    await flushPromises()
    expect(w.find('iframe.cm-ship-frame').exists()).toBe(false)
    expect(w.find('.cm-ship-error').text()).toContain('too long')
    w.unmount()
  })

  it('sends { ship: 1, line: false } on initial ready when opened while offline', async () => {
    state.connected = false
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(framePostSpy).toHaveBeenCalledWith({ ship: 1, line: false }, '*')
    w.unmount()
  })

  it('routes ship.error away from chat onError, and handles ship.rejoin with 2s rate limit and never after cut or kick', async () => {
    // 1. Gateway routes ship.error without triggering chat onError, and routes ship.rejoin to onShipRejoin.
    const onError = vi.fn()
    const onShipRejoin = vi.fn()
    const gw = new Gateway({ onError, onShipRejoin } as unknown as ConstructorParameters<typeof Gateway>[0])
    const handle = (gw as unknown as { handle: (data: string) => void }).handle.bind(gw)

    handle(JSON.stringify({ type: 'ship.error', serverId: 's1', message: 'not aboard the ship' }))
    expect(onError).not.toHaveBeenCalled()

    handle(JSON.stringify({ type: 'ship.rejoin', serverId: 's1' }))
    expect(onShipRejoin).toHaveBeenCalledWith('s1')

    // 2. ShipView rejoins on shipRejoinSeq, throttled to at most once every 2s, and never after cut or kick.
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const fakeFrameWin = { postMessage: vi.fn() } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })
    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    const winId = joinSpy.mock.calls[0][0]

    // First ship.rejoin triggers immediate rejoin with the same winId.
    const stAny = state as unknown as { shipRejoinSeq?: number }
    stAny.shipRejoinSeq = (stAny.shipRejoinSeq ?? 0) + 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(2)
    expect(joinSpy.mock.calls[1][0]).toBe(winId)

    // Second ship.rejoin 500ms later is suppressed by the 2s rate limit.
    await vi.advanceTimersByTimeAsync(500)
    stAny.shipRejoinSeq = (stAny.shipRejoinSeq ?? 0) + 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(2)

    // Third ship.rejoin after >2s is allowed.
    await vi.advanceTimersByTimeAsync(2_000)
    stAny.shipRejoinSeq = (stAny.shipRejoinSeq ?? 0) + 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(3)

    // After kick, ship.rejoin NEVER triggers another join.
    state.shipKickedReason = 'You are no longer a member of this server.'
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5_000)
    stAny.shipRejoinSeq = (stAny.shipRejoinSeq ?? 0) + 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(3)
    w.unmount()

    // After bridge cut (2nd iframe load), ship.rejoin NEVER triggers another join.
    state.shipKickedReason = ''
    joinSpy.mockClear()
    const w2 = mount(ShipView)
    await flushPromises()
    const iframe2 = w2.find('iframe.cm-ship-frame')
    const fakeWin2 = { postMessage: vi.fn() } as unknown as Window
    Object.defineProperty(iframe2.element, 'contentWindow', { configurable: true, value: fakeWin2 })
    window.dispatchEvent(new MessageEvent('message', { source: fakeWin2, data: { ship: 1, word: 'ready' } }))
    await iframe2.trigger('load')
    await iframe2.trigger('load') // cuts bridge
    await flushPromises()
    const countAfterCut = joinSpy.mock.calls.length
    await vi.advanceTimersByTimeAsync(5_000)
    stAny.shipRejoinSeq = (stAny.shipRejoinSeq ?? 0) + 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(countAfterCut)
    w2.unmount()
  })
})
