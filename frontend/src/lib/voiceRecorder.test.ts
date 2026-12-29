import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import {
  VoiceController,
  VOICE_WAIT_FOR_TONE_MESSAGE,
  computeTranscribeTimeoutMs,
  createBrowserVoiceEnv,
  defaultOpenAudioCapture,
  pruneOldVoiceCaches,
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
    const notices: string[] = []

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
        onNotice: (m) => notices.push(m),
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
      notices,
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

  it('defaultOpenAudioCapture ignores all-zero blocks and fires onFirstSound only when peak > 0', async () => {
    let portMsgHandler: ((ev: MessageEvent) => void) | null = null
    let stoppedTracks = 0
    const origMediaDevices = navigator.mediaDevices
    const origAudioCtx = window.AudioContext
    const origWorkletNode = (window as any).AudioWorkletNode

    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: {
        getUserMedia: async () => ({
          getTracks: () => [{ stop: () => { stoppedTracks += 1 } }],
        }),
      },
    })
    ;(window as any).AudioContext = class FakeAudioContext {
      sampleRate = 16000
      state = 'running'
      audioWorklet = { addModule: async () => {} }
      createMediaStreamSource() { return { connect() {}, disconnect() {} } }
      close() { return Promise.resolve() }
    }
    ;(window as any).AudioWorkletNode = class FakeAudioWorkletNode {
      port = {
        set onmessage(fn: ((ev: MessageEvent) => void) | null) { portMsgHandler = fn },
        close() {},
      }
      disconnect() {}
    }

    try {
      let firstCount = 0
      const session = await defaultOpenAudioCapture('/api/voice/h/capture-worklet.js', () => {
        firstCount += 1
      })
      expect(portMsgHandler).toBeTruthy()
      // Three silent all-zero headset blocks must NOT trigger the ready tone.
      portMsgHandler!({ data: { samples: new Float32Array(128), peak: 0 } } as MessageEvent)
      portMsgHandler!({ data: { samples: new Float32Array(128), peak: 0 } } as MessageEvent)
      portMsgHandler!({ data: { samples: new Float32Array(128), peak: 0 } } as MessageEvent)
      expect(firstCount).toBe(0)

      // First non-zero audio block triggers onFirstSound exactly once.
      portMsgHandler!({ data: { samples: new Float32Array([0.02, -0.01]), peak: 0.02 } } as MessageEvent)
      portMsgHandler!({ data: { samples: new Float32Array([0.03, 0.01]), peak: 0.03 } } as MessageEvent)
      expect(firstCount).toBe(1)

      session.abort()
      expect(stoppedTracks).toBe(1)
    } finally {
      Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: origMediaDevices })
      ;(window as any).AudioContext = origAudioCtx
      ;(window as any).AudioWorkletNode = origWorkletNode
    }
  })

  it('closes microphone without tone after 3 s of zeros and reports no sound', async () => {
    const h = makeHarness()
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(h.getActiveTracks()).toBe(1)
    expect(h.getToneCount()).toBe(0)

    await vi.advanceTimersByTimeAsync(3_050)
    expect(h.getToneCount()).toBe(0)
    expect(h.getActiveTracks()).toBe(0)
    expect(h.errors).toHaveLength(1)
    expect(h.errors[0].message).toBe('No sound is coming from this microphone.')
  })

  it('preserves retry audio in memory across a short press after a transcription error', async () => {
    const h = makeHarness()
    h.setFailLoadsRemaining(2)
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    h.emitFirstSound()
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(h.ctrl.hasRetryAudio).toBe(true)

    // Accidental short press on Talk before tone must NOT wipe the saved recording.
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(50)
    expect(h.ctrl.hasRetryAudio).toBe(true)

    const retryPromise = h.ctrl.retryTranscription()
    await vi.advanceTimersByTimeAsync(100)
    await retryPromise
    expect(h.transcripts).toHaveLength(1)
    expect(h.transcripts[0].text).toBe('hello from bridge')
  })

  it('prunes old hash caches, notifies on early release, times out hung load at 30 s, and treats 30 s hold cap as interrupted', async () => {
    // 5: pruneOldVoiceCaches deletes older /api/voice/<oldHash> entries and keeps current hash
    const stored = new Map<string, string>([
      ['https://chat.test/api/voice/oldhash11111/m/onnx/encoder.onnx', 'old'],
      ['https://chat.test/api/voice/newhash22222/m/onnx/encoder.onnx', 'new'],
      ['https://chat.test/other/file.bin', 'other'],
    ])
    const origCaches = (globalThis as any).caches
    ;(globalThis as any).caches = {
      open: async () => ({
        keys: async () => [...stored.keys()].map((url) => ({ url })),
        delete: async (req: { url: string }) => stored.delete(req.url),
      }),
    }
    try {
      const removed = await pruneOldVoiceCaches('newhash22222')
      expect(removed).toBe(1)
      expect(stored.has('https://chat.test/api/voice/oldhash11111/m/onnx/encoder.onnx')).toBe(false)
      expect(stored.has('https://chat.test/api/voice/newhash22222/m/onnx/encoder.onnx')).toBe(true)
      expect(stored.has('https://chat.test/other/file.bin')).toBe(true)
    } finally {
      ;(globalThis as any).caches = origCaches
    }

    // 7: letting go before tone notifies "Wait for the tone, then talk."
    const h7 = makeHarness()
    h7.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    h7.ctrl.releaseHold()
    expect(h7.notices).toContain(VOICE_WAIT_FOR_TONE_MESSAGE)
    expect(h7.getActiveTracks()).toBe(0)

    // 8: hung transcribe times out at 30 s + 4 s/sec of audio and preserves recording for Retry
    const h8 = makeHarness()
    h8.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    // Worker loaded; now hang transcribe!
    const hungWorker = h8.getWorkers()[0]
    hungWorker.postMessage = () => {}
    h8.emitFirstSound()
    h8.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(330)
    // 1600 samples = 0.1 s -> ceil = 1 s -> 30 s + 4 s = 34 s timeout.
    await vi.advanceTimersByTimeAsync(31_000)
    expect(h8.errors).toHaveLength(0)
    await vi.advanceTimersByTimeAsync(3_100)
    expect(h8.errors).toHaveLength(1)
    expect(h8.errors[0].canRetry).toBe(true)
    expect(h8.ctrl.hasRetryAudio).toBe(true)

    // 9: 30 s hold cap marks transcript as interrupted and clears userActivated so auto-send never fires while still holding
    const h9 = makeHarness()
    h9.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    h9.emitFirstSound()
    await vi.advanceTimersByTimeAsync(30_050)
    await vi.advanceTimersByTimeAsync(50)
    expect(h9.transcripts).toHaveLength(1)
    expect(h9.transcripts[0].interrupted).toBe(true)
    expect(h9.transcripts[0].target.userActivated).toBe(false)
  })

  it('download timeout resets on progress events (30 s without progress, not 30 s total), transcribe scales with audio length, and multiple failures retry in order', async () => {
    // 1. Progress messages keep a slow download alive past 30 s total, while 30 s of silence times out.
    const progressEvents: Array<[number, number]> = []
    let workerRef: FakeWorker | null = null
    const envSlow: VoiceEnvironment = {
      createWorker: () => {
        const w = new FakeWorker()
        w.postMessage = (msg: any) => { w.messages.push(msg) } // manual control
        workerRef = w
        return w
      },
      openAudioCapture: async (_u, onFirstSound) => {
        setTimeout(onFirstSound, 5)
        return { stop: () => new Float32Array(1600), abort: () => {} }
      },
      playReadyTone: () => {},
      now: () => Date.now(),
      loadTimeoutMs: 30_000,
    }
    const slowCtrl = new VoiceController(
      () => '/api/voice/abc123def456',
      {
        onPhaseChange: () => {},
        onWarnSoon: () => {},
        onTranscript: () => {},
        onError: () => {},
        onDownloadProgress: (loaded, total) => progressEvents.push([loaded, total]),
      },
      envSlow,
    )
    const warmPromise = slowCtrl.warmModel()
    // Emit progress at 20 s and 40 s -> past 30 s total, still alive!
    await vi.advanceTimersByTimeAsync(20_000)
    workerRef!.onmessage?.({ data: { type: 'progress', loadedBytes: 25 * 1024 * 1024, totalBytes: 70 * 1024 * 1024 } } as MessageEvent)
    await vi.advanceTimersByTimeAsync(20_000)
    workerRef!.onmessage?.({ data: { type: 'progress', loadedBytes: 50 * 1024 * 1024, totalBytes: 70 * 1024 * 1024 } } as MessageEvent)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(workerRef!.terminated).toBe(false)
    expect(progressEvents.length).toBe(2)
    // Now finish cleanly at 55 s!
    const loadId = (workerRef!.messages[0] as any).id
    workerRef!.onmessage?.({ data: { id: loadId, ok: true, type: 'loaded', ms: 55_000 } } as MessageEvent)
    await warmPromise
    slowCtrl.destroy()

    // 2. Transcribe timeout formula: 30 s + 4 s per second of audio.
    expect(computeTranscribeTimeoutMs(16_000 * 30)).toBe(150_000)
    expect(computeTranscribeTimeoutMs(16_000 * 5)).toBe(50_000)

    // 3. Two failures in a row keep BOTH recordings in order; Try again transcribes both in order.
    const h = makeHarness()
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    const w = h.getWorkers()[0]
    w.failNextTranscribe = true
    h.emitFirstSound()
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(h.ctrl.retryCount).toBe(1)

    // Second recording also fails -> queued behind first, NOT replacing it!
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(15)
    w.failNextTranscribe = true
    h.emitFirstSound()
    h.ctrl.releaseHold()
    await vi.advanceTimersByTimeAsync(400)
    expect(h.ctrl.retryCount).toBe(2)

    // Retry drains both in FIFO order.
    let call = 0
    const origPost = w.postMessage.bind(w)
    w.postMessage = (msg: any) => {
      if (msg.type === 'transcribe') {
        call += 1
        w.nextText = call === 1 ? 'first failed recording' : 'second failed recording'
      }
      origPost(msg)
    }
    const p = h.ctrl.retryTranscription()
    await vi.advanceTimersByTimeAsync(200)
    await p
    expect(h.ctrl.retryCount).toBe(0)
    expect(h.transcripts.map((t) => t.text)).toEqual(['first failed recording', 'second failed recording'])
  })

  it('checks press isTrusted at press and userActivation.isActive at release (touch finger support)', async () => {
    const h = makeHarness()
    // Real touch press: isTrusted=true on press, userActivation.isActive becomes true only at release!
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: false, pressTrusted: true })
    await vi.advanceTimersByTimeAsync(15)
    h.emitFirstSound()
    h.ctrl.releaseHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    expect(h.transcripts).toHaveLength(1)
    expect(h.transcripts[0].target.userActivated).toBe(true)

    // Scripted press (pressTrusted=false) STILL fails even if release has userActivated=true!
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: false, pressTrusted: false })
    await vi.advanceTimersByTimeAsync(15)
    h.emitFirstSound()
    h.ctrl.releaseHold({ eventTrusted: true, userActivated: true })
    await vi.advanceTimersByTimeAsync(400)
    expect(h.transcripts).toHaveLength(2)
    expect(h.transcripts[1].target.userActivated).toBe(false)

    // Real press + release with isActive=false -> blocked!
    h.ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: false, pressTrusted: true })
    await vi.advanceTimersByTimeAsync(15)
    h.emitFirstSound()
    h.ctrl.releaseHold({ eventTrusted: true, userActivated: false })
    await vi.advanceTimersByTimeAsync(400)
    expect(h.transcripts).toHaveLength(3)
    expect(h.transcripts[2].target.userActivated).toBe(false)
  })

  it('closes mic tracks at 0 ms via AbortSignal when AudioContext.resume() hangs, and caps 30 s from press', async () => {
    let stoppedTracks = 0
    const origMediaDevices = navigator.mediaDevices
    const origAudioCtx = window.AudioContext
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: {
        getUserMedia: async () => ({
          getTracks: () => [{ stop: () => { stoppedTracks += 1 } }],
        }),
      },
    })
    ;(window as any).AudioContext = class HangingResumeAudioContext {
      sampleRate = 16000
      state = 'suspended'
      resume() { return new Promise(() => {}) } // never resolves (e.g. iOS Safari)
      close() { return Promise.resolve() }
    }

    try {
      const ac = new AbortController()
      const p = (defaultOpenAudioCapture as any)('/api/voice/h/capture-worklet.js', () => {}, ac.signal)
      await vi.advanceTimersByTimeAsync(5)
      expect(stoppedTracks).toBe(0)

      // User lets go while resume() is hung -> abort signal MUST close the tracks at once!
      ac.abort()
      await p.catch(() => {})
      expect(stoppedTracks).toBe(1)
    } finally {
      Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: origMediaDevices })
      ;(window as any).AudioContext = origAudioCtx
    }

    // Also verify VoiceController caps 30 s from press even when openAudioCapture hangs
    // AND schedules idle worker termination even after an error!
    let hungTracks = 0
    const workers: FakeWorker[] = []
    const ctrl = new VoiceController(
      () => '/api/voice/abc123def456',
      {
        onPhaseChange: () => {},
        onWarnSoon: () => {},
        onTranscript: () => {},
        onError: () => {},
      },
      {
        createWorker: () => {
          const w = new FakeWorker()
          workers.push(w)
          return w
        },
        openAudioCapture: (_url, _onFirst, signal) => {
          hungTracks += 1
          let closed = false
          const close = () => { if (!closed) { closed = true; hungTracks -= 1 } }
          signal?.addEventListener('abort', close, { once: true })
          return new Promise(() => {}) // hangs forever until aborted
        },
        playReadyTone: () => {},
        now: () => Date.now(),
        maxHoldMs: 30_000,
        idleTerminateMs: 300_000,
      },
    )

    ctrl.startHold({ channelId: 'room-1', hadExistingDraft: false, userActivated: true })
    await vi.advanceTimersByTimeAsync(20)
    expect(hungTracks).toBe(1)
    // 30 s from press aborts the hung capture and closes tracks!
    await vi.advanceTimersByTimeAsync(30_050)
    expect(hungTracks).toBe(0)
    // After the error, idle worker still terminates after 5 minutes!
    expect(workers[0].terminated).toBe(false)
    await vi.advanceTimersByTimeAsync(300_050)
    expect(workers[0].terminated).toBe(true)
  })

  it('stops tracks when getUserMedia resolves after AbortSignal already aborted', async () => {
    let resolveGum: ((s: any) => void) | null = null
    let stoppedTracks = 0
    const origMediaDevices = navigator.mediaDevices
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: {
        getUserMedia: () => new Promise((resolve) => { resolveGum = resolve }),
      },
    })
    try {
      const ac = new AbortController()
      const p = defaultOpenAudioCapture('/api/voice/h/capture-worklet.js', () => {}, ac.signal)
      ac.abort()
      await p.catch(() => {})
      expect(stoppedTracks).toBe(0)

      // Permission prompt resolves AFTER user already let go -> late cleanup MUST stop every track!
      resolveGum!({
        getTracks: () => [{ stop: () => { stoppedTracks += 1 } }],
      })
      await Promise.resolve()
      await Promise.resolve()
      expect(stoppedTracks).toBe(1)
    } finally {
      Object.defineProperty(navigator, 'mediaDevices', { configurable: true, value: origMediaDevices })
    }
  })

  it('resumes a suspended AudioContext and always closes it even if onended never fires', async () => {
    const origAC = (window as unknown as { AudioContext?: unknown }).AudioContext
    let resumeCalls = 0
    let closeCalls = 0
    class FakeSuspendedAudioContext {
      state: AudioContextState = 'suspended'
      currentTime = 0
      destination = {}
      createOscillator() {
        return {
          type: 'sine',
          frequency: { value: 0 },
          onended: null as (() => void) | null,
          connect() {},
          start() {},
          stop() {},
        }
      }
      createGain() {
        return {
          gain: {
            setValueAtTime() {},
            exponentialRampToValueAtTime() {},
          },
          connect() {},
        }
      }
      resume() {
        resumeCalls += 1
        // Simulate autoplay policy leaving resume pending so osc.onended never fires.
        return new Promise<void>(() => {})
      }
      close() {
        closeCalls += 1
        this.state = 'closed'
        return Promise.resolve()
      }
    }
    ;(window as unknown as { AudioContext: unknown }).AudioContext = FakeSuspendedAudioContext
    try {
      const env = createBrowserVoiceEnv()
      env.playReadyTone()
      expect(resumeCalls).toBe(1)
      await vi.advanceTimersByTimeAsync(600)
      expect(closeCalls).toBe(1)
    } finally {
      ;(window as unknown as { AudioContext?: unknown }).AudioContext = origAC
    }
  })
})
