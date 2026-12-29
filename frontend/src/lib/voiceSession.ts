// Tab-wide reactive Hold-to-Talk session coordinator.
// Ensures at most one microphone stream and one speech worker exist across
// rooms and threads, enforces zero-leak shutoff on every interruption, guards
// beforeunload while transcribing, and drives the optional 4 s auto-send
// countdown with every safety guard.

import { reactive, watch } from 'vue'
import { state, actions } from '../store'
import {
  isVoiceModelApproved,
  saveVoiceModelApproved,
  recordVoicePress,
  recordVoiceTranscription,
} from './voicePrefs'
import {
  findVoiceNameSuggestions,
  applyVoiceNameSuggestion,
  type VoiceNameCandidate,
  type VoiceNameSuggestion,
} from './voiceNames'
import {
  VoiceCountdownController,
  type AutoSendCheckContext,
} from './voiceCountdown'
import {
  VoiceController,
  createBrowserVoiceEnv,
  type VoiceEnvironment,
  type VoicePhase,
  type VoicePressTarget,
} from './voiceRecorder'

export interface VoiceSessionState {
  phase: VoicePhase
  statusText: string
  warnSecondsLeft: number
  needsConsent: boolean
  downloadingModel: boolean
  consentError: string
  errorText: string
  canRetry: boolean
  nothingHeardNotice: boolean
  targetChannelId: string
  targetThreadRootId: string
  suggestions: VoiceNameSuggestion[]
  suggestionsChannelId: string
  suggestionsThreadRootId: string
  countdownActive: boolean
  countdownRemainingMs: number
  countdownChannelId: string
  countdownThreadRootId: string
}

export const voiceState = reactive<VoiceSessionState>({
  phase: 'idle',
  statusText: '',
  warnSecondsLeft: 0,
  needsConsent: false,
  downloadingModel: false,
  consentError: '',
  errorText: '',
  canRetry: false,
  nothingHeardNotice: false,
  targetChannelId: '',
  targetThreadRootId: '',
  suggestions: [],
  suggestionsChannelId: '',
  suggestionsThreadRootId: '',
  countdownActive: false,
  countdownRemainingMs: 0,
  countdownChannelId: '',
  countdownThreadRootId: '',
})

let controller: VoiceController | null = null
let countdown: VoiceCountdownController | null = null
let windowBlurred = false
let globalListenersAttached = false
let watchersAttached = false
let nothingHeardTimer: ReturnType<typeof setTimeout> | null = null
let customEnv: VoiceEnvironment | null = null
let countdownSendFn: (() => void) | null = null

function assetBaseUrl(): string {
  if (!state.voiceEnabled || !state.voiceHash) return ''
  return `/api/voice/${state.voiceHash}`
}

function currentActiveChannel(): string {
  return state.currentDMId || state.currentRoomId || ''
}

function currentActiveThreadRoot(): string {
  return state.activeThread?.rootId || ''
}

function isIframeFocused(): boolean {
  if (typeof document === 'undefined') return false
  return document.activeElement?.tagName === 'IFRAME'
}

function isWindowFocused(): boolean {
  if (typeof document === 'undefined') return true
  if (windowBlurred) return false
  if (typeof document.hasFocus === 'function') return document.hasFocus()
  return true
}

function collectRoomCandidates(channelId: string): VoiceNameCandidate[] {
  const out: VoiceNameCandidate[] = []
  for (const p of state.personas) {
    out.push({ displayName: p.displayName, handle: p.slug || p.displayName })
  }
  for (const m of state.registry) {
    out.push({ displayName: m.displayName, handle: m.displayName })
    for (const p of m.personas ?? []) {
      out.push({ displayName: p.displayName, handle: p.slug || p.displayName })
    }
  }
  for (const part of state.roster[channelId] ?? []) {
    out.push({ displayName: part.name, handle: part.name })
  }
  for (const c of state.cast[channelId] ?? []) {
    out.push({ displayName: c.displayName, handle: c.displayName })
  }
  return out
}

