import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import {
  VOICE_AUTO_SEND_MS,
  VOICE_AUTO_SEND_MAX_WORDS,
  countSpokenWords,
  evaluateAutoSendEligibility,
  VoiceCountdownController,
  type AutoSendCheckContext,
} from './voiceCountdown'

function goodCtx(overrides: Partial<AutoSendCheckContext> = {}): AutoSendCheckContext {
  return {
    autoSendEnabled: true,
    spokenText: 'Please move the round table',
    tabHidden: false,
    windowFocused: true,
    iframeHasFocus: false,
    activeChannelId: 'room-1',
    targetChannelId: 'room-1',
    hasSuggestions: false,
    connected: true,
    hadExistingDraft: false,
    userActivated: true,
    ...overrides,
  }
}

describe('voiceCountdown — every never-auto-send guard and 12-word limit', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-29T00:00:00Z'))
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('allows 12 words and blocks 13 words', () => {
    const twelve = 'one two three four five six seven eight nine ten eleven twelve'
    const thirteen = `${twelve} thirteen`
    expect(countSpokenWords(twelve)).toBe(VOICE_AUTO_SEND_MAX_WORDS)
    expect(countSpokenWords(thirteen)).toBe(13)
    expect(evaluateAutoSendEligibility(goodCtx({ spokenText: twelve }))).toEqual({ allowed: true, reason: null })
    expect(evaluateAutoSendEligibility(goodCtx({ spokenText: thirteen }))).toEqual({ allowed: false, reason: 'too_long' })
  })

  it('blocks before start for every single guard condition', () => {
    expect(evaluateAutoSendEligibility(goodCtx({ autoSendEnabled: false })).reason).toBe('switch_off')
    expect(evaluateAutoSendEligibility(goodCtx({ spokenText: '   ' })).reason).toBe('empty_text')
    expect(evaluateAutoSendEligibility(goodCtx({ spokenText: '/roll 1d20' })).reason).toBe('slash_command')
    expect(evaluateAutoSendEligibility(goodCtx({ tabHidden: true })).reason).toBe('tab_hidden')
    expect(evaluateAutoSendEligibility(goodCtx({ windowFocused: false })).reason).toBe('window_unfocused')
    expect(evaluateAutoSendEligibility(goodCtx({ iframeHasFocus: true })).reason).toBe('iframe_focused')
    expect(evaluateAutoSendEligibility(goodCtx({ activeChannelId: 'room-2' })).reason).toBe('wrong_channel')
    expect(evaluateAutoSendEligibility(goodCtx({ hasSuggestions: true })).reason).toBe('suggestions_open')
    expect(evaluateAutoSendEligibility(goodCtx({ connected: false })).reason).toBe('offline')
    expect(evaluateAutoSendEligibility(goodCtx({ hadExistingDraft: true })).reason).toBe('existing_draft')
    expect(evaluateAutoSendEligibility(goodCtx({ userActivated: false })).reason).toBe('no_user_activation')
  })

  it('sends exactly once after 4 seconds when all guards stay good', () => {
    const onSend = vi.fn()
    const onStop = vi.fn()
    const ticks: number[] = []
    const ctrl = new VoiceCountdownController({
      getContext: () => goodCtx(),
      onTick: (ms) => ticks.push(ms),
      onSend,
      onStop,
    })

    expect(ctrl.start()).toEqual({ started: true, reason: null })
    vi.advanceTimersByTime(VOICE_AUTO_SEND_MS - 100)
    expect(onSend).not.toHaveBeenCalled()
    vi.advanceTimersByTime(200)
    expect(onSend).toHaveBeenCalledTimes(1)
    expect(onStop).not.toHaveBeenCalled()
    expect(ticks.length).toBeGreaterThan(5)

    // Calling sendNow() or start() afterwards never sends a second time.
    expect(ctrl.sendNow()).toBe(false)
    expect(ctrl.start().started).toBe(false)
    vi.advanceTimersByTime(10_000)
    expect(onSend).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['tab hidden at second 2', (c: AutoSendCheckContext) => { c.tabHidden = true }, (c: AutoSendCheckContext) => { c.tabHidden = false }],
    ['window blurred at second 2', (c: AutoSendCheckContext) => { c.windowFocused = false }, (c: AutoSendCheckContext) => { c.windowFocused = true }],
    ['iframe steals focus at second 2', (c: AutoSendCheckContext) => { c.iframeHasFocus = true }, (c: AutoSendCheckContext) => { c.iframeHasFocus = false }],
    ['switched room at second 2', (c: AutoSendCheckContext) => { c.activeChannelId = 'room-2' }, (c: AutoSendCheckContext) => { c.activeChannelId = 'room-1' }],
    ['offline at second 2', (c: AutoSendCheckContext) => { c.connected = false }, (c: AutoSendCheckContext) => { c.connected = true }],
    ['switch turned off at second 2', (c: AutoSendCheckContext) => { c.autoSendEnabled = false }, (c: AutoSendCheckContext) => { c.autoSendEnabled = true }],
  ])('stops for good on %s and never restarts when condition clears', (_label, trip, restore) => {
    const ctx = goodCtx()
    const onSend = vi.fn()
    const onStop = vi.fn()
    const ctrl = new VoiceCountdownController({
      getContext: () => ctx,
      onTick: () => {},
      onSend,
      onStop,
    })

    expect(ctrl.start().started).toBe(true)
    vi.advanceTimersByTime(2000)
    expect(ctrl.isActive).toBe(true)

    trip(ctx)
    vi.advanceTimersByTime(200)
    expect(ctrl.isActive).toBe(false)
    expect(onStop).toHaveBeenCalledTimes(1)

    // Restoring condition never resumes or sends.
    restore(ctx)
    vi.advanceTimersByTime(10_000)
    expect(onSend).not.toHaveBeenCalled()
    expect(ctrl.start().started).toBe(false)
  })

  it('stops for good on manual stop at second 1 and just before 4 s', () => {
    for (const stopAt of [1000, 3850]) {
      const onSend = vi.fn()
      const onStop = vi.fn()
      const ctrl = new VoiceCountdownController({
        getContext: () => goodCtx(),
        onTick: () => {},
        onSend,
        onStop,
      })
      expect(ctrl.start().started).toBe(true)
      vi.advanceTimersByTime(stopAt)
      ctrl.stop('Escape')
      expect(onStop).toHaveBeenCalledTimes(1)
      vi.advanceTimersByTime(5000)
      expect(onSend).not.toHaveBeenCalled()
    }
  })

  it('sendNow sends immediately and never fires again at deadline', () => {
    const onSend = vi.fn()
    const ctrl = new VoiceCountdownController({
      getContext: () => goodCtx(),
      onTick: () => {},
      onSend,
      onStop: () => {},
    })
    expect(ctrl.start().started).toBe(true)
    vi.advanceTimersByTime(1200)
    expect(ctrl.sendNow()).toBe(true)
    expect(onSend).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(5000)
    expect(onSend).toHaveBeenCalledTimes(1)
  })
})
