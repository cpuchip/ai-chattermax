// Standard Unicode 16.0 emoji dataset and search helpers.
// Data derived from Unicode emoji-test.txt (16.0) and CLDR English annotations.
// SPDX-License-Identifier: Unicode-3.0 (see emojiData.license.txt and /licenses/unicode-emoji-license.txt).

import { ref } from 'vue'

export interface EmojiEntry {
  emoji: string
  name: string
  category: number
  keywords: string[]
  searchText: string
  nameLower: string
}

export interface EmojiCategory {
  id: number
  name: string
  icon: string
}

const CATEGORY_DEFS: [string, string][] = [
  ['Smileys & Emotion', '😀'],
  ['People & Body', '👋'],
  ['Animals & Nature', '🦊'],
  ['Food & Drink', '🍕'],
  ['Travel & Places', '🚀'],
  ['Activities', '🎲'],
  ['Objects', '💡'],
  ['Symbols', '❤️'],
  ['Flags', '🚩'],
]

export const EMOJI_CATEGORIES: EmojiCategory[] = CATEGORY_DEFS.map(([name, icon], id) => ({
  id,
  name,
  icon,
}))

type RawTuple = [string, string, number] | [string, string, number, string]
interface RawEmojiDataset {
  categories: string[]
  items: RawTuple[]
}

export const emojiReady = ref(false)
export const emojiLoadError = ref(false)

let emojiList: EmojiEntry[] = []
const byEmoji = new Map<string, EmojiEntry>()
const byCategory = new Map<number, EmojiEntry[]>()
let loadPromise: Promise<void> | null = null

function hydrate(raw: RawEmojiDataset): void {
  const nextList: EmojiEntry[] = []
  byEmoji.clear()
  byCategory.clear()
  for (const tuple of raw.items) {
    const [emoji, name, category, kwStr] = tuple
    const keywords = kwStr ? kwStr.split('|').filter(Boolean) : []
    const nameLower = name.toLowerCase()
    const searchText = keywords.length ? `${nameLower} ${keywords.join(' ')}` : nameLower
    const entry: EmojiEntry = { emoji, name, category, keywords, searchText, nameLower }
    nextList.push(entry)
    if (!byEmoji.has(emoji)) byEmoji.set(emoji, entry)
    const bucket = byCategory.get(category)
    if (bucket) bucket.push(entry)
    else byCategory.set(category, [entry])
  }
  emojiList = nextList
  emojiLoadError.value = false
  emojiReady.value = true
}

// Loads emojiData.json in a separate bundle chunk the first time the picker opens,
// keeping the initial app download unaffected.
export function ensureEmojiLoaded(): Promise<void> {
  if (emojiReady.value) return Promise.resolve()
  if (loadPromise) return loadPromise
  emojiLoadError.value = false
  loadPromise = import('./emojiData.json')
    .then((mod) => {
      const data = (mod.default ?? mod) as RawEmojiDataset
      hydrate(data)
    })
    .catch(() => {
      emojiLoadError.value = true
      loadPromise = null
    })
  return loadPromise
}

export function getEmojiList(): EmojiEntry[] {
  void emojiReady.value
  return emojiList
}

export const RECENT_EMOJI_KEY = 'chattermax.emoji.recent.v1'
export const MAX_RECENT_EMOJI = 24

// Bumped on every write so any mounted picker recomputes its Recent section.
export const recentEmojiVersion = ref(0)

function readStoredRecent(): string[] {
  try {
    const raw = window.localStorage.getItem(RECENT_EMOJI_KEY)
    if (!raw) return []
    const parsed: unknown = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    const out: string[] = []
    for (const item of parsed) {
      if (typeof item === 'string' && item && !out.includes(item)) {
        out.push(item)
        if (out.length >= MAX_RECENT_EMOJI) break
      }
    }
    return out
  } catch {
    return []
  }
}

function writeStoredRecent(list: string[]): void {
  try {
    window.localStorage.setItem(RECENT_EMOJI_KEY, JSON.stringify(list.slice(0, MAX_RECENT_EMOJI)))
  } catch {
    // Storage unavailable (private mode or quota full); ignore cleanly.
  }
}

export function getRecentEmoji(): EmojiEntry[] {
  void recentEmojiVersion.value
  void emojiReady.value
  const stored = readStoredRecent()
  const out: EmojiEntry[] = []
  for (const ch of stored) {
    const known = byEmoji.get(ch)
    out.push(known ?? {
      emoji: ch,
      name: ch,
      category: -1,
      keywords: [],
      searchText: ch,
      nameLower: ch,
    })
  }
  return out
}

export function recordRecentEmoji(emoji: string): void {
  const clean = emoji.trim()
  if (!clean) return
  const prev = readStoredRecent().filter((e) => e !== clean)
  writeStoredRecent([clean, ...prev].slice(0, MAX_RECENT_EMOJI))
  recentEmojiVersion.value++
}

export function emojiByCategory(categoryId: number): EmojiEntry[] {
  void emojiReady.value
  return byCategory.get(categoryId) ?? []
}

export function findEmoji(emoji: string): EmojiEntry | undefined {
  void emojiReady.value
  return byEmoji.get(emoji)
}

function rankMatch(entry: EmojiEntry, q: string): number {
  if (entry.emoji === q) return 0
  if (entry.nameLower === q) return 0
  if (entry.nameLower.startsWith(q)) return 1
  if (entry.nameLower.includes(` ${q}`)) return 2
  if (entry.nameLower.includes(q)) return 3
  if (entry.keywords.some((k) => k === q)) return 4
  return 5
}

export function searchEmoji(query: string, limit = 160): EmojiEntry[] {
  void emojiReady.value
  const q = query.trim().toLowerCase()
  if (!q) return emojiList
  const tokens = q.split(/\s+/).filter(Boolean)
  const hits: { entry: EmojiEntry; rank: number; idx: number }[] = []
  for (let i = 0; i < emojiList.length; i++) {
    const entry = emojiList[i]
    const allMatch = tokens.every((tok) => entry.emoji === tok || entry.searchText.includes(tok))
    if (!allMatch) continue
    hits.push({ entry, rank: rankMatch(entry, q), idx: i })
  }
  hits.sort((a, b) => a.rank - b.rank || a.idx - b.idx)
  return hits.slice(0, limit).map((h) => h.entry)
}

export function insertAtCursor(
  text: string,
  insertion: string,
  selectionStart?: number | null,
  selectionEnd?: number | null,
): { text: string; cursor: number } {
  const len = text.length
  const start = Math.max(0, Math.min(len, selectionStart ?? len))
  const end = Math.max(start, Math.min(len, selectionEnd ?? start))
  return {
    text: text.slice(0, start) + insertion + text.slice(end),
    cursor: start + insertion.length,
  }
}
