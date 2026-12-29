import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import {
  VoiceController,
  resampleLinear,
  type VoiceAudioCaptureSession,
  type VoiceEnvironment,
  type VoiceWorkerLike,
} from './voiceRecorder'

class FakeWorker implements VoiceWorkerLike {
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: ErrorEvent) => void) | null = null
  terminated = false
  loadDelayMs = 10
  transcribeDelayMs = 10
  failNextLoad = false
  failNextTranscribe = false
  nextText = 'hello from bridge'
  messages: unknown[] = []

  postMessage(msg: any) {
    this.messages.push(msg)
    if (msg.type === 'load') {
      setTimeout(() => {
        if (this.terminated) return
        if (this.failNextLoad) {
          this.failNextLoad = false
          this.onmessage?.({ data: { id: msg.id, ok: false, error: 'model failed' } } as MessageEvent)
          return
        }
        this.onmessage?.({ data: { id: msg.id, ok: true, type: 'loaded', ms: 5 } } as MessageEvent)
      }, this.loadDelayMs)
    } else if (msg.type === 'transcribe') {
      setTimeout(() => {
        if (this.terminated) return
        if (this.failNextTranscribe) {
          this.failNextTranscribe = false
          this.onmessage?.({ data: { id: msg.id, ok: false, error: 'transcribe failed' } } as MessageEvent)
          return
        }
        this.onmessage?.({ data: { id: msg.id, ok: true, type: 'result', text: this.nextText, ms: 12 } } as MessageEvent)
      }, this.transcribeDelayMs)
    }
  }

  terminate() {
    this.terminated = true
  }
}

