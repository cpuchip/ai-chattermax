import { describe, it, expect } from 'vitest'
import { findVoiceNameSuggestions, applyVoiceNameSuggestion } from './voiceNames'

describe('voiceNames — Did you mean suggestions', () => {
  const candidates = [
    { displayName: 'Scout', handle: 'Scout' },
    { displayName: 'Cora', handle: 'Cora' },
    { displayName: 'Helmsman', handle: 'helmsman' },
  ]

  it('suggests @handle for exact spoken name without auto-replacing', () => {
    const orig = 'scout please check the table'
    const suggestions = findVoiceNameSuggestions(orig, candidates)
    expect(suggestions).toHaveLength(1)
    expect(suggestions[0].replacement).toBe('@Scout')
    expect(suggestions[0].original).toBe('scout')
    // User taps the chip -> replaced cleanly.
    expect(applyVoiceNameSuggestion(orig, suggestions[0])).toBe('@Scout please check the table')
  })

  it('suggests close misheard spellings for agent names', () => {
    const suggestions = findVoiceNameSuggestions('scoot check with helmsmen', candidates)
    expect(suggestions.map((s) => s.replacement)).toEqual(['@Scout', '@helmsman'])
  })

  it('does not flag already-mentioned @names or common English words', () => {
    expect(findVoiceNameSuggestions('@Scout please move the round table', candidates)).toEqual([])
  })
})
