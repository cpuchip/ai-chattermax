import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

describe('QuestionCard wrapping on narrow screens', () => {
  it('wraps long unbroken words in the stopped line', () => {
    const rule = /\.cm-qcard-stopped\s*\{([^}]*)\}/.exec(css)?.[1] ?? ''
    expect(rule).toMatch(/overflow-wrap:\s*anywhere/)
    expect(rule).toMatch(/word-break:\s*break-word/)
  })
})
