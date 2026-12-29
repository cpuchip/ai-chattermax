// Auto-send countdown state machine for spoken messages.
// Enforces every "never sends by itself" guard and the 12-word limit.

export const VOICE_AUTO_SEND_MS = 4000
export const VOICE_AUTO_SEND_MAX_WORDS = 12

export type AutoSendBlockReason =
  | 'switch_off'
  | 'empty_text'
  | 'too_long'
  | 'tab_hidden'
  | 'window_unfocused'
  | 'iframe_focused'
  | 'wrong_channel'
  | 'suggestions_open'
  | 'offline'
  | 'existing_draft'
  | 'draft_changed'
  | 'visible_field_mismatch'
  | 'attachments_present'
  | 'reply_target'
  | 'slash_command'
  | 'no_user_activation'

export interface AutoSendCheckContext {
  autoSendEnabled: boolean
  spokenText: string
  tabHidden: boolean
  windowFocused: boolean
  iframeHasFocus: boolean
  activeChannelId: string
  targetChannelId: string
  hasSuggestions: boolean
  connected: boolean
  hadExistingDraft: boolean
  userActivated: boolean
  draftMatchesSpoken?: boolean
  visibleFieldMatchesSpoken?: boolean
  hasPendingAttachments?: boolean
  hasReplyTarget?: boolean
}

export function countSpokenWords(text: string): number {
  const trimmed = text.trim()
  if (!trimmed) return 0
  return trimmed.split(/\s+/).length
}

export function evaluateAutoSendEligibility(
  ctx: AutoSendCheckContext,
): { allowed: boolean; reason: AutoSendBlockReason | null } {
  if (!ctx.autoSendEnabled) return { allowed: false, reason: 'switch_off' }
  const trimmed = ctx.spokenText.trim()
  if (!trimmed) return { allowed: false, reason: 'empty_text' }
  if (trimmed.startsWith('/')) return { allowed: false, reason: 'slash_command' }
  if (countSpokenWords(trimmed) > VOICE_AUTO_SEND_MAX_WORDS) return { allowed: false, reason: 'too_long' }
  if (ctx.tabHidden) return { allowed: false, reason: 'tab_hidden' }
  if (ctx.iframeHasFocus) return { allowed: false, reason: 'iframe_focused' }
  if (!ctx.windowFocused) return { allowed: false, reason: 'window_unfocused' }
  if (!ctx.targetChannelId || ctx.activeChannelId !== ctx.targetChannelId) {
    return { allowed: false, reason: 'wrong_channel' }
  }
  if (ctx.hasSuggestions) return { allowed: false, reason: 'suggestions_open' }
  if (!ctx.connected) return { allowed: false, reason: 'offline' }
  if (ctx.hadExistingDraft) return { allowed: false, reason: 'existing_draft' }
  if (ctx.draftMatchesSpoken === false) return { allowed: false, reason: 'draft_changed' }
  if (ctx.visibleFieldMatchesSpoken === false) return { allowed: false, reason: 'visible_field_mismatch' }
  if (ctx.hasPendingAttachments) return { allowed: false, reason: 'attachments_present' }
  if (ctx.hasReplyTarget) return { allowed: false, reason: 'reply_target' }
  if (!ctx.userActivated) return { allowed: false, reason: 'no_user_activation' }
  return { allowed: true, reason: null }
}

export interface CountdownCallbacks {
  getContext: () => AutoSendCheckContext
  onTick: (remainingMs: number) => void
  onSend: () => void
  onStop: (reason: string) => void
  durationMs?: number
  tickMs?: number
}

/**
 * Single-use countdown for one transcribed utterance. Once stopped or sent, it
 * never restarts (returning to the tab, regaining focus, or reconnecting keeps
 * the words safely waiting in the field).
 */
export class VoiceCountdownController {
  private timer: ReturnType<typeof setInterval> | null = null
  private deadline = 0
  private active = false
  private finalized = false
  private readonly durationMs: number
  private readonly tickMs: number

  constructor(private readonly cb: CountdownCallbacks) {
    this.durationMs = cb.durationMs ?? VOICE_AUTO_SEND_MS
    this.tickMs = cb.tickMs ?? 100
  }

  get isActive(): boolean {
    return this.active
  }

  start(): { started: boolean; reason: AutoSendBlockReason | null } {
    if (this.finalized || this.active) {
      return { started: false, reason: null }
    }
    const check = evaluateAutoSendEligibility(this.cb.getContext())
    if (!check.allowed) {
      this.finalized = true
      return { started: false, reason: check.reason }
    }
    this.active = true
    this.deadline = Date.now() + this.durationMs
    this.cb.onTick(this.durationMs)
    this.timer = setInterval(() => this.tick(), this.tickMs)
    return { started: true, reason: null }
  }

  private tick() {
    if (!this.active || this.finalized) return
    const check = evaluateAutoSendEligibility(this.cb.getContext())
    if (!check.allowed) {
      this.stop(check.reason ?? 'guard')
      return
    }
    const remaining = this.deadline - Date.now()
    if (remaining <= 0) {
      this.fireSend()
      return
    }
    this.cb.onTick(remaining)
  }

  stop(reason: string) {
    if (!this.active) {
      this.finalized = true
      return
    }
    this.active = false
    this.finalized = true
    if (this.timer !== null) {
      clearInterval(this.timer)
      this.timer = null
    }
    this.cb.onStop(reason)
  }

  sendNow(): boolean {
    if (this.finalized) return false
    const check = evaluateAutoSendEligibility(this.cb.getContext())
    // Manual "Send now" / Enter can still send even if countdown was stopped,
    // as long as the caller invokes their normal send path; inside the
    // countdown controller we only fire if active and not finalized.
    if (!this.active || check.reason === 'offline' || check.reason === 'empty_text') {
      return false
    }
    this.fireSend()
    return true
  }

  private fireSend() {
    if (this.finalized) return
    this.active = false
    this.finalized = true
    if (this.timer !== null) {
      clearInterval(this.timer)
      this.timer = null
    }
    this.cb.onSend()
  }
}