function handleBeforeUnload(e: BeforeUnloadEvent) {
  if (voiceState.phase === 'transcribing') {
    e.preventDefault()
    e.returnValue = 'Your words are still being written down. Leave anyway?'
  }
}

function syncBeforeUnload() {
  if (typeof window === 'undefined') return
  window.removeEventListener('beforeunload', handleBeforeUnload)
  if (voiceState.phase === 'transcribing') {
    window.addEventListener('beforeunload', handleBeforeUnload)
  }
}

function handleVisibilityChange() {
  if (typeof document !== 'undefined' && document.hidden) {
    controller?.interruptHold(false)
    stopCountdown('tab_hidden')
  }
}

function handleWindowBlur() {
  windowBlurred = true
  controller?.interruptHold(false)
  stopCountdown('window_blur')
}

function handleWindowFocus() {
  windowBlurred = false
}

function handleGlobalKeydown(e: KeyboardEvent) {
  if (!voiceState.countdownActive) return
  if (e.key === 'Enter' && !e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey) {
    e.preventDefault()
    sendCountdownNow()
    return
  }
  if (e.key === 'Escape' || e.key === 'b' || e.key === 'B') {
    e.preventDefault()
  }
  stopCountdown(`key:${e.key}`)
}

function handleGlobalPointerDown(e: PointerEvent) {
  if (!voiceState.countdownActive) return
  const target = e.target as HTMLElement | null
  if (target?.closest?.('[data-voice-send-now]')) return
  stopCountdown('pointer')
}

function ensureGlobalListeners() {
  if (!globalListenersAttached && typeof window !== 'undefined' && typeof document !== 'undefined') {
    globalListenersAttached = true
    document.addEventListener('visibilitychange', handleVisibilityChange)
    window.addEventListener('blur', handleWindowBlur)
    window.addEventListener('focus', handleWindowFocus)
    window.addEventListener('keydown', handleGlobalKeydown, true)
    window.addEventListener('pointerdown', handleGlobalPointerDown, true)
  }
  if (!watchersAttached) {
    watchersAttached = true
    watch(() => state.connected, (ok) => {
      if (!ok) {
        controller?.interruptHold(false)
        stopCountdown('offline')
      }
    })
    watch(
      () => `${currentActiveChannel()}|${currentActiveThreadRoot()}`,
      () => {
        if (controller && (controller.isHolding || voiceState.phase === 'opening' || voiceState.phase === 'trailing')) {
          controller.interruptHold(false)
        }
        if (voiceState.countdownActive) {
          stopCountdown('channel_changed')
        }
      },
    )
    watch(() => state.voiceAutoSend, (on) => {
      if (!on && voiceState.countdownActive) {
        stopCountdown('switch_off')
      }
    })
  }
}

function ensureController(): VoiceController {
  ensureGlobalListeners()
  if (controller) return controller
  controller = new VoiceController(
    assetBaseUrl,
    {
      onPhaseChange(phase, detail) {
        voiceState.phase = phase
        voiceState.statusText = detail ?? ''
        if (phase !== 'listening') voiceState.warnSecondsLeft = 0
        if (phase !== 'error') {
          voiceState.errorText = ''
          voiceState.canRetry = false
        }
        syncBeforeUnload()
      },
      onWarnSoon(secondsLeft) {
        voiceState.warnSecondsLeft = secondsLeft
      },
      onTranscript(ev) {
        voiceState.warnSecondsLeft = 0
        if (state.me) {
          recordVoicePress(state.me.id, ev.pressToToneMs ?? undefined)
          recordVoiceTranscription(state.me.id, ev.releaseToWordsMs)
        }
        const text = ev.text.trim()
        if (!text) {
          voiceState.nothingHeardNotice = true
          if (nothingHeardTimer) clearTimeout(nothingHeardTimer)
          nothingHeardTimer = setTimeout(() => {
            voiceState.nothingHeardNotice = false
            nothingHeardTimer = null
          }, 3000)
          return
        }

        actions.appendSpokenDraft(ev.target.channelId, text, ev.target.threadRootId)

        // Compute name correction suggestions ("Did you mean ...?").
        const suggestions = findVoiceNameSuggestions(text, collectRoomCandidates(ev.target.channelId))
        if (suggestions.length) {
          voiceState.suggestions = suggestions
          voiceState.suggestionsChannelId = ev.target.channelId
          voiceState.suggestionsThreadRootId = ev.target.threadRootId || ''
        } else {
          clearSuggestions()
        }

        // Auto-send countdown only starts when NOT interrupted and all guards pass.
        if (!ev.interrupted) {
          maybeStartCountdown(ev.target, text, suggestions.length > 0)
        }
      },
      onError(ev) {
        voiceState.errorText = ev.message
        voiceState.canRetry = ev.canRetry
        syncBeforeUnload()
      },
    },
    customEnv ?? createBrowserVoiceEnv(),
  )
  return controller
}

