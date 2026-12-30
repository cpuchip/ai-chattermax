import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const emojiVue: string = readFileSync('src/components/EmojiPicker.vue', 'utf8')
const gifVue: string = readFileSync('src/components/GifPicker.vue', 'utf8')
const ceVue: string = readFileSync('src/components/CustomEmojiSettings.vue', 'utf8')
const picVue: string = readFileSync('src/components/PicturePanel.vue', 'utf8')

function minHeightOf(src: string, cls: string): number {
  const re = new RegExp(`${cls}\\s*\\{([^}]*)\\}`, 'g')
  let last = 0
  for (const m of src.matchAll(re)) {
    const hm = /min-height:\s*(\d+)px/.exec(m[1])
    if (hm) last = Number(hm[1])
  }
  return last
}

function fontSizeOf(src: string, cls: string): number {
  const re = new RegExp(`${cls}\\s*\\{([^}]*)\\}`, 'g')
  let last = 0
  for (const m of src.matchAll(re)) {
    const fm = /font-size:\s*(\d+(?:\.\d+)?)px/.exec(m[1])
    if (fm) last = Number(fm[1])
  }
  return last
}

describe('Phone touch targets (>= 44px) and non-zooming inputs (>= 16px)', () => {
  it('makes picker motion/clear, custom emoji remove, members, reactions, picture buttons, and small Talk button at least 44px tall', () => {
    expect(minHeightOf(emojiVue, '\\.cm-emoji-motion-btn')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(emojiVue, '\\.cm-emoji-clear')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(ceVue, '\\.cm-ce-rm')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-members-btn')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-react-btn')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-react-opt')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-chip')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-voice-btn-sm')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-bridge-pop-btn')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-bridge-reply-input')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-bridge-pop-item')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-att-orig,\\s*\\.cm-att-act')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(css, '\\.cm-about-card-tag')).toBeGreaterThanOrEqual(44)
    expect(minHeightOf(picVue, '\\.cm-pic-quiet')).toBeGreaterThanOrEqual(44)
    expect(picVue).toMatch(/\.cm-pic-zoom-btn,\s*\.cm-pic-close,\s*\.cm-pic-nav-btn\s*\{\s*min-width:\s*44px;\s*min-height:\s*44px;/)
    expect(picVue).toMatch(/\.cm-pic-mini-close\s*\{\s*width:\s*44px;\s*height:\s*44px;/)
    expect(picVue).toMatch(/\.cm-pic-pin::before\s*\{[^}]*inset:\s*-6px/)
  })

  it('keeps phone text inputs at 16px or larger so iOS Safari does not zoom on focus', () => {
    expect(fontSizeOf(gifVue, '\\.cm-gif-search')).toBeGreaterThanOrEqual(16)
    expect(fontSizeOf(css, '\\.cm-bridge-reply-input')).toBeGreaterThanOrEqual(16)
    expect(fontSizeOf(css, '\\.cm-bridge-talk-input')).toBeGreaterThanOrEqual(16)
    expect(fontSizeOf(css, '\\.cm-search-fitem \\.cm-field')).toBeGreaterThanOrEqual(16)
    expect(css).toMatch(/\.cm-field,\s*\.cm-select\s*\{\s*font-size:\s*16px;/)
  })
})
