import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const css: string = readFileSync('src/styles/ship.css', 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

// The body of the block that opens at `from`, braces balanced.
function blockAt(from: number): string {
  const open = css.indexOf('{', from)
  let depth = 0
  for (let i = open; i < css.length; i++) {
    if (css[i] === '{') depth++
    else if (css[i] === '}' && --depth === 0) return css.slice(open + 1, i)
  }
  return ''
}

function blocks(head: RegExp): string[] {
  return [...css.matchAll(head)].map((m) => blockAt(m.index ?? 0))
}

describe('the Bridge on a narrow screen', () => {
  const narrow = blocks(/@container \(max-width: 700px\)/g).join('\n')

  it('gives the scroll area to the grid', () => {
    const grid = /\.cm-bridge-grid\s*\{([^}]*)\}/.exec(narrow)?.[1] ?? ''
    expect(grid).toMatch(/overflow-y:\s*auto/)
  })

  it('never styles the container from its own query, which has no effect', () => {
    for (const body of blocks(/@container \(/g)) {
      expect(body).not.toMatch(/(^|[\s,}])\.cm-bridge\s*[,{]/)
    }
  })

  it('never lets one wide row push the column past the edge', () => {
    const all = [...css.matchAll(/\.cm-bridge-grid\s*\{([^}]*)\}/g)].map((m) => m[1]).join('\n')
    expect(all).toContain('grid-template-columns: minmax(0, 1fr)')
    expect(all).not.toMatch(/grid-template-columns:\s*1fr/)
  })

  it('disables scroll anchoring on the Bridge scrollers so growing the talk strip while holding never moves a short list up', () => {
    const gridAll = [...css.matchAll(/\.cm-bridge-grid\s*\{([^}]*)\}/g)].map((m) => m[1]).join('\n')
    const panelAll = [...css.matchAll(/\.cm-bridge-panel\s*\{([^}]*)\}/g)].map((m) => m[1]).join('\n')
    expect(gridAll).toMatch(/overflow-anchor:\s*none/)
    expect(panelAll).toMatch(/overflow-anchor:\s*none/)
  })
})
