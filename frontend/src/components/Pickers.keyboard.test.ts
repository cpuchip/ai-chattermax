import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const emojiVue: string = readFileSync('src/components/EmojiPicker.vue', 'utf8')
const gifVue: string = readFileSync('src/components/GifPicker.vue', 'utf8')

function shortBlock(src: string): string {
  const m = /@media \(max-height: 540px\)\s*\{/.exec(src)
  if (!m) return ''
  const open = src.indexOf('{', m.index)
  let depth = 0
  for (let i = open; i < src.length; i++) {
    if (src[i] === '{') depth++
    else if (src[i] === '}' && --depth === 0) return src.slice(open + 1, i)
  }
  return ''
}

describe('Emoji and GIF pickers when the phone keyboard is open', () => {
  it('hides section labels and footer, keeps tabs on one row, and frees full viewport height for emoji rows', () => {
    const body = shortBlock(emojiVue)
    expect(body).toMatch(/\.cm-emoji-up[\s\S]*position:\s*fixed/)
    expect(body).toMatch(/\.cm-emoji-up[\s\S]*max-height:\s*calc\(100dvh\s*-\s*16px\)/)
    expect(body).toMatch(/\.cm-emoji-foot[\s\S]*display:\s*none/)
    expect(body).toMatch(/\.cm-emoji-section-label[\s\S]*display:\s*none/)
    expect(body).toMatch(/\.cm-emoji-tabs[\s\S]*flex-wrap:\s*nowrap/)
    expect(emojiVue.indexOf('@media (max-height: 540px)')).toBeGreaterThan(emojiVue.indexOf('.cm-emoji-foot {'))
  })

  it('gives the GIF picker the same short-viewport fixed guard', () => {
    const body = shortBlock(gifVue)
    expect(body).toMatch(/\.cm-gif-panel[\s\S]*position:\s*fixed/)
    expect(body).toMatch(/\.cm-gif-panel[\s\S]*max-height:\s*calc\(100dvh\s*-\s*16px\)/)
  })
})
