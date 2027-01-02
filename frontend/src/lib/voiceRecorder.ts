// Browser hold-to-talk recorder + dedicated CSP-isolated worker client.
// Guarantees:
// - Microphone tracks are always closed whenever a hold is not active.
// - Tone plays only after the first non-zero audio frame (peak > 0) arrives;
//   if only zeros arrive for 3 s, closes without tone and reports no sound.
// - Normal release keeps mic open 330 ms for trailing syllables; interruption
//   (hidden tab, blur, pointercancel, room change, disconnect, 30 s cap) closes at once.
// - Recording state and background transcription state are tracked separately so
//   finishing an earlier transcription never hides an active microphone indicator.
// - Worker load/transcribe requests time out after 30 s; worker terminates after
//   5 idle minutes to free browser memory while keeping Browser Cache intact.

import { areSoundsOff } from './soundPrefs'

export const VOICE_TRAILING_MS = 330
export const VOICE_WARN_MS = 25_000
export const VOICE_MAX_HOLD_MS = 30_000
export const VOICE_SILENCE_TIMEOUT_MS = 3_000
export const VOICE_LOAD_TIMEOUT_MS = 30_000
export const VOICE_LOAD_MAX_TOTAL_MS = 10 * 60 * 1000
export const VOICE_TRANSCRIBE_BASE_TIMEOUT_MS = 30_000
export const VOICE_TRANSCRIBE_PER_SEC_MS = 4_000
export const VOICE_IDLE_TERMINATE_MS = 5 * 60 * 1000
export const VOICE_TARGET_SAMPLE_RATE = 16_000
export const VOICE_MAX_RETRY_QUEUE = 8
export const VOICE_NO_SOUND_MESSAGE = 'No sound is coming from this microphone.'
export const VOICE_WAIT_FOR_TONE_MESSAGE = 'Wait for the tone, then talk.'

export function computeTranscribeTimeoutMs(
  sampleCount: number,
  baseMs = VOICE_TRANSCRIBE_BASE_TIMEOUT_MS,
  perSecMs = VOICE_TRANSCRIBE_PER_SEC_MS,
): number {
  const durSec = Math.max(0, sampleCount / VOICE_TARGET_SAMPLE_RATE)
  return Math.round(baseMs + Math.ceil(durSec) * perSecMs)
}

export function readBrowserUserActivation(): boolean {
  if (typeof navigator === 'undefined' || !('userActivation' in navigator)) return true
  const ua = (navigator as Navigator & { userActivation?: { isActive?: boolean } }).userActivation
  return ua ? Boolean(ua.isActive) : true
}

export type VoicePhase =
  | 'idle'
  | 'opening'
  | 'listening'
  | 'trailing'
  | 'transcribing'
  | 'error'

type RecordingPhase = 'idle' | 'opening' | 'listening' | 'trailing'

export interface VoicePressTarget {
  channelId: string
  threadRootId?: string
  cardKey?: string
  hadExistingDraft: boolean
  userActivated: boolean
  pressTrusted?: boolean
  pressActivated?: boolean
}

export interface VoiceReleaseInfo {
  eventTrusted?: boolean
  userActivated?: boolean
}

export interface VoiceTranscriptEvent {
  pressId: number
  target: VoicePressTarget
  text: string
  interrupted: boolean
  superseded: boolean
  pressToToneMs: number | null
  releaseToWordsMs: number
}

export interface VoiceErrorEvent {
  target: VoicePressTarget
  message: string
  canRetry: boolean
}

export interface VoiceWorkerLike {
  onmessage: ((ev: MessageEvent) => void) | null
  onerror: ((ev: ErrorEvent) => void) | null
  postMessage: {
    (msg: unknown): void
    (msg: unknown, transfer: Transferable[]): void
  }
  terminate: () => void
}

export interface VoiceAudioCaptureSession {
  stop: () => Float32Array
  abort: () => void
}

export interface VoiceEnvironment {
  createWorker: (url: string) => VoiceWorkerLike
  openAudioCapture: (
    workletUrl: string,
    onFirstSound: () => void,
    signal?: AbortSignal,
  ) => Promise<VoiceAudioCaptureSession>
  playReadyTone: () => void
  now: () => number
  trailingMs?: number
  warnMs?: number
  maxHoldMs?: number
  silenceTimeoutMs?: number
  loadTimeoutMs?: number
  maxLoadTotalMs?: number
  transcribeBaseTimeoutMs?: number
  transcribePerSecMs?: number
  idleTerminateMs?: number
}

