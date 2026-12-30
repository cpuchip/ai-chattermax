import { describe, expect, it } from 'vitest'
import { computeRoomLoudCounts, formatChannelUnreadSR, formatLoudBadge } from './roomUnread'
import type { Notification, OpenBoard, OpenItem } from '../api'

function makeMention(i: number, roomId = 'r-workshop'): Notification {
  return {
    id: `n-${i}`,
    kind: 'mention',
    roomId,
    roomName: 'workshop',
    messageId: `m-${i}`,
    from: 'Frank',
    snippet: `ping ${i}`,
    createdAt: '2026-12-30T00:00:00Z',
  }
}

function makeTaskNotif(i: number, roomId = 'r-plans'): Notification {
  return {
    id: `nt-${i}`,
    kind: 'task_asked',
    roomId,
    roomName: 'plans',
    messageId: '',
    from: 'Chattermax',
    snippet: 'Alice asked you to take a task',
    createdAt: '2026-12-30T00:00:00Z',
  }
}

function makeWaitingTask(id: string, roomId = 'r-plans'): OpenItem {
  return {
    id,
    kind: 'task',
    group: 'waits_for_you',
    serverId: 's1',
    serverName: 'Ship',
    roomId,
    roomName: 'plans',
    roomVisibility: 'public',
    roomKind: 'people',
    roomStopped: false,
    title: 'Sand the rail',
    needed: 'Waiting for your promise',
    state: 'open',
    waiterCount: 1,
    countsOnBadge: true,
    createdAt: '2026-12-30T00:00:00Z',
    updatedAt: '2026-12-30T00:00:00Z',
  }
}

function makeBoard(items: OpenItem[]): OpenBoard {
  return {
    serverId: 's1',
    waitingCount: items.length,
    waitsForYou: items,
    stuck: [],
    working: [],
    finishedWeek: [],
    generatedAt: '2026-12-30T00:00:00Z',
  }
}

describe('roomUnread loud badge cap and deduplication', () => {
  it('formats live >50 room mentions as 50+ to match reload and the bell', () => {
    const notes = Array.from({ length: 56 }, (_, i) => makeMention(i + 1))
    const map = computeRoomLoudCounts(notes, null, () => false)
    const entry = map.get('r-workshop')
    expect(entry).toBeDefined()
    expect(entry!.capped).toBe(true)
    expect(formatLoudBadge(entry!.count, entry!.capped)).toBe('50+')
    expect(formatLoudBadge(56, false)).toBe('50+')
    expect(formatLoudBadge(50, true)).toBe('50+')
    expect(formatLoudBadge(50, false)).toBe('50')
    expect(formatChannelUnreadSR(0, entry!.count, entry!.capped)).toBe('50+ for you')
  })

  it('does not double-count a task between unread task_asked notifications and openBoard.waitsForYou', () => {
    // 1. 1 unread task_asked + 1 waiting task in #plans -> 1 (not 2)
    const oneTask = computeRoomLoudCounts(
      [makeTaskNotif(1, 'r-plans')],
      makeBoard([makeWaitingTask('t-1', 'r-plans')]),
      () => false,
    )
    expect(oneTask.get('r-plans')?.count).toBe(1)

    // 2. 1 task + 1 mention in #plans -> 2 (not 3)
    const taskPlusMention = computeRoomLoudCounts(
      [makeTaskNotif(1, 'r-plans'), makeMention(1, 'r-plans')],
      makeBoard([makeWaitingTask('t-1', 'r-plans')]),
      () => false,
    )
    expect(taskPlusMention.get('r-plans')?.count).toBe(2)

    // 3. 1 unread task_asked + 2 waiting tasks -> 2 (extra waiting task still counted)
    const twoTasksOneAlert = computeRoomLoudCounts(
      [makeTaskNotif(1, 'r-plans')],
      makeBoard([makeWaitingTask('t-1', 'r-plans'), makeWaitingTask('t-2', 'r-plans')]),
      () => false,
    )
    expect(twoTasksOneAlert.get('r-plans')?.count).toBe(2)

    // 4. 0 unread task_asked (alert read or quiet) + 1 waiting task -> 1
    const onlyWaiting = computeRoomLoudCounts(
      [],
      makeBoard([makeWaitingTask('t-1', 'r-plans')]),
      () => false,
    )
    expect(onlyWaiting.get('r-plans')?.count).toBe(1)

    // 5. 1 unread task_asked + 0 waiting tasks (task already finished, alert unread) -> 1
    const onlyAlert = computeRoomLoudCounts(
      [makeTaskNotif(1, 'r-plans')],
      makeBoard([]),
      () => false,
    )
    expect(onlyAlert.get('r-plans')?.count).toBe(1)
  })
})
