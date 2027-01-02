// Tab-wide reactive Hold-to-Talk session coordinator.
// Ensures at most one microphone stream and one speech worker exist across
// rooms and threads, enforces zero-leak shutoff on every interruption, guards
// beforeunload while transcribing, and drives the optional 4 s auto-send
// countdown with every safety guard.

import { reactive, watch } from 'vue'
import { state, actions, registerLogoutCleanup, registerChannelGoneCleanup, OFFLINE_SEND_NOTICE } from '../store'
import {
  isVoiceModelApproved,
  saveVoiceModelApproved,
  clearAllVoiceApprovals,
  loadVoiceAutoSend,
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
  clearAllVoiceCaches,
  pruneOldVoiceCaches,
  readBrowserUserActivation,
  type VoiceEnvironment,
  type VoicePhase,
  type VoicePressTarget,
  type VoiceReleaseInfo,
} from './voiceRecorder'

export interface VoiceComposerAdapter {
  /** Appends spoken words to the live visible composer field (preserving cursor), or queues until compositionend. Returns true if visible DOM field now holds the spoken words. */
  insertSpoken: (spokenText: string) => boolean
  /** Reads the live visible DOM textarea value and IME composition state. */
  getVisibleState: () => { value: string; composing: boolean } | null
  /** Clears the visible composer field after auto-send. */
  clearAfterSend: () => void
  /** Optional custom send hook (used by card-scoped talk panels on the Bridge). */
  sendSpoken?: () => boolean
}

const composerAdapters = new Map<string, VoiceComposerAdapter>()

function composerKey(channelId: string, threadRootId?: string, cardKey?: string): string {
  if (cardKey) return `${channelId}|card:${cardKey}`
  return threadRootId ? `${channelId}|${threadRootId}` : channelId
}

export function registerVoiceComposer(
  channelId: string,
  adapter: VoiceComposerAdapter,
  threadRootId?: string,
  cardKey?: string,
): () => void {
  const key = composerKey(channelId, threadRootId, cardKey)
  composerAdapters.set(key, adapter)
  return () => {
    if (composerAdapters.get(key) === adapter) {
      composerAdapters.delete(key)
    }
  }
}

export interface VoiceSessionState {
  phase: VoicePhase
  statusText: string
  warnSecondsLeft: number
  needsConsent: boolean
  downloadingModel: boolean
  downloadLoadedMB: number
  downloadTotalMB: number
  consentError: string
  errorText: string
  canRetry: boolean
  noticeText: string
  nothingHeardNotice: boolean
  targetChannelId: string
  targetThreadRootId: string
  targetCardKey: string
  suggestions: VoiceNameSuggestion[]
  suggestionsChannelId: string
  suggestionsThreadRootId: string
  suggestionsCardKey: string
  countdownActive: boolean
  countdownRemainingMs: number
  countdownChannelId: string
  countdownThreadRootId: string
  countdownCardKey: string
}

