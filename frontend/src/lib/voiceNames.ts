// Room name matching for spoken messages ("Did you mean ...?").
// Never replaces anything automatically; returns user-clickable suggestions.

export interface VoiceNameCandidate {
  displayName: string
  handle: string // mention token without leading @ (e.g. "Scout" or "scout-1")
}

export interface VoiceNameSuggestion {
  id: string
  original: string
  replacement: string // e.g. "@Scout"
  displayName: string
  start: number
  end: number
}

function normalizeToken(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9]/g, '')
}

function levenshtein(a: string, b: string): number {
  if (a === b) return 0
  if (!a.length) return b.length
  if (!b.length) return a.length
  const prev = new Array<number>(b.length + 1)
  const curr = new Array<number>(b.length + 1)
  for (let j = 0; j <= b.length; j++) prev[j] = j
  for (let i = 1; i <= a.length; i++) {
    curr[0] = i
    for (let j = 1; j <= b.length; j++) {
      const cost = a[i - 1] === b[j - 1] ? 0 : 1
      curr[j] = Math.min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + cost)
    }
    for (let j = 0; j <= b.length; j++) prev[j] = curr[j]
  }
  return prev[b.length]
}

// Common English words we should not confuse with short names via fuzzy match.
const COMMON_WORDS = new Set([
  'about', 'after', 'again', 'could', 'every', 'first', 'found', 'great',
  'hello', 'here', 'house', 'just', 'know', 'later', 'make', 'more', 'need',
  'never', 'other', 'place', 'please', 'right', 'round', 'should', 'small',
  'some', 'start', 'still', 'table', 'thank', 'that', 'their', 'there',
  'these', 'they', 'thing', 'think', 'this', 'those', 'three', 'today',
  'under', 'water', 'where', 'which', 'while', 'white', 'words', 'world',
  'would', 'write', 'your',
])

export function findVoiceNameSuggestions(
  text: string,
  candidates: VoiceNameCandidate[],
): VoiceNameSuggestion[] {
  if (!text.trim() || !candidates.length) return []

  // Deduplicate candidates by normalized handle/displayName.
  const seenHandles = new Set<string>()
  const cleanCandidates: { displayName: string; handle: string; normName: string; normFirst: string; normHandle: string }[] = []
  for (const c of candidates) {
    const handle = c.handle.trim().replace(/^@+/, '')
    const displayName = c.displayName.trim()
    if (!handle || !displayName) continue
    const key = handle.toLowerCase()
    if (seenHandles.has(key)) continue
    seenHandles.add(key)
    const firstWord = displayName.split(/\s+/)[0] ?? displayName
    cleanCandidates.push({
      displayName,
      handle,
      normName: normalizeToken(displayName),
      normFirst: normalizeToken(firstWord),
      normHandle: normalizeToken(handle),
    })
  }
  if (!cleanCandidates.length) return []

  const suggestions: VoiceNameSuggestion[] = []
  const usedTargets = new Set<string>()
  const wordRe = /(?<![A-Za-z0-9_@])[A-Za-z][A-Za-z0-9'-]{2,}/g
  let m: RegExpExecArray | null
  while ((m = wordRe.exec(text)) !== null) {
    const original = m[0]
    const start = m.index
    const end = start + original.length
    const norm = normalizeToken(original)
    if (norm.length < 3) continue

    let best: { cand: typeof cleanCandidates[number]; score: number } | null = null
    for (const cand of cleanCandidates) {
      const targets = [cand.normName, cand.normFirst, cand.normHandle].filter((t) => t.length >= 3)
      for (const target of targets) {
        if (norm === target) {
          // Exact match missing '@' (e.g., "scout" -> "@Scout").
          const score = 0
          if (!best || score < best.score) best = { cand, score }
          continue
        }
        if (COMMON_WORDS.has(norm)) continue
        const maxDist = target.length >= 6 && norm.length >= 5 ? 2 : target.length >= 4 && norm.length >= 4 ? 1 : 0
        if (maxDist === 0) continue
        if (Math.abs(norm.length - target.length) > maxDist) continue
        const d = levenshtein(norm, target)
        if (d > 0 && d <= maxDist) {
          // Require first letter match for distance 2 so we don't suggest wild replacements.
          if (d === 2 && norm[0] !== target[0]) continue
          if (!best || d < best.score) best = { cand, score: d }
        }
      }
    }

    if (best) {
      const replacement = '@' + best.cand.handle
      const dedupeKey = `${start}:${replacement.toLowerCase()}`
      if (!usedTargets.has(dedupeKey)) {
        usedTargets.add(dedupeKey)
        suggestions.push({
          id: `${start}-${best.cand.handle}`,
          original,
          replacement,
          displayName: best.cand.displayName,
          start,
          end,
        })
      }
    }
    if (suggestions.length >= 4) break
  }

  return suggestions
}

export function applyVoiceNameSuggestion(text: string, suggestion: VoiceNameSuggestion): string {
  if (
    suggestion.start >= 0 &&
    suggestion.end <= text.length &&
    text.slice(suggestion.start, suggestion.end) === suggestion.original
  ) {
    return text.slice(0, suggestion.start) + suggestion.replacement + text.slice(suggestion.end)
  }
  // Fallback if the user edited earlier characters before tapping the chip.
  const idx = text.indexOf(suggestion.original)
  if (idx >= 0) {
    return text.slice(0, idx) + suggestion.replacement + text.slice(idx + suggestion.original.length)
  }
  return text
}
