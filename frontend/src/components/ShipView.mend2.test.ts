import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { Gateway } from '../gateway'
import { actions, state } from '../store'
import { shipSupport } from '../lib/ship'
import ShipView from './ShipView.vue'

describe('Shared ship step 1 mend round 2', () => {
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
    state.shipState = null
    state.shipKickedReason = ''
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('gives .cm-ship-overlay left/right/bottom safe-area padding and keeps .cm-ship-bar plain 10px left/right', async () => {
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const css = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    const overlayMatch = css.match(/\.cm-ship-overlay\s*\{([^}]*)\}/)
    const barMatch = css.match(/\.cm-ship-bar\s*\{([^}]*)\}/)
    expect(overlayMatch).not.toBeNull()
    expect(barMatch).not.toBeNull()

    const overlayBody = overlayMatch![1]
    const barBody = barMatch![1]
    expect(overlayBody).toContain('env(safe-area-inset-left')
    expect(overlayBody).toContain('env(safe-area-inset-right')
    expect(overlayBody).toContain('env(safe-area-inset-bottom')
    expect(barBody).not.toContain('safe-area-inset-left')
    expect(barBody).not.toContain('safe-area-inset-right')
    expect(barBody).toMatch(/padding\s*:[^;]*\b10px\b/)
  })

  it('shows plain sentence with Try again beside Back to the chat on refused join (ship.error), retries join, and supports Back', async () => {
    // Verify Gateway routes ship.error to onShipError without firing chat onError.
    const onError = vi.fn()
    const onShipError = vi.fn()
    const gw = new Gateway({ onError, onShipError } as unknown as ConstructorParameters<typeof Gateway>[0])
    const handle = (gw as unknown as { handle: (data: string) => void }).handle.bind(gw)
    handle(JSON.stringify({ type: 'ship.error', serverId: 's1', message: 'database unavailable' }))
    expect(onError).not.toHaveBeenCalled()
    expect(onShipError).toHaveBeenCalledWith('s1', 'database unavailable')

    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    // Frame sends ready -> joins, stays on "Coming aboard" until server replies.
    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    expect(w.find('.cm-ship-loading').exists()).toBe(true)

    // Refused join arrives via ship.error -> shows plain sentence + Try again beside Back to the chat.
    const stAny = state as unknown as { shipErrorSeq?: number; shipErrorMessage?: string }
    stAny.shipErrorMessage = 'could not check server membership'
    stAny.shipErrorSeq = (stAny.shipErrorSeq ?? 0) + 1
    await flushPromises()

    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    expect(w.find('.cm-ship-error').exists()).toBe(true)
    const retryBtn = w.find('button.cm-ship-retry')
    expect(retryBtn.exists()).toBe(true)
    expect(retryBtn.text()).toBe('Try again')
    expect(w.find('.cm-ship-error').text()).toContain('Back to the chat')

    // Pressing Try again clears error, shows Coming aboard, and re-sends ship.join with same winId.
    const firstWin = joinSpy.mock.calls[0][0]
    await retryBtn.trigger('click')
    await flushPromises()
    expect(w.find('.cm-ship-error').exists()).toBe(false)
    expect(w.find('.cm-ship-loading').exists()).toBe(true)
    expect(joinSpy).toHaveBeenCalledTimes(2)
    expect(joinSpy.mock.calls[1][0]).toBe(firstWin)

    // Server now delivers own picture -> frame gets state and loading clears.
    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'outside', e: null, y: 0, p: 0 }],
      table: null,
    }
    await flushPromises()
    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    expect(w.find('.cm-ship-error').exists()).toBe(false)
    expect(framePostSpy).toHaveBeenCalledWith({ ship: 1, state: state.shipState }, '*')
    w.unmount()

    // Pressing Back to the chat from the refused-join screen closes cleanly.
    state.shipOpen = true
    state.shipState = null
    const wBack = mount(ShipView)
    await flushPromises()
    const iframeBack = wBack.find('iframe.cm-ship-frame')
    const fakeBackWin = { postMessage: vi.fn() } as unknown as Window
    Object.defineProperty(iframeBack.element, 'contentWindow', { configurable: true, value: fakeBackWin })
    window.dispatchEvent(new MessageEvent('message', { source: fakeBackWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    stAny.shipErrorSeq = (stAny.shipErrorSeq ?? 0) + 1
    await flushPromises()
    expect(wBack.find('.cm-ship-error').exists()).toBe(true)
    const backBtn = wBack.findAll('.cm-ship-error button').find((b) => b.text() === 'Back to the chat')
    expect(backBtn).toBeDefined()
    await backBtn!.trigger('click')
    await flushPromises()
    expect(state.shipOpen).toBe(false)
    wBack.unmount()
  })

  it('ignores ship.error once already aboard and does not throw the user out', async () => {
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const leaveSpy = vi.spyOn(actions, 'sendShipLeave').mockImplementation(() => {})
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const framePostSpy = vi.fn()
    const fakeFrameWin = { postMessage: framePostSpy } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    state.shipState = {
      v: 1,
      you: 'u-alice',
      crew: [{ id: 'u-alice', name: 'Alice', kind: 'person', of: null, seat: 0, at: 'outside', e: null, y: 0, p: 0 }],
      table: null,
    }
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    expect(iframe.classes()).toContain('ready')

    // A later ship.error while aboard must change NOTHING.
    const stAny = state as unknown as { shipErrorSeq?: number; shipErrorMessage?: string }
    stAny.shipErrorMessage = 'invalid place'
    stAny.shipErrorSeq = (stAny.shipErrorSeq ?? 0) + 1
    await flushPromises()

    expect(w.find('.cm-ship-error').exists()).toBe(false)
    expect(w.find('iframe.cm-ship-frame').exists()).toBe(true)
    expect(w.find('iframe.cm-ship-frame').classes()).toContain('ready')
    expect(state.shipOpen).toBe(true)
    expect(leaveSpy).not.toHaveBeenCalled()
    w.unmount()
  })

  it('shows the same plain sentence with Try again if join receives no answer for 10 seconds', async () => {
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const fakeFrameWin = { postMessage: vi.fn() } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: fakeFrameWin })

    window.dispatchEvent(new MessageEvent('message', { source: fakeFrameWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)

    // Still waiting at 9.9s.
    await vi.advanceTimersByTimeAsync(9_900)
    await flushPromises()
    expect(w.find('.cm-ship-loading').exists()).toBe(true)
    expect(w.find('.cm-ship-error').exists()).toBe(false)

    // At 10.1s with no ship.state, shows the plain sentence + Try again beside Back to the chat.
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    expect(w.find('.cm-ship-error').exists()).toBe(true)
    expect(w.find('button.cm-ship-retry').exists()).toBe(true)
    expect(w.find('.cm-ship-error').text()).toContain('Back to the chat')

    // Pressing Try again re-sends ship.join and returns to Coming aboard.
    await w.find('button.cm-ship-retry').trigger('click')
    await flushPromises()
    expect(w.find('.cm-ship-error').exists()).toBe(false)
    expect(w.find('.cm-ship-loading').exists()).toBe(true)
    expect(joinSpy).toHaveBeenCalledTimes(2)
    w.unmount()
  })
})
