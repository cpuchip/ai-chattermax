import { describe, it, expect, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import AlertsView from './AlertsView.vue'
import { actions, formatRoomNotifSummary, state } from '../store'

describe('Quiet bell notifications', () => {
  beforeEach(() => {
    state.notifications = []
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
    state.roomNotifPrefs = {}
    state.rooms = []
  })

  it('excludes quiet notifications and room_resting from unreadCount', () => {
    state.notifications = [
      { id: '1', kind: 'mention', roomId: 'r1', messageId: 'm1', from: 'Alice', snippet: 'Hi', createdAt: '2026-12-29T00:00:00Z' },
      { id: '2', kind: 'decision_card', roomId: 'r1', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', quiet: true, createdAt: '2026-12-29T00:01:00Z' },
      { id: '3', kind: 'room_resting', roomId: 'r1', messageId: '', from: 'Chattermax', snippet: 'Room resting', quiet: true, createdAt: '2026-12-29T00:02:00Z' },
      { id: '4', kind: 'task_asked', roomId: 'r1', messageId: '', from: 'Chattermax', snippet: 'Alice asked you to take a task', createdAt: '2026-12-29T00:03:00Z' },
    ]
    expect(actions.unreadCount()).toBe(2)
  })

  it('renders plain tags for decision, task, resting, and silent rows', () => {
    state.notifications = [
      { id: 'd1', kind: 'decision_card', roomId: 'r1', roomName: 'Work', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', quiet: true, createdAt: '2026-12-29T00:01:00Z' },
      { id: 't1', kind: 'task_asked', roomId: 'r1', roomName: 'Work', messageId: '', from: 'Chattermax', snippet: 'Alice asked you to take a task', createdAt: '2026-12-29T00:02:00Z' },
      { id: 'r1', kind: 'room_resting', roomId: 'r1', roomName: 'Work', messageId: '', from: 'Chattermax', snippet: 'Resting', quiet: true, createdAt: '2026-12-29T00:03:00Z' },
    ]
    const w = mount(AlertsView)
    const rows = w.findAll('.cm-alert')
    expect(rows).toHaveLength(3)

    expect(rows[0].classes()).toContain('quiet')
    expect(rows[0].classes()).not.toContain('unread')
    expect(rows[0].text()).toContain('decision')
    expect(rows[0].text()).toContain('silent')

    expect(rows[1].classes()).toContain('unread')
    expect(rows[1].text()).toContain('task')
    expect(rows[1].text()).not.toContain('silent')

    expect(rows[2].classes()).toContain('quiet')
    expect(rows[2].text()).toContain('resting')
  })

  it('formats exact one-sentence room notification summaries', () => {
    expect(formatRoomNotifSummary('people', 'called')).toContain('threads you joined')
    expect(formatRoomNotifSummary('working', 'called')).toContain('Agents and thread replies stay silent')
    expect(formatRoomNotifSummary('working', 'silent')).toContain('Nothing rings')
    expect(formatRoomNotifSummary('people', 'silent')).toContain('Decision cards still appear in Alerts')
  })
})
