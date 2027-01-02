import { describe, it, expect, vi, beforeEach } from 'vitest'
import { api, type Notification, type TaskView } from '../api'
import { state, actions } from '../store'

class FakeWS {
  static OPEN = 1
  static CONNECTING = 0
  readyState = 1
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  onclose: (() => void) | null = null
  onerror: (() => void) | null = null
  send = vi.fn()
  close = vi.fn()
  constructor(_url: string) {
    liveWS = this
  }
}

let liveWS: FakeWS | null = null

function makeTask(id: string, overrides: Partial<TaskView> = {}): TaskView {
  return {
    id,
    serverId: 's1',
    roomId: 'r1',
    kind: 'task',
    title: 'Fix latch',
    state: 'open',
    rev: 1,
    createdBy: { kind: 'user', id: 'u-alice', name: 'Alice' },
    asked: { kind: 'user', id: 'u-bob', name: 'Bob' },
    goalVersion: 1,
    handinVersion: 0,
    builders: [],
    checks: [],
    back: [],
    links: [],
    use: 'fresh',
    createdAt: '2027-01-02T09:00:00Z',
    updatedAt: '2027-01-02T09:00:00Z',
    ...overrides,
  }
}

describe('Finishing or deleting a task clears its bell line live', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    liveWS = null
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = FakeWS
    state.me = { id: 'u-bob', displayName: 'Bob' }
    state.servers = [{ id: 's1', slug: 's1', name: 'Alpha', ownerUserId: 'u-alice' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.tasks = {}
    state.notifications = []
    state.notificationsServerUnread = null
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
  })

  it('clears only the finished or deleted task notification from the bell live', async () => {
    const n1: Notification = {
      id: 'n-t1',
      kind: 'task_asked',
      serverId: 's1',
      roomId: 'r1',
      roomName: 'general',
      taskId: 't-1',
      messageId: '',
      from: 'Chattermax',
      snippet: 'Alice asked you to take a task',
      createdAt: '2027-01-02T09:01:00Z',
    }
    const n2: Notification = {
      id: 'n-t2',
      kind: 'task_asked',
      serverId: 's1',
      roomId: 'r1',
      roomName: 'general',
      taskId: 't-2',
      messageId: '',
      from: 'Chattermax',
      snippet: 'Alice asked you to take a task',
      createdAt: '2027-01-02T09:02:00Z',
    }

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      if (url === '/api/servers') return new Response(JSON.stringify(state.servers), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/rooms')) return new Response(JSON.stringify(state.rooms), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url === '/api/notifications') return new Response(JSON.stringify([n2, n1]), { status: 200, headers: { 'Content-Type': 'application/json', 'X-Unread-Count': '2' } })
      if (url.startsWith('/api/me/open')) return new Response(JSON.stringify({ scope: 'server', waitingCount: 2, waitsForYou: [], stuck: [], working: [], finishedWeek: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/tasks')) return new Response(JSON.stringify({ tasks: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/cards')) return new Response(JSON.stringify({ cards: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url.endsWith('/unreads')) return new Response(JSON.stringify({ rooms: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      if (url === '/api/config') return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: false }), { status: 200, headers: { 'Content-Type': 'application/json' } })
      return new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })
    })

    await actions.afterAuth()
    state.notifications = [n2, n1]
    state.notificationsServerUnread = 2
    expect(actions.unreadCount()).toBe(2)
    expect(liveWS).not.toBeNull()

    // Finishing task t-1 clears n1 immediately while leaving n2 unread
    liveWS!.onmessage?.({
      data: JSON.stringify({
        type: 'task.changed',
        channel: 'r1',
        task: makeTask('t-1', { state: 'finished', rev: 5 }),
      }),
    })
    expect(n1.readAt).toBeTruthy()
    expect(n2.readAt).toBeFalsy()
    expect(actions.unreadCount()).toBe(1)

    // Deleting task t-2 clears n2 immediately
    liveWS!.onmessage?.({
      data: JSON.stringify({
        type: 'task.changed',
        channel: 'r1',
        task: makeTask('t-2', { deleted: true, rev: 2 }),
      }),
    })
    expect(n2.readAt).toBeTruthy()
    expect(actions.unreadCount()).toBe(0)
  })
})
