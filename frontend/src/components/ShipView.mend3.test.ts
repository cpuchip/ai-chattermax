import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { actions, state } from '../store'
import { shipSupport } from '../lib/ship'
import ShipView from './ShipView.vue'

describe('Shared ship step 1 mend round 3', () => {
  const alicePic = {
    v: 1 as const,
    you: 'u-alice',
    crew: [
      { id: 'u-alice', name: 'Alice', kind: 'person' as const, of: null, seat: 0, at: 'outside', e: null, y: 0, p: 0 },
    ],
    table: null,
  }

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
    state.shipRejoinSeq = 0
    state.shipErrorSeq = 0
    state.shipErrorMessage = ''
    vi.spyOn(shipSupport, 'hasWebGL').mockReturnValue(true)
    vi.spyOn(actions, 'probeLiveness').mockResolvedValue(true)
  })

  afterEach(() => {
    state.shipOpen = false
    state.shipState = null
    state.shipKickedReason = ''
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('never talks to a reloaded frame, replaces it with a fresh frame up to 4 times while staying aboard, then stops with Try again', async () => {
    const joinSpy = vi.spyOn(actions, 'sendShipJoin').mockImplementation(() => {})
    const leaveSpy = vi.spyOn(actions, 'sendShipLeave').mockImplementation(() => {})
    const meSpy = vi.spyOn(actions, 'sendShipMe').mockImplementation(() => {})

    const w = mount(ShipView)
    await flushPromises()

    function attachFakeWin(iframeEl: Element) {
      const post = vi.fn()
      const win = { postMessage: post } as unknown as Window
      Object.defineProperty(iframeEl, 'contentWindow', { configurable: true, value: win })
      return { win, post }
    }

    // Initial load of frame #0 -> ready -> gets picture.
    let iframe = w.find('iframe.cm-ship-frame')
    let curEl = iframe.element
    let { win: curWin, post: curPost } = attachFakeWin(curEl)
    await iframe.trigger('load')
    window.dispatchEvent(new MessageEvent('message', { source: curWin, data: { ship: 1, word: 'ready' } }))
    state.shipState = { ...alicePic }
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(1)
    expect(curPost).toHaveBeenCalledTimes(1)

    // Reloads 1..4: each 2nd load discards the old frame (0 messages to/from it),
    // mounts a BRAND-NEW iframe element at /api/servers/s1/ship, keeps user aboard (0 leave calls),
    // and delivers live state once the fresh frame sends ready.
    for (let r = 1; r <= 4; r++) {
      const prevEl = curEl
      const prevWin = curWin
      const prevPost = curPost
      const prevPostCount = prevPost.mock.calls.length

      // Second load on current frame (e.g. WebGL context lost / seat change / hostile nav).
      await iframe.trigger('load')
      await flushPromises()

      // Must NEVER leave the ship during reloads 1..4 so other people still see us.
      expect(leaveSpy).toHaveBeenCalledTimes(0)
      expect(w.find('.cm-ship-error').exists()).toBe(false)

      // A brand-new iframe DOM node must be mounted at our own address.
      iframe = w.find('iframe.cm-ship-frame')
      expect(iframe.exists()).toBe(true)
      expect(iframe.element).not.toBe(prevEl)
      expect(iframe.attributes('src')).toBe('/api/servers/s1/ship')

      // Old reloaded frame MUST NEVER receive any picture or have its messages accepted!
      state.shipState = {
        ...alicePic,
        crew: [{ ...alicePic.crew[0], y: r }],
      }
      window.dispatchEvent(new MessageEvent('message', {
        source: prevWin,
        data: { ship: 1, word: 'me', at: 'window', e: [1, 0, 0], y: 0.5, p: 0 },
      }))
      await flushPromises()
      expect(prevPost).toHaveBeenCalledTimes(prevPostCount)
      expect(meSpy).not.toHaveBeenCalled()

      // Wire fresh frame -> load 1 + ready -> receives live picture cleanly.
      curEl = iframe.element
      ;({ win: curWin, post: curPost } = attachFakeWin(curEl))
      await iframe.trigger('load')
      window.dispatchEvent(new MessageEvent('message', { source: curWin, data: { ship: 1, word: 'ready' } }))
      await flushPromises()
      expect(curPost).toHaveBeenCalledWith({ ship: 1, state: state.shipState }, '*')
      expect(w.find('.cm-ship-loading').exists()).toBe(false)
    }

    // 5th reload attempt exceeds OUR 4-reload limit -> removes iframe, leaves ship, shows plain sentence + Try again!
    const lastPost = curPost
    const lastCount = lastPost.mock.calls.length
    await iframe.trigger('load')
    await flushPromises()

    expect(w.find('iframe.cm-ship-frame').exists()).toBe(false)
    expect(leaveSpy).toHaveBeenCalledTimes(1)
    expect(w.find('.cm-ship-error').exists()).toBe(true)
    expect(w.find('button.cm-ship-retry').text()).toBe('Try again')
    expect(w.find('.cm-ship-error').text()).toContain('Back to the chat')
    expect(lastPost).toHaveBeenCalledTimes(lastCount)

    // ship.rejoin must NOT auto-join while stopped at the reload limit.
    const joinsBeforeRejoin = joinSpy.mock.calls.length
    await vi.advanceTimersByTimeAsync(3_000)
    state.shipRejoinSeq += 1
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(joinsBeforeRejoin)

    // Pressing Try again resets the limit, mounts a fresh iframe, and waits for a
    // FRESH server ship.state (must NOT post stale pre-leave state or clear joinTimer).
    await w.find('button.cm-ship-retry').trigger('click')
    await flushPromises()
    expect(w.find('.cm-ship-error').exists()).toBe(false)
    const retryIframe = w.find('iframe.cm-ship-frame')
    expect(retryIframe.exists()).toBe(true)
    const { win: retryWin, post: retryPost } = attachFakeWin(retryIframe.element)
    await retryIframe.trigger('load')
    window.dispatchEvent(new MessageEvent('message', { source: retryWin, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(joinSpy).toHaveBeenCalledTimes(joinsBeforeRejoin + 1)
    expect(retryPost).toHaveBeenCalledTimes(0)
    expect(w.find('.cm-ship-loading').exists()).toBe(true)

    // Once the server answers the retry ship.join with a fresh picture, frame receives it!
    state.shipState = { ...alicePic }
    await flushPromises()
    expect(retryPost).toHaveBeenCalledWith({ ship: 1, state: state.shipState }, '*')
    expect(w.find('.cm-ship-loading').exists()).toBe(false)
    w.unmount()
  })

  it('answers repeated ready with { ship: 1, line: false } while offline (including after frame replacement)', async () => {
    state.connected = false
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const post = vi.fn()
    const win = { postMessage: post } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: win })

    window.dispatchEvent(new MessageEvent('message', { source: win, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenLastCalledWith({ ship: 1, line: false }, '*')

    // Second ready retry 2s later while still offline also gets { ship: 1, line: false }.
    await vi.advanceTimersByTimeAsync(2_000)
    window.dispatchEvent(new MessageEvent('message', { source: win, data: { ship: 1, word: 'ready' } }))
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(2)
    expect(post).toHaveBeenLastCalledWith({ ship: 1, line: false }, '*')
    w.unmount()
  })

  it('probes gateway liveness periodically when the line stays silent while the ship is open, forwarding line:false on drop', async () => {
    const probeSpy = vi.spyOn(actions, 'probeLiveness').mockImplementation(async () => {
      state.connected = false
      return false
    })
    const w = mount(ShipView)
    await flushPromises()
    const iframe = w.find('iframe.cm-ship-frame')
    const post = vi.fn()
    const win = { postMessage: post } as unknown as Window
    Object.defineProperty(iframe.element, 'contentWindow', { configurable: true, value: win })

    window.dispatchEvent(new MessageEvent('message', { source: win, data: { ship: 1, word: 'ready' } }))
    state.shipState = { ...alicePic }
    await flushPromises()
    expect(probeSpy).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(25_100)
    await flushPromises()
    expect(probeSpy).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith({ ship: 1, line: false }, '*')
    w.unmount()
  })
})