export const voiceState = reactive<VoiceSessionState>({
  phase: 'idle',
  statusText: '',
  warnSecondsLeft: 0,
  needsConsent: false,
  downloadingModel: false,
  downloadLoadedMB: 0,
  downloadTotalMB: 0,
  consentError: '',
  errorText: '',
  canRetry: false,
  noticeText: '',
  nothingHeardNotice: false,
  targetChannelId: '',
  targetThreadRootId: '',
  targetCardKey: '',
  suggestions: [],
  suggestionsChannelId: '',
  suggestionsThreadRootId: '',
  suggestionsCardKey: '',
  countdownActive: false,
  countdownRemainingMs: 0,
  countdownChannelId: '',
  countdownThreadRootId: '',
  countdownCardKey: '',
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

function showBriefNotice(msg: string) {
  voiceState.noticeText = msg
  voiceState.nothingHeardNotice = msg === 'Nothing heard.'
  if (nothingHeardTimer) clearTimeout(nothingHeardTimer)
  nothingHeardTimer = setTimeout(() => {
    voiceState.noticeText = ''
    voiceState.nothingHeardNotice = false
    nothingHeardTimer = null
  }, 3000)
}

function clearBriefNotice() {
  if (nothingHeardTimer) {
    clearTimeout(nothingHeardTimer)
    nothingHeardTimer = null
  }
  voiceState.noticeText = ''
  voiceState.nothingHeardNotice = false
}

function handleBeforeUnload(e: BeforeUnloadEvent) {
  if (voiceState.phase === 'transcribing' || controller?.isTranscribing) {
    e.preventDefault()
    e.returnValue = 'Your words are still being written down. Leave anyway?'
  }
}

function syncBeforeUnload() {
  if (typeof window === 'undefined') return
  window.removeEventListener('beforeunload', handleBeforeUnload)
  if (voiceState.phase === 'transcribing' || controller?.isTranscribing) {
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
    e.stopPropagation()
    e.stopImmediatePropagation()
    sendCountdownNow()
    return
  }
  if (e.key === 'Escape' || e.key === 'b' || e.key === 'B') {
    e.preventDefault()
    e.stopPropagation()
    e.stopImmediatePropagation()
  }
  stopCountdown(`key:${e.key}`)
}

function handleGlobalPointerDown(e: PointerEvent) {
  if (!voiceState.countdownActive) return
  const target = e.target as HTMLElement | null
  if (target?.closest?.('[data-voice-send-now]')) return
  stopCountdown('pointer')
}

function syncAutoSendFromStorage(): boolean {
  if (!state.me?.id) {
    state.voiceAutoSend = false
    return false
  }
  const latest = loadVoiceAutoSend(state.me.id)
  if (state.voiceAutoSend !== latest) {
    state.voiceAutoSend = latest
  }
  return latest
}

function handleStorageChange(e: StorageEvent) {
  if (!state.me?.id) return
  if (e.key === `cm-voice-autosend:${state.me.id}` || e.key === null) {
    const on = syncAutoSendFromStorage()
    if (!on && voiceState.countdownActive) {
      stopCountdown('switch_off_other_tab')
    }
  }
}

function ensureGlobalListeners() {
  if (!globalListenersAttached && typeof window !== 'undefined' && typeof document !== 'undefined') {
    globalListenersAttached = true
    document.addEventListener('visibilitychange', handleVisibilityChange)
    window.addEventListener('blur', handleWindowBlur)
    window.addEventListener('focus', handleWindowFocus)
    window.addEventListener('keydown', handleGlobalKeydown, true)
    window.addEventListener('pointerdown', handleGlobalPointerDown, true)
    window.addEventListener('storage', handleStorageChange)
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
      () => state.me?.id ?? '',
      (nextId, prevId) => {
        if (prevId && nextId !== prevId) {
          clearVoiceSessionOnLogout()
        }
      },
    )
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
    watch(
      () => state.activeVoiceCardKey,
      (nextKey, prevKey) => {
        if (nextKey === prevKey) return
        if (voiceState.targetCardKey && controller && (controller.isHolding || voiceState.phase === 'opening' || voiceState.phase === 'trailing')) {
          controller.interruptHold(false)
        }
        if (voiceState.countdownActive && voiceState.countdownCardKey && voiceState.countdownCardKey !== nextKey) {
          stopCountdown('card_changed')
        }
      },
    )
    watch(() => state.voiceAutoSend, (on) => {
      if (!on && voiceState.countdownActive) {
        stopCountdown('switch_off')
      }
    })
    watch(
      () => {
        const ch = voiceState.countdownChannelId
        if (!ch || voiceState.countdownThreadRootId) return ''
        return (state.pendingAttachments[ch] ?? []).map((a) => a.id).join(',')
      },
      (next, prev) => {
        if (voiceState.countdownActive && prev !== undefined && next !== prev) {
          stopCountdown('attachments_changed')
        }
      },
    )
    watch(
      () => (voiceState.countdownChannelId && !voiceState.countdownThreadRootId && state.replyTarget?.channel === voiceState.countdownChannelId ? state.replyTarget.id : ''),
      (next) => {
        if (voiceState.countdownActive && next) {
          stopCountdown('reply_target')
        }
      },
    )
    watch(
      () => [state.voiceEnabled, state.voiceHash] as const,
      ([enabled, hash]) => {
        if (!enabled) void clearAllVoiceCaches()
        else if (hash) void pruneOldVoiceCaches(hash)
      },
      { immediate: true },
    )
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
        if (phase === 'idle' && !controller?.hasRetryAudio) {
          voiceState.errorText = ''
          voiceState.canRetry = false
        }
        syncBeforeUnload()
      },
      onDownloadProgress(loadedBytes, totalBytes) {
        if (loadedBytes > 0) {
          voiceState.downloadLoadedMB = Math.round((loadedBytes / (1024 * 1024)) * 10) / 10
        }
        if (totalBytes > 0) {
          voiceState.downloadTotalMB = Math.max(1, Math.round(totalBytes / (1024 * 1024)))
        }
      },
      onWarnSoon(secondsLeft) {
        voiceState.warnSecondsLeft = secondsLeft
      },
      onNotice(message) {
        showBriefNotice(message)
      },
      onTranscript(ev) {
        voiceState.warnSecondsLeft = 0
        if (state.me) {
          recordVoicePress(state.me.id, ev.pressToToneMs ?? undefined)
          recordVoiceTranscription(state.me.id, ev.releaseToWordsMs)
        }
        const text = ev.text.trim()
        if (!text) {
          showBriefNotice('Nothing heard.')
          return
        }

        // Clear any prior retry error once no failed recordings remain.
        if (!controller?.hasRetryAudio) {
          voiceState.errorText = ''
          voiceState.canRetry = false
        }

        if (
          !ev.target.cardKey &&
          (state.closedPlace?.channelId === ev.target.channelId ||
            (!actions.isChannelLive(ev.target.channelId) && currentActiveChannel() !== ev.target.channelId))
        ) {
          actions.noteClosedPlaceDraft(ev.target.channelId, text, Boolean(ev.target.threadRootId))
          actions.noteClosedPlaceInFlight(
            ev.target.channelId,
            state.closedPlace?.kind === 'dm-deleted'
              ? 'Your spoken message was not sent because this conversation was deleted.'
              : "Your spoken message was not sent because you're no longer in this channel.",
          )
          return
        }

        const key = composerKey(ev.target.channelId, ev.target.threadRootId, ev.target.cardKey)
        const adapter = composerAdapters.get(key)
        const visBefore = adapter?.getVisibleState() ?? null
        const existingDraftNow = (
          visBefore
            ? visBefore.value
            : ev.target.cardKey
              ? (state.cardTalkDrafts[ev.target.cardKey] ?? '')
              : ev.target.threadRootId
                ? (state.threadDrafts[ev.target.threadRootId] ?? '')
                : (state.drafts[ev.target.channelId] ?? '')
        ).trim()
        const wasComposingBefore = Boolean(visBefore?.composing)
        const hadPendingAttsNow = !ev.target.cardKey && !ev.target.threadRootId && (state.pendingAttachments[ev.target.channelId]?.length ?? 0) > 0
        const hadReplyTargetNow = !ev.target.cardKey && !ev.target.threadRootId && Boolean(state.replyTarget && state.replyTarget.channel === ev.target.channelId)

        let appliedToVisibleField = false
        if (adapter) {
          appliedToVisibleField = adapter.insertSpoken(text)
        } else if (ev.target.cardKey) {
          actions.appendCardTalkDraft(ev.target.cardKey, text)
        } else {
          actions.appendSpokenDraft(ev.target.channelId, text, ev.target.threadRootId)
        }

        // Compute name correction suggestions ("Did you mean ...?").
        const suggestions = findVoiceNameSuggestions(text, collectRoomCandidates(ev.target.channelId))
        if (suggestions.length) {
          voiceState.suggestions = suggestions
          voiceState.suggestionsChannelId = ev.target.channelId
          voiceState.suggestionsThreadRootId = ev.target.threadRootId || ''
          voiceState.suggestionsCardKey = ev.target.cardKey || ''
        } else {
          clearSuggestions()
        }

        // Auto-send countdown only starts when NOT interrupted, NOT superseded
        // by a newer press, no recording is active, no draft/attachment/reply existed,
        // NOT mid-IME composition, and the words are visible in the live field.
        if (
          !ev.interrupted &&
          !ev.superseded &&
          !controller?.isRecording &&
          !ev.target.hadExistingDraft &&
          !existingDraftNow &&
          !wasComposingBefore &&
          !hadPendingAttsNow &&
          !hadReplyTargetNow &&
          appliedToVisibleField
        ) {
          maybeStartCountdown(ev.target, text, suggestions.length > 0)
        }
      },
      onError(ev) {
        // Keep a recoverable retry error card if a transient short-press error happened.
        if (!ev.canRetry && controller?.hasRetryAudio) {
          showBriefNotice(ev.message)
          return
        }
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
  const expectedSpoken = spokenText.trim()
  const targetKey = composerKey(target.channelId, target.threadRootId, target.cardKey)
  const getCurrentDraft = () =>
    target.cardKey
      ? (state.cardTalkDrafts[target.cardKey] ?? '')
      : target.threadRootId
        ? (state.threadDrafts[target.threadRootId] ?? '')
        : (state.drafts[target.channelId] ?? '')

  const checkVisibleFieldMatches = (): boolean => {
    const adapter = composerAdapters.get(targetKey)
    if (!adapter) return false
    const vis = adapter.getVisibleState()
    if (!vis || vis.composing) return false
    return vis.value.trim() === expectedSpoken
  }

  const getCtx = (): AutoSendCheckContext => {
    const activeKey = target.cardKey
      ? (state.activeVoiceCardKey ? composerKey(target.channelId, undefined, state.activeVoiceCardKey) : '')
      : currentActiveThreadRoot()
        ? `${currentActiveChannel()}|${currentActiveThreadRoot()}`
        : currentActiveChannel()
    const autoSendEnabled = syncAutoSendFromStorage()
    const currentDraft = getCurrentDraft()
    const hasPendingAttachments = !target.cardKey && !target.threadRootId && (state.pendingAttachments[target.channelId]?.length ?? 0) > 0
    const hasReplyTarget = !target.cardKey && !target.threadRootId && Boolean(state.replyTarget && state.replyTarget.channel === target.channelId)
    return {
      autoSendEnabled,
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
      draftMatchesSpoken: currentDraft.trim() === expectedSpoken,
      visibleFieldMatchesSpoken: checkVisibleFieldMatches(),
      hasPendingAttachments,
      hasReplyTarget,
    }
  }

  const doSend = (isManual = false) => {
    voiceState.countdownActive = false
    voiceState.countdownRemainingMs = 0
    if (!state.connected) {
      state.sendError = OFFLINE_SEND_NOTICE
      return
    }
    if (!target.cardKey) {
      const channelGone =
        state.closedPlace?.channelId === target.channelId ||
        currentActiveChannel() !== target.channelId ||
        (Boolean(target.threadRootId) &&
          (state.activeThread?.roomId !== target.channelId || state.activeThread?.rootId !== target.threadRootId))
      if (channelGone) {
        actions.noteClosedPlaceInFlight(
          target.channelId,
          state.closedPlace?.kind === 'dm-deleted'
            ? 'Your spoken message was not sent because this conversation was deleted.'
            : "Your spoken message was not sent because you're no longer in this channel.",
        )
        return
      }
    }
    if (!isManual) {
      // Re-check every invariant right at send time (another tab may have turned
      // auto-send off, or typed text / attachment / reply may have appeared,
      // or the visible field no longer shows the exact spoken words).
      if (!syncAutoSendFromStorage()) return
      if (!target.cardKey && !target.threadRootId) {
        if ((state.pendingAttachments[target.channelId]?.length ?? 0) > 0) return
        if (state.replyTarget && state.replyTarget.channel === target.channelId) return
      }
      if (getCurrentDraft().trim() !== expectedSpoken) return
      if (!checkVisibleFieldMatches()) return
    }
    const adapter = composerAdapters.get(targetKey)
    if (target.cardKey) {
      if (adapter?.sendSpoken) {
        adapter.sendSpoken()
      }
      return
    }
    if (target.threadRootId) {
      const body = state.threadDrafts[target.threadRootId] ?? ''
      if (!body.trim()) return
      actions.sendThreadReply(target.channelId, target.threadRootId, body, { spoken: true })
      delete state.threadDrafts[target.threadRootId]
      actions.persistThreadDraft(target.threadRootId)
      adapter?.clearAfterSend()
      state.composerSyncSeq += 1
    } else {
      const body = state.drafts[target.channelId] ?? ''
      if (!body.trim()) return
      const atts = (state.pendingAttachments[target.channelId]?.length ?? 0) > 0
        ? (state.pendingAttachments[target.channelId] ?? []).map((a) => a.id)
        : []
      actions.send(body, atts.length ? atts : undefined, undefined, { spoken: true })
      delete state.drafts[target.channelId]
      delete state.pendingAttachments[target.channelId]
      actions.persistChannelDraft(target.channelId)
      adapter?.clearAfterSend()
      state.composerSyncSeq += 1
    }
  }
  countdownSendFn = () => doSend(true)

  countdown = new VoiceCountdownController({
    getContext: getCtx,
    onTick(remainingMs) {
      voiceState.countdownActive = true
      voiceState.countdownRemainingMs = remainingMs
      voiceState.countdownChannelId = target.channelId
      voiceState.countdownThreadRootId = target.threadRootId || ''
      voiceState.countdownCardKey = target.cardKey || ''
    },
    onSend() {
      countdown = null
      countdownSendFn = null
      doSend(false)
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
    const manualSend = countdownSendFn
    countdown.stop('manual_send')
    if (manualSend) manualSend()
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
  voiceState.suggestionsCardKey = ''
}

export function applySuggestion(id: string) {
  const s = voiceState.suggestions.find((x) => x.id === id)
  if (!s) return
  stopCountdown('suggestion_tap')
  const ch = voiceState.suggestionsChannelId
  const threadRootId = voiceState.suggestionsThreadRootId
  const cardKey = voiceState.suggestionsCardKey
  if (cardKey) {
    const prev = state.cardTalkDrafts[cardKey] ?? ''
    state.cardTalkDrafts[cardKey] = applyVoiceNameSuggestion(prev, s)
    actions.persistCardTalkDraft(cardKey)
  } else if (threadRootId) {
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
  cardKey?: string
  existingDraftText: string
  eventTrusted?: boolean
  userActivated?: boolean
}) {
  if (!state.voiceEnabled || !state.voiceHash) return
  stopCountdown('new_press')
  clearBriefNotice()
  voiceState.consentError = ''

  // First press never records: asks with the exact download size first.
  if (!isVoiceModelApproved(state.voiceHash)) {
    voiceState.needsConsent = true
    voiceState.targetChannelId = opts.channelId
    voiceState.targetThreadRootId = opts.threadRootId || ''
    voiceState.targetCardKey = opts.cardKey || ''
    return
  }

  voiceState.needsConsent = false
  voiceState.targetChannelId = opts.channelId
  voiceState.targetThreadRootId = opts.threadRootId || ''
  voiceState.targetCardKey = opts.cardKey || ''
  // Record both press trust and press userActivation now: mouse/key holds longer
  // than ~5 s expire transient userActivation before release, while touch gestures
  // activate on pointerup. Both press and release must be trusted, and userActivation
  // must be active at either press or release.
  const pressTrusted =
    opts.eventTrusted !== undefined
      ? Boolean(opts.eventTrusted)
      : opts.userActivated !== undefined
        ? Boolean(opts.userActivated)
        : true
  const pressActivated =
    opts.userActivated !== undefined
      ? Boolean(opts.userActivated)
      : readBrowserUserActivation()

  const hasPendingAtts = !opts.cardKey && !opts.threadRootId && (state.pendingAttachments[opts.channelId]?.length ?? 0) > 0
  const hasReplyTarget = !opts.cardKey && !opts.threadRootId && Boolean(state.replyTarget && state.replyTarget.channel === opts.channelId)
  const key = composerKey(opts.channelId, opts.threadRootId, opts.cardKey)
  const liveVis = composerAdapters.get(key)?.getVisibleState()
  const existingText = liveVis ? liveVis.value : opts.existingDraftText
  ensureController().startHold({
    channelId: opts.channelId,
    threadRootId: opts.threadRootId,
    cardKey: opts.cardKey,
    hadExistingDraft: Boolean(existingText.trim()) || Boolean(liveVis?.composing) || hasPendingAtts || hasReplyTarget,
    userActivated: pressTrusted && pressActivated,
    pressTrusted,
    pressActivated,
  })
}

export function endVoiceHold(releaseInfo?: VoiceReleaseInfo) {
  controller?.releaseHold(releaseInfo)
}

export function cancelVoiceHold(discardAudio = false) {
  controller?.interruptHold(discardAudio)
}

export async function approveAndDownloadVoiceModel(): Promise<boolean> {
  if (!state.voiceEnabled || !state.voiceHash || voiceState.downloadingModel) return false
  voiceState.downloadingModel = true
  voiceState.downloadLoadedMB = 0
  voiceState.downloadTotalMB = state.voiceDownloadMB || 70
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
    voiceState.downloadLoadedMB = 0
    voiceState.downloadTotalMB = 0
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

export function clearVoiceSessionOnLogout() {
  stopCountdown('logout')
  clearBriefNotice()
  controller?.destroy()
  controller = null
  voiceState.phase = 'idle'
  voiceState.statusText = ''
  voiceState.warnSecondsLeft = 0
  voiceState.needsConsent = false
  voiceState.downloadingModel = false
  voiceState.downloadLoadedMB = 0
  voiceState.downloadTotalMB = 0
  voiceState.consentError = ''
  voiceState.errorText = ''
  voiceState.canRetry = false
  voiceState.targetChannelId = ''
  voiceState.targetThreadRootId = ''
  voiceState.targetCardKey = ''
  voiceState.countdownCardKey = ''
  clearSuggestions()
  syncBeforeUnload()
}

export async function removeVoiceFilesFromBrowser(): Promise<void> {
  clearVoiceSessionOnLogout()
  clearAllVoiceApprovals()
  await clearAllVoiceCaches()
}

registerLogoutCleanup(() => clearVoiceSessionOnLogout())

registerChannelGoneCleanup((channelId, reason) => {
  const reasonText = reason === 'dm-deleted'
    ? 'Your spoken message was not sent because this conversation was deleted.'
    : reason === 'server-gone'
      ? 'Your spoken message was not sent because this server is no longer available.'
      : "Your spoken message was not sent because you're no longer in this channel."
  let affected = false
  if (voiceState.countdownActive && voiceState.countdownChannelId === channelId) {
    stopCountdown('channel_gone')
    affected = true
  }
  if (
    voiceState.targetChannelId === channelId &&
    (controller?.isHolding || voiceState.phase === 'opening' || voiceState.phase === 'listening' || voiceState.phase === 'trailing' || voiceState.phase === 'transcribing')
  ) {
    controller?.interruptHold(false)
    affected = true
  }
  if (voiceState.suggestionsChannelId === channelId) {
    clearSuggestions()
  }
  return affected ? reasonText : undefined
})

export function resetVoiceSessionForTest(env?: VoiceEnvironment | null) {
  stopCountdown('reset')
  clearBriefNotice()
  controller?.destroy()
  controller = null
  customEnv = env ?? null
  windowBlurred = false
  voiceState.phase = 'idle'
  voiceState.statusText = ''
  voiceState.warnSecondsLeft = 0
  voiceState.needsConsent = false
  voiceState.downloadingModel = false
  voiceState.downloadLoadedMB = 0
  voiceState.downloadTotalMB = 0
  voiceState.consentError = ''
  voiceState.errorText = ''
  voiceState.canRetry = false
  voiceState.noticeText = ''
  voiceState.nothingHeardNotice = false
  voiceState.targetChannelId = ''
  voiceState.targetThreadRootId = ''
  voiceState.targetCardKey = ''
  voiceState.countdownCardKey = ''
  clearSuggestions()
  syncBeforeUnload()
}
