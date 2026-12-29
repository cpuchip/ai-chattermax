import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import GifPicker from './GifPicker.vue'
import GifEmbed from './GifEmbed.vue'
import GiphySettings from './GiphySettings.vue'
import { resetGiphyMemoryCache, getTapToLoadGifs } from '../lib/giphy'
import { api } from '../api'

describe('GifPicker', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    localStorage.clear()
    resetGiphyMemoryCache()
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('hides the GIF button when no API key is set', () => {
    const w = mount(GifPicker, { props: { apiKey: '', rating: 'g' } })
    expect(w.find('button.cm-gif-btn').exists()).toBe(false)
  })

  it('starts empty with Powered By GIPHY visible, debounces typing, preserves order, and emits id+title only', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [
          { id: 'secondAlpha', title: 'Wave', rating: 'g', images: { original: { url: 'https://media0.giphy.com/media/secondAlpha/giphy.gif' } } },
          { id: 'firstAlpha', title: 'Cheer', rating: 'g', images: { original: { url: 'https://media1.giphy.com/media/firstAlpha/giphy.gif' } } },
        ],
      }),
    })
    const w = mount(GifPicker, {
      props: { apiKey: 'fake-key', rating: 'g', apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch },
    })

    // Opening must NOT call trending or any endpoint.
    await w.find('button.cm-gif-btn').trigger('click')
    expect(w.find('.cm-gif-panel').exists()).toBe(true)
    expect(w.text()).toContain('Powered By GIPHY')
    expect(fetchMock).not.toHaveBeenCalled()

    // Typing debounces 500 ms before calling GIPHY once.
    const input = w.find('input.cm-gif-search')
    await input.setValue('c')
    await vi.advanceTimersByTimeAsync(200)
    await input.setValue('cat')
    await vi.advanceTimersByTimeAsync(400)
    expect(fetchMock).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(150)
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)

    const items = w.findAll('button.cm-gif-tile')
    expect(items).toHaveLength(2)
    expect(items[0].attributes('data-gif-id')).toBe('secondAlpha')
    expect(items[1].attributes('data-gif-id')).toBe('firstAlpha')

    await items[0].trigger('click')
    const emitted = w.emitted('select')
    expect(emitted).toHaveLength(1)
    expect(emitted![0][0]).toEqual({ provider: 'giphy', externalId: 'secondAlpha', title: 'Wave' })
    // Must NOT include a media URL in the emitted message payload.
    expect((emitted![0][0] as Record<string, unknown>).url).toBeUndefined()
  })

  it('shows friendly message on HTTP 429 rate limit without retrying', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: false, status: 429 })
    const w = mount(GifPicker, {
      props: { apiKey: 'fake-key', rating: 'g', apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch },
    })
    await w.find('button.cm-gif-btn').trigger('click')
    await w.find('input.cm-gif-search').setValue('dogs')
    await vi.advanceTimersByTimeAsync(550)
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(w.text().toLowerCase()).toContain('limit')
  })

  it('does not auto-load preview images when tapToLoad is enabled', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [
          { id: 'cat1', title: 'Sleepy Cat', rating: 'g', images: { original: { url: 'https://media0.giphy.com/media/cat1/giphy.gif' } } },
        ],
      }),
    })
    const w = mount(GifPicker, {
      props: { apiKey: 'fake-key', rating: 'g', tapToLoad: true, apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch },
    })
    await w.find('button.cm-gif-btn').trigger('click')
    await w.find('input.cm-gif-search').setValue('sleepy')
    await vi.advanceTimersByTimeAsync(550)
    await flushPromises()
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toContain('Tap to load')
  })
})

describe('GifEmbed', () => {
  beforeEach(() => resetGiphyMemoryCache())

  it('renders plain tile with sender title when no API key is configured', () => {
    const w = mount(GifEmbed, {
      props: { externalId: 'abc123', senderTitle: 'Wave hello', apiKey: '', rating: 'g' },
    })
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toContain('Wave hello')
  })

  it('waits for tap before fetching or rendering when tapToLoad is true', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [{ id: 'ok1', title: 'GIPHY Title', rating: 'g', images: { original: { url: 'https://media0.giphy.com/media/ok1/giphy.gif' } } }],
      }),
    })
    const w = mount(GifEmbed, {
      props: { externalId: 'ok1', senderTitle: 'Sender text', apiKey: 'fake-key', rating: 'g', tapToLoad: true, apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch },
    })
    expect(fetchMock).not.toHaveBeenCalled()
    expect(w.find('img').exists()).toBe(false)
    await w.find('button.cm-gif-tap').trigger('click')
    await new Promise((r) => setTimeout(r, 80))
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(w.find('img').attributes('src')).toBe('https://media0.giphy.com/media/ok1/giphy.gif')
    // People see GIPHY's own title, not the sender's words.
    expect(w.find('img').attributes('alt')).toBe('GIPHY Title')
  })

  it('shows "GIF not shown" for pg-13 GIFs under a g server setting', () => {
    const w = mount(GifEmbed, {
      props: {
        externalId: 'pg13id',
        senderTitle: 'Actually pg-13',
        apiKey: 'fake-key',
        rating: 'g',
        resolved: { status: 'blocked', externalId: 'pg13id' },
      },
    })
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toContain('GIF not shown')
  })
})

