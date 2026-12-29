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

const emptyOpenBoard = {
  serverId: 's1',
  waitingCount: 0,
  waitsForYou: [],
  stuck: [],
  working: [],
  finishedWeek: [],
  generatedAt: '2026-12-29T22:00:00Z',
}

describe('Gateway reconnect catch-up', () => {
  const origWS = globalThis.WebSocket
  const origFetch = globalThis.fetch

  beforeEach(async () => {
    vi.restoreAllMocks()
    localStorage.clear()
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
    vi.spyOn(api, 'rooms').mockResolvedValue([{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }])
    vi.spyOn(api, 'commands').mockResolvedValue([])
    vi.spyOn(api, 'personas').mockResolvedValue([])
    vi.spyOn(api, 'registry').mockResolvedValue([])
    vi.spyOn(api, 'listDMs').mockResolvedValue([])
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 50 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'listRoomCards').mockResolvedValue({ cards: [] })
    vi.spyOn(api, 'getRoomScene').mockResolvedValue({ exists: false, canEdit: false, chairs: [], here: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
    state.me = { id: 'u1', displayName: 'Alice' }
  })

  afterEach(async () => {
    vi.useRealTimers()
    ;(actions as unknown as { resetPendingSendsForTest?: () => void }).resetPendingSendsForTest?.()
    await actions.logout().catch(() => {})
    ;(globalThis as unknown as { WebSocket: typeof WebSocket }).WebSocket = origWS
    ;(globalThis as unknown as { fetch: typeof fetch }).fetch = origFetch
    localStorage.clear()
  })

  it('refreshes Waits for me and notifications after gateway reconnect', async () => {
    vi.useFakeTimers()
    const meOpenSpy = vi.spyOn(api, 'meOpen').mockResolvedValue({
      ...emptyOpenBoard,
      waitingCount: 1,
      waitsForYou: [{ id: 'c1', kind: 'card', serverId: 's1', roomId: 'r1', roomName: 'general', title: 'Old card' } as never],
    })
    const notifSpy = vi.spyOn(api, 'notifications').mockResolvedValue([])

    await actions.afterAuth()
    await flushPromises()
    expect(FakeWS.instances.length).toBe(1)
    const ws1 = FakeWS.instances[0]

    const openCallsBefore = meOpenSpy.mock.calls.length
    const notifCallsBefore = notifSpy.mock.calls.length

    // While disconnected, another device answered the card and a new notification arrived.
    meOpenSpy.mockResolvedValue({ ...emptyOpenBoard, waitingCount: 0, waitsForYou: [] })
    notifSpy.mockResolvedValue([
      {
        id: 'n1',
        kind: 'mention',
        channelId: 'r1',
        roomId: 'r1',
        messageId: 'm-new',
        sender: 'Bob',
        body: '@Alice hi',
        ts: '2026-12-29T22:01:00Z',
        read: false,
      } as never,
    ])

    ws1.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    expect(FakeWS.instances.length).toBeGreaterThanOrEqual(2)

    expect(meOpenSpy.mock.calls.length).toBeGreaterThan(openCallsBefore)
    expect(notifSpy.mock.calls.length).toBeGreaterThan(notifCallsBefore)
    expect(state.openBoard?.waitingCount).toBe(0)
    expect(state.notifications.some((n) => n.id === 'n1')).toBe(true)
  })

  it('reconciles closed-thread pending sends on reconnect so committed replies never trigger a false unsent banner', async () => {
    vi.useFakeTimers()
    vi.spyOn(api, 'meOpen').mockResolvedValue(emptyOpenBoard)
    vi.spyOn(api, 'notifications').mockResolvedValue([])

    const rootMsg = {
      id: 'm-root',
      num: 1,
      roomId: 'r1',
      senderId: 'u2',
      sender: 'Bob',
      senderKind: 'human' as const,
      body: 'Root message',
      ts: '2026-12-29T22:00:00Z',
    }
    const committedReply = {
      id: 'm-reply-srv',
      num: 2,
      roomId: 'r1',
      threadRootId: 'm-root',
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human' as const,
      body: 'Committed before drop',
      ts: '2026-12-29T22:00:05Z',
    }
    const getThreadSpy = vi.spyOn(api, 'getThread').mockResolvedValue({
      root: {
        ...rootMsg,
        thread: { count: 1, lastAt: committedReply.ts, lastSender: 'Alice', lastSenderKind: 'human' },
      },
      messages: [committedReply],
      total: 1,
    })

    await actions.afterAuth()
    await flushPromises()
    const ws1 = FakeWS.instances[0]

    state.messages.r1 = [rootMsg]
    state.threadRoots['m-root'] = rootMsg
    state.threadMessages['m-root'] = []
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }

    // User sends a reply, server commits it, echo is lost, user closes thread panel.
    actions.sendThreadReply('r1', 'm-root', 'Committed before drop')
    expect(state.threadMessages['m-root'].some((m) => m.id.startsWith('local-'))).toBe(true)
    state.activeThread = null

    // Gateway drops and reconnects before the 10s unsent timeout.
    ws1.close()
    await vi.advanceTimersByTimeAsync(2500)
    await flushPromises()
    expect(FakeWS.instances.length).toBeGreaterThanOrEqual(2)
    expect(getThreadSpy).toHaveBeenCalledWith('r1', 'm-root')

    // Advance past 10s: must NOT show a false unsent banner or unsent local row.
    await vi.advanceTimersByTimeAsync(10_500)
    await flushPromises()
    expect(state.unsentThreadNotice.r1).toBeUndefined()
    expect(Object.keys(state.unsentIds)).toEqual([])
    expect(state.threadMessages['m-root'].map((m) => m.id)).toEqual(['m-reply-srv'])
  })
})
