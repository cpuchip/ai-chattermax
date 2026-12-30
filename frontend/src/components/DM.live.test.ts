import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { Gateway } from '../gateway'
import { api } from '../api'
import { state, actions } from '../store'
import Sidebar from './Sidebar.vue'
import Shell from './Shell.vue'

describe('First-time DM live push and unread badge', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-bob', displayName: 'Bob', mood: '' }
    state.servers = [{ id: 'srv-1', slug: 'ship', name: 'Main Ship', ownerUserId: 'u-alice' }]
    state.currentServerId = 'srv-1'
    state.rooms = [{ id: 'room-porch', serverId: 'srv-1', slug: 'porch', name: 'porch', visibility: 'public', roomKind: 'people' }]
    state.currentRoomId = 'room-porch'
    state.dms = []
    state.currentDMId = ''
    state.personas = []
    state.registry = []
    state.roomUnread = {}
    state.notifications = []
    state.notificationsServerUnread = 0
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
    state.openBoard = null
    state.drafts = {}
    state.connected = true
    state.shipEnabled = false
    state.shipOpen = false
    state.bridgeEnabled = false
    state.sharedPageEnabled = false
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.rosterOpen = false
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 25 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'listRoomCards').mockResolvedValue({ cards: [] })
    vi.spyOn(api, 'roomNotificationPref').mockResolvedValue({ roomId: 'room-porch', roomKind: 'people', mode: 'called', summary: 'Called' })
    vi.spyOn(api, 'getRoomScene').mockResolvedValue({ exists: false, canEdit: false, chairs: [], here: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
  })

  it('Gateway parses dm.added frame and forwards dm + hasUnread', () => {
    const onDMAdded = vi.fn()
    const gw = new Gateway({ onDMAdded })
    const handle = (gw as unknown as { handle: (raw: string) => void }).handle.bind(gw)

    handle(JSON.stringify({
      type: 'dm.added',
      dm: { id: 'dm-1', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      hasUnread: true,
    }))

    expect(onDMAdded).toHaveBeenCalledTimes(1)
    expect(onDMAdded).toHaveBeenCalledWith(
      { id: 'dm-1', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      true,
    )
  })

  it('adds DM live to Sidebar with unread count and mobile menu dot, then clears on selectDM', async () => {
    const sb = mount(Sidebar)
    const sh = mount(Shell, {
      global: {
        stubs: {
          Sidebar: true,
          RoomView: true,
          RosterPanel: true,
          SettingsView: true,
          AttachAgentView: true,
          AlertsView: true,
          WaitsForMeView: true,
          SharedPageView: true,
          BridgeView: true,
          ShipView: true,
          ScripturePanel: true,
          CharacterPanel: true,
          PicturePanel: true,
          ThreadPanel: true,
          SearchModal: true,
          QuickSwitcher: true,
        },
      },
    })
    await flushPromises()

    expect(state.dms).toHaveLength(0)
    expect(sh.find('.cm-menu-dot').exists()).toBe(false)

    // 1. First-time DM opened (hasUnread=false) -> appears in sidebar with no badge
    actions.applyDMAdded(
      { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      false,
    )
    await flushPromises()
    expect(state.dms.map((d) => d.id)).toEqual(['dm-alice'])
    expect(sb.text()).toContain('Alice')
    expect(sb.find('.cm-room-unread-count').exists()).toBe(false)
    expect(sh.find('.cm-menu-dot').exists()).toBe(false)

    // 2. Two incoming DM messages while Bob is still in #porch
    actions.applyDMAdded(
      { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      true,
    )
    actions.applyDMAdded(
      { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      true,
    )
    await flushPromises()

    expect(sb.find('.cm-room-unread-count').text()).toBe('2')
    expect(sh.find('.cm-menu-dot').exists()).toBe(true)

    // 3. Selecting the DM clears unread count and mobile dot
    actions.selectDM('dm-alice')
    await flushPromises()
    expect(sb.find('.cm-room-unread-count').exists()).toBe(false)
    expect(sh.find('.cm-menu-dot').exists()).toBe(false)

    // 4. Another message while Bob is actively viewing the DM does not add unread
    actions.applyDMAdded(
      { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      true,
    )
    await flushPromises()
    expect(sb.find('.cm-room-unread-count').exists()).toBe(false)

    // 5. Deleting DM and receiving a fresh DM brings it back live with unread badge 1
    vi.spyOn(api, 'deleteDM').mockResolvedValue(undefined)
    await actions.deleteDM('dm-alice')
    expect(state.dms).toHaveLength(0)

    actions.applyDMAdded(
      { id: 'dm-alice-2', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
      true,
    )
    await flushPromises()
    expect(state.dms.map((d) => d.id)).toEqual(['dm-alice-2'])
    expect(sb.find('.cm-room-unread-count').text()).toBe('1')

    sb.unmount()
    sh.unmount()
  })

  it('clears channel active highlight and shows DM name in desktop top readout when viewing a DM', async () => {
    state.dms = [
      { id: 'dm-alice', kind: 'user_user', otherId: 'u-alice', otherName: 'Alice', otherKind: 'human' },
    ]
    actions.selectDM('dm-alice')

    const sb = mount(Sidebar)
    const sh = mount(Shell, {
      global: {
        stubs: {
          Sidebar: true,
          RoomView: true,
          RosterPanel: true,
          SettingsView: true,
          AttachAgentView: true,
          AlertsView: true,
          WaitsForMeView: true,
          SharedPageView: true,
          BridgeView: true,
          ShipView: true,
          ScripturePanel: true,
          CharacterPanel: true,
          PicturePanel: true,
          ThreadPanel: true,
          SearchModal: true,
          QuickSwitcher: true,
        },
      },
    })
    await flushPromises()

    const activePills = sb.findAll('.cm-pill.active').map((el) => el.text())
    expect(activePills).toHaveLength(1)
    expect(activePills[0]).toContain('Alice')
    expect(activePills[0]).not.toContain('porch')

    const readout = sh.find('.cm-readout').text()
    expect(readout).toContain('@Alice')
    expect(readout).not.toContain('#porch')

    sb.unmount()
    sh.unmount()
  })

  it('clears DM unread whenever the open DM becomes visible again (from Waits for me, phone drawer, or DM link)', async () => {
    const dm = { id: 'dm-bob', kind: 'user_user', otherId: 'u-bob', otherName: 'Bob', otherKind: 'human' }
    state.dms = [dm]
    state.dmUnread = {}

    // 1. Coming back from "Waits for me" clears unread on the active DM
    actions.selectDM('dm-bob')
    state.ui.view = 'waits'
    actions.applyDMAdded(dm, true)
    expect(state.dmUnread['dm-bob']).toBe(1)
    actions.openChat()
    await flushPromises()
    expect(state.currentDMId).toBe('dm-bob')
    expect(state.dmUnread['dm-bob'] ?? 0).toBe(0)

    // 2. Closing the phone drawer clears unread on the active DM
    state.ui.drawer = true
    actions.applyDMAdded(dm, true)
    expect(state.dmUnread['dm-bob']).toBe(1)
    state.ui.drawer = false
    await flushPromises()
    expect(state.dmUnread['dm-bob'] ?? 0).toBe(0)

    // 3. Following a link to a DM message (at live tail) clears unread
    actions.selectRoom('room-porch')
    actions.applyDMAdded(dm, true)
    expect(state.dmUnread['dm-bob']).toBe(1)
    vi.spyOn(api, 'dmMessagesAround').mockResolvedValue({
      targetId: 'm-dm-1',
      messages: [{
        id: 'm-dm-1',
        senderId: 'u-bob',
        sender: 'Bob',
        senderKind: 'human',
        body: 'hi',
        ts: '2026-12-30T21:00:00Z',
      }],
      hasOlder: false,
      hasNewer: false,
      changeSeq: 1,
    })
    await actions.openDMMessageLink('dm-bob', 'm-dm-1')
    await flushPromises()
    expect(state.currentDMId).toBe('dm-bob')
    expect(state.dmUnread['dm-bob'] ?? 0).toBe(0)
  })
})
