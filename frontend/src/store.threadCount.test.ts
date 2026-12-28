import { describe, it, expect, beforeEach } from 'vitest'
import { state, applyMessageDeleteToState } from './store'

describe('thread reply counts on delete', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.currentRoomId = 'r1'
    state.activeThread = null
    state.threadRoots = {}
    state.threadMessages = {}
    state.messages = {
      r1: [
        {
          id: 'root-1',
          num: 1,
          roomId: 'r1',
          senderId: 'u1',
          sender: 'Alice',
          senderKind: 'human',
          body: 'Root message',
          ts: '2026-12-28T08:00:00Z',
          thread: { count: 5, lastAt: '2026-12-28T08:05:00Z', lastSender: 'Bob', lastSenderKind: 'human' },
        },
      ],
    }
  })

  it('uses authoritative server threadSummary on message.deleted for an unopened thread (never wipes 5 replies)', () => {
    // 6th reply arrives live while thread is unopened, then is deleted
    state.threadMessages['root-1'] = [
      {
        id: 'rep-6',
        num: 6,
        roomId: 'r1',
        threadRootId: 'root-1',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Oops',
        ts: '2026-12-28T08:06:00Z',
      },
    ]
    state.messages.r1[0].thread = { count: 6, lastAt: '2026-12-28T08:06:00Z', lastSender: 'Bob', lastSenderKind: 'human' }

    applyMessageDeleteToState(
      'r1',
      'rep-6',
      '2026-12-28T08:06:30Z',
      undefined,
      undefined,
      'root-1',
      { count: 5, lastAt: '2026-12-28T08:05:00Z', lastSender: 'Bob', lastSenderKind: 'human' },
    )

    expect(state.messages.r1[0].thread?.count).toBe(5)
    expect(state.messages.r1[0].thread?.lastSender).toBe('Bob')
  })

  it('clears thread summary when server reports null (0 live replies left)', () => {
    applyMessageDeleteToState('r1', 'rep-1', '2026-12-28T08:06:30Z', undefined, undefined, 'root-1', null)
    expect(state.messages.r1[0].thread).toBeUndefined()
  })
})
