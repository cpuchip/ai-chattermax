import { describe, expect, it } from 'vitest'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'

const vue: string = readFileSync('src/components/SettingsView.vue', 'utf8')

describe('SettingsView selects on narrow screens', () => {
  it('caps every width:auto select so long room or campaign names cannot overflow the phone width', () => {
    const matches = [...vue.matchAll(/<select\b[^>]*style="[^"]*width:\s*auto[^"]*"[^>]*>/g)]
    expect(matches.length).toBeGreaterThanOrEqual(4)
    for (const m of matches) {
      const tag = m[0]
      expect(tag).toMatch(/max-width:\s*100%/)
      expect(tag).toMatch(/min-width:\s*0/)
    }
  })
})
