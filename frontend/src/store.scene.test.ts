import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { state, actions } from './store'
import { api } from './api'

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
    this.onclose?.()
  }

  receive(obj: unknown) {
    this.onmessage?.({ data: JSON.stringify(obj) })
  }
}

const sampleScene = {
  exists: true,
  canEdit: true,
  scene: {
    version: 1,
    width: 1600,
    height: 900,
    layers: [{ name: 'room-base', file: '', z: 1 }],
    places: [{ name: 'chair-1', kind: 'chair' as const, x: 100, y: 100, w: 120, h: 120, z: 20, label: 'Chair 1' }],
  },
  chairs: [],
  here: [],
}

describe('Room scene chair auto-resit vs cross-device stand-up (Fault B)', () => {
  const origWS = globalThis.WebSocket
  const origFetch = globalThis.fetch

  beforeEach(async () => {
    vi.restoreAllMocks()
    FakeWS.instances = []
    ;(globalThis as unknown as { WebSocket: typeof FakeWS }).WebSocket = FakeWS
    ;(globalThis as unknown as { fetch: typeof fetch }).fetch = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({}),
      text: async () => '{}',
    } as Response)
    await actions.logout().catch(() => {})
    vi.spyOn(api, 'servers').mockResolvedValue([{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }])
    vi.spyOn(api, 'rooms').mockResolvedValue([{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasScene: true }])
    vi.spyOn(api, 'notifications').mockResolvedValue([])
    vi.spyOn(api, 'commands').mockResolvedValue([])
    vi.spyOn(api, 'personas').mockResolvedValue([])
    vi.spyOn(api, 'registry').mockResolvedValue([])
    vi.spyOn(api, 'listDMs').mockResolvedValue([])

    state.me = { id: 'u1', displayName: 'Alice' }
    state.currentRoomId = ''
    state.currentDMId = ''
    state.roomScenes = {}
    state.sceneChairNotice = {}
  })

  afterEach(async () => {
    vi.useRealTimers()
    await actions.logout().catch(() => {})
    ;(globalThis as unknown as { WebSocket: typeof WebSocket }).WebSocket = origWS
    ;(globalThis as unknown as { fetch: typeof fetch }).fetch = origFetch
  })

  it('does NOT re-sit on PC when user stands up on another device while PC stays connected', async () => {
    vi.spyOn(api, 'getRoomScene').mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    const sitSpy = vi.spyOn(api, 'sitRoomSceneChair').mockResolvedValue({
      chairs: [{ chair: 'chair-1', userId: 'u1', name: 'Alice', state: 'sitting', satAt: '2026-12-29T12:00:00Z' }],
      here: [{ id: 'u1', name: 'Alice', kind: 'human', chair: 'chair-1', state: 'sitting' }],
    })

    await actions.afterAuth()
    await flushPromises()
    expect(FakeWS.instances.length).toBe(1)
    const ws = FakeWS.instances[0]

    // Sit on PC.
    await actions.sitInChair('r1', 'chair-1')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    // User stands up on phone -> server broadcasts empty chairs while PC stays connected.
    ws.receive({
      type: 'scene.state',
      channel: 'r1',
      chairs: [],
      here: [{ id: 'u1', name: 'Alice', kind: 'human' }],
    })
    await flushPromises()

    // PC must NOT re-sit automatically!
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(state.roomScenes['r1']?.chairs).toEqual([])

    // Even if PC later disconnects and reconnects, it must NOT resurrect the stood-up chair.
    vi.useFakeTimers()
    ws.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    expect(sitSpy).toHaveBeenCalledTimes(1)
  })

  it('DOES re-sit once after a server restart (new bootId in ready)', async () => {
    vi.useFakeTimers()
    const getSceneSpy = vi.spyOn(api, 'getRoomScene').mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    const sitSpy = vi.spyOn(api, 'sitRoomSceneChair').mockResolvedValue({
      chairs: [{ chair: 'chair-1', userId: 'u1', name: 'Alice', state: 'sitting', satAt: '2026-12-29T12:00:00Z' }],
      here: [{ id: 'u1', name: 'Alice', kind: 'human', chair: 'chair-1', state: 'sitting' }],
    })

    await actions.afterAuth()
    await flushPromises()
    const ws1 = FakeWS.instances[0]
    ws1.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-1' })
    await flushPromises()

    // Sit on PC.
    await actions.sitInChair('r1', 'chair-1')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    // Server restarts -> PC's socket drops and reconnects with a NEW bootId.
    getSceneSpy.mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    ws1.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    expect(FakeWS.instances.length).toBeGreaterThanOrEqual(2)
    const ws2 = FakeWS.instances[FakeWS.instances.length - 1]
    ws2.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-2' })
    ws2.receive({ type: 'scene.state', channel: 'r1', chairs: [], here: [{ id: 'u1', name: 'Alice', kind: 'human' }] })
    await flushPromises()

    expect(sitSpy).toHaveBeenCalledTimes(2)
    expect(sitSpy).toHaveBeenLastCalledWith('r1', 'chair-1')
  })

  it('point 5: does NOT re-sit when PC line drops without server restart (standing up on phone while PC is offline is respected)', async () => {
    vi.useFakeTimers()
    const getSceneSpy = vi.spyOn(api, 'getRoomScene').mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    const sitSpy = vi.spyOn(api, 'sitRoomSceneChair').mockResolvedValue({
      chairs: [{ chair: 'chair-1', userId: 'u1', name: 'Alice', state: 'sitting', satAt: '2026-12-29T12:00:00Z' }],
      here: [{ id: 'u1', name: 'Alice', kind: 'human', chair: 'chair-1', state: 'sitting' }],
    })

    await actions.afterAuth()
    await flushPromises()
    const ws1 = FakeWS.instances[0]
    ws1.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-1' })
    await flushPromises()

    // Sit on PC.
    await actions.sitInChair('r1', 'chair-1')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    // PC line drops; while offline, user stands up on phone so server now reports empty chairs
    // on the SAME server bootId.
    getSceneSpy.mockResolvedValue({ ...sampleScene, chairs: [], here: [{ id: 'u1', name: 'Alice', kind: 'human' }] })
    ws1.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    const ws2 = FakeWS.instances[FakeWS.instances.length - 1]
    ws2.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-1' })
    ws2.receive({ type: 'scene.state', channel: 'r1', chairs: [], here: [{ id: 'u1', name: 'Alice', kind: 'human' }] })
    await flushPromises()

    // Must NOT undo the phone's stand-up.
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(state.roomScenes['r1']?.chairs).toEqual([])
  })

  it('settles all marked rooms on reconnect even when viewing a different room', async () => {
    vi.useFakeTimers()
    vi.spyOn(api, 'rooms').mockResolvedValue([
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', hasScene: true },
      { id: 'r2', serverId: 's1', slug: 'other', name: 'other', visibility: 'public', hasScene: true },
    ])
    const getSceneSpy = vi.spyOn(api, 'getRoomScene').mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    const sitSpy = vi.spyOn(api, 'sitRoomSceneChair').mockResolvedValue({
      chairs: [{ chair: 'chair-1', userId: 'u1', name: 'Alice', state: 'sitting', satAt: '2026-12-29T12:00:00Z' }],
      here: [{ id: 'u1', name: 'Alice', kind: 'human', chair: 'chair-1', state: 'sitting' }],
    })

    await actions.afterAuth()
    await flushPromises()
    const ws1 = FakeWS.instances[0]
    ws1.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-1' })
    await flushPromises()

    // Sit in r1, then switch to viewing r2.
    await actions.sitInChair('r1', 'chair-1')
    expect(sitSpy).toHaveBeenCalledTimes(1)
    actions.selectRoom('r2')
    await flushPromises()

    // Server restarts while viewing r2 -> r1 must still be settled and re-sat.
    getSceneSpy.mockResolvedValue({ ...sampleScene, chairs: [], here: [] })
    ws1.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    const ws2 = FakeWS.instances[FakeWS.instances.length - 1]
    ws2.receive({ type: 'ready', session: { id: 'u1', name: 'Alice', kind: 'human' }, bootId: 'boot-2' })
    await flushPromises()

    expect(sitSpy).toHaveBeenCalledTimes(2)
    expect(sitSpy).toHaveBeenLastCalledWith('r1', 'chair-1')
  })
})