export function computePeak(samples: Float32Array): number {
  let peak = 0
  for (let i = 0; i < samples.length; i++) {
    const a = Math.abs(samples[i])
    if (a > peak) peak = a
  }
  return peak
}

export async function clearAllVoiceCaches(): Promise<boolean> {
  if (typeof caches === 'undefined') return false
  try {
    return await caches.delete('transformers-cache')
  } catch {
    return false
  }
}

export async function pruneOldVoiceCaches(currentHash?: string): Promise<number> {
  if (typeof caches === 'undefined') return 0
  const keepPrefix = currentHash ? `/api/voice/${currentHash}/` : ''
  let removed = 0
  try {
    const cache = await caches.open('transformers-cache')
    const keys = await cache.keys()
    for (const req of keys) {
      const p = new URL(req.url, 'http://localhost').pathname
      if (p.startsWith('/api/voice/') && (!keepPrefix || !p.startsWith(keepPrefix))) {
        if (await cache.delete(req)) removed += 1
      }
    }
  } catch {
    /* private mode or CacheStorage unavailable */
  }
  return removed
}

export function resampleLinear(input: Float32Array, fromRate: number, toRate: number): Float32Array {
  if (!input.length || fromRate === toRate || fromRate <= 0 || toRate <= 0) return input
  const ratio = fromRate / toRate
  const outLen = Math.max(1, Math.round(input.length / ratio))
  const out = new Float32Array(outLen)
  for (let i = 0; i < outLen; i++) {
    const pos = i * ratio
    const idx = Math.floor(pos)
    const frac = pos - idx
    const a = input[Math.min(idx, input.length - 1)]
    const b = input[Math.min(idx + 1, input.length - 1)]
    out[i] = a + (b - a) * frac
  }
  return out
}

export function concatFloat32(chunks: Float32Array[]): Float32Array {
  let total = 0
  for (const c of chunks) total += c.length
  const out = new Float32Array(total)
  let offset = 0
  for (const c of chunks) {
    out.set(c, offset)
    offset += c.length
  }
  return out
}

function defaultPlayReadyTone() {
  if (areSoundsOff()) return
  try {
    const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
    if (!Ctor) return
    const ctx = new Ctor()
    let closed = false
    let fallbackTimer: ReturnType<typeof setTimeout> | null = null
    const closeOnce = () => {
      if (closed) return
      closed = true
      if (fallbackTimer !== null) {
        clearTimeout(fallbackTimer)
        fallbackTimer = null
      }
      void ctx.close().catch(() => {})
    }
    const osc = ctx.createOscillator()
    const gain = ctx.createGain()
    osc.type = 'sine'
    osc.frequency.value = 660
    const now = ctx.currentTime
    gain.gain.setValueAtTime(0.0001, now)
    gain.gain.exponentialRampToValueAtTime(0.09, now + 0.015)
    gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.09)
    osc.connect(gain)
    gain.connect(ctx.destination)
    osc.onended = closeOnce
    fallbackTimer = setTimeout(closeOnce, 500)
    if (ctx.state === 'suspended' && typeof ctx.resume === 'function') {
      void ctx.resume().catch(() => {
        closeOnce()
      })
    }
    osc.start(now)
    osc.stop(now + 0.095)
  } catch {
    /* audio playback blocked or unavailable */
  }
}

function abortError(): Error {
  const err = new Error('Voice capture aborted.')
  err.name = 'AbortError'
  return err
}

function raceWithAbort<T>(promise: Promise<T>, signal?: AbortSignal): Promise<T> {
  if (!signal) return promise
  if (signal.aborted) return Promise.reject(abortError())
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(abortError())
    signal.addEventListener('abort', onAbort, { once: true })
    promise.then(
      (v) => {
        signal.removeEventListener('abort', onAbort)
        resolve(v)
      },
      (e) => {
        signal.removeEventListener('abort', onAbort)
        reject(e)
      },
    )
  })
}

