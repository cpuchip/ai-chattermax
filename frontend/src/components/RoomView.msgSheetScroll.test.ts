import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

describe('Message actions sheet on short screens', () => {
  it('bounds height with dvh and scrolls vertically when the keyboard is open or text is enlarged', () => {
    const rule = /\.cm-msg-sheet\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
    expect(rule).toMatch(/max-height:\s*calc\(100dvh\s*-/)
    expect(rule).toMatch(/overflow-y:\s*auto/)
  })
})
