import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { Gateway } from './gateway'

class FakeWS {
  static OPEN = 1
  static CLOSED = 3
  static instances: FakeWS[] = []
  readyState = FakeWS.OPEN
  sent: string[] = []
  closed = false
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null

  constructor(public url: string) {
    FakeWS.instances.push(this)
    queueMicrotask(() => {
      if (!this.closed) this.onopen?.()
    })
  }

  send(data: string) {
    this.sent.push(data)
  }

  close() {
    if (this.closed) return
    this.closed = true
    this.readyState = FakeWS.CLOSED
    if (!this.blackholed) this.onclose?.()
  }
  blackholed = false

  receive(obj: unknown) {
    this.onmessage?.({ data: JSON.stringify(obj) })
  }
}

describe('Gateway wake-up liveness check', () => {
  const origWS = globalThis.WebSocket

  beforeEach(() => {
    vi.useFakeTimers()
    FakeWS.instances = []
    ;(globalThis as unknown as { WebSocket: typeof FakeWS }).WebSocket = FakeWS
  })

  afterEach(() => {
    vi.useRealTimers()
    ;(globalThis as unknown as { WebSocket: typeof WebSocket }).WebSocket = origWS
  })

  it('closes a silently dead (half-open) socket on wake and reconnects + re-subscribes', async () => {
    const gw = new Gateway({})
    gw.connect()
    await Promise.resolve()
    gw.subscribe('r1')
    expect(FakeWS.instances.length).toBe(1)
    const first = FakeWS.instances[0]
    first.sent = []

    // Line cut silently while phone slept: readyState is still OPEN and ws.close() never fires onclose.
    first.blackholed = true
    gw.checkLiveness('r1', 100)
    expect(first.sent.some((s) => s.includes('"type":"ping"') && s.includes('"channel":"r1"'))).toBe(true)

    // No pong arrives within timeout -> dead socket is detached/closed and a fresh socket opens immediately.
    vi.advanceTimersByTime(150)
    expect(first.closed).toBe(true)
    await Promise.resolve()
    expect(FakeWS.instances.length).toBe(2)
    expect(FakeWS.instances[1].sent.some((s) => s.includes('"type":"subscribe"') && s.includes('r1'))).toBe(true)
    gw.close()
  })

  it('keeps a live socket open when pong + fresh presence snapshot arrive on wake', async () => {
    const snapshots: Array<{ ch: string; names: string[] }> = []
    const gw = new Gateway({
      onPresenceSnapshot: (ch, roster) => snapshots.push({ ch, names: roster.map((p) => p.name) }),
    })
    gw.connect()
    await Promise.resolve()
    gw.subscribe('r1')
    const first = FakeWS.instances[0]

    gw.checkLiveness('r1', 100)
    first.receive({ type: 'pong' })
    first.receive({ type: 'presence', channel: 'r1', roster: [{ id: 'p1', name: 'Beacon', kind: 'persona' }] })

    vi.advanceTimersByTime(500)
    expect(first.closed).toBe(false)
    expect(FakeWS.instances.length).toBe(1)
    expect(snapshots).toEqual([{ ch: 'r1', names: ['Beacon'] }])
    gw.close()
  })
})
