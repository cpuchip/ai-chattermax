import { describe, it, expect, beforeEach } from 'vitest'
import type { CustomEmoji } from '../api'
import {
  CUSTOM_EMOJI_MAX_BYTES,
  CUSTOM_EMOJI_NAME_RE,
  applyCustomEmojiToHTML,
  customEmojiUrl,
  parseStandaloneMixedEmoji,
  prepareCustomEmojiFile,
  resetCustomEmojiCache,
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

  it('matches backend shortcode regex strictly', () => {
    expect(CUSTOM_EMOJI_NAME_RE.test('yay-fox')).toBe(true)
    expect(CUSTOM_EMOJI_NAME_RE.test('a1')).toBe(true)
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
})
