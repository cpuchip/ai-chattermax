// Browser hold-to-talk recorder + dedicated CSP-isolated worker client.
// Guarantees:
// - Microphone tracks are always closed whenever a hold is not active.
// - Tone plays only after the first real audio frame arrives from the mic.
// - Normal release keeps mic open 330 ms for trailing syllables; interruption
//   (hidden tab, blur, pointercancel, room change, disconnect) closes at once.
// - Max hold is 30 s (warning at 25 s).
// - Worker is terminated after 5 idle minutes to free browser memory; on the
//   next press, microphone and worker start in parallel.

export const VOICE_TRAILING_MS = 330
export const VOICE_WARN_MS = 25_000
export const VOICE_MAX_HOLD_MS = 30_000
export const VOICE_IDLE_TERMINATE_MS = 5 * 60 * 1000
export const VOICE_TARGET_SAMPLE_RATE = 16_000

export type VoicePhase =
  | 'idle'
  | 'opening'
  | 'listening'
  | 'trailing'
  | 'transcribing'
  | 'error'

export interface VoicePressTarget {
  channelId: string
  threadRootId?: string
  hadExistingDraft: boolean
  userActivated: boolean
}

export interface VoiceTranscriptEvent {
  target: VoicePressTarget
  text: string
  interrupted: boolean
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
  ) => Promise<VoiceAudioCaptureSession>
  playReadyTone: () => void
  now: () => number
  trailingMs?: number
  warnMs?: number
  maxHoldMs?: number
  idleTerminateMs?: number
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
  try {
    const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
    if (!Ctor) return
    const ctx = new Ctor()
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
    osc.start(now)
    osc.stop(now + 0.095)
    osc.onended = () => {
      void ctx.close().catch(() => {})
    }
  } catch {
    /* audio playback blocked or unavailable */
  }
}