function maybeStartCountdown(target: VoicePressTarget, spokenText: string, hasSuggestions: boolean) {
  stopCountdown('replaced')
  const targetKey = target.threadRootId ? `${target.channelId}|${target.threadRootId}` : target.channelId
  const getCtx = (): AutoSendCheckContext => {
    const activeKey = currentActiveThreadRoot()
      ? `${currentActiveChannel()}|${currentActiveThreadRoot()}`
      : currentActiveChannel()
    return {
      autoSendEnabled: state.voiceAutoSend,
      spokenText,
      tabHidden: typeof document !== 'undefined' ? document.hidden : false,
      windowFocused: isWindowFocused(),
      iframeHasFocus: isIframeFocused(),
      activeChannelId: activeKey,
      targetChannelId: targetKey,
      hasSuggestions: hasSuggestions || voiceState.suggestions.length > 0,
      connected: state.connected,
      hadExistingDraft: target.hadExistingDraft,
      userActivated: target.userActivated,
    }
  }

  const doSend = () => {
    voiceState.countdownActive = false
    voiceState.countdownRemainingMs = 0
    if (target.threadRootId) {
      const body = state.threadDrafts[target.threadRootId] ?? ''
      if (!body.trim()) return
      actions.sendThreadReply(target.channelId, target.threadRootId, body, { spoken: true })
      delete state.threadDrafts[target.threadRootId]
      actions.persistThreadDraft(target.threadRootId)
      state.composerSyncSeq += 1
    } else {
      const body = state.drafts[target.channelId] ?? ''
      if (!body.trim()) return
      const atts = (state.pendingAttachments[target.channelId] ?? []).map((a) => a.id)
      actions.send(body, atts.length ? atts : undefined, undefined, { spoken: true })
      delete state.drafts[target.channelId]
      delete state.pendingAttachments[target.channelId]
      actions.persistChannelDraft(target.channelId)
      state.composerSyncSeq += 1
    }
  }
  countdownSendFn = doSend

  countdown = new VoiceCountdownController({
    getContext: getCtx,
    onTick(remainingMs) {
      voiceState.countdownActive = true
      voiceState.countdownRemainingMs = remainingMs
      voiceState.countdownChannelId = target.channelId
      voiceState.countdownThreadRootId = target.threadRootId || ''
    },
    onSend() {
      countdown = null
      countdownSendFn = null
      doSend()
    },
    onStop() {
      voiceState.countdownActive = false
      voiceState.countdownRemainingMs = 0
      countdown = null
      countdownSendFn = null
    },
  })

  const res = countdown.start()
  if (!res.started) {
    countdown = null
    countdownSendFn = null
  }
}

export function stopCountdown(reason = 'user') {
  if (countdown) {
    countdown.stop(reason)
  }
  voiceState.countdownActive = false
  voiceState.countdownRemainingMs = 0
  countdown = null
  countdownSendFn = null
}

export function sendCountdownNow() {
  if (countdown) {
    countdown.sendNow()
  } else if (countdownSendFn) {
    const fn = countdownSendFn
    countdownSendFn = null
    fn()
  }
}

export function clearSuggestions() {
  voiceState.suggestions = []
  voiceState.suggestionsChannelId = ''
  voiceState.suggestionsThreadRootId = ''
}

