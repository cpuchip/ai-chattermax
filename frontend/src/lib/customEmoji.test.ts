import { describe, it, expect, beforeEach, vi } from 'vitest'
import { api, type CustomEmoji } from '../api'
import {
  CUSTOM_EMOJI_MAX_BYTES,
  CUSTOM_EMOJI_NAME_RE,
  applyCustomEmojiToHTML,
  customEmojiListForServer,
  customEmojiUrl,
  loadCustomEmoji,
  parseStandaloneMixedEmoji,
  prepareCustomEmojiFile,
  resetCustomEmojiCache,
  setCustomEmojiCache,
} from './customEmoji'

const FOX: CustomEmoji = {
  id: '11111111-1111-1111-1111-111111111111',
  serverId: '22222222-2222-2222-2222-222222222222',
  name: 'yay-fox',
  mime: 'image/gif',
  sizeBytes: 12000,
  width: 128,
  height: 128,
  animated: true,
  createdAt: '2026-12-28T03:00:00Z',
  url: '/api/servers/22222222-2222-2222-2222-222222222222/emoji/11111111-1111-1111-1111-111111111111/file',
  stillUrl: '/api/servers/22222222-2222-2222-2222-222222222222/emoji/11111111-1111-1111-1111-111111111111/file?still=1',
}

