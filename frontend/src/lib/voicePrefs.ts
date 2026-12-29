// Per-person Hold-to-Talk preferences and local-only diagnostics.
// Diagnostics store counts and durations ONLY — never spoken words.

export interface VoiceStats {
  presses: number
  sentSpoken: number
  editedBeforeSend: number
  discarded: number
  over2sCount: number
  pressToToneMs: number[]
  releaseToWordsMs: number[]
}

const MAX_SAMPLES = 50
const AUTO_SEND_PREFIX = 'cm-voice-autosend:'
const APPROVED_PREFIX = 'cm-voice-approved:'
const STATS_PREFIX = 'cm-voice-stats:'

function safeGet(key: string): string | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage.getItem(key) : null
  } catch {
    return null
  }
}

function safeSet(key: string, val: string) {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem(key, val)
  } catch {
    /* ignore storage quota / private mode */
  }
}

function safeRemove(key: string) {
  try {
    if (typeof localStorage !== 'undefined') localStorage.removeItem(key)
  } catch {
    /* ignore */
  }
}

export function loadVoiceAutoSend(userId: string): boolean {
  if (!userId) return false
  return safeGet(AUTO_SEND_PREFIX + userId) === '1'
}

export function saveVoiceAutoSend(userId: string, enabled: boolean) {
  if (!userId) return
  safeSet(AUTO_SEND_PREFIX + userId, enabled ? '1' : '0')
}

export function isVoiceModelApproved(hash: string): boolean {
  if (!hash) return false
  return safeGet(APPROVED_PREFIX + hash) === '1'
}

export function saveVoiceModelApproved(hash: string, approved: boolean) {
  if (!hash) return
  if (approved) safeSet(APPROVED_PREFIX + hash, '1')
  else safeRemove(APPROVED_PREFIX + hash)
}

export function clearAllVoiceApprovals() {
  try {
    if (typeof localStorage === 'undefined') return
    const toRemove: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const k = localStorage.key(i)
      if (k && k.startsWith(APPROVED_PREFIX)) toRemove.push(k)
    }
    for (const k of toRemove) localStorage.removeItem(k)
  } catch {
    /* ignore */
  }
}

export function emptyVoiceStats(): VoiceStats {
  return {
    presses: 0,
    sentSpoken: 0,
    editedBeforeSend: 0,
    discarded: 0,
    over2sCount: 0,
    pressToToneMs: [],
    releaseToWordsMs: [],
  }
}

export function loadVoiceStats(userId: string): VoiceStats {
  if (!userId) return emptyVoiceStats()
  const raw = safeGet(STATS_PREFIX + userId)
  if (!raw) return emptyVoiceStats()
  try {
    const p = JSON.parse(raw) as Partial<VoiceStats>
    return {
      presses: typeof p.presses === 'number' && p.presses >= 0 ? Math.floor(p.presses) : 0,
      sentSpoken: typeof p.sentSpoken === 'number' && p.sentSpoken >= 0 ? Math.floor(p.sentSpoken) : 0,
      editedBeforeSend: typeof p.editedBeforeSend === 'number' && p.editedBeforeSend >= 0 ? Math.floor(p.editedBeforeSend) : 0,
      discarded: typeof p.discarded === 'number' && p.discarded >= 0 ? Math.floor(p.discarded) : 0,
      over2sCount: typeof p.over2sCount === 'number' && p.over2sCount >= 0 ? Math.floor(p.over2sCount) : 0,
      pressToToneMs: Array.isArray(p.pressToToneMs)
        ? p.pressToToneMs.filter((n): n is number => typeof n === 'number' && Number.isFinite(n) && n >= 0).slice(-MAX_SAMPLES)
        : [],
      releaseToWordsMs: Array.isArray(p.releaseToWordsMs)
        ? p.releaseToWordsMs.filter((n): n is number => typeof n === 'number' && Number.isFinite(n) && n >= 0).slice(-MAX_SAMPLES)
        : [],
    }
  } catch {
    return emptyVoiceStats()
  }
}

export function saveVoiceStats(userId: string, stats: VoiceStats) {
  if (!userId) return
  safeSet(STATS_PREFIX + userId, JSON.stringify({
    presses: stats.presses,
    sentSpoken: stats.sentSpoken,
    editedBeforeSend: stats.editedBeforeSend,
    discarded: stats.discarded,
    over2sCount: stats.over2sCount,
    pressToToneMs: stats.pressToToneMs.slice(-MAX_SAMPLES),
    releaseToWordsMs: stats.releaseToWordsMs.slice(-MAX_SAMPLES),
  }))
}

export function resetVoiceStats(userId: string): VoiceStats {
  const fresh = emptyVoiceStats()
  if (userId) safeRemove(STATS_PREFIX + userId)
  return fresh
}

export function recordVoicePress(userId: string, pressToToneMs?: number): VoiceStats {
  const s = loadVoiceStats(userId)
  s.presses += 1
  if (typeof pressToToneMs === 'number' && Number.isFinite(pressToToneMs) && pressToToneMs >= 0) {
    s.pressToToneMs = [...s.pressToToneMs, Math.round(pressToToneMs)].slice(-MAX_SAMPLES)
  }
  saveVoiceStats(userId, s)
  return s
}

export function recordVoiceTranscription(userId: string, releaseToWordsMs: number): VoiceStats {
  const s = loadVoiceStats(userId)
  if (Number.isFinite(releaseToWordsMs) && releaseToWordsMs >= 0) {
    const rounded = Math.round(releaseToWordsMs)
    s.releaseToWordsMs = [...s.releaseToWordsMs, rounded].slice(-MAX_SAMPLES)
    if (rounded > 2000) s.over2sCount += 1
  }
  saveVoiceStats(userId, s)
  return s
}

export function recordVoiceOutcome(userId: string, outcome: 'sent' | 'edited' | 'discarded'): VoiceStats {
  const s = loadVoiceStats(userId)
  if (outcome === 'sent') s.sentSpoken += 1
  else if (outcome === 'edited') {
    s.sentSpoken += 1
    s.editedBeforeSend += 1
  } else {
    s.discarded += 1
  }
  saveVoiceStats(userId, s)
  return s
}

export function medianOf(values: number[]): number | null {
  if (!values.length) return null
  const sorted = [...values].sort((a, b) => a - b)
  const mid = Math.floor(sorted.length / 2)
  return sorted.length % 2 ? sorted[mid] : Math.round((sorted[mid - 1] + sorted[mid]) / 2)
}

export function summarizeVoiceStats(stats: VoiceStats): string {
  const toneMed = medianOf(stats.pressToToneMs)
  const wordsMed = medianOf(stats.releaseToWordsMs)
  const wordsMax = stats.releaseToWordsMs.length ? Math.max(...stats.releaseToWordsMs) : null
  return [
    `Voice presses: ${stats.presses}`,
    `Sent spoken: ${stats.sentSpoken} (edited before send: ${stats.editedBeforeSend})`,
    `Discarded: ${stats.discarded}`,
    `Press to tone: ${toneMed !== null ? `${toneMed} ms median` : 'no samples'}`,
    `Release to words: ${wordsMed !== null ? `${wordsMed} ms median, ${wordsMax} ms max` : 'no samples'}`,
    `Over 2 s: ${stats.over2sCount}`,
  ].join('\n')
}
