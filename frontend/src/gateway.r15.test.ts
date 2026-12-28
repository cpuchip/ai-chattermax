import { afterEach, describe, expect, it, vi } from 'vitest'
import { Gateway } from './gateway'
import { api, type Message, type Room, type TaskView } from './api'
import { actions, applyMessageDeleteToState, mergeRoomWithWorkRev, state } from './store'

class FakeWebSocket {
  static OPEN = 1
  static instances: FakeWebSocket[] = []
  readyState = FakeWebSocket.OPEN
  sent: any[] = []
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  constructor(public url: string) {
    FakeWebSocket.instances.push(this)
  }
  send(data: string) {
    this.sent.push(JSON.parse(data))
  }
  close() {
    this.readyState = 3
  }
  emit(obj: unknown) {
    this.onmessage?.({ data: JSON.stringify(obj) })
  }
}

describe('Gateway change-sync pagination and thread-delete broadcast', () => {
  afterEach(() => {
    FakeWebSocket.instances = []
    vi.unstubAllGlobals()
  })

  it('requests additional history pages while a full 200-change page comes back so changes >200 are never lost', () => {
    vi.stubGlobal('WebSocket', FakeWebSocket)
    vi.stubGlobal('location', { protocol: 'http:', host: 'chat.test' })

    const seenUpdated: Message[] = []
    const changeOnlyFlags: boolean[] = []
    const gw = new Gateway({
      onHistory: (_ch, _msgs, updated, _seq, changeOnly) => {
        changeOnlyFlags.push(Boolean(changeOnly))
        if (updated) seenUpdated.push(...updated)
      },
    })
    gw.connect()
    const ws = FakeWebSocket.instances[0]
    ws.onopen?.()
    gw.setChangeSeq('r1', 0)
    gw.subscribe('r1')

    const page1: Message[] = Array.from({ length: 200 }, (_, i) => ({
      id: `m-${i + 1}`,
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: `edit ${i + 1}`,
      ts: '2026-12-28T08:00:00Z',
      changeSeq: i + 1,
    }))
    ws.emit({ type: 'history', channel: 'r1', changeSeq: 200, messages: [], updated: page1 })

    const followUps = ws.sent.filter((f) => f.type === 'history')
    expect(followUps.length).toBe(1)
    expect(followUps[0]).toMatchObject({ type: 'history', channel: 'r1', afterChangeSeq: 200 })

    const page2: Message[] = Array.from({ length: 5 }, (_, i) => ({
      id: `m-${201 + i}`,
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: `edit ${201 + i}`,
      ts: '2026-12-28T08:01:00Z',
      changeSeq: 201 + i,
    }))
    ws.emit({ type: 'history', channel: 'r1', changeSeq: 205, messages: [], updated: page2 })

    expect(seenUpdated.length).toBe(205)
    expect(seenUpdated[204].id).toBe('m-205')
    expect(changeOnlyFlags).toEqual([false, true])
    // Short page (<200) stops pagination cleanly.
    expect(ws.sent.filter((f) => f.type === 'history').length).toBe(1)
  })

  it('forwards threadRootId and authoritative thread summary on message.deleted frames', () => {
    vi.stubGlobal('WebSocket', FakeWebSocket)
    vi.stubGlobal('location', { protocol: 'http:', host: 'chat.test' })

    const received: any[] = []
    const gw = new Gateway({
      onMessageDeleted: (ch, id, delAt, _att, _note, _seq, threadRootId, thread) => {
        received.push({ ch, id, delAt, threadRootId, thread })
      },
    })
    gw.connect()
    const ws = FakeWebSocket.instances[0]
    ws.emit({
      type: 'message.deleted',
      channel: 'r1',
      messageId: 'rep-1',
      deletedAt: '2026-12-28T08:05:00Z',
      changeSeq: 42,
      threadRootId: 'root-1',
      thread: { count: 1, lastAt: '2026-12-28T08:02:00Z', lastSender: 'Bob', lastSenderKind: 'human' },
    })

    expect(received.length).toBe(1)
    expect(received[0].threadRootId).toBe('root-1')
    expect(received[0].thread).toMatchObject({ count: 1, lastSender: 'Bob' })
  })

  it('lowers main-room thread reply count on a page where the thread was never opened', () => {
    state.messages['r-unopened'] = [
      {
        id: 'root-unopened',
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body: 'Top-level topic',
        ts: '2026-12-28T08:00:00Z',
        thread: { count: 2, lastAt: '2026-12-28T08:02:00Z', lastSender: 'Bob', lastSenderKind: 'human' },
      },
    ]
    delete state.threadMessages['root-unopened']

    // Authoritative summary from live message.deleted frame: 2 -> 1
    applyMessageDeleteToState(
      'r-unopened',
      'rep-1',
      '2026-12-28T08:03:00Z',
      undefined,
      undefined,
      'root-unopened',
      { count: 1, lastAt: '2026-12-28T08:01:00Z', lastSender: 'Alice', lastSenderKind: 'human' },
    )
    expect(state.messages['r-unopened'][0].thread).toMatchObject({ count: 1, lastSender: 'Alice' })

    // Last reply deleted -> count=0 clears the thread badge completely.
    applyMessageDeleteToState(
      'r-unopened',
      'rep-2',
      '2026-12-28T08:04:00Z',
      undefined,
      undefined,
      'root-unopened',
      { count: 0, lastAt: '', lastSender: '', lastSenderKind: '' },
    )
    expect(state.messages['r-unopened'][0].thread).toBeUndefined()
    delete state.messages['r-unopened']
  })

  it('mergeRoomWithWorkRev treats missing workRev as 0 and refuses older states', () => {
    const newer: Room = {
      id: 'r1', serverId: 's1', slug: 'gen', name: 'general', visibility: 'public', topic: '',
      roomKind: 'working', workingPaused: true, workRev: 5,
      stops: [{ userId: 'u2', name: 'Bob', stoppedAt: '2026-12-28T09:00:00Z' }],
    }
    const staleWithoutRev: Room = {
      id: 'r1', serverId: 's1', slug: 'gen', name: 'general', visibility: 'public', topic: 'new topic',
      roomKind: 'working', workingPaused: false, stops: [],
    }
    const kept = mergeRoomWithWorkRev(newer, staleWithoutRev)
    expect(kept.workingPaused).toBe(true)
    expect(kept.workRev).toBe(5)
    expect(kept.stops).toHaveLength(1)
    expect(kept.topic).toBe('new topic')

    const fresh: Room = { ...staleWithoutRev, workRev: 6 }
    const updated = mergeRoomWithWorkRev(newer, fresh)
    expect(updated.workingPaused).toBe(false)
    expect(updated.workRev).toBe(6)
    expect(updated.stops).toEqual([])
  })

  it('loadRoomTasks preserves in-flight WS tasks and refuses to repopulate after logout', async () => {
    const wsTask = { id: 't-ws', roomId: 'r-task', rev: 2, title: 'Created via WS' } as TaskView
    const restTask = { id: 't-rest', roomId: 'r-task', rev: 1, title: 'From REST' } as TaskView
    state.me = { id: 'u1', displayName: 'Alice' }
    state.tasks['r-task'] = [wsTask]

    vi.spyOn(api, 'listRoomTasks').mockResolvedValueOnce({ tasks: [restTask] })
    await actions.loadRoomTasks('r-task')
    expect(state.tasks['r-task'].map((t) => t.id).sort()).toEqual(['t-rest', 't-ws'])

    let resolveLate!: (v: { tasks: TaskView[] }) => void
    vi.spyOn(api, 'listRoomTasks').mockReturnValueOnce(new Promise((r) => { resolveLate = r }))
    state.tasks['r-task'] = []
    const p = actions.loadRoomTasks('r-task')
    state.me = null
    resolveLate({ tasks: [restTask] })
    await p
    expect(state.tasks['r-task']).toEqual([])
    delete state.tasks['r-task']
  })
})
