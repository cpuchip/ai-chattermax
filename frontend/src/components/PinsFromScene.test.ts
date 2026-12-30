import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { api } from '../api'
import { state, actions } from '../store'
import { defaultRoomScene } from '../lib/sceneDefaults'
import RoomView from './RoomView.vue'

describe('togglePinsPanel switches from Gray Room to Chat and opens pins', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-bob', displayName: 'Bob', mood: '' }
    state.currentServerId = 'srv-1'
    state.currentRoomId = 'room-porch'
    state.currentDMId = ''
    state.rooms = [{
      id: 'room-porch',
      serverId: 'srv-1',
      slug: 'porch',
      name: 'porch',
      visibility: 'public',
      roomKind: 'people',
      hasScene: true,
    }]
    state.roomViewMode = {}
    state.roomScenes = {}
    state.messages = { 'room-porch': [] }
    state.pins = {
      'room-porch': [{
        messageId: 'm-1',
        roomId: 'room-porch',
        pinnedAt: '2026-12-30T19:00:00Z',
        pinnedBy: 'u-alice',
        pinnedByName: 'Alice',
        message: {
          id: 'm-1',
          num: 1,
          senderKind: 'human',
          senderId: 'u-alice',
          sender: 'Alice',
          body: 'House rules on the porch',
          ts: '2026-12-30T19:00:00Z',
          reactions: [],
        },
      }],
    }
    state.pinsOpen = false
    state.connected = true
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.rosterOpen = false
    state.shipOpen = false
    vi.spyOn(api, 'getRoomScene').mockResolvedValue({
      exists: true,
      canEdit: true,
      chairs: [],
      here: [],
      scene: defaultRoomScene(),
    })
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: state.pins['room-porch'], limit: 25 })
  })

  it('switches from Gray Room to Chat mode and renders Pinned messages panel', async () => {
    const w = mount(RoomView, {
      global: {
        stubs: {
          SceneRoomView: { template: '<div class="stub-scene-room" />' },
        },
      },
    })
    await flushPromises()

    // Starts in Gray Room (scene mode) with pins panel absent
    expect(w.find('.stub-scene-room').exists()).toBe(true)
    expect(w.find('.cm-pins-panel').exists()).toBe(false)

    // User taps "#porch -> Pinned messages" while in Gray Room
    actions.togglePinsPanel()
    await flushPromises()

    expect(state.roomViewMode['room-porch']).toBe('chat')
    expect(state.pinsOpen).toBe(true)
    expect(w.find('.stub-scene-room').exists()).toBe(false)
    expect(w.find('.cm-pins-panel').exists()).toBe(true)
    expect(w.find('.cm-pins-panel').text()).toContain('House rules on the porch')

    // Toggling again while already in Chat closes the panel
    actions.togglePinsPanel()
    await flushPromises()
    expect(state.pinsOpen).toBe(false)
    expect(w.find('.cm-pins-panel').exists()).toBe(false)

    w.unmount()
  })

  it('still opens pins in Chat mode even if pinsOpen was stale-true in Gray Room', async () => {
    state.pinsOpen = true
    state.roomViewMode['room-porch'] = 'scene'

    actions.togglePinsPanel()
    await flushPromises()

    expect(state.roomViewMode['room-porch']).toBe('chat')
    expect(state.pinsOpen).toBe(true)
  })
})
