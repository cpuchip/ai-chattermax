import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import AnimatedEmoji from './AnimatedEmoji.vue'
import { osReducedMotion, setMotionOff } from '../lib/animatedEmoji'

describe('AnimatedEmoji', () => {
  beforeEach(() => {
    window.localStorage.clear()
    osReducedMotion.value = false
    setMotionOff(false)
    vi.restoreAllMocks()
  })

  it('renders local animated WebP lazily and switches to still WebP when motion is off', async () => {
    const w = mount(AnimatedEmoji, { props: { emoji: '🦊', size: 32 } })
    const img = w.find('img.cm-anim-emoji')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('/animated-emoji/cm-yay-fox.webp')
    expect(img.attributes('loading')).toBe('lazy')
    expect(img.attributes('decoding')).toBe('async')
    expect(img.attributes('referrerpolicy')).toBe('no-referrer')

    setMotionOff(true)
    await flushPromises()
    expect(w.find('img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')

    setMotionOff(false)
    osReducedMotion.value = true
    await flushPromises()
    expect(w.find('img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')
  })

  it('shows still first under lazyAnimate and upgrades to animated only when visible', async () => {
    const cbs: Array<(entries: Partial<IntersectionObserverEntry>[]) => void> = []
    const origIO = globalThis.IntersectionObserver
    class MockIO {
      constructor(fn: (entries: Partial<IntersectionObserverEntry>[]) => void) { cbs.push(fn) }
      observe() {}
      disconnect() {}
    }
    globalThis.IntersectionObserver = MockIO as unknown as typeof IntersectionObserver
    try {
      const w = mount(AnimatedEmoji, { props: { emoji: '🦊', size: 32, lazyAnimate: true } })
      expect(w.find('img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')

      for (const fn of cbs) fn([{ isIntersecting: false }])
      await flushPromises()
      expect(w.find('img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')

      for (const fn of cbs) fn([{ isIntersecting: true }])
      await flushPromises()
      expect(w.find('img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox.webp')
    } finally {
      globalThis.IntersectionObserver = origIO
    }
  })

  it('falls back to plain Unicode glyph for non-allowlisted emoji or load error', async () => {
    const unknown = mount(AnimatedEmoji, { props: { emoji: '🥦' } })
    expect(unknown.find('img').exists()).toBe(false)
    expect(unknown.text()).toBe('🥦')

    const w = mount(AnimatedEmoji, { props: { emoji: '🦊' } })
    await w.find('img').trigger('error')
    await flushPromises()
    expect(w.find('img').exists()).toBe(false)
    expect(w.text()).toBe('🦊')
  })
})