describe('GiphySettings', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.restoreAllMocks()
  })

  it('explains search words and IP go to GIPHY, masks key as "A key is set" with Change and Turn off, and restricts form to owners', async () => {
    const spy = vi.spyOn(api, 'updateGiphyConfig')
      .mockResolvedValueOnce({ enabled: true, rating: 'pg' })
      .mockResolvedValueOnce({ enabled: true, rating: 'g' })
      .mockResolvedValueOnce({ enabled: true, rating: 'g' })
      .mockResolvedValueOnce({ enabled: false, rating: 'g' })

    const memberView = mount(GiphySettings, {
      props: { serverId: 's1', isOwner: false, enabled: true, initialRating: 'g' },
    })
    expect(memberView.text().toLowerCase()).toContain('search words')
    expect(memberView.text().toLowerCase()).toContain('ip address')
    expect(memberView.text()).toContain('GIPHY')
    expect(memberView.find('input.cm-giphy-key').exists()).toBe(false)
    expect(memberView.find('input.cm-giphy-key-masked').exists()).toBe(false)

    await memberView.find('input.cm-giphy-tap').setValue(true)
    expect(getTapToLoadGifs()).toBe(true)

    const ownerView = mount(GiphySettings, {
      props: { serverId: 's1', isOwner: true, enabled: false, initialRating: 'g' },
    })
    expect(ownerView.find('input.cm-giphy-key').attributes('type')).toBe('password')
    await ownerView.find('input.cm-giphy-key').setValue('fake-k')
    await ownerView.find('select.cm-giphy-rating').setValue('pg')
    await ownerView.find('button.cm-giphy-save').trigger('click')
    await flushPromises()
    expect(spy).toHaveBeenNthCalledWith(1, 's1', 'pg', 'fake-k')

    // After save: shows "A key is set" + masked dots + Change + Turn off, never the raw key.
    expect(ownerView.text()).toContain('A key is set')
    expect(ownerView.find('input.cm-giphy-key-masked').exists()).toBe(true)
    expect(ownerView.html()).not.toContain('fake-k')
    expect(ownerView.find('button.cm-giphy-change').exists()).toBe(true)
    expect(ownerView.find('button.cm-giphy-off').exists()).toBe(true)

    // Rating-only save omits apiKey so stored key stays intact.
    await ownerView.find('select.cm-giphy-rating').setValue('g')
    await ownerView.find('button.cm-giphy-save').trigger('click')
    await flushPromises()
    expect(spy).toHaveBeenNthCalledWith(2, 's1', 'g', undefined)

    // Change opens empty password input with Cancel, and rotates key cleanly.
    await ownerView.find('button.cm-giphy-change').trigger('click')
    expect(ownerView.find('input.cm-giphy-key').exists()).toBe(true)
    await ownerView.find('button.cm-giphy-cancel').trigger('click')
    expect(ownerView.find('input.cm-giphy-key-masked').exists()).toBe(true)

    await ownerView.find('button.cm-giphy-change').trigger('click')
    await ownerView.find('input.cm-giphy-key').setValue('rotated-k')
    await ownerView.find('button.cm-giphy-save').trigger('click')
    await flushPromises()
    expect(spy).toHaveBeenNthCalledWith(3, 's1', 'g', 'rotated-k')
    expect(ownerView.html()).not.toContain('rotated-k')

    // Turn off clears key.
    await ownerView.find('button.cm-giphy-off').trigger('click')
    await flushPromises()
    expect(spy).toHaveBeenNthCalledWith(4, 's1', 'g', '')
    expect(ownerView.find('input.cm-giphy-key').exists()).toBe(true)

    // Switching servers resets edit state and draft key.
    await ownerView.setProps({ serverId: 's1', enabled: true, initialRating: 'g' })
    await ownerView.find('button.cm-giphy-change').trigger('click')
    await ownerView.find('input.cm-giphy-key').setValue('draft-server1')
    await ownerView.setProps({ serverId: 's2', enabled: true, initialRating: 'pg' })
    await flushPromises()
    expect(ownerView.find('input.cm-giphy-key').exists()).toBe(false)
    expect(ownerView.find('input.cm-giphy-key-masked').exists()).toBe(true)
    expect(ownerView.html()).not.toContain('draft-server1')
  })
})