export async function defaultOpenAudioCapture(
  workletUrl: string,
  onFirstSound: () => void,
  signal?: AbortSignal,
): Promise<VoiceAudioCaptureSession> {
  if (signal?.aborted) {
    throw abortError()
  }
  if (!navigator.mediaDevices?.getUserMedia) {
    throw new Error('This browser does not support microphone capture.')
  }

  let closed = false
  let stream: MediaStream | null = null
  let ctx: AudioContext | null = null
  const chunks: Float32Array[] = []
  let firstFired = false
  let source: MediaStreamAudioSourceNode | null = null
  let workletNode: AudioWorkletNode | null = null
  let scriptNode: ScriptProcessorNode | null = null

  const cleanup = () => {
    if (closed) return
    closed = true
    try { workletNode?.port.close() } catch { /* ignore */ }
    try { workletNode?.disconnect() } catch { /* ignore */ }
    try { scriptNode?.disconnect() } catch { /* ignore */ }
    try { source?.disconnect() } catch { /* ignore */ }
    if (stream) {
      for (const track of stream.getTracks()) {
        try { track.stop() } catch { /* ignore */ }
      }
    }
    if (ctx) {
      void ctx.close().catch(() => {})
    }
  }

  const onSignalAbort = () => {
    cleanup()
  }
  signal?.addEventListener('abort', onSignalAbort, { once: true })

  try {
    const gumPromise = navigator.mediaDevices.getUserMedia({
      audio: {
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
    })
    // CRITICAL LATE-RESOLVE GUARD: if aborted while the permission prompt was
    // open, raceWithAbort rejects immediately; stop every track if getUserMedia
    // resolves afterwards so the microphone never leaks.
    void gumPromise.then(
      (s) => {
        if (closed || signal?.aborted) {
          for (const track of s.getTracks()) {
            try { track.stop() } catch { /* ignore */ }
          }
        }
      },
      () => {},
    )
    const gotStream = await raceWithAbort(gumPromise, signal)
    stream = gotStream
    if (signal?.aborted || closed) {
      cleanup()
      throw abortError()
    }

    const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
    if (!Ctor) {
      cleanup()
      throw new Error('This browser does not support Web Audio.')
    }

    try {
      ctx = new Ctor({ sampleRate: VOICE_TARGET_SAMPLE_RATE })
    } catch {
      ctx = new Ctor()
    }

    if (ctx.state === 'suspended') {
      await raceWithAbort(ctx.resume(), signal)
    }
    if (signal?.aborted || closed) {
      cleanup()
      throw abortError()
    }

    source = ctx.createMediaStreamSource(stream)
    if (ctx.audioWorklet && workletUrl) {
      await raceWithAbort(ctx.audioWorklet.addModule(workletUrl), signal)
      if (signal?.aborted || closed) {
        cleanup()
        throw abortError()
      }
      workletNode = new AudioWorkletNode(ctx, 'voice-capture-processor')
      workletNode.port.onmessage = (ev: MessageEvent) => {
        if (closed) return
        const samples = ev.data?.samples as Float32Array | undefined
        if (!samples || !samples.length) return
        const peak = typeof ev.data?.peak === 'number' ? ev.data.peak : computePeak(samples)
        if (!firstFired) {
          if (!(peak > 0)) return
          firstFired = true
          chunks.push(samples)
          onFirstSound()
          return
        }
        chunks.push(samples)
      }
      source.connect(workletNode)
    } else {
      // Fallback for environments without AudioWorklet.
      scriptNode = ctx.createScriptProcessor(2048, 1, 1)
      scriptNode.onaudioprocess = (ev) => {
        if (closed) return
        const data = ev.inputBuffer.getChannelData(0)
        if (!data.length) return
        const peak = computePeak(data)
        if (!firstFired) {
          if (!(peak > 0)) return
          firstFired = true
          chunks.push(data.slice())
          onFirstSound()
          return
        }
        chunks.push(data.slice())
      }
      source.connect(scriptNode)
      scriptNode.connect(ctx.destination)
    }
  } catch (err) {
    cleanup()
    throw err
  }

  return {
    stop: () => {
      signal?.removeEventListener('abort', onSignalAbort)
      const rate = ctx?.sampleRate || VOICE_TARGET_SAMPLE_RATE
      cleanup()
      const merged = concatFloat32(chunks)
      return resampleLinear(merged, rate, VOICE_TARGET_SAMPLE_RATE)
    },
    abort: () => {
      signal?.removeEventListener('abort', onSignalAbort)
      cleanup()
    },
  }
}

export function createBrowserVoiceEnv(): VoiceEnvironment {
  return {
    createWorker: (url) => new Worker(url, { type: 'module' }),
    openAudioCapture: defaultOpenAudioCapture,
    playReadyTone: defaultPlayReadyTone,
    now: () => performance.now(),
  }
}

export interface VoiceControllerHooks {
  onPhaseChange: (phase: VoicePhase, detail?: string) => void
  onWarnSoon: (secondsLeft: number) => void
  onTranscript: (ev: VoiceTranscriptEvent) => void
  onError: (ev: VoiceErrorEvent) => void
  onNotice?: (message: string) => void
  onDownloadProgress?: (loadedBytes: number, totalBytes: number) => void
}

interface PendingWorkerReq {
  kind: 'load' | 'transcribe'
  inactivityMs: number
  resolve: (data: any) => void
  reject: (err: Error) => void
  timer: ReturnType<typeof setTimeout> | null
  totalTimer: ReturnType<typeof setTimeout> | null
  resetInactivity: () => void
}

interface RetryQueueItem {
  audio: Float32Array
  target: VoicePressTarget
  interrupted: boolean
}

export class VoiceController {
  private worker: VoiceWorkerLike | null = null
  private workerReadyPromise: Promise<void> | null = null
  private workerReqSeq = 0
  private pendingWorkerReqs = new Map<number, PendingWorkerReq>()
  private idleTimer: ReturnType<typeof setTimeout> | null = null

  private phase: VoicePhase = 'idle'
  private recordingPhase: RecordingPhase = 'idle'
  private recordingDetail = ''
  private transcribingCount = 0
  private transcribeChain: Promise<void> = Promise.resolve()
  private errorDetail = ''

  private pressSeq = 0
  private activePressId = 0
  private activeTarget: VoicePressTarget | null = null
  private activeSession: VoiceAudioCaptureSession | null = null
  private activeAbort: AbortController | null = null
  private pressStartedAt = 0
  private pressToToneMs: number | null = null
  private gotFirstSound = false
  private holding = false

  private trailingTimer: ReturnType<typeof setTimeout> | null = null
  private warnTimer: ReturnType<typeof setTimeout> | null = null
  private maxTimer: ReturnType<typeof setTimeout> | null = null
  private silenceTimer: ReturnType<typeof setTimeout> | null = null

  private retryQueue: RetryQueueItem[] = []
  private destroyed = false

  private readonly trailingMs: number
  private readonly warnMs: number
  private readonly maxHoldMs: number
  private readonly silenceTimeoutMs: number
  private readonly loadTimeoutMs: number
  private readonly maxLoadTotalMs: number
  private readonly transcribeBaseTimeoutMs: number
  private readonly transcribePerSecMs: number
  private readonly idleTerminateMs: number

  constructor(
    private readonly getAssetBaseUrl: () => string,
    private readonly hooks: VoiceControllerHooks,
    private readonly env: VoiceEnvironment = createBrowserVoiceEnv(),
  ) {
    this.trailingMs = env.trailingMs ?? VOICE_TRAILING_MS
    this.warnMs = env.warnMs ?? VOICE_WARN_MS
    this.maxHoldMs = env.maxHoldMs ?? VOICE_MAX_HOLD_MS
    this.silenceTimeoutMs = env.silenceTimeoutMs ?? VOICE_SILENCE_TIMEOUT_MS
    this.loadTimeoutMs = env.loadTimeoutMs ?? VOICE_LOAD_TIMEOUT_MS
    this.maxLoadTotalMs = env.maxLoadTotalMs ?? VOICE_LOAD_MAX_TOTAL_MS
    this.transcribeBaseTimeoutMs = env.transcribeBaseTimeoutMs ?? VOICE_TRANSCRIBE_BASE_TIMEOUT_MS
    this.transcribePerSecMs = env.transcribePerSecMs ?? VOICE_TRANSCRIBE_PER_SEC_MS
    this.idleTerminateMs = env.idleTerminateMs ?? VOICE_IDLE_TERMINATE_MS
  }

  get currentPhase(): VoicePhase {
    return this.phase
  }

  get isHolding(): boolean {
    return this.holding
  }

  get isRecording(): boolean {
    return this.recordingPhase !== 'idle'
  }

  get isTranscribing(): boolean {
    return this.transcribingCount > 0
  }

  get hasRetryAudio(): boolean {
    return this.retryQueue.length > 0
  }

  get retryCount(): number {
    return this.retryQueue.length
  }

  private syncPhase() {
    let nextPhase: VoicePhase
    let nextDetail = ''
    if (this.recordingPhase !== 'idle') {
      nextPhase = this.recordingPhase
      nextDetail = this.recordingDetail
    } else if (this.transcribingCount > 0) {
      nextPhase = 'transcribing'
      nextDetail = 'Writing your words down…'
    } else if (this.errorDetail) {
      nextPhase = 'error'
      nextDetail = this.errorDetail
    } else {
      nextPhase = 'idle'
      nextDetail = ''
    }
    this.phase = nextPhase
    this.hooks.onPhaseChange(nextPhase, nextDetail)
  }

  private setRecordingPhase(next: RecordingPhase, detail = '') {
    this.recordingPhase = next
    this.recordingDetail = detail
    this.syncPhase()
  }

  private clearHoldTimers() {
    if (this.trailingTimer !== null) {
      clearTimeout(this.trailingTimer)
      this.trailingTimer = null
    }
    if (this.warnTimer !== null) {
      clearTimeout(this.warnTimer)
      this.warnTimer = null
    }
    if (this.maxTimer !== null) {
      clearTimeout(this.maxTimer)
      this.maxTimer = null
    }
    if (this.silenceTimer !== null) {
      clearTimeout(this.silenceTimer)
      this.silenceTimer = null
    }
  }

  private scheduleIdleTerminate() {
    if (this.idleTimer !== null) clearTimeout(this.idleTimer)
    if (this.idleTerminateMs <= 0) return
    this.idleTimer = setTimeout(() => {
      this.idleTimer = null
      if (this.recordingPhase === 'idle' && this.transcribingCount === 0 && !this.holding) {
        this.terminateWorker()
      }
    }, this.idleTerminateMs)
  }

  private cancelIdleTerminate() {
    if (this.idleTimer !== null) {
      clearTimeout(this.idleTimer)
      this.idleTimer = null
    }
  }

  terminateWorker() {
    this.cancelIdleTerminate()
    if (this.worker) {
      try { this.worker.terminate() } catch { /* ignore */ }
      this.worker = null
    }
    this.workerReadyPromise = null
    for (const [, pending] of this.pendingWorkerReqs) {
      if (pending.timer !== null) clearTimeout(pending.timer)
      if (pending.totalTimer !== null) clearTimeout(pending.totalTimer)
      pending.reject(new Error('Voice worker terminated'))
    }
    this.pendingWorkerReqs.clear()
  }

  ensureWorkerLoaded(): Promise<void> {
    this.cancelIdleTerminate()
    if (this.workerReadyPromise) return this.workerReadyPromise
    const base = this.getAssetBaseUrl()
    if (!base) return Promise.reject(new Error('Voice is not available on this server.'))
    const workerUrl = `${base}/worker.js`
    const w = this.env.createWorker(workerUrl)
    this.worker = w
    w.onmessage = (ev: MessageEvent) => {
      const data = ev.data || {}
      if (data.type === 'progress') {
        // Every download progress message resets the 30 s inactivity clock on pending loads.
        for (const req of this.pendingWorkerReqs.values()) {
          if (req.kind === 'load') req.resetInactivity()
        }
        this.hooks.onDownloadProgress?.(Number(data.loadedBytes) || 0, Number(data.totalBytes) || 0)
        return
      }
      const req = this.pendingWorkerReqs.get(data.id)
      if (!req) return
      this.pendingWorkerReqs.delete(data.id)
      if (req.timer !== null) clearTimeout(req.timer)
      if (req.totalTimer !== null) clearTimeout(req.totalTimer)
      if (data.ok) req.resolve(data)
      else req.reject(new Error(data.error || 'Voice worker error'))
    }
    w.onerror = (ev: ErrorEvent) => {
      const err = new Error(ev.message || 'Voice worker failed to load')
      for (const [, pending] of this.pendingWorkerReqs) {
        if (pending.timer !== null) clearTimeout(pending.timer)
        if (pending.totalTimer !== null) clearTimeout(pending.totalTimer)
        pending.reject(err)
      }
      this.pendingWorkerReqs.clear()
      this.workerReadyPromise = null
      this.worker = null
    }
    this.workerReadyPromise = this.callWorker(
      { type: 'load' },
      undefined,
      'load',
      this.loadTimeoutMs,
      this.maxLoadTotalMs,
    ).then(() => {
      this.scheduleIdleTerminate()
    }).catch((err) => {
      this.terminateWorker()
      throw err
    })
    return this.workerReadyPromise
  }

  private callWorker(
    payload: Record<string, unknown>,
    transfer: Transferable[] | undefined,
    kind: 'load' | 'transcribe',
    inactivityMs: number,
    maxTotalMs = 0,
  ): Promise<any> {
    if (!this.worker) return Promise.reject(new Error('Voice worker not started'))
    const id = ++this.workerReqSeq
    const activeWorker = this.worker
    return new Promise((resolve, reject) => {
      const failTimeout = () => {
        const req = this.pendingWorkerReqs.get(id)
        if (!req) return
        this.pendingWorkerReqs.delete(id)
        if (req.timer !== null) clearTimeout(req.timer)
        if (req.totalTimer !== null) clearTimeout(req.totalTimer)
        if (this.worker === activeWorker) {
          this.terminateWorker()
        }
        reject(new Error('Voice model timed out.'))
      }

      const entry: PendingWorkerReq = {
        kind,
        inactivityMs,
        resolve,
        reject,
        timer: null,
        totalTimer: null,
        resetInactivity: () => {
          if (entry.timer !== null) clearTimeout(entry.timer)
          if (entry.inactivityMs > 0) {
            entry.timer = setTimeout(failTimeout, entry.inactivityMs)
          }
        },
      }
      entry.resetInactivity()
      if (maxTotalMs > 0) {
        entry.totalTimer = setTimeout(failTimeout, maxTotalMs)
      }
      this.pendingWorkerReqs.set(id, entry)
      if (transfer && transfer.length) {
        activeWorker.postMessage({ ...payload, id }, transfer)
      } else {
        activeWorker.postMessage({ ...payload, id })
      }
    })
  }

  async warmModel(): Promise<void> {
    await this.ensureWorkerLoaded()
  }

  startHold(target: VoicePressTarget) {
    if (this.holding || this.recordingPhase === 'opening' || this.recordingPhase === 'listening') {
      return
    }
    // If the user presses Talk again during the 330 ms trailing window of the
    // previous press, finish that press immediately (marked interrupted so it
    // never auto-sends) and start the new press right away.
    if (this.recordingPhase === 'trailing') {
      this.finishHold(this.activePressId, true, false)
    }
    const base = this.getAssetBaseUrl()
    if (!base) return

    const pressId = ++this.pressSeq
    this.activePressId = pressId
    this.activeTarget = {
      ...target,
      pressTrusted: target.pressTrusted ?? target.userActivated,
      pressActivated: target.pressActivated ?? target.userActivated,
    }
    const abortCtrl = new AbortController()
    this.activeAbort = abortCtrl
    this.holding = true
    this.gotFirstSound = false
    this.pressStartedAt = this.env.now()
    this.pressToToneMs = null
    // Preserve retryAudio/retryTarget until a new recording produces words or user dismisses/retries.
    if (!this.hasRetryAudio) {
      this.errorDetail = ''
    }
    this.clearHoldTimers()
    this.setRecordingPhase('opening', 'Opening the microphone. Please wait for the tone…')

    // 30 s hard cap ALWAYS counts from the press (not only from first sound),
    // so a hung audio resume/worklet fetch can never leave the microphone open.
    this.maxTimer = setTimeout(() => {
      this.maxTimer = null
      if (this.activePressId !== pressId || !this.holding) return
      if (this.gotFirstSound && this.activeSession) {
        // Treat the 30 s limit as an interruption so auto-send never starts while still holding.
        this.finishHold(pressId, true, true)
      } else {
        const tgt = this.activeTarget
        this.activePressId = ++this.pressSeq
        this.holding = false
        this.clearHoldTimers()
        abortCtrl.abort()
        if (this.activeAbort === abortCtrl) this.activeAbort = null
        if (this.activeSession) {
          this.activeSession.abort()
          this.activeSession = null
        }
        this.activeTarget = null
        if (!this.hasRetryAudio) {
          this.errorDetail = VOICE_NO_SOUND_MESSAGE
        }
        this.setRecordingPhase('idle')
        this.scheduleIdleTerminate()
        if (tgt) {
          this.hooks.onError({ target: tgt, message: VOICE_NO_SOUND_MESSAGE, canRetry: false })
        }
      }
    }, this.maxHoldMs)

    // Start model worker in parallel with microphone open so nobody waits before talking.
    void this.ensureWorkerLoaded().catch(() => {
      // Handled when transcription runs (or via Retry).
    })

    const workletUrl = `${base}/capture-worklet.js`
    void this.env.openAudioCapture(workletUrl, () => {
      // Real non-zero sound arrived from the microphone.
      if (this.activePressId !== pressId || !this.holding) return
      if (this.gotFirstSound) return
      this.gotFirstSound = true
      if (this.silenceTimer !== null) {
        clearTimeout(this.silenceTimer)
        this.silenceTimer = null
      }
      this.pressToToneMs = Math.max(0, Math.round(this.env.now() - this.pressStartedAt))
      this.env.playReadyTone()
      this.setRecordingPhase('listening', 'Talk now.')
      const elapsed = Math.max(0, this.env.now() - this.pressStartedAt)
      const warnDelay = Math.max(0, this.warnMs - elapsed)
      this.warnTimer = setTimeout(() => {
        if (this.activePressId === pressId && this.holding) {
          this.hooks.onWarnSoon(Math.max(1, Math.round((this.maxHoldMs - this.warnMs) / 1000)))
        }
      }, warnDelay)
    }, abortCtrl.signal).then((session) => {
      // CRITICAL ZERO-LEAK GUARD: if user already let go or cancelled while
      // the browser was asking for permission, close every track immediately!
      if (this.activePressId !== pressId || !this.holding || abortCtrl.signal.aborted) {
        session.abort()
        return
      }
      this.activeSession = session
      // Start the 3 s silence cutoff only after the microphone stream is open
      // so time spent answering a browser permission dialog never triggers it.
      if (!this.gotFirstSound && this.silenceTimeoutMs > 0) {
        this.silenceTimer = setTimeout(() => {
          this.silenceTimer = null
          if (this.activePressId !== pressId || !this.holding || this.gotFirstSound) return
          const tgt = this.activeTarget
          this.activePressId = ++this.pressSeq
          this.holding = false
          this.clearHoldTimers()
          abortCtrl.abort()
          if (this.activeAbort === abortCtrl) this.activeAbort = null
          if (this.activeSession) {
            this.activeSession.abort()
            this.activeSession = null
          }
          this.activeTarget = null
          if (!this.hasRetryAudio) {
            this.errorDetail = VOICE_NO_SOUND_MESSAGE
          }
          this.setRecordingPhase('idle')
          this.scheduleIdleTerminate()
          if (tgt) {
            this.hooks.onError({
              target: tgt,
              message: VOICE_NO_SOUND_MESSAGE,
              canRetry: false,
            })
          }
        }, this.silenceTimeoutMs)
      }
    }).catch((err) => {
      if (this.activePressId !== pressId || abortCtrl.signal.aborted) return
      const tgt = this.activeTarget
      this.holding = false
      this.clearHoldTimers()
      if (this.activeAbort === abortCtrl) this.activeAbort = null
      this.activeSession = null
      this.activeTarget = null
      const msg = err instanceof Error ? err.message : String(err)
      const friendly = /NotAllowedError|Permission|denied/i.test(msg)
        ? 'Microphone permission was not granted.'
        : msg || 'Could not open the microphone.'
      if (!this.hasRetryAudio) {
        this.errorDetail = friendly
      }
      this.setRecordingPhase('idle')
      this.scheduleIdleTerminate()
      if (tgt) {
        this.hooks.onError({ target: tgt, message: friendly, canRetry: false })
      }
    })
  }

  /**
   * Normal release (pointerup / keyup): keep microphone open 330 ms to catch the
   * end of the last word, then close tracks and transcribe.
   * User activation for auto-send requires BOTH pressTrusted AND releaseTrusted,
   * PLUS user activation active at EITHER press (mouse/key held > 5 s where
   * Chrome expires transient activation) OR release (touch activates on pointerup).
   */
  releaseHold(releaseInfo?: VoiceReleaseInfo) {
    if (!this.holding) return
    const pressId = this.activePressId
    this.holding = false
    this.clearHoldTimers()

    if (this.activeTarget) {
      const pressTrusted = Boolean(this.activeTarget.pressTrusted)
      const releaseTrusted = releaseInfo?.eventTrusted ?? true
      const pressActive = Boolean(this.activeTarget.pressActivated)
      const releaseActive = releaseInfo?.userActivated ?? readBrowserUserActivation()
      this.activeTarget = {
        ...this.activeTarget,
        userActivated: pressTrusted && Boolean(releaseTrusted) && (pressActive || Boolean(releaseActive)),
      }
    }

    // Released before the ready tone (permission prompt still open, hung audio resume,
    // or only zeros so far): abort immediately so tracks close at 0 ms.
    if (!this.activeSession || !this.gotFirstSound) {
      this.activePressId = ++this.pressSeq
      if (this.activeAbort) {
        this.activeAbort.abort()
        this.activeAbort = null
      }
      if (this.activeSession) {
        this.activeSession.abort()
        this.activeSession = null
      }
      this.activeTarget = null
      this.setRecordingPhase('idle')
      this.scheduleIdleTerminate()
      this.hooks.onNotice?.(VOICE_WAIT_FOR_TONE_MESSAGE)
      return
    }

    this.setRecordingPhase('trailing', 'Writing your words down…')
    this.trailingTimer = setTimeout(() => {
      this.trailingTimer = null
      this.finishHold(pressId, false, false)
    }, this.trailingMs)
  }

  /**
   * Immediate interruption (tab hidden, window blur, pointercancel, room change,
   * lost keyup, or connection drop): closes microphone tracks at 0 ms!
   * If audio was already captured, finishes transcribing into the original
   * room's draft (marked interrupted=true so auto-send never starts).
   */
  interruptHold(discardAudio = false) {
    if (!this.holding && this.recordingPhase === 'idle') return
    const pressId = this.activePressId
    this.holding = false
    this.clearHoldTimers()

    if (discardAudio || !this.activeSession || !this.gotFirstSound) {
      this.activePressId = ++this.pressSeq
      if (this.activeAbort) {
        this.activeAbort.abort()
        this.activeAbort = null
      }
      if (this.activeSession) {
        this.activeSession.abort()
        this.activeSession = null
      }
      this.activeTarget = null
      this.setRecordingPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    this.finishHold(pressId, true, false)
  }

  private finishHold(pressId: number, interrupted: boolean, _hitMaxCap: boolean) {
    if (this.activePressId !== pressId) return
    this.holding = false
    this.clearHoldTimers()
    const session = this.activeSession
    const target = this.activeTarget
    const pressToToneMs = this.pressToToneMs
    this.activeAbort = null
    this.activeSession = null
    this.activeTarget = null

    if (!session || !target) {
      this.setRecordingPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    const audio = session.stop()
    if (!audio.length) {
      this.setRecordingPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    // Any interrupted end (30 s cap, blur, tab hidden, pointercancel) has no
    // hand at the end: never allow auto-send.
    const finalTarget: VoicePressTarget = interrupted
      ? { ...target, userActivated: false }
      : target

    const releaseAt = this.env.now()
    this.transcribingCount += 1
    this.setRecordingPhase('idle')

    this.transcribeChain = this.transcribeChain.then(async () => {
      await this.transcribeCaptured(pressId, audio, finalTarget, interrupted, pressToToneMs, releaseAt)
    })
  }

  private async transcribeCaptured(
    pressId: number,
    audio: Float32Array,
    target: VoicePressTarget,
    interrupted: boolean,
    pressToToneMs: number | null,
    releaseAt: number,
    isRetry = false,
  ): Promise<boolean> {
    try {
      await this.ensureWorkerLoaded()
      if (this.destroyed) return false
      const copy = audio.slice()
      const transcribeTimeoutMs = computeTranscribeTimeoutMs(
        copy.length,
        this.transcribeBaseTimeoutMs,
        this.transcribePerSecMs,
      )
      const res = await this.callWorker(
        { type: 'transcribe', audio: copy },
        [copy.buffer],
        'transcribe',
        transcribeTimeoutMs,
      )
      if (this.destroyed) return false
      const text = typeof res?.text === 'string' ? res.text.trim() : ''
      const releaseToWordsMs = Math.max(0, Math.round(this.env.now() - releaseAt))
      if (this.retryQueue.length === 0) {
        this.errorDetail = ''
      }
      const superseded = !isRetry && (pressId !== this.pressSeq || this.recordingPhase !== 'idle')
      this.hooks.onTranscript({
        pressId,
        target,
        text,
        interrupted,
        superseded,
        pressToToneMs,
        releaseToWordsMs,
      })
      return true
    } catch {
      if (this.destroyed) return false
      if (isRetry) {
        this.retryQueue.unshift({ audio, target, interrupted })
      } else {
        this.retryQueue.push({ audio, target, interrupted })
        if (this.retryQueue.length > VOICE_MAX_RETRY_QUEUE) {
          this.retryQueue.shift()
        }
      }
      this.errorDetail = this.retryQueue.length > 1
        ? `Could not transcribe right now. ${this.retryQueue.length} recordings are still in memory.`
        : 'Could not transcribe right now. Your recording is still in memory.'
      this.hooks.onError({
        target,
        message: this.errorDetail,
        canRetry: true,
      })
      return false
    } finally {
      if (!this.destroyed) {
        this.transcribingCount = Math.max(0, this.transcribingCount - 1)
        this.syncPhase()
        if (this.recordingPhase === 'idle' && this.transcribingCount === 0) {
          this.scheduleIdleTerminate()
        }
      }
    }
  }

  async retryTranscription() {
    if (this.retryQueue.length === 0 || this.transcribingCount > 0) return
    const run = this.transcribeChain.then(async () => {
      while (this.retryQueue.length > 0 && !this.destroyed) {
        const item = this.retryQueue.shift()!
        this.transcribingCount += 1
        this.syncPhase()
        const ok = await this.transcribeCaptured(
          this.pressSeq,
          item.audio,
          item.target,
          item.interrupted,
          null,
          this.env.now(),
          true,
        )
        if (!ok) break
      }
      if (!this.destroyed && this.retryQueue.length === 0) {
        this.errorDetail = ''
        this.syncPhase()
      }
    })
    this.transcribeChain = run
    await run
  }

  dismissError() {
    this.retryQueue = []
    this.errorDetail = ''
    this.syncPhase()
  }

  destroy() {
    this.destroyed = true
    this.retryQueue = []
    this.errorDetail = ''
    this.interruptHold(true)
    this.terminateWorker()
  }
}
