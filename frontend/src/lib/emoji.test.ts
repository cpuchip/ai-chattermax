import { describe, it, expect, beforeAll, beforeEach, vi } from 'vitest'
import {
  EMOJI_CATEGORIES,
  MAX_RECENT_EMOJI,
  RECENT_EMOJI_KEY,
  emojiByCategory,
  ensureEmojiLoaded,
  findEmoji,
  getEmojiList,
  getRecentEmoji,
  insertAtCursor,
  recordRecentEmoji,
  searchEmoji,
} from './emoji'

describe('emoji dataset and search', () => {
  beforeAll(async () => {
    await ensureEmojiLoaded()
  })

  beforeEach(() => {
    window.localStorage.clear()
  })

  it('loads the full base Unicode 16.0 set across all 9 categories within 32 UTF-8 bytes', () => {
    expect(EMOJI_CATEGORIES).toHaveLength(9)
    const list = getEmojiList()
    expect(list.length).toBeGreaterThanOrEqual(1900)
    const enc = new TextEncoder()
    for (const entry of list) {
      expect(entry.emoji.length).toBeGreaterThan(0)
      expect(entry.name.length).toBeGreaterThan(0)
      expect(enc.encode(entry.emoji).length).toBeLessThanOrEqual(32)
    }
    expect(emojiByCategory(0).length).toBeGreaterThan(100)
  })

  it('searches by name, keywords, and ranks exact matches first', () => {
    const fox = searchEmoji('fox')
    expect(fox[0]?.emoji).toBe('🦊')

    const yay = searchEmoji('yay')
    expect(yay.length).toBeGreaterThanOrEqual(1)
    expect(yay.some((e) => e.emoji === '👏' || e.emoji === '😃')).toBe(true)

    const heart = searchEmoji('red heart')
    expect(heart[0]?.emoji).toBe('❤️')

    const multi = searchEmoji('smiling eyes')
    expect(multi.length).toBeGreaterThan(0)
    expect(multi.every((e) => e.searchText.includes('smiling') && e.searchText.includes('eyes'))).toBe(true)

    expect(searchEmoji('zzzznotanemoji')).toEqual([])
  })

  it('persists recently used emojis most-recent-first, deduplicated and bounded', () => {
    expect(getRecentEmoji()).toEqual([])
    recordRecentEmoji('🔥')
    recordRecentEmoji('🦊')
    recordRecentEmoji('🎉')
    recordRecentEmoji('🔥')
    expect(getRecentEmoji().map((e) => e.emoji)).toEqual(['🔥', '🎉', '🦊'])

    const list = getEmojiList()
    for (let i = 0; i < MAX_RECENT_EMOJI + 5; i++) {
      recordRecentEmoji(list[i].emoji)
    }
    expect(getRecentEmoji()).toHaveLength(MAX_RECENT_EMOJI)
    expect(getRecentEmoji()[0].emoji).toBe(list[MAX_RECENT_EMOJI + 4].emoji)
  })

  it('tolerates corrupt or blocked localStorage gracefully', () => {
    window.localStorage.setItem(RECENT_EMOJI_KEY, '{not-json')
    expect(getRecentEmoji()).toEqual([])

    const spy = vi.spyOn(window.localStorage, 'setItem').mockImplementation(() => {
      throw new Error('blocked')
    })
    expect(() => recordRecentEmoji('😀')).not.toThrow()
    spy.mockRestore()
  })

  it('resolves known emoji metadata and inserts cleanly at cursor position', () => {
    expect(findEmoji('🦊')?.name).toBe('fox')
    expect(insertAtCursor('hello world', ' 🦊', 5, 5)).toEqual({ text: 'hello 🦊 world', cursor: 8 })
    expect(insertAtCursor('hello world', '🎉', 6, 11)).toEqual({ text: 'hello 🎉', cursor: 8 })
    expect(insertAtCursor('hi', '!', null, null)).toEqual({ text: 'hi!', cursor: 3 })
  })
})