export function applySuggestion(id: string) {
  const s = voiceState.suggestions.find((x) => x.id === id)
  if (!s) return
  stopCountdown('suggestion_tap')
  const ch = voiceState.suggestionsChannelId
  const threadRootId = voiceState.suggestionsThreadRootId
  if (threadRootId) {
    const prev = state.threadDrafts[threadRootId] ?? ''
    state.threadDrafts[threadRootId] = applyVoiceNameSuggestion(prev, s)
    actions.persistThreadDraft(threadRootId)
  } else if (ch) {
    const prev = state.drafts[ch] ?? ''
    state.drafts[ch] = applyVoiceNameSuggestion(prev, s)
    actions.persistChannelDraft(ch)
  }
  state.composerSyncSeq += 1
  voiceState.suggestions = voiceState.suggestions.filter((x) => x.id !== id)
}

export function beginVoiceHold(opts: {
  channelId: string
  threadRootId?: string
  existingDraftText: string
  userActivated?: boolean
}) {
  if (!state.voiceEnabled || !state.voiceHash) return
  stopCountdown('new_press')
  voiceState.nothingHeardNotice = false
  voiceState.consentError = ''

  // First press never records: asks with the exact download size first.
  if (!isVoiceModelApproved(state.voiceHash)) {
    voiceState.needsConsent = true
    voiceState.targetChannelId = opts.channelId
    voiceState.targetThreadRootId = opts.threadRootId || ''
    return
  }

  voiceState.needsConsent = false
  voiceState.targetChannelId = opts.channelId
  voiceState.targetThreadRootId = opts.threadRootId || ''
  const navActivation =
    typeof navigator !== 'undefined' && 'userActivation' in navigator
      ? Boolean((navigator as Navigator & { userActivation?: { isActive?: boolean } }).userActivation?.isActive)
      : true
  const userActivated = opts.userActivated !== undefined ? opts.userActivated : navActivation

  const hasPendingAtts = !opts.threadRootId && (state.pendingAttachments[opts.channelId]?.length ?? 0) > 0
  ensureController().startHold({
    channelId: opts.channelId,
    threadRootId: opts.threadRootId,
    hadExistingDraft: Boolean(opts.existingDraftText.trim()) || hasPendingAtts,
    userActivated,
  })
}

export function endVoiceHold() {
  controller?.releaseHold()
}

export function cancelVoiceHold(discardAudio = false) {
  controller?.interruptHold(discardAudio)
}

export async function approveAndDownloadVoiceModel(): Promise<boolean> {
  if (!state.voiceEnabled || !state.voiceHash || voiceState.downloadingModel) return false
  voiceState.downloadingModel = true
  voiceState.consentError = ''
  try {
    await ensureController().warmModel()
    saveVoiceModelApproved(state.voiceHash, true)
    voiceState.needsConsent = false
    return true
  } catch (err) {
    voiceState.consentError = err instanceof Error ? err.message : 'Could not download voice files.'
    return false
  } finally {
    voiceState.downloadingModel = false
  }
}

export function dismissVoiceConsent() {
  voiceState.needsConsent = false
  voiceState.consentError = ''
}

export async function retryVoiceTranscription() {
  await controller?.retryTranscription()
}

export function dismissVoiceError() {
  controller?.dismissError()
  voiceState.errorText = ''
  voiceState.canRetry = false
}

export function isVoiceHolding(): boolean {
  return Boolean(controller?.isHolding)
}

export function resetVoiceSessionForTest(env?: VoiceEnvironment | null) {
  stopCountdown('reset')
  controller?.destroy()
  controller = null
  customEnv = env ?? null
  windowBlurred = false
  voiceState.phase = 'idle'
  voiceState.statusText = ''
  voiceState.warnSecondsLeft = 0
  voiceState.needsConsent = false
  voiceState.downloadingModel = false
  voiceState.consentError = ''
  voiceState.errorText = ''
  voiceState.canRetry = false
  voiceState.nothingHeardNotice = false
  voiceState.targetChannelId = ''
  voiceState.targetThreadRootId = ''
  clearSuggestions()
  syncBeforeUnload()
}
