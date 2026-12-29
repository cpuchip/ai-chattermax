// Server-scoped custom emoji cache, shortcode validation, safe message rendering,
// and client-side square-crop preparation for still photos.
// Matches backend rules strictly: 2..32 lowercase chars, JPEG/PNG/GIF only, <=256 KB, <=256x256 px.

import { ref } from 'vue'
import { api, type CustomEmoji } from '../api'
import { parseEmojiOnlyMessage } from './animatedEmoji'
import { isGifFile, isHeicFile, isJpegFile, isPngFile, toJpegFilename } from './photoPrep'

// Single canonical pattern shared with internal/media/custom_emoji.go.
// Requires at least one lowercase ASCII letter so timestamps like 10:30:45 cannot collide.
export const CUSTOM_EMOJI_NAME_RE = /^(?=.*[a-z])[a-z0-9][a-z0-9_-]{0,30}[a-z0-9]$/
export const CUSTOM_EMOJI_MAX_BYTES = 256 * 1024
export const CUSTOM_EMOJI_MAX_DIM = 256

const SHORTCODE_SCAN_RE = /:([a-z0-9][a-z0-9_-]{0,30}[a-z0-9]):/g
const SAFE_EMOJI_URL_RE = /^\/api\/servers\/[0-9a-f-]+\/emoji\/[0-9a-f-]+\/file(\?still=1)?$/i
const CUSTOM_REACTION_RE = /^custom:([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i
const ALNUM_RE = /[a-zA-Z0-9]/

export function parseCustomEmojiReactionId(emoji: string): string | null {
  const m = CUSTOM_REACTION_RE.exec(emoji || '')
  return m ? m[1].toLowerCase() : null
}

function hasValidShortcodeBounds(text: string, start: number, end: number): boolean {
  if (start > 0 && ALNUM_RE.test(text[start - 1])) return false
  if (end < text.length && ALNUM_RE.test(text[end])) return false
  return true
}

function toPngFilename(name: string): string {
  const base = name.replace(/\.[^.]+$/, '') || 'emoji'
  return `${base}.png`
}

export const customEmojiByServer = ref<Record<string, CustomEmoji[]>>({})
export const customEmojiVersion = ref(0)
const loadedServers = new Set<string>()
const inflight = new Map<string, Promise<CustomEmoji[]>>()
const fetchSeq = new Map<string, number>()

export function customEmojiListForServer(serverId: string): CustomEmoji[] {
  if (!serverId) return []
  return customEmojiByServer.value[serverId] ?? []
}

export function customEmojiMapForServer(serverId: string): Map<string, CustomEmoji> {
  const m = new Map<string, CustomEmoji>()
  for (const e of customEmojiListForServer(serverId)) {
    m.set(e.name, e)
  }
  return m
}

export function customEmojiIdMapForServer(serverId: string): Map<string, CustomEmoji> {
  const m = new Map<string, CustomEmoji>()
  for (const e of customEmojiListForServer(serverId)) {
    m.set(e.id.toLowerCase(), e)
  }
  return m
}

export function setCustomEmojiCache(serverId: string, list: CustomEmoji[]): void {
  customEmojiByServer.value = { ...customEmojiByServer.value, [serverId]: list }
  loadedServers.add(serverId)
  customEmojiVersion.value++
}

export function invalidateCustomEmojiCache(): void {
  loadedServers.clear()
}

export function resetCustomEmojiCache(): void {
  customEmojiByServer.value = {}
  loadedServers.clear()
  inflight.clear()
  fetchSeq.clear()
  customEmojiVersion.value++
}

export async function loadCustomEmoji(serverId: string, force = false): Promise<CustomEmoji[]> {
  if (!serverId) return []
  if (!force && loadedServers.has(serverId)) {
    return customEmojiByServer.value[serverId] ?? []
  }
  const existing = inflight.get(serverId)
  if (!force && existing) return existing
  const seq = (fetchSeq.get(serverId) ?? 0) + 1
  fetchSeq.set(serverId, seq)
  const promise = api.listCustomEmoji(serverId)
    .then((res) => {
      if (fetchSeq.get(serverId) !== seq) {
        return customEmojiByServer.value[serverId] ?? []
      }
      const list = Array.isArray(res.emojis) ? res.emojis : []
      setCustomEmojiCache(serverId, list)
      return list
    })
    .catch(() => {
      return customEmojiByServer.value[serverId] ?? []
    })
    .finally(() => {
      if (inflight.get(serverId) === promise) {
        inflight.delete(serverId)
      }
    })
  inflight.set(serverId, promise)
  return promise
}

export function customEmojiUrl(entry: CustomEmoji, still: boolean): string {
  const candidate = still && entry.animated && entry.stillUrl ? entry.stillUrl : entry.url
  return SAFE_EMOJI_URL_RE.test(candidate) ? candidate : ''
}

export interface StandaloneEmojiToken {
  kind: 'unicode' | 'custom'
  value: string
  custom?: CustomEmoji
}

// Parses a message containing solely 1 to 5 Unicode or active custom :name: emoji.
// Unknown or removed :name: tokens return null so they stay plain text.
export function parseStandaloneMixedEmoji(
  body: string,
  map: Map<string, CustomEmoji>,
  maxCount = 5,
): StandaloneEmojiToken[] | null {
  if (!body) return null
  const trimmed = body.trim()
  if (!trimmed) return null
  if (!trimmed.includes(':') || map.size === 0) {
    const uni = parseEmojiOnlyMessage(trimmed, maxCount)
    return uni ? uni.map((g) => ({ kind: 'unicode', value: g })) : null
  }
  const tokens: StandaloneEmojiToken[] = []
  let last = 0
  SHORTCODE_SCAN_RE.lastIndex = 0
  let m: RegExpExecArray | null
  while ((m = SHORTCODE_SCAN_RE.exec(trimmed)) !== null) {
    if (!hasValidShortcodeBounds(trimmed, m.index, SHORTCODE_SCAN_RE.lastIndex)) {
      return null
    }
    const before = trimmed.slice(last, m.index).trim()
    if (before) {
      const uni = parseEmojiOnlyMessage(before, maxCount - tokens.length)
      if (!uni) return null
      for (const g of uni) tokens.push({ kind: 'unicode', value: g })
    }
    const entry = map.get(m[1])
    if (!entry) return null
    tokens.push({ kind: 'custom', value: m[0], custom: entry })
    if (tokens.length > maxCount) return null
    last = SHORTCODE_SCAN_RE.lastIndex
  }
  const tail = trimmed.slice(last).trim()
  if (tail) {
    const uni = parseEmojiOnlyMessage(tail, maxCount - tokens.length)
    if (!uni) return null
    for (const g of uni) tokens.push({ kind: 'unicode', value: g })
  }
  return tokens.length >= 1 && tokens.length <= maxCount ? tokens : null
}

// Safely enhances already-escaped markdown HTML by replacing active :name:
// shortcodes inside non-code text nodes with <img> tags pointing only at
// verified server URLs. Unknown/removed names stay plain text; raw HTML is
// never constructed from untrusted text.
export function applyCustomEmojiToHTML(
  sanitizedHtml: string,
  map: Map<string, CustomEmoji>,
  still: boolean,
): string {
  if (!sanitizedHtml || map.size === 0 || !sanitizedHtml.includes(':')) return sanitizedHtml
  if (typeof document === 'undefined') return sanitizedHtml
  const tpl = document.createElement('template')
  tpl.innerHTML = sanitizedHtml

  const walker = document.createTreeWalker(tpl.content, NodeFilter.SHOW_TEXT)
  const nodes: Text[] = []
  let cur: Node | null
  while ((cur = walker.nextNode())) {
    const parent = cur.parentElement
    if (parent && parent.closest('code, pre, a')) continue
    if (cur.nodeValue && cur.nodeValue.includes(':')) {
      nodes.push(cur as Text)
    }
  }

  for (const node of nodes) {
    const text = node.nodeValue ?? ''
    SHORTCODE_SCAN_RE.lastIndex = 0
    let m: RegExpExecArray | null
    let last = 0
    let changed = false
    const frag = document.createDocumentFragment()
    while ((m = SHORTCODE_SCAN_RE.exec(text)) !== null) {
      if (!hasValidShortcodeBounds(text, m.index, SHORTCODE_SCAN_RE.lastIndex)) continue
      const entry = map.get(m[1])
      if (!entry) continue
      const url = customEmojiUrl(entry, still)
      if (!url) continue
      if (m.index > last) frag.appendChild(document.createTextNode(text.slice(last, m.index)))
      const img = document.createElement('img')
      img.className = 'cm-custom-emoji-inline'
      img.src = url
      img.alt = `:${entry.name}:`
      img.title = `:${entry.name}:`
      img.width = 22
      img.height = 22
      img.loading = 'lazy'
      img.decoding = 'async'
      img.setAttribute('referrerpolicy', 'no-referrer')
      frag.appendChild(img)
      last = SHORTCODE_SCAN_RE.lastIndex
      changed = true
    }
    if (changed) {
      if (last < text.length) frag.appendChild(document.createTextNode(text.slice(last)))
      node.parentNode?.replaceChild(frag, node)
    }
  }

  return tpl.innerHTML
}

export async function prepareCustomEmojiFile(file: File): Promise<{ file: File } | { error: string }> {
  if (isGifFile(file)) {
    if (file.size > CUSTOM_EMOJI_MAX_BYTES) {
      return { error: 'This GIF is too big for a custom emoji (max 256 KB).' }
    }
    return { file }
  }
  if (!isJpegFile(file) && !isPngFile(file) && !isHeicFile(file)) {
    return { error: 'Choose a JPEG, PNG, or GIF image.' }
  }
  if (typeof createImageBitmap !== 'function' && typeof Image === 'undefined') {
    return { file }
  }
  let draw: (ctx: CanvasRenderingContext2D, sx: number, sy: number, sw: number, sh: number, dw: number, dh: number) => void
  let w = 0
  let h = 0
  let close = () => {}
  try {
    if (typeof createImageBitmap === 'function') {
      const bm = await createImageBitmap(file, { imageOrientation: 'from-image' })
      w = bm.width
      h = bm.height
      draw = (ctx, sx, sy, sw, sh, dw, dh) => ctx.drawImage(bm, sx, sy, sw, sh, 0, 0, dw, dh)
      close = () => bm.close()
    } else {
      const url = URL.createObjectURL(file)
      const img = await new Promise<HTMLImageElement>((resolve, reject) => {
        const el = new Image()
        el.onload = () => resolve(el)
        el.onerror = () => reject(new Error('decode failed'))
        el.src = url
      })
      w = img.naturalWidth || img.width
      h = img.naturalHeight || img.height
      draw = (ctx, sx, sy, sw, sh, dw, dh) => ctx.drawImage(img, sx, sy, sw, sh, 0, 0, dw, dh)
      close = () => URL.revokeObjectURL(url)
    }
  } catch {
    return { file }
  }

  try {
    // Already fits within 256x256 and 256 KB and is not HEIC -> keep original cleanly.
    if (!isHeicFile(file) && w <= CUSTOM_EMOJI_MAX_DIM && h <= CUSTOM_EMOJI_MAX_DIM && file.size <= CUSTOM_EMOJI_MAX_BYTES) {
      return { file }
    }
    const side = Math.max(1, Math.min(w, h))
    const sx = Math.floor((w - side) / 2)
    const sy = Math.floor((h - side) / 2)
    const outSide = Math.min(side, CUSTOM_EMOJI_MAX_DIM)

    // Preserve alpha transparency for PNGs by keeping PNG encoding and stepping
    // down dimensions only when needed to stay under 256 KB.
    if (isPngFile(file)) {
      const dims = [...new Set([outSide, 192, 160, 128, 96, 64].filter((d) => d <= outSide))]
      for (const dim of dims) {
        const canvas = document.createElement('canvas')
        canvas.width = dim
        canvas.height = dim
        const ctx = canvas.getContext('2d')
        if (!ctx) return { file }
        ctx.clearRect(0, 0, dim, dim)
        draw(ctx, sx, sy, side, side, dim, dim)
        const blob = await new Promise<Blob | null>((r) => canvas.toBlob(r, 'image/png'))
        if (blob && blob.size <= CUSTOM_EMOJI_MAX_BYTES) {
          return {
            file: new File([blob], toPngFilename(file.name), {
              type: 'image/png',
              lastModified: file.lastModified,
            }),
          }
        }
      }
      return { error: 'This PNG is too big for a custom emoji (max 256 KB).' }
    }

    const canvas = document.createElement('canvas')
    canvas.width = outSide
    canvas.height = outSide
    const ctx = canvas.getContext('2d')
    if (!ctx) return { file }
    draw(ctx, sx, sy, side, side, outSide, outSide)

    for (const q of [0.88, 0.78, 0.68, 0.55]) {
      const blob = await new Promise<Blob | null>((r) => canvas.toBlob(r, 'image/jpeg', q))
      if (blob && blob.size <= CUSTOM_EMOJI_MAX_BYTES) {
        return {
          file: new File([blob], toJpegFilename(file.name), {
            type: 'image/jpeg',
            lastModified: file.lastModified,
          }),
        }
      }
    }
    return { error: 'This image is too big for a custom emoji (max 256 KB).' }
  } finally {
    close()
  }
}
