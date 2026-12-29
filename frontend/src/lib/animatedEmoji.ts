// Curated Microsoft Fluent UI Emoji Animated manifest and reduced-motion preference.
// Assets are 72x72 animated and static first-frame WebPs served strictly from our own
// server under /animated-emoji/<slug>.webp (never external URLs, never user-supplied paths).
// SPDX-License-Identifier: MIT (see animatedEmoji.license.txt and /licenses/fluentui-emoji-animated-license.txt).

import { computed, ref } from 'vue'
import rawManifest from './animatedEmojiData.json'

export interface AnimatedEmojiEntry {
  slug: string
  emoji: string
  name: string
  keywords: string[]
  searchText: string
}

interface RawAnimatedEntry {
  slug: string
  emoji: string
  name: string
  keywords: string[]
}

const SLUG_RE = /^[a-z0-9-]+$/

export const ANIMATED_EMOJI: AnimatedEmojiEntry[] = (rawManifest as RawAnimatedEntry[])
  .filter((item) => SLUG_RE.test(item.slug) && !!item.emoji)
  .map((item) => ({
    slug: item.slug,
    emoji: item.emoji,
    name: item.name,
    keywords: item.keywords ?? [],
    searchText: [item.name, ...(item.keywords ?? [])].join(' ').toLowerCase(),
  }))

const byEmoji = new Map<string, AnimatedEmojiEntry>()
const bySlug = new Map<string, AnimatedEmojiEntry>()
for (const entry of ANIMATED_EMOJI) {
  // Match both exact glyph and variant-selector-stripped glyph (e.g. heart with/without U+FE0F).
  byEmoji.set(entry.emoji, entry)
  const stripped = entry.emoji.replace(/\uFE0F/g, '')
  if (!byEmoji.has(stripped)) byEmoji.set(stripped, entry)
  bySlug.set(entry.slug, entry)
}

export function getAnimatedEmoji(emoji: string): AnimatedEmojiEntry | undefined {
  if (!emoji) return undefined
  return byEmoji.get(emoji) ?? byEmoji.get(emoji.replace(/\uFE0F/g, ''))
}

export function getAnimatedEmojiBySlug(slug: string): AnimatedEmojiEntry | undefined {
  if (!SLUG_RE.test(slug)) return undefined
  return bySlug.get(slug)
}

export function animatedEmojiUrl(entry: AnimatedEmojiEntry, still: boolean): string {
  return still
    ? `/animated-emoji/${entry.slug}-still.webp`
    : `/animated-emoji/${entry.slug}.webp`
}

export function searchAnimatedEmoji(query: string): AnimatedEmojiEntry[] {
  const q = query.trim().toLowerCase()
  if (!q) return ANIMATED_EMOJI
  const tokens = q.split(/\s+/).filter(Boolean)
  return ANIMATED_EMOJI.filter((entry) =>
    tokens.every((tok) => entry.emoji === tok || entry.searchText.includes(tok)),
  )
}

export const MOTION_OFF_KEY = 'chattermax.emoji.motion.off.v1'

function readStoredMotionOff(): boolean {
  try {
    return window.localStorage.getItem(MOTION_OFF_KEY) === '1'
  } catch {
    return false
  }
}

function readOsReducedMotion(): boolean {
  try {
    return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false
  } catch {
    return false
  }
}

export const userMotionOff = ref(typeof window !== 'undefined' ? readStoredMotionOff() : false)
export const osReducedMotion = ref(typeof window !== 'undefined' ? readOsReducedMotion() : false)

let osListenerAttached = false
export function ensureMotionListener(): void {
  if (osListenerAttached || typeof window === 'undefined' || !window.matchMedia) return
  try {
    const mq = window.matchMedia('(prefers-reduced-motion: reduce)')
    osReducedMotion.value = mq.matches
    const onChange = (e: MediaQueryListEvent) => { osReducedMotion.value = e.matches }
    if (mq.addEventListener) mq.addEventListener('change', onChange)
    else if (mq.addListener) mq.addListener(onChange)
    osListenerAttached = true
  } catch {
    // Ignore in environments without full matchMedia.
  }
}

export const useStillEmoji = computed(() => osReducedMotion.value || userMotionOff.value)

