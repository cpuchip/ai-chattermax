import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import EmojiPicker from './EmojiPicker.vue'
import { emojiLoadError, emojiReady, ensureEmojiLoaded, recordRecentEmoji, getRecentEmoji } from '../lib/emoji'
import { osReducedMotion, setMotionOff } from '../lib/animatedEmoji'
import { resetCustomEmojiCache, setCustomEmojiCache } from '../lib/customEmoji'

describe('EmojiPicker', () => {
  beforeEach(async () => {
    await ensureEmojiLoaded()
    window.localStorage.clear()
    document.body.innerHTML = ''
    osReducedMotion.value = false
    setMotionOff(false)
    vi.restoreAllMocks()
  })

  it('opens on button click, searches by keyword, selects an emoji, records recent, and closes', async () => {
    const w = mount(EmojiPicker, { props: { placement: 'up' } })
    expect(w.find('[role="dialog"]').exists()).toBe(false)

    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(true)

    const input = w.find('input.cm-emoji-search')
    await input.setValue('fox')
    await flushPromises()

    const results = w.findAll('button.cm-emoji-cell')
    expect(results.length).toBeGreaterThanOrEqual(1)
    expect(results[0].attributes('aria-label')).toBe('cheering fox')

    await results[0].trigger('click')
    await flushPromises()

    expect(w.emitted('select')).toEqual([['🦊']])
    expect(w.find('[role="dialog"]').exists()).toBe(false)
    expect(getRecentEmoji()[0]?.emoji).toBe('🦊')
  })

  it('shows recently used emojis on top when reopening and handles no-match searches', async () => {
    recordRecentEmoji('🔥')
    recordRecentEmoji('🎉')
    const w = mount(EmojiPicker, { props: { placement: 'up' } })
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()

    const recentButtons = w.findAll('.cm-emoji-recent button.cm-emoji-cell')
    expect(recentButtons.map((b) => b.text())).toEqual(['🎉', '🔥'])

    expect(w.find('button[aria-label="Recently used"]').exists()).toBe(true)

    await w.find('input.cm-emoji-search').setValue('no_such_emoji_xyz')
    await flushPromises()
    expect(w.find('.cm-emoji-empty').text()).toContain('No matching emoji')
  })

  it('closes on Escape and switches categories via tab buttons', async () => {
    const w = mount(EmojiPicker, { props: { placement: 'up' } })
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()

    await w.find('button[aria-label="Animals & Nature"]').trigger('click')
    await flushPromises()
    expect(w.text()).toContain('Animals & Nature')
    expect(w.findAll('button.cm-emoji-cell').some((b) => b.text() === '🦊')).toBe(true)

    await w.find('[role="dialog"]').trigger('keydown', { key: 'Escape' })
    await flushPromises()
    expect(w.find('[role="dialog"]').exists()).toBe(false)
  })

  it('renders overlay placement teleported to body and emits clear when requested', async () => {
    const w = mount(EmojiPicker, {
      props: {
        placement: 'overlay',
        showClear: true,
        activeEmoji: '🦊',
        clearLabel: 'Clear mood',
      },
      attachTo: document.body,
    })

    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    const dlg = document.body.querySelector('[role="dialog"]')
    expect(dlg).not.toBeNull()

    const clearBtn = document.body.querySelector('button.cm-emoji-clear') as HTMLButtonElement | null
    expect(clearBtn?.textContent?.trim()).toBe('Clear mood')
    clearBtn?.click()
    await flushPromises()

    expect(w.emitted('clear')).toHaveLength(1)
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    w.unmount()
  })

  it('skips search auto-focus on touch screens and focuses search on desktop', async () => {
    const origMatchMedia = window.matchMedia
    try {
      window.matchMedia = vi.fn().mockImplementation((q: string) => ({
        matches: q === '(pointer: coarse)',
        media: q,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }))
      const touchW = mount(EmojiPicker, { props: { placement: 'up' }, attachTo: document.body })
      await touchW.find('button.cm-emoji-btn').trigger('click')
      await flushPromises()
      const touchInput = touchW.find('input.cm-emoji-search').element
      expect(document.activeElement).not.toBe(touchInput)
      touchW.unmount()

      window.matchMedia = vi.fn().mockImplementation((q: string) => ({
        matches: false,
        media: q,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => false,
      }))
      const deskW = mount(EmojiPicker, { props: { placement: 'up' }, attachTo: document.body })
      await deskW.find('button.cm-emoji-btn').trigger('click')
      await flushPromises()
      const deskInput = deskW.find('input.cm-emoji-search').element
      expect(document.activeElement).toBe(deskInput)
      deskW.unmount()
    } finally {
      window.matchMedia = origMatchMedia
    }
  })

  it('picks the first hit on Enter, ignores Enter without a hit, and offers reload on load error', async () => {
    const w = mount(EmojiPicker, { props: { placement: 'up' } })
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()

    const input = w.find('input.cm-emoji-search')
    await input.setValue('zzzznotanemoji')
    await flushPromises()
    const noHitEvt = new KeyboardEvent('keydown', { key: 'Enter', cancelable: true })
    input.element.dispatchEvent(noHitEvt)
    await flushPromises()
    expect(noHitEvt.defaultPrevented).toBe(true)
    expect(w.emitted('select')).toBeUndefined()
    expect(w.find('[role="dialog"]').exists()).toBe(true)

    await input.setValue('fox')
    await flushPromises()
    const hitEvt = new KeyboardEvent('keydown', { key: 'Enter', cancelable: true })
    input.element.dispatchEvent(hitEvt)
    await flushPromises()
    expect(hitEvt.defaultPrevented).toBe(true)
    expect(w.emitted('select')).toEqual([['🦊']])
    expect(w.find('[role="dialog"]').exists()).toBe(false)

    emojiReady.value = false
    emojiLoadError.value = true
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    expect(w.find('button.cm-emoji-reload').text()).toBe('Reload the page')
    emojiLoadError.value = false
    emojiReady.value = true
  })

  it('opens the Animated tab with still-first local WebP assets, toggles motion, and emits the Unicode glyph', async () => {
    const cbs: Array<(entries: Partial<IntersectionObserverEntry>[]) => void> = []
    const origIO = globalThis.IntersectionObserver
    class MockIO {
      constructor(fn: (entries: Partial<IntersectionObserverEntry>[]) => void) { cbs.push(fn) }
      observe() {}
      disconnect() {}
    }
    globalThis.IntersectionObserver = MockIO as unknown as typeof IntersectionObserver
    try {
      const w = mount(EmojiPicker, { props: { placement: 'up' } })
      await w.find('button.cm-emoji-btn').trigger('click')
      await flushPromises()

      await w.find('button[aria-label="Animated"]').trigger('click')
      await flushPromises()

      // Still picture loads first until IntersectionObserver reports visibility.
      expect(w.find('button[aria-label="cheering fox"] img').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')
      for (const fn of cbs) fn([{ isIntersecting: true }])
      await flushPromises()
      expect(w.find('button[aria-label="cheering fox"] img').attributes('src')).toBe('/animated-emoji/cm-yay-fox.webp')

      await w.find('button.cm-emoji-motion-btn').trigger('click')
      await flushPromises()
      expect(w.find('button[aria-label="cheering fox"] img').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')
      expect(w.find('button.cm-emoji-motion-btn').text()).toBe('Motion: Off')

      await w.find('button[aria-label="cheering fox"]').trigger('click')
      await flushPromises()
      expect(w.emitted('select')).toEqual([['🦊']])
    } finally {
      globalThis.IntersectionObserver = origIO
    }
  })

  it('emits custom:<id> in react mode and :name: in insert mode for server emoji', async () => {
    resetCustomEmojiCache()
    const id = '11111111-1111-1111-1111-111111111111'
    setCustomEmojiCache('s-react', [{
      id,
      serverId: 's-react',
      name: 'yay-fox',
      mime: 'image/png',
      sizeBytes: 300,
      width: 64,
      height: 64,
      animated: false,
      createdAt: '2026-12-28T03:00:00Z',
      url: `/api/servers/22222222-2222-2222-2222-222222222222/emoji/${id}/file`,
    }])

    const wReact = mount(EmojiPicker, { props: { mode: 'react', serverId: 's-react' } })
    await wReact.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    await wReact.find('button[aria-label="Server emoji"]').trigger('click')
    await flushPromises()
    await wReact.find('button[aria-label=":yay-fox:"]').trigger('click')
    await flushPromises()
    expect(wReact.emitted('select')).toEqual([[`custom:${id}`]])

    const wInsert = mount(EmojiPicker, { props: { mode: 'insert', serverId: 's-react' } })
    await wInsert.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    await wInsert.find('button[aria-label="Server emoji"]').trigger('click')
    await flushPromises()
    await wInsert.find('button[aria-label=":yay-fox:"]').trigger('click')
    await flushPromises()
    expect(wInsert.emitted('select')).toEqual([[':yay-fox: ']])
    resetCustomEmojiCache()
  })

  it('finds custom server emoji and new original animated emoji in search and Enter', async () => {
    resetCustomEmojiCache()
    const id = '11111111-1111-1111-1111-111111111111'
    setCustomEmojiCache('s-search', [{
      id,
      serverId: 's-search',
      name: 'ship-bell',
      mime: 'image/png',
      sizeBytes: 300,
      width: 64,
      height: 64,
      animated: false,
      createdAt: '2026-12-28T03:00:00Z',
      url: `/api/servers/22222222-2222-2222-2222-222222222222/emoji/${id}/file`,
    }])

    // Searching "yay fox" finds original cheering fox and Enter selects it
    const w = mount(EmojiPicker, { props: { mode: 'insert', serverId: 's-search' } })
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    const input = w.find('input.cm-emoji-search')
    await input.setValue('yay fox')
    await flushPromises()
    expect(w.find('button[aria-label="cheering fox"]').exists()).toBe(true)
    const enterFox = new KeyboardEvent('keydown', { key: 'Enter', cancelable: true })
    input.element.dispatchEvent(enterFox)
    await flushPromises()
    expect(w.emitted('select')?.[0]).toEqual(['🦊'])

    // Searching "ship lantern" finds original ship lantern
    await w.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    const input2 = w.find('input.cm-emoji-search')
    await input2.setValue('ship lantern')
    await flushPromises()
    expect(w.find('button[aria-label="ship lantern"]').exists()).toBe(true)

    // Searching "ship bell" finds server custom emoji and Enter emits :ship-bell: (insert mode)
    await input2.setValue('ship bell')
    await flushPromises()
    expect(w.find('button[aria-label=":ship-bell:"]').exists()).toBe(true)
    const enterCustom = new KeyboardEvent('keydown', { key: 'Enter', cancelable: true })
    input2.element.dispatchEvent(enterCustom)
    await flushPromises()
    expect(w.emitted('select')?.[1]).toEqual([':ship-bell: '])

    // In react mode, Enter on matching custom emoji emits custom:<id>
    const wReact = mount(EmojiPicker, { props: { mode: 'react', serverId: 's-search' } })
    await wReact.find('button.cm-emoji-btn').trigger('click')
    await flushPromises()
    const rInput = wReact.find('input.cm-emoji-search')
    await rInput.setValue('ship-bell')
    await flushPromises()
    rInput.element.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', cancelable: true }))
    await flushPromises()
    expect(wReact.emitted('select')).toEqual([[`custom:${id}`]])

    // Emits closed when showTrigger=false and close(false) is called
    const wHidden = mount(EmojiPicker, { props: { mode: 'react', showTrigger: false, serverId: 's-search' } })
    ;(wHidden.vm as unknown as { openPicker: () => void; close: (r?: boolean) => void }).openPicker()
    await flushPromises()
    ;(wHidden.vm as unknown as { close: (r?: boolean) => void }).close(false)
    await flushPromises()
    expect(wHidden.emitted('closed')).toHaveLength(1)
    resetCustomEmojiCache()
  })
})
