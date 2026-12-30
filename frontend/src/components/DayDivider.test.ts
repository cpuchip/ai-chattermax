import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { state } from '../store'
import { api, type Message } from '../api'
import RoomView from './RoomView.vue'

function makeMsg(id: string, num: number, body: string, ts: string, senderId = 'u-bob', sender = 'Bob'): Message {
  return {
    id,
    num,
    senderId,
    sender,
    senderKind: 'human',
    body,
    ts,
    reactions: [],
  }
}

describe('RoomView day dividers between calendar days', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.currentServerId = 'srv-1'
    state.rooms = [{ id: 'r1', serverId: 'srv-1', slug: 'porch', name: 'porch', visibility: 'public', roomKind: 'people' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.tasks = {}
    state.cards = {}
    state.pins = {}
    state.roomViewMode = {}
    state.roomScenes = {}
    state.roomReadMarks = {}
    state.roomUnread = {}
    state.viewingAround = {}
    state.hasOlder = {}
    state.connected = true
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.rosterOpen = false
    state.shipOpen = false
    vi.spyOn(api, 'markRoomRead').mockResolvedValue({
      roomId: 'r1', hasReadMark: true, lastReadNum: 10, lastReadId: 'm10', unreadCount: 0, countedToNum: 10,
    })
  })

  it('shows local-time day dividers across days, works alongside New messages, and updates cleanly when older messages prepend', async () => {
    const now = new Date()
    const todayLocal = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 14, 30, 0)
    const yesterdayLocal = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 20, 54, 0)
    const yesterdayEarlier = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 9, 15, 0)
    const twoDaysAgoLocal = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 2, 18, 0, 0)

    state.roomReadMarks.r1 = { hasMark: true, lastReadNum: 1, lastReadId: 'm-y2' }
    state.messages.r1 = [
      makeMsg('m-y2', 1, 'Last night note', yesterdayLocal.toISOString()),
      makeMsg('m-t1', 2, 'Good afternoon', todayLocal.toISOString()),
    ]

    const w = mount(RoomView)
    await flushPromises()

    const dayLabels = w.findAll('.cm-day-line').map((el) => el.text())
    expect(dayLabels).toEqual(['Yesterday', 'Today'])

    // "New messages" divider also renders on m-t1 right after the Today day divider
    const unreadLine = w.find('.cm-unread-line')
    expect(unreadLine.exists()).toBe(true)
    expect(unreadLine.text()).toBe('New messages')

    // Prepend older messages (two days ago + earlier yesterday):
    // Yesterday divider moves cleanly to m-y1 (no duplicate Yesterday on m-y2),
    // and twoDaysAgo gets its own formatted local date divider.
    state.messages.r1 = [
      makeMsg('m-old', 0, 'Two days ago', twoDaysAgoLocal.toISOString()),
      makeMsg('m-y1', 0, 'Yesterday morning', yesterdayEarlier.toISOString()),
      ...state.messages.r1,
    ]
    await flushPromises()

    const afterPrepend = w.findAll('.cm-day-line').map((el) => el.text())
    expect(afterPrepend).toHaveLength(3)
    expect(afterPrepend[1]).toBe('Yesterday')
    expect(afterPrepend[2]).toBe('Today')
    expect(afterPrepend[0]).not.toBe('Yesterday')
    expect(afterPrepend[0]).not.toBe('Today')
    expect(afterPrepend[0].length).toBeGreaterThan(2)

    w.unmount()
  })

  it('omits a redundant day divider when all loaded messages are from today', async () => {
    const now = new Date()
    const t1 = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 10, 0, 0)
    const t2 = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 10, 5, 0)
    state.messages.r1 = [
      makeMsg('m-1', 1, 'First today', t1.toISOString()),
      makeMsg('m-2', 2, 'Second today', t2.toISOString()),
    ]
    const w = mount(RoomView)
    await flushPromises()
    expect(w.findAll('.cm-day-line')).toHaveLength(0)
    w.unmount()
  })
})
