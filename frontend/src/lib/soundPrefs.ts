// Per-person browser preference to silence all app tones and sound effects.
// Stored per user ID in localStorage so it survives reload without bleeding
// between people sharing a browser.

const SOUNDS_OFF_PREFIX = 'cm-sounds-off:'

let currentSoundsOff = false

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

export function loadSoundsOff(userId: string): boolean {
  if (!userId) return false
  return safeGet(SOUNDS_OFF_PREFIX + userId) === '1'
}

export function saveSoundsOff(userId: string, off: boolean): void {
  if (!userId) return
  safeSet(SOUNDS_OFF_PREFIX + userId, off ? '1' : '0')
}

export function areSoundsOff(): boolean {
  return currentSoundsOff
}

export function setSoundsOffState(off: boolean): void {
  currentSoundsOff = Boolean(off)
}
