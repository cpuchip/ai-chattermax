import { describe, it, expect, beforeEach, vi } from 'vitest'
import {
  ANIMATED_EMOJI,
  MOTION_OFF_KEY,
  animatedEmojiUrl,
  getAnimatedEmoji,
  getAnimatedEmojiBySlug,
  osReducedMotion,
  parseEmojiOnlyMessage,
  refreshMotionPrefs,
  searchAnimatedEmoji,
  setMotionOff,
  useStillEmoji,
} from './animatedEmoji'

describe('animatedEmoji manifest and motion preference', () => {
  beforeEach(() => {
    window.localStorage.clear()
    osReducedMotion.value = false
    setMotionOff(false)
    vi.restoreAllMocks()
  })

  it('contains all 53 curated local original and Fluent emoji entries with strict slug allowlisting', () => {
    expect(ANIMATED_EMOJI).toHaveLength(53)
    expect(getAnimatedEmoji('🦊')?.slug).toBe('cm-yay-fox')
    expect(getAnimatedEmoji('👍')?.slug).toBe('thumbs-up')
    expect(getAnimatedEmoji('❤️')?.slug).toBe('red-heart')
    expect(getAnimatedEmoji('❤')?.slug).toBe('red-heart')
    expect(getAnimatedEmojiBySlug('../etc/passwd')).toBeUndefined()
    expect(getAnimatedEmoji('unknown-emoji-name')).toBeUndefined()
  })

  it('serves only local animated and still WebP paths', () => {
    const fox = getAnimatedEmoji('🦊')!
    expect(animatedEmojiUrl(fox, false)).toBe('/animated-emoji/cm-yay-fox.webp')
    expect(animatedEmojiUrl(fox, true)).toBe('/animated-emoji/cm-yay-fox-still.webp')
    for (const entry of ANIMATED_EMOJI) {
      expect(animatedEmojiUrl(entry, false)).toMatch(/^\/animated-emoji\/[a-z0-9-]+\.webp$/)
      expect(animatedEmojiUrl(entry, true)).toMatch(/^\/animated-emoji\/[a-z0-9-]+-still\.webp$/)
    }
  })

  it('searches animated entries by name and keywords', () => {
    expect(searchAnimatedEmoji('fox').map((e) => e.slug)).toEqual(['cm-yay-fox'])
    expect(searchAnimatedEmoji('party').length).toBeGreaterThanOrEqual(2)
    expect(searchAnimatedEmoji('not-a-match')).toEqual([])
  })

  it('respects both user motion toggle and OS prefers-reduced-motion', () => {
    expect(useStillEmoji.value).toBe(false)
    setMotionOff(true)
    expect(window.localStorage.getItem(MOTION_OFF_KEY)).toBe('1')
    expect(useStillEmoji.value).toBe(true)

    setMotionOff(false)
    expect(useStillEmoji.value).toBe(false)

    osReducedMotion.value = true
    expect(useStillEmoji.value).toBe(true)

    window.localStorage.setItem(MOTION_OFF_KEY, '1')
    osReducedMotion.value = false
    refreshMotionPrefs()
    expect(useStillEmoji.value).toBe(true)
  })

  it('recognizes only pure 1-to-5 emoji messages and rejects mixed text, digits, or 6+ emoji', () => {
    expect(parseEmojiOnlyMessage('🦊')).toEqual(['🦊'])
    expect(parseEmojiOnlyMessage('  🦊  🎉  ')).toEqual(['🦊', '🎉'])
    expect(parseEmojiOnlyMessage('❤️‍🔥')).toEqual(['❤️‍🔥'])
    expect(parseEmojiOnlyMessage('👍 😂 🎉 🔥 👀')).toEqual(['👍', '😂', '🎉', '🔥', '👀'])
    expect(parseEmojiOnlyMessage('😀😀😀😀😀😀')).toBeNull()
    expect(parseEmojiOnlyMessage('yay 🦊')).toBeNull()
    expect(parseEmojiOnlyMessage('🦊!')).toBeNull()
    expect(parseEmojiOnlyMessage('123')).toBeNull()
    expect(parseEmojiOnlyMessage('')).toBeNull()
    expect(parseEmojiOnlyMessage('   ')).toBeNull()
    expect(parseEmojiOnlyMessage('©')).toBeNull()
  })
})
