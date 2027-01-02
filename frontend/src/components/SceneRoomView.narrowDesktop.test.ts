import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

describe('Scene room view width on narrow desktop windows (980 px)', () => {
  it('hides .cm-rosterpanel for .cm-app.has-scene below 1024px (starting at 861px) and narrows side columns so the viewport gets at least half of 980px', () => {
    // Must not wait until min-width: 1024px to hide the roster panel in scene view
    const oldWideOnly = /@media\s*\(\s*min-width:\s*1024px\s*\)\s*\{[^}]*\.cm-app\.has-scene:not\(\.has-picture\)/
    expect(oldWideOnly.test(css)).toBe(false)

    // Must hide roster panel starting at 861px (right above the 860px mobile drawer breakpoint)
    const sceneRule = /@media\s*\(\s*min-width:\s*861px\s*\)\s*\{[\s\S]*?\.cm-app\.has-scene:not\(\.has-picture\)\s+\.cm-rosterpanel\s*\{\s*display:\s*none;\s*\}/
    expect(sceneRule.test(css)).toBe(true)

    // Must narrow side columns in the 861..1120px range so the room viewport gets >= 50% of a 980px window (>= 490px)
    const narrowBlock = css.match(/@media\s*\(\s*min-width:\s*861px\s*\)\s+and\s*\(\s*max-width:\s*1120px\s*\)\s*\{[\s\S]*?\}\s*\}/)?.[0] ?? ''
    expect(narrowBlock).toContain('--ship-rail:')
    expect(narrowBlock).toContain('.cm-scene-body')
  })
})