export function setMotionOff(off: boolean): void {
  userMotionOff.value = off
  try {
    window.localStorage.setItem(MOTION_OFF_KEY, off ? '1' : '0')
  } catch {
    // Ignore private mode / quota errors.
  }
}

export function refreshMotionPrefs(): void {
  userMotionOff.value = readStoredMotionOff()
  osReducedMotion.value = readOsReducedMotion()
}

// Strict grapheme-level check for messages consisting solely of 1 to 5 emoji
// (whitespace allowed). Messages with words, digits, punctuation, or >5 emoji
// return null so inline emoji remain small and still.
const EMOJI_GRAPHEME_RE = /(?:\p{Extended_Pictographic}|\p{RI}{2}|^[0-9#*]\uFE0F?\u20E3$)/u
const WHITESPACE_RE = /^\s+$/u
const ASCII_WORD_OR_DIGIT_RE = /^[A-Za-z0-9]$/u

const segmenter = typeof Intl !== 'undefined' && 'Segmenter' in Intl
  ? new Intl.Segmenter(undefined, { granularity: 'grapheme' })
  : null

// Yields one grapheme at a time: this runs for every message on every render,
// so an ordinary message has to stop at its first letter, not be split in full.
function* graphemes(text: string): Generator<string> {
  if (!segmenter) {
    yield* text
    return
  }
  for (const s of segmenter.segment(text)) yield s.segment
}

export function parseEmojiOnlyMessage(body: string, maxCount = 5): string[] | null {
  if (!body) return null
  const trimmed = body.trim()
  if (!trimmed) return null
  const glyphs: string[] = []
  for (const part of graphemes(trimmed)) {
    if (WHITESPACE_RE.test(part)) continue
    if (ASCII_WORD_OR_DIGIT_RE.test(part)) return null
    if (!EMOJI_GRAPHEME_RE.test(part)) return null
    // Exclude bare ASCII punctuation/symbols that Unicode marks Extended_Pictographic only with VS16?
    // Guard plain copyright/trademark/registered text without U+FE0F if present.
    if ((part === '©' || part === '®' || part === '™') && !part.includes('\uFE0F')) return null
    glyphs.push(part)
    if (glyphs.length > maxCount) return null
  }
  return glyphs.length >= 1 && glyphs.length <= maxCount ? glyphs : null
}

const NON_ASCII_RE = /[^\x00-\x7F]/

// Safely replaces allowlisted animated emoji glyphs inside non-code, non-link
// text nodes of already-escaped HTML with self-hosted <img> elements.
// Unknown emoji stay plain text; load errors fall back to alt (the glyph).
export function applyAnimatedEmojiToHTML(sanitizedHtml: string, still: boolean): string {
  if (!sanitizedHtml || !NON_ASCII_RE.test(sanitizedHtml)) return sanitizedHtml
  if (typeof document === 'undefined') return sanitizedHtml
  const tpl = document.createElement('template')
  tpl.innerHTML = sanitizedHtml

  const walker = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT)
  const nodes: Text[] = []
  let cur: Node | null
  while ((cur = walker.nextNode())) {
    const parent = cur.parentElement
    if (parent && parent.closest('code, pre, a')) continue
    if (cur.nodeValue && NON_ASCII_RE.test(cur.nodeValue)) {
      nodes.push(cur as Text)
    }
  }

  for (const node of nodes) {
    const text = node.nodeValue ?? ''
    const frag = document.createDocumentFragment()
    let buf = ''
    let changed = false
    for (const part of graphemes(text)) {
      const entry = getAnimatedEmoji(part)
      if (!entry) {
        buf += part
        continue
      }
      if (buf) {
        frag.appendChild(document.createTextNode(buf))
        buf = ''
      }
      const img = document.createElement('img')
      img.className = 'cm-anim-emoji-inline'
      img.src = animatedEmojiUrl(entry, still)
      img.alt = part
      img.title = entry.name
      img.width = 22
      img.height = 22
      img.loading = 'lazy'
      img.decoding = 'async'
      img.draggable = false
      img.setAttribute('referrerpolicy', 'no-referrer')
      frag.appendChild(img)
      changed = true
    }
    if (changed) {
      if (buf) frag.appendChild(document.createTextNode(buf))
      node.parentNode?.replaceChild(frag, node)
    }
  }

  return tpl.innerHTML
}