describe('VoiceController — zero-leak microphone, tone gating, trailing window, cap, idle clear, retry', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  function makeHarness() {
    let workers: FakeWorker[] = []
    let failLoadsRemaining = 0
    let activeTracks = 0
    let toneCount = 0
    let pendingPermResolve: ((s: VoiceAudioCaptureSession) => void) | null = null
    let pendingFirstSound: (() => void) | null = null
    let deferPermission = false

    const phases: string[] = []
    const transcripts: any[] = []
    const errors: any[] = []
    const warnings: number[] = []

    const env: VoiceEnvironment = {
      createWorker: () => {
        const w = new FakeWorker()
        if (failLoadsRemaining > 0) {
          w.failNextLoad = true
          failLoadsRemaining -= 1
        }
        workers.push(w)
        return w
      },
      openAudioCapture: (_url, onFirstSound) => {
        pendingFirstSound = onFirstSound
        const makeSession = (): VoiceAudioCaptureSession => {
          activeTracks += 1
          let closed = false
          const close = () => {
            if (!closed) {
              closed = true
              activeTracks -= 1
            }
          }
          return {
            stop: () => {
              close()
              return new Float32Array(1600)
            },
            abort: () => {
              close()
            },
          }
        }
        if (deferPermission) {
          return new Promise<VoiceAudioCaptureSession>((resolve) => {
            pendingPermResolve = () => resolve(makeSession())
          })
        }
        return Promise.resolve(makeSession())
      },
      playReadyTone: () => {
        toneCount += 1
      },
      now: () => Date.now(),
      trailingMs: 330,
      warnMs: 25_000,
      maxHoldMs: 30_000,
      idleTerminateMs: 300_000,
    }

    const ctrl = new VoiceController(
      () => '/api/voice/abc123def456',
      {
        onPhaseChange: (p) => phases.push(p),
        onWarnSoon: (s) => warnings.push(s),
        onTranscript: (ev) => transcripts.push(ev),
        onError: (ev) => errors.push(ev),
      },
      env,
    )

    return {
      ctrl,
      getWorkers: () => workers,
      setFailLoadsRemaining: (n: number) => { failLoadsRemaining = n },
      getActiveTracks: () => activeTracks,
      getToneCount: () => toneCount,
      setDeferPermission: (v: boolean) => { deferPermission = v },
      grantPermission: () => pendingPermResolve?.({} as VoiceAudioCaptureSession),
      emitFirstSound: () => pendingFirstSound?.(),
      phases,
      transcripts,
      errors,
      warnings,
    }
  }

  it('closes microphone tracks immediately if user lets go while permission prompt is open', async () => {
    const h = makeHarness()
    h.setDeferPermission(true)

    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    expect(h.getToneCount()).toBe(0)
    expect(h.ctrl.currentPhase).toBe('opening')

    // User lets go before browser permission dialog resolves.
    h.ctrl.releaseHold()
    expect(h.ctrl.currentPhase).toBe('idle')

    // Browser grants permission later -> tracks MUST be closed immediately!
    h.grantPermission()
    await vi.runAllTimersAsync()
    expect(h.getActiveTracks()).toBe(0)
    expect(h.getToneCount()).toBe(0)
    expect(h.transcripts).toHaveLength(0)
  })

  it('plays tone ONLY when real audio arrives, keeps 330 ms trail on normal release, and terminates worker after idle', async () => {
    const h = makeHarness()

    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(h.getToneCount()).toBe(0)
    expect(h.ctrl.currentPhase).toBe('opening')

    // First real sound chunk arrives -> tone plays and phase flips to listening.
    h.emitFirstSound()
    expect(h.getToneCount()).toBe(1)
    expect(h.ctrl.currentPhase).toBe('listening')
    expect(h.getActiveTracks()).toBe(1)

    // Release -> stays open during 330 ms trail, then closes mic and transcribes.
    h.ctrl.releaseHold()
    expect(h.ctrl.currentPhase).toBe('trailing')
    expect(h.getActiveTracks()).toBe(1)

    await vi.advanceTimersByTimeAsync(330)
    expect(h.getActiveTracks()).toBe(0)

    await vi.advanceTimersByTimeAsync(50)
    expect(h.transcripts).toHaveLength(1)
    expect(h.transcripts[0].text).toBe('hello from bridge')
    expect(h.transcripts[0].interrupted).toBe(false)
    expect(h.ctrl.currentPhase).toBe('idle')

    // After 5 idle minutes, worker is terminated to release browser memory.
    const w = h.getWorkers()[0]
    expect(w.terminated).toBe(false)
    vi.advanceTimersByTime(300_000)
    expect(w.terminated).toBe(true)

    // Next press starts mic and fresh worker in parallel!
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(h.getWorkers()).toHaveLength(2)
    h.emitFirstSound()
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(h.getActiveTracks()).toBe(0)
    expect(h.transcripts).toHaveLength(2)
  })

  it('closes microphone at 0 ms on interruption and transcribes into the original room marked interrupted', async () => {
    const h = makeHarness()
    h.ctrl.startHold({ channelId: 'room-original', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    h.emitFirstSound()
    expect(h.getActiveTracks()).toBe(1)

    // Interrupted (tab hidden / blur / pointercancel / room switch / offline)
    h.ctrl.interruptHold(false)
    expect(h.getActiveTracks()).toBe(0)

    await vi.advanceTimersByTimeAsync(50)
    expect(h.transcripts).toHaveLength(1)
    expect(h.transcripts[0].target.channelId).toBe('room-original')
    expect(h.transcripts[0].interrupted).toBe(true)
  })

  it('warns at 25 s and ends hold automatically at 30 s while keeping what was said', async () => {
    const h = makeHarness()
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    h.emitFirstSound()

    await vi.advanceTimersByTimeAsync(25_000)
    expect(h.warnings).toEqual([5])
    expect(h.getActiveTracks()).toBe(1)

    await vi.advanceTimersByTimeAsync(5_000)
    expect(h.getActiveTracks()).toBe(0)

    await vi.advanceTimersByTimeAsync(50)
    expect(h.transcripts).toHaveLength(1)
    expect(h.transcripts[0].text).toBe('hello from bridge')
  })

  it('keeps audio in memory on worker load failure and retries cleanly', async () => {
    const h = makeHarness()
    h.setFailLoadsRemaining(2)
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    h.emitFirstSound()
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(400)

    expect(h.getActiveTracks()).toBe(0)
    expect(h.errors).toHaveLength(1)
    expect(h.errors[0].canRetry).toBe(true)
    expect(h.ctrl.hasRetryAudio).toBe(true)

    const retryPromise = h.ctrl.retryTranscription()
    await vi.advanceTimersByTimeAsync(100)
    await retryPromise
    expect(h.transcripts).toHaveLength(1)
    expect(h.ctrl.hasRetryAudio).toBe(false)
  })

  it('resamples 48 kHz audio down to 16 kHz cleanly', () => {
    const src = new Float32Array(4800)
    for (let i = 0; i < src.length; i++) src[i] = Math.sin(i / 10)
    const dst = resampleLinear(src, 48_000, 16_000)
    expect(dst.length).toBe(1600)
  })
})
