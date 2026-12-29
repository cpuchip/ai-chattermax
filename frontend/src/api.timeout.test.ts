import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { api } from './api'
import { state } from './store'
import { uploadErrorMessage } from './lib/photoPrep'
import MakeTaskModal from './components/MakeTaskModal.vue'

class FakeXHR {
  static instances: FakeXHR[] = []
  method = ''
  url = ''
  withCredentials = false
  headers: Record<string, string> = {}
  status = 0
  statusText = ''
  responseText = ''
  aborted = false
  uploadListeners: Record<string, ((ev: { loaded: number; total: number }) => void)[]> = {}
  listeners: Record<string, ((ev?: unknown) => void)[]> = {}
  upload = {
    addEventListener: (type: string, fn: (ev: { loaded: number; total: number }) => void) => {
      ;(this.uploadListeners[type] ||= []).push(fn)
    },
  }

  constructor() {
    FakeXHR.instances.push(this)
  }

  open(method: string, url: string) {
    this.method = method
    this.url = url
  }

  setRequestHeader(k: string, v: string) {
    this.headers[k] = v
  }

  addEventListener(type: string, fn: (ev?: unknown) => void) {
    ;(this.listeners[type] ||= []).push(fn)
  }

  send() {
    // Wait for test to drive progress / load / abort
  }

  abort() {
    this.aborted = true
    for (const fn of this.listeners.abort ?? []) fn()
  }

  emitUploadProgress(loaded: number, total: number) {
    for (const fn of this.uploadListeners.progress ?? []) fn({ loaded, total })
  }

  emitLoad(status: number, body: unknown) {
    this.status = status
    this.responseText = JSON.stringify(body)
    for (const fn of this.listeners.load ?? []) fn()
  }
}

describe('F2 request wait limits and progress-based upload stall timeout', () => {
  const origFetch = globalThis.fetch
  const origXHR = globalThis.XMLHttpRequest

  beforeEach(() => {
    vi.useFakeTimers()
    FakeXHR.instances = []
    ;(globalThis as unknown as { XMLHttpRequest: typeof FakeXHR }).XMLHttpRequest = FakeXHR
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.personas = []
    state.registry = []
    state.roster = { r1: [] }
  })

  afterEach(() => {
    vi.useRealTimers()
    globalThis.fetch = origFetch
    globalThis.XMLHttpRequest = origXHR
    vi.restoreAllMocks()
  })

  function mockHangingFetch() {
    const signals: (AbortSignal | undefined)[] = []
    globalThis.fetch = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      signals.push(init?.signal ?? undefined)
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => {
          reject(new DOMException('The operation was aborted.', 'AbortError'))
        })
      })
    }) as typeof fetch
    return signals
  }

  it('aborts a hanging GET after 20s', async () => {
    const signals = mockHangingFetch()
    const p = api.servers()
    const settled = p.then(
      () => 'ok',
      (e: Error & { isTimeout?: boolean }) => e,
    )
    await vi.advanceTimersByTimeAsync(19_900)
    expect(signals[0]?.aborted).toBe(false)
    await vi.advanceTimersByTimeAsync(200)
    const err = await settled
    expect(err).toBeInstanceOf(Error)
    expect((err as Error & { isTimeout?: boolean }).isTimeout).toBe(true)
  })

  it('aborts a hanging F1-keyed creation POST after 20s with honest uncertain-save text and unlocks MakeTaskModal', async () => {
    mockHangingFetch()
    const srcMsg = {
      id: 'm1',
      roomId: 'r1',
      senderId: 'u2',
      sender: 'Bob',
      senderKind: 'human' as const,
      body: 'Check valve',
      ts: '2026-12-29T00:00:00Z',
    }
    const w = mount(MakeTaskModal, { props: { roomId: 'r1', sourceMessage: srcMsg }, attachTo: document.body })
    await flushPromises()
    await w.find('form#make-task-form').trigger('submit')
    await flushPromises()
    expect(w.find('button[type="submit"]').attributes('disabled')).toBeDefined()

    await vi.advanceTimersByTimeAsync(20_100)
    await flushPromises()

    expect(w.find('button[type="submit"]').attributes('disabled')).toBeUndefined()
    expect(w.find('.cm-err').text()).toContain("We don't know yet whether it was saved")
    w.unmount()
  })

  it('does NOT auto-abort creation POSTs that do not carry an Idempotency-Key', async () => {
    const signals = mockHangingFetch()
    void api.createRoomTask('r1', { title: 'No key' }).catch(() => {})
    void api.createInvite('s1').catch(() => {})
    void api.mintKey('p1', 'dev').catch(() => {})
    void api.createSharedLineKey('s1', 'Bridge').catch(() => {})

    await vi.advanceTimersByTimeAsync(30_000)
    expect(signals.length).toBe(4)
    for (const sig of signals) {
      expect(sig?.aborted ?? false).toBe(false)
    }
  })

  it('allows a slow upload lasting 45s to succeed as long as progress keeps arriving', async () => {
    const f = new File(['abc'], 'big.png', { type: 'image/png' })
    const p = api.uploadFiles('r1', [f], 'idem-slow-12345')
    expect(FakeXHR.instances.length).toBe(1)
    const xhr = FakeXHR.instances[0]
    expect(xhr.headers['Idempotency-Key']).toBe('idem-slow-12345')

    await vi.advanceTimersByTimeAsync(12_000)
    xhr.emitUploadProgress(1000, 4000)
    await vi.advanceTimersByTimeAsync(12_000)
    xhr.emitUploadProgress(2000, 4000)
    await vi.advanceTimersByTimeAsync(12_000)
    xhr.emitUploadProgress(3000, 4000)
    await vi.advanceTimersByTimeAsync(9_000)
    expect(xhr.aborted).toBe(false)

    xhr.emitLoad(201, {
      attachments: [{ id: 'att-slow', kind: 'image', name: 'big.png', url: '/api/files/att-slow' }],
    })
    const res = await p
    expect(res.attachments[0].id).toBe('att-slow')
  })

  it('aborts a stalled F1-keyed upload after 20s without progress and preserves honest uncertain-save message', async () => {
    const f = new File(['abc'], 'stuck.png', { type: 'image/png' })
    const p = api.uploadFiles('r1', [f], 'idem-stall-12345')
    const settled = p.then(
      () => 'ok',
      (e: Error & { isTimeout?: boolean }) => e,
    )
    const xhr = FakeXHR.instances[0]

    await vi.advanceTimersByTimeAsync(10_000)
    xhr.emitUploadProgress(500, 4000)
    await vi.advanceTimersByTimeAsync(19_900)
    expect(xhr.aborted).toBe(false)
    await vi.advanceTimersByTimeAsync(200)

    const err = await settled
    expect(xhr.aborted).toBe(true)
    expect(err).toBeInstanceOf(Error)
    expect((err as Error & { isTimeout?: boolean }).isTimeout).toBe(true)
    expect((err as Error).message).toContain("We don't know yet whether it was saved")
    expect(uploadErrorMessage(err)).toContain("We don't know yet whether it was saved")
  })

  it('does NOT auto-abort an upload that lacks an Idempotency-Key', async () => {
    const f = new File(['abc'], 'nokey.png', { type: 'image/png' })
    void api.uploadFiles('r1', [f]).catch(() => {})
    const xhr = FakeXHR.instances[0]
    await vi.advanceTimersByTimeAsync(30_000)
    expect(xhr.aborted).toBe(false)
  })
})
