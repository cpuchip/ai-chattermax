import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function shortBlock(src: string): string {
  const matches = [...src.matchAll(/@media \(max-height: 540px\)\s*\{/g)]
  return matches.map((m) => {
    const open = src.indexOf('{', m.index ?? 0)
    let depth = 0
    for (let i = open; i < src.length; i++) {
      if (src[i] === '{') depth++
      else if (src[i] === '}' && --depth === 0) return src.slice(open + 1, i)
    }
    return ''
  }).join('\n')
}

describe('Sidebar menu when the phone keyboard is open', () => {
  it('scrolls the whole sidebar as one instead of pinning the footer and shrinking the list', () => {
    const body = shortBlock(css)
    expect(body).toMatch(/\.cm-sidebar\s*\{[^}]*overflow-y:\s*auto/)
    expect(body).toMatch(/\.cm-nav-scroll\s*\{[^}]*flex:\s*none/)
    expect(body).toMatch(/\.cm-nav-scroll\s*\{[^}]*overflow:\s*visible/)
  })
})
