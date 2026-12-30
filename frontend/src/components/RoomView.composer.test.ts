import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { resetGiphyMemoryCache } from '../lib/giphy'
import * as photoPrep from '../lib/photoPrep'

function mockMainWidth(w: ReturnType<typeof mount>, width: number) {
  const main = w.find('section.cm-main').element as HTMLElement
  Object.defineProperty(main, 'clientWidth', { configurable: true, value: width })
  window.dispatchEvent(new Event('resize'))
}

describe('RoomView narrow composer, + menu, and auto-grow', () => {
  beforeEach(() => {
    resetGiphyMemoryCache()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'random', name: 'random', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.dms = [{ id: 'dm1', kind: 'dm', otherId: 'u2', otherName: 'Bob', otherKind: 'human' }]
    state.currentDMId = ''
    state.messages = { r1: [], r2: [], dm1: [] }
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: true, apiKey: 'fake-key', rating: 'g' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('opens + menu with only available role="menuitem" actions in a narrow column (440px)', async () => {
    const w = mount(RoomView, { attachTo: document.body })
    mockMainWidth(w, 440)
    await flushPromises()

    const plus = w.find('button.cm-plus-btn')
    expect(plus.exists()).toBe(true)
    await plus.trigger('click')
    await flushPromises()

    const items = w.findAll('[role="menuitem"]').map((b) => b.text().trim())
    expect(items).toEqual(['Photo or file', 'GIF', 'Emoji'])

    // When files are unavailable, Photo or file is omitted from the + menu.
    await plus.trigger('click') // close
    state.filesAvailable = false
    await flushPromises()
    await plus.trigger('click')
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').map((b) => b.text().trim())).toEqual(['GIF', 'Emoji'])

    // When GIPHY is disabled too, only Emoji remains.
    await plus.trigger('click') // close
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    await flushPromises()
    await plus.trigger('click')
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').map((b) => b.text().trim())).toEqual(['Emoji'])

    // Restore filesAvailable and switch to DM -> still only Emoji.
    state.filesAvailable = true
    state.currentDMId = 'dm1'
    await flushPromises()
    await plus.trigger('click')
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').map((b) => b.text().trim())).toEqual(['Emoji'])
    w.unmount()
  })

  it('preserves text, cursor, and pending pictures across opening/closing + menu with Esc or outside click', async () => {
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    vi.spyOn(actions, 'uploadFiles').mockResolvedValue({
      attachments: [{ id: 'a1', kind: 'image', name: 'pic.jpg', mime: 'image/jpeg', size: 1234, url: '/f/a1' }],
      warnings: [],
    })
    const w = mount(RoomView, { attachTo: document.body })
    mockMainWidth(w, 440)
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    const el = ta.element as HTMLTextAreaElement
    await ta.setValue('hello world')
    el.setSelectionRange(5, 5)

    // Add a pending picture
    const fi = w.find('input[type="file"]').element as HTMLInputElement
    const file = new File(['abc'], 'pic.jpg', { type: 'image/jpeg' })
    Object.defineProperty(fi, 'files', { configurable: true, value: [file] })
    await w.find('input[type="file"]').trigger('change')
    await flushPromises()
    expect(w.find('.cm-att-chip-name').text()).toBe('pic.jpg')

    // Open + menu, press Esc -> menu closes, text/cursor/pending picture intact
    el.setSelectionRange(5, 5)
    await w.find('button.cm-plus-btn').trigger('click')
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').length).toBe(3)

    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').length).toBe(0)
    expect(el.value).toBe('hello world')
    expect(el.selectionStart).toBe(5)
    expect(w.find('.cm-att-chip-name').text()).toBe('pic.jpg')

    // Open + menu again, click outside -> menu closes, state intact
    await w.find('button.cm-plus-btn').trigger('click')
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').length).toBe(3)
    document.body.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    await flushPromises()
    expect(w.findAll('[role="menuitem"]').length).toBe(0)
    expect(el.value).toBe('hello world')
    expect(el.selectionStart).toBe(5)
    expect(w.find('.cm-att-chip-name').text()).toBe('pic.jpg')
    w.unmount()
  })

  it('grows textarea with writing up to ~40% viewport height, scrolls past cap, and shrinks after send', async () => {
    vi.spyOn(actions, 'send').mockImplementation(() => {})
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 800 })
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    const el = ta.element as HTMLTextAreaElement

    // Simulate natural scrollHeight growing with content
    let mockScrollHeight = 44
    Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => mockScrollHeight })

    // Short text -> 44px, hidden overflow
    await ta.setValue('hi')
    await flushPromises()
    expect(el.style.height).toBe('44px')
    expect(el.style.overflowY).toBe('hidden')

    // Medium text -> 160px (< 40% of 800 = 320px)
    mockScrollHeight = 160
    await ta.setValue('line1\nline2\nline3\nline4')
    await flushPromises()
    expect(el.style.height).toBe('160px')
    expect(el.style.overflowY).toBe('hidden')

    // Very long text -> capped at 320px (40% of 800) with scroll
    mockScrollHeight = 520
    await ta.setValue('x\n'.repeat(25))
    await flushPromises()
    expect(el.style.height).toBe('320px')
    expect(el.style.overflowY).toBe('auto')

    // Send -> shrinks back to single line
    mockScrollHeight = 44
    await w.find('button.cm-send').trigger('click')
    await w.find('form.cm-composer').trigger('submit')
    await flushPromises()
    expect(el.value).toBe('')
    expect(el.style.height).toBe('44px')
    expect(el.style.overflowY).toBe('hidden')
    w.unmount()
  })

  it('caps multi-line composer height tightly when phone keyboard shrinks viewport to 411x344 and includes border height to prevent text clipping', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 411 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 344 })
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    const el = ta.element as HTMLTextAreaElement

    // 1. Multi-line draft with natural height 155px on 344px keyboard-open viewport MUST cap <= 88px and scroll
    let mockScrollHeight = 155
    Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => mockScrollHeight })
    Object.defineProperty(el, 'offsetHeight', { configurable: true, get: () => 46 })
    Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => 44 })

    await ta.setValue('line one\nline two\nline three\nline four\nline five')
    await flushPromises()
    const cappedPx = parseInt(el.style.height, 10)
    expect(cappedPx).toBeLessThanOrEqual(88)
    expect(cappedPx).toBeGreaterThanOrEqual(64)
    expect(el.style.overflowY).toBe('auto')

    // 2. Short 2-line draft includes the 2px border (offsetHeight - clientHeight) so top/bottom border never clips text
    mockScrollHeight = 62
    await ta.setValue('line one\nline two')
    await flushPromises()
    expect(el.style.height).toBe('64px')
    expect(el.style.overflowY).toBe('hidden')

    // 3. CSS also bounds .cm-input on short keyboard-open viewports (max-height: 460px)
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(shipCss).toMatch(/@media\s*\(max-height:\s*460px\)\s*\{[\s\S]*?\.cm-input\s*\{[^}]*max-height:\s*88px/s)

    w.unmount()
  })
})
