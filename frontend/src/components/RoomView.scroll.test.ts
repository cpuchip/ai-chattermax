import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { resetGiphyMemoryCache } from '../lib/giphy'

function stubScrollMetrics(el: HTMLElement, metrics: { scrollHeight: number; clientHeight: number; scrollTop?: number }) {
  let top = metrics.scrollTop ?? 0
  let height = metrics.scrollHeight
  let client = metrics.clientHeight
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

describe('RoomView media scroll-to-bottom', () => {
  beforeEach(() => {
    resetGiphyMemoryCache()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'photos', name: 'photos', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.messages = { r1: [], r2: [] }
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: true, apiKey: 'fake-key', rating: 'g' }
  })

  it('reserves image width/height/aspect-ratio and re-scrolls to bottom when image loads', async () => {
    state.messages.r1 = [{
      id: 'm1', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human',
      body: '', ts: '2026-12-28T02:00:00Z',
      attachments: [{
        id: 'att1', kind: 'image', name: 'sunset.jpg', mime: 'image/jpeg',
        size: 12345, url: '/api/files/att1', thumbUrl: '/api/files/att1?thumb=1',
        width: 1200, height: 800,
      }],
    }]
    const w = mount(RoomView)
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScrollMetrics(scroller, { scrollHeight: 500, clientHeight: 400, scrollTop: 100 })
    await flushPromises()

    const img = w.find('img.cm-att-img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('width')).toBe('1200')
    expect(img.attributes('height')).toBe('800')
    expect(img.attributes('style')).toContain('1200 / 800')

    // Image decodes and grows list height: scroller jumps to new bottom.
    m.setHeight(760)
    await img.trigger('load')
    await flushPromises()
    expect(m.getTop()).toBe(760)
  })

  it('scrolls to bottom after own GIF send when GIF resolves and image loads, even if previously scrolled up', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(JSON.stringify({
      data: [{
        id: 'wave1',
        title: 'Wave Hello',
        rating: 'g',
        images: {
          fixed_height: { url: 'https://media.giphy.com/media/wave1/200.gif', width: '220', height: '200' },
        },
      }],
    }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})

    state.messages.r1 = [
      { id: 'm0', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'hi', ts: '2026-12-28T02:00:00Z' },
    ]
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScrollMetrics(scroller, { scrollHeight: 1200, clientHeight: 400, scrollTop: 0 })
    // User scrolled way up to read history first.
    await w.find('.cm-msgs').trigger('scroll')

    // User picks and sends a GIF.
    const picker = w.findComponent({ name: 'GifPicker' })
    picker.vm.$emit('select', { provider: 'giphy', externalId: 'wave1', title: 'Wave Hello' })
    await flushPromises()
    expect(sendSpy).toHaveBeenCalled()

    // Authoritative server echo arrives with the GIF attachment.
    m.setHeight(1260)
    state.messages.r1.push({
      id: 'm-gif', roomId: 'r1', senderId: 'u1', sender: 'Alice', senderKind: 'human',
      body: '', ts: '2026-12-28T02:01:00Z',
      attachments: [{ id: 'g1', kind: 'gif', provider: 'giphy', externalId: 'wave1', title: 'Wave Hello' }],
    })
    await flushPromises()
    expect(m.getTop()).toBe(1260)

    // Wait past GIPHY's 50 ms batch coalesce window so the embed resolves.
    m.setHeight(1400)
    await new Promise((r) => setTimeout(r, 80))
    await flushPromises()
    expect(m.getTop()).toBe(1400)

    // GIF image resolves with reserved dimensions and finishes loading (+80px).
    const gifImg = w.find('.cm-gif-figure img')
    expect(gifImg.exists()).toBe(true)
    expect(gifImg.attributes('width')).toBe('220')
    expect(gifImg.attributes('height')).toBe('200')
    expect(gifImg.attributes('style')).toContain('220 / 200')
    m.setHeight(1480)
    await gifImg.trigger('load')
    await flushPromises()
    expect(m.getTop()).toBe(1480)

    sendSpy.mockRestore()
    fetchSpy.mockRestore()
  })

  it('scrolls to bottom when switching to another channel with the same message count', async () => {
    state.messages.r1 = [{ id: 'a1', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'one', ts: '2026-12-28T02:00:00Z' }]
    state.messages.r2 = [{ id: 'b1', roomId: 'r2', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'two', ts: '2026-12-28T02:00:00Z' }]
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScrollMetrics(scroller, { scrollHeight: 900, clientHeight: 400, scrollTop: 0 })
    await w.find('.cm-msgs').trigger('scroll')
    expect(m.getTop()).toBe(0)

    state.currentRoomId = 'r2'
    await flushPromises()
    expect(m.getTop()).toBe(900)
  })

  it('does not yank scroll when user is reading history and another user image loads', async () => {
    state.messages.r1 = [{
      id: 'm1', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human',
      body: '', ts: '2026-12-28T02:00:00Z',
      attachments: [{
        id: 'att2', kind: 'image', name: 'pic.jpg', mime: 'image/jpeg',
        size: 5000, url: '/api/files/att2', thumbUrl: '/api/files/att2?thumb=1',
        width: 800, height: 600,
      }],
    }]
    const w = mount(RoomView)
    await flushPromises()
    const scroller = w.find('.cm-msgs').element as HTMLElement
    const m = stubScrollMetrics(scroller, { scrollHeight: 1500, clientHeight: 400, scrollTop: 50 })
    await w.find('.cm-msgs').trigger('scroll')

    m.setHeight(1760)
    await w.find('img.cm-att-img').trigger('load')
    await flushPromises()
    expect(m.getTop()).toBe(50)
  })
})
