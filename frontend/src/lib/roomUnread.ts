import type { Notification, OpenBoard } from '../api'

export interface RoomLoudEntry {
  count: number
  capped: boolean
}

export function formatQuietUnread(count: number): string {
  if (!count || count <= 0) return ''
  return count >= 100 ? '99+' : String(count)
}

export function formatLoudBadge(count: number, capped: boolean): string {
  if (!count || count <= 0) return ''
  if (capped || count > 50) return '50+'
  return String(count)
}

/**
 * Computes per-room "loud" counts: unread ringing notifications (mentions,
 * thread replies, decision cards, tasks) plus open items waiting on the user
 * in that room (deduplicated against unread decision_card notifications by id
 * and against unread task_asked notifications per room).
 */
export function computeRoomLoudCounts(
  notifications: Notification[],
  openBoard: OpenBoard | null,
  isRoomCallsCapped: (roomId: string) => boolean,
): Map<string, RoomLoudEntry> {
  const counts = new Map<string, number>()
  const countedCardIds = new Map<string, Set<string>>()
  const countedTaskNotifs = new Map<string, number>()

  for (const n of notifications) {
    if (n.readAt || n.quiet || !n.roomId) continue
    if (n.kind !== 'mention' && n.kind !== 'decision_card' && n.kind !== 'task_asked') {
      continue
    }
    counts.set(n.roomId, (counts.get(n.roomId) ?? 0) + 1)
    if (n.kind === 'decision_card' && n.cardId) {
      let set = countedCardIds.get(n.roomId)
      if (!set) {
        set = new Set<string>()
        countedCardIds.set(n.roomId, set)
      }
      set.add(n.cardId)
    } else if (n.kind === 'task_asked') {
      countedTaskNotifs.set(n.roomId, (countedTaskNotifs.get(n.roomId) ?? 0) + 1)
    }
  }

  for (const item of openBoard?.waitsForYou ?? []) {
    if (!item.roomId || item.countsOnBadge === false) continue
    if (item.kind === 'card' && countedCardIds.get(item.roomId)?.has(item.id)) {
      continue
    }
    if (item.kind === 'task') {
      const rem = countedTaskNotifs.get(item.roomId) ?? 0
      if (rem > 0) {
        countedTaskNotifs.set(item.roomId, rem - 1)
        continue
      }
    }
    counts.set(item.roomId, (counts.get(item.roomId) ?? 0) + 1)
  }

  const out = new Map<string, RoomLoudEntry>()
  for (const [roomId, count] of counts.entries()) {
    if (count <= 0) continue
    out.set(roomId, {
      count,
      capped: isRoomCallsCapped(roomId) || count > 50,
    })
  }
  return out
}

/**
 * Screen reader text for a channel's unread state, e.g.
 * "4 new messages, 1 for you", "1 new message", or "2 for you".
 */
export function formatChannelUnreadSR(quietCount: number, loudCount: number, loudCapped: boolean): string {
  const parts: string[] = []
  if (quietCount > 0) {
    if (quietCount >= 100) parts.push('99+ new messages')
    else if (quietCount === 1) parts.push('1 new message')
    else parts.push(`${quietCount} new messages`)
  }
  if (loudCount > 0) {
    parts.push(`${formatLoudBadge(loudCount, loudCapped)} for you`)
  }
  return parts.join(', ')
}
