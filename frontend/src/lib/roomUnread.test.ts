import { describe, expect, it } from 'vitest'
import { computeRoomLoudCounts, formatChannelUnreadSR, formatLoudBadge } from './roomUnread'
import type { Notification } from '../api'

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

describe('roomUnread loud badge cap', () => {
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
})