describe('customEmoji helpers', () => {
  beforeEach(() => resetCustomEmojiCache())

  it('matches backend shortcode regex strictly and requires at least one letter', () => {
    expect(CUSTOM_EMOJI_NAME_RE.test('yay-fox')).toBe(true)
    expect(CUSTOM_EMOJI_NAME_RE.test('a1')).toBe(true)
    expect(CUSTOM_EMOJI_NAME_RE.test('30')).toBe(false)
    expect(CUSTOM_EMOJI_NAME_RE.test('12-34')).toBe(false)
    expect(CUSTOM_EMOJI_NAME_RE.test('-bad')).toBe(false)
    expect(CUSTOM_EMOJI_NAME_RE.test('bad-')).toBe(false)
    expect(CUSTOM_EMOJI_NAME_RE.test('Bad')).toBe(false)
    expect(CUSTOM_EMOJI_NAME_RE.test('a'.repeat(33))).toBe(false)
  })

  it('selects animated vs still URL safely and rejects external URLs', () => {
    expect(customEmojiUrl(FOX, false)).toBe(FOX.url)
    expect(customEmojiUrl(FOX, true)).toBe(FOX.stillUrl)
    expect(customEmojiUrl({ ...FOX, url: 'https://evil.example/x.gif' }, false)).toBe('')
  })

  it('replaces active :name: outside code blocks, leaves removed names as text, and ignores XSS', () => {
    const map = new Map([['yay-fox', FOX]])
    const out = applyCustomEmojiToHTML('<p>Go :yay-fox: and :gone: <code>:yay-fox:</code></p>', map, false)
    expect(out).toContain(`src="${FOX.url}"`)
    expect(out).toContain(':gone:')
    expect(out).toContain('<code>:yay-fox:</code>')

    const xss = applyCustomEmojiToHTML('<p>&lt;script&gt;alert(1)&lt;/script&gt; :yay-fox:</p>', map, false)
    expect(xss).not.toContain('<script>')
    expect(xss).toContain('&lt;script&gt;')

    // No letter or digit directly before opening colon or after closing colon
    const bounded = applyCustomEmojiToHTML('<p>10:yay-fox:45 a:yay-fox: :yay-fox:b (:yay-fox:)</p>', map, false)
    expect((bounded.match(/class="cm-custom-emoji-inline"/g) ?? []).length).toBe(1)
    expect(bounded).toContain('10:yay-fox:45')
    expect(bounded).toContain('a:yay-fox:')
    expect(bounded).toContain(':yay-fox:b')
  })

  it('handles 200 repeated :name: tokens with identical URL and lazy decoding', () => {
    const map = new Map([['yay-fox', FOX]])
    const html = '<p>' + ':yay-fox: '.repeat(200) + '</p>'
    const out = applyCustomEmojiToHTML(html, map, false)
    const count = (out.match(/class="cm-custom-emoji-inline"/g) ?? []).length
    expect(count).toBe(200)
    expect(out).toContain('loading="lazy"')
  })

  it('parses standalone 1-to-5 mixed Unicode and custom emoji messages', () => {
    const map = new Map([['yay-fox', FOX]])
    expect(parseStandaloneMixedEmoji(':yay-fox:', map)?.length).toBe(1)
    expect(parseStandaloneMixedEmoji('🎉 :yay-fox:', map)?.length).toBe(2)
    expect(parseStandaloneMixedEmoji(':gone:', map)).toBeNull()
    expect(parseStandaloneMixedEmoji('hi :yay-fox:', map)).toBeNull()
    expect(parseStandaloneMixedEmoji(':yay-fox:'.repeat(6), map)).toBeNull()
  })

  it('refuses oversized GIFs with a plain sentence naming 256 KB', async () => {
    const bigGif = new File([new Uint8Array(CUSTOM_EMOJI_MAX_BYTES + 1)], 'huge.gif', { type: 'image/gif' })
    const res = await prepareCustomEmojiFile(bigGif)
    expect('error' in res && res.error).toContain('256 KB')

    const svg = new File(['<svg></svg>'], 'bad.svg', { type: 'image/svg+xml' })
    const svgRes = await prepareCustomEmojiFile(svg)
    expect('error' in svgRes).toBe(true)
  })

  it('keeps PNG encoding (preserving transparency) when resizing a large PNG', async () => {
    const origBitmap = (globalThis as Record<string, unknown>).createImageBitmap
    const origGetCtx = HTMLCanvasElement.prototype.getContext
    const origToBlob = HTMLCanvasElement.prototype.toBlob
    const seenTypes: string[] = []
    ;(globalThis as Record<string, unknown>).createImageBitmap = async () => ({
      width: 600,
      height: 600,
      close() {},
    })
    HTMLCanvasElement.prototype.getContext = function () {
      return { clearRect() {}, drawImage() {} } as unknown as CanvasRenderingContext2D
    } as unknown as typeof HTMLCanvasElement.prototype.getContext
    HTMLCanvasElement.prototype.toBlob = function (cb, type) {
      seenTypes.push(type ?? '')
      cb(new Blob([new Uint8Array(100)], { type: type ?? 'image/png' }))
    }
    try {
      const bigPng = new File([new Uint8Array(2000)], 'sticker.png', { type: 'image/png' })
      const res = await prepareCustomEmojiFile(bigPng)
      expect('file' in res).toBe(true)
      if ('file' in res) {
        expect(res.file.type).toBe('image/png')
        expect(res.file.name.endsWith('.png')).toBe(true)
      }
      expect(seenTypes).toEqual(['image/png'])
    } finally {
      ;(globalThis as Record<string, unknown>).createImageBitmap = origBitmap
      HTMLCanvasElement.prototype.getContext = origGetCtx
      HTMLCanvasElement.prototype.toBlob = origToBlob
    }
  })

  it('rejects alphanumeric-bounded shortcodes in standalone jumbo parsing too', () => {
    const map = new Map([['yay-fox', FOX]])
    expect(parseStandaloneMixedEmoji('10:yay-fox:45', map)).toBeNull()
    expect(parseStandaloneMixedEmoji('a:yay-fox:', map)).toBeNull()
  })

  it('drops an older out-of-order fetch response when a newer force fetch finishes first', async () => {
    const oldList: CustomEmoji[] = [{ ...FOX, name: 'old-one' }]
    const newList: CustomEmoji[] = [{ ...FOX, name: 'new-one' }]
    let resolveFirst!: (v: { policy: 'members'; canAdd: true; canManage: true; emojis: CustomEmoji[] }) => void
    let resolveSecond!: (v: { policy: 'members'; canAdd: true; canManage: true; emojis: CustomEmoji[] }) => void
    const spy = vi.spyOn(api, 'listCustomEmoji')
      .mockImplementationOnce(() => new Promise((r) => { resolveFirst = r }))
      .mockImplementationOnce(() => new Promise((r) => { resolveSecond = r }))

    const p1 = loadCustomEmoji('s1', true)
    const p2 = loadCustomEmoji('s1', true)
    resolveSecond({ policy: 'members', canAdd: true, canManage: true, emojis: newList })
    await p2
    resolveFirst({ policy: 'members', canAdd: true, canManage: true, emojis: oldList })
    await p1

    expect(spy).toHaveBeenCalledTimes(2)
    expect(customEmojiListForServer('s1').map((e) => e.name)).toEqual(['new-one'])
    spy.mockRestore()
  })

  it('refetches previously loaded servers after invalidateCustomEmojiCache without clearing existing cache prematurely', async () => {
    setCustomEmojiCache('s2', [FOX])
    const spy = vi.spyOn(api, 'listCustomEmoji').mockResolvedValue({
      policy: 'members', canAdd: true, canManage: true, emojis: [{ ...FOX, name: 'reloaded' }],
    })
    const mod = await import('./customEmoji')
    expect(typeof (mod as Record<string, unknown>).invalidateCustomEmojiCache).toBe('function')
    ;(mod as unknown as { invalidateCustomEmojiCache: () => void }).invalidateCustomEmojiCache()
    // Existing list stays visible while stale so UI does not flicker
    expect(customEmojiListForServer('s2').map((e) => e.name)).toEqual(['yay-fox'])
    await loadCustomEmoji('s2')
    expect(spy).toHaveBeenCalledTimes(1)
    expect(customEmojiListForServer('s2').map((e) => e.name)).toEqual(['reloaded'])
    spy.mockRestore()
  })
})