async function defaultOpenAudioCapture(
  workletUrl: string,
  onFirstSound: () => void,
): Promise<VoiceAudioCaptureSession> {
  if (!navigator.mediaDevices?.getUserMedia) {
    throw new Error('This browser does not support microphone capture.')
  }
  const stream = await navigator.mediaDevices.getUserMedia({
    audio: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
    },
  })

  const Ctor = window.AudioContext || (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
  if (!Ctor) {
    stream.getTracks().forEach((t) => t.stop())
    throw new Error('This browser does not support Web Audio.')
  }

  let ctx: AudioContext
  try {
    ctx = new Ctor({ sampleRate: VOICE_TARGET_SAMPLE_RATE })
  } catch {
    ctx = new Ctor()
  }

  let closed = false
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
    for (const track of stream.getTracks()) {
      try { track.stop() } catch { /* ignore */ }
    }
    void ctx.close().catch(() => {})
  }

  try {
    if (ctx.state === 'suspended') {
      await ctx.resume()
    }
    source = ctx.createMediaStreamSource(stream)
    if (ctx.audioWorklet && workletUrl) {
      await ctx.audioWorklet.addModule(workletUrl)
      workletNode = new AudioWorkletNode(ctx, 'voice-capture-processor')
      workletNode.port.onmessage = (ev: MessageEvent) => {
        if (closed) return
        const samples = ev.data?.samples as Float32Array | undefined
        if (!samples || !samples.length) return
        chunks.push(samples)
        if (!firstFired) {
          firstFired = true
          onFirstSound()
        }
      }
      source.connect(workletNode)
    } else {
      // Fallback for environments without AudioWorklet.
      scriptNode = ctx.createScriptProcessor(2048, 1, 1)
      scriptNode.onaudioprocess = (ev) => {
        if (closed) return
        const data = ev.inputBuffer.getChannelData(0)
        if (!data.length) return
        chunks.push(data.slice())
        if (!firstFired) {
          firstFired = true
          onFirstSound()
        }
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
      const rate = ctx.sampleRate || VOICE_TARGET_SAMPLE_RATE
      cleanup()
      const merged = concatFloat32(chunks)
      return resampleLinear(merged, rate, VOICE_TARGET_SAMPLE_RATE)
    },
    abort: () => {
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
}

export class VoiceController {
  private worker: VoiceWorkerLike | null = null
  private workerReadyPromise: Promise<void> | null = null
  private workerReqSeq = 0
  private pendingWorkerReqs = new Map<number, { resolve: (data: any) => void; reject: (err: Error) => void }>()
  private idleTimer: ReturnType<typeof setTimeout> | null = null

  private phase: VoicePhase = 'idle'
  private pressSeq = 0
  private activePressId = 0
  private activeTarget: VoicePressTarget | null = null
  private activeSession: VoiceAudioCaptureSession | null = null
  private pressStartedAt = 0
  private pressToToneMs: number | null = null
  private gotFirstSound = false
  private holding = false

  private trailingTimer: ReturnType<typeof setTimeout> | null = null
  private warnTimer: ReturnType<typeof setTimeout> | null = null
  private maxTimer: ReturnType<typeof setTimeout> | null = null

  private retryAudio: Float32Array | null = null
  private retryTarget: VoicePressTarget | null = null
  private retryInterrupted = false

  private readonly trailingMs: number
  private readonly warnMs: number
  private readonly maxHoldMs: number
  private readonly idleTerminateMs: number

  constructor(
    private readonly getAssetBaseUrl: () => string,
    private readonly hooks: VoiceControllerHooks,
    private readonly env: VoiceEnvironment = createBrowserVoiceEnv(),
  ) {
    this.trailingMs = env.trailingMs ?? VOICE_TRAILING_MS
    this.warnMs = env.warnMs ?? VOICE_WARN_MS
    this.maxHoldMs = env.maxHoldMs ?? VOICE_MAX_HOLD_MS
    this.idleTerminateMs = env.idleTerminateMs ?? VOICE_IDLE_TERMINATE_MS
  }

  get currentPhase(): VoicePhase {
    return this.phase
  }

  get isHolding(): boolean {
    return this.holding
  }

  get isTranscribing(): boolean {
    return this.phase === 'transcribing'
  }

  get hasRetryAudio(): boolean {
    return this.retryAudio !== null && this.retryTarget !== null
  }

  private setPhase(phase: VoicePhase, detail?: string) {
    this.phase = phase
    this.hooks.onPhaseChange(phase, detail)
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
  }

  private scheduleIdleTerminate() {
    if (this.idleTimer !== null) clearTimeout(this.idleTimer)
    if (this.idleTerminateMs <= 0) return
    this.idleTimer = setTimeout(() => {
      this.idleTimer = null
      if (this.phase === 'idle' && !this.holding) {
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
      const req = this.pendingWorkerReqs.get(data.id)
      if (!req) return
      this.pendingWorkerReqs.delete(data.id)
      if (data.ok) req.resolve(data)
      else req.reject(new Error(data.error || 'Voice worker error'))
    }
    w.onerror = (ev: ErrorEvent) => {
      const err = new Error(ev.message || 'Voice worker failed to load')
      for (const [, pending] of this.pendingWorkerReqs) pending.reject(err)
      this.pendingWorkerReqs.clear()
      this.workerReadyPromise = null
      this.worker = null
    }
    this.workerReadyPromise = this.callWorker({ type: 'load' }).then(() => {
      this.scheduleIdleTerminate()
    }).catch((err) => {
      this.terminateWorker()
      throw err
    })
    return this.workerReadyPromise
  }

  private callWorker(payload: Record<string, unknown>, transfer?: Transferable[]): Promise<any> {
    if (!this.worker) return Promise.reject(new Error('Voice worker not started'))
    const id = ++this.workerReqSeq
    return new Promise((resolve, reject) => {
      this.pendingWorkerReqs.set(id, { resolve, reject })
      if (transfer && transfer.length) {
        this.worker!.postMessage({ ...payload, id }, transfer)
      } else {
        this.worker!.postMessage({ ...payload, id })
      }
    })
  }

  async warmModel(): Promise<void> {
    await this.ensureWorkerLoaded()
  }

  startHold(target: VoicePressTarget) {
    if (this.holding || this.phase === 'opening' || this.phase === 'listening' || this.phase === 'trailing') {
      return
    }
    const base = this.getAssetBaseUrl()
    if (!base) return

    const pressId = ++this.pressSeq
    this.activePressId = pressId
    this.activeTarget = { ...target }
    this.holding = true
    this.gotFirstSound = false
    this.pressStartedAt = this.env.now()
    this.pressToToneMs = null
    this.retryAudio = null
    this.retryTarget = null
    this.clearHoldTimers()
    this.setPhase('opening', 'Opening the microphone. Please wait for the tone…')

    // Start model worker in parallel with microphone open so nobody waits before talking.
    void this.ensureWorkerLoaded().catch(() => {
      // Handled when transcription runs (or via Retry).
    })

    const workletUrl = `${base}/capture-worklet.js`
    void this.env.openAudioCapture(workletUrl, () => {
      // Real sound arrived from the microphone.
      if (this.activePressId !== pressId || !this.holding) return
      if (this.gotFirstSound) return
      this.gotFirstSound = true
      this.pressToToneMs = Math.max(0, Math.round(this.env.now() - this.pressStartedAt))
      this.env.playReadyTone()
      this.setPhase('listening', 'Talk now.')
      this.warnTimer = setTimeout(() => {
        if (this.activePressId === pressId && this.holding) {
          this.hooks.onWarnSoon(Math.max(1, Math.round((this.maxHoldMs - this.warnMs) / 1000)))
        }
      }, this.warnMs)
      this.maxTimer = setTimeout(() => {
        if (this.activePressId === pressId && this.holding) {
          this.finishHold(pressId, false, true)
        }
      }, this.maxHoldMs)
    }).then((session) => {
      // CRITICAL ZERO-LEAK GUARD: if user already let go or cancelled while
      // the browser was asking for permission, close every track immediately!
      if (this.activePressId !== pressId || !this.holding) {
        session.abort()
        return
      }
      this.activeSession = session
    }).catch((err) => {
      if (this.activePressId !== pressId) return
      this.holding = false
      this.clearHoldTimers()
      this.activeSession = null
      const msg = err instanceof Error ? err.message : String(err)
      const friendly = /NotAllowedError|Permission|denied/i.test(msg)
        ? 'Microphone permission was not granted.'
        : msg || 'Could not open the microphone.'
      this.setPhase('error', friendly)
      this.hooks.onError({ target: this.activeTarget!, message: friendly, canRetry: false })
      this.activeTarget = null
    })
  }

  /**
   * Normal release (pointerup / keyup): keep microphone open 330 ms to catch the
   * end of the last word, then close tracks and transcribe.
   */
  releaseHold() {
    if (!this.holding) return
    const pressId = this.activePressId
    this.holding = false
    this.clearHoldTimers()

    // If mic hasn't even opened yet (released while permission prompt open),
    // abort cleanly so permission arriving later never records anything.
    if (!this.activeSession || !this.gotFirstSound) {
      this.activePressId = ++this.pressSeq // invalidate in-flight getUserMedia
      if (this.activeSession) {
        this.activeSession.abort()
        this.activeSession = null
      }
      this.activeTarget = null
      this.setPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    this.setPhase('trailing', 'Writing your words down…')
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
    if (!this.holding && this.phase !== 'trailing' && this.phase !== 'opening') return
    const pressId = this.activePressId
    this.holding = false
    this.clearHoldTimers()

    if (discardAudio || !this.activeSession || !this.gotFirstSound) {
      this.activePressId = ++this.pressSeq
      if (this.activeSession) {
        this.activeSession.abort()
        this.activeSession = null
      }
      this.activeTarget = null
      this.setPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    this.finishHold(pressId, true, false)
  }

  private finishHold(pressId: number, interrupted: boolean, hitMaxCap: boolean) {
    if (this.activePressId !== pressId) return
    this.holding = false
    this.clearHoldTimers()
    const session = this.activeSession
    const target = this.activeTarget
    this.activeSession = null
    this.activeTarget = null

    if (!session || !target) {
      this.setPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    const audio = session.stop()
    if (!audio.length) {
      this.setPhase('idle')
      this.scheduleIdleTerminate()
      return
    }

    const releaseAt = this.env.now()
    void this.transcribeCaptured(
      audio,
      target,
      interrupted,
      hitMaxCap ? this.pressToToneMs : this.pressToToneMs,
      releaseAt,
    )
  }

  private async transcribeCaptured(
    audio: Float32Array,
    target: VoicePressTarget,
    interrupted: boolean,
    pressToToneMs: number | null,
    releaseAt: number,
  ) {
    this.setPhase('transcribing', 'Writing your words down…')
    try {
      await this.ensureWorkerLoaded()
      const copy = audio.slice()
      const res = await this.callWorker({ type: 'transcribe', audio: copy }, [copy.buffer])
      const text = typeof res?.text === 'string' ? res.text.trim() : ''
      const releaseToWordsMs = Math.max(0, Math.round(this.env.now() - releaseAt))
      this.retryAudio = null
      this.retryTarget = null
      this.setPhase('idle')
      this.scheduleIdleTerminate()
      this.hooks.onTranscript({
        target,
        text,
        interrupted,
        pressToToneMs,
        releaseToWordsMs,
      })
    } catch (err) {
      this.retryAudio = audio
      this.retryTarget = target
      this.retryInterrupted = interrupted
      const msg = err instanceof Error ? err.message : String(err)
      this.setPhase('error', msg || 'Could not load voice model.')
      this.hooks.onError({
        target,
        message: 'Could not transcribe right now. Your recording is still in memory.',
        canRetry: true,
      })
    }
  }

  async retryTranscription() {
    if (!this.retryAudio || !this.retryTarget || this.phase === 'transcribing') return
    const audio = this.retryAudio
    const target = this.retryTarget
    const interrupted = this.retryInterrupted
    await this.transcribeCaptured(audio, target, interrupted, null, this.env.now())
  }

  dismissError() {
    this.retryAudio = null
    this.retryTarget = null
    if (this.phase === 'error') this.setPhase('idle')
  }

  destroy() {
    this.interruptHold(true)
    this.terminateWorker()
  }
}
