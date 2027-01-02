import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import SettingsView from './SettingsView.vue'
import Shell from './Shell.vue'
import { state, actions } from '../store'
import { api } from '../api'

function resetState() {
  state.ui.view = 'chat'
  state.ui.drawer = false
  state.ui.rosterOpen = false
  state.ui.workPanelOpen = false
  state.me = { id: 'u-owner', displayName: 'Owner' }
  state.servers = [{ id: 'sv-1', slug: 'crew', name: 'Crew', ownerUserId: 'u-owner' }]
  state.currentServerId = 'sv-1'
  state.rooms = [
    {
      id: 'r-1',
      serverId: 'sv-1',
      slug: 'bench',
      name: 'bench',
      visibility: 'public',
      roomKind: 'working',
      workingUntil: new Date(Date.now() + 3_600_000).toISOString(),
      workingPaused: false,
    },
  ]
  state.currentRoomId = 'r-1'
  state.currentDMId = ''
  state.registry = [{ userId: 'u-owner', displayName: 'Owner', role: 'owner', personas: [] }]
  state.messages = {
    'r-1': [
      {
        id: 'm-sys',
        num: 1,
        roomId: 'r-1',
        senderId: 'u-owner',
        sender: 'Chattermax',
        senderKind: 'system',
        systemNotice: true,
        body: 'Working room enabled until 14:30 UTC by Owner.',
        ts: '2026-12-28T06:30:00Z',
      },
    ],
  }
  state.notifications = [
    {
      id: 'n-rest',
      kind: 'room_resting',
      roomId: 'r-1',
      roomName: 'bench',
      messageId: '',
      from: 'Chattermax',
      snippet: 'Agents are only thanking each other in #bench, so it rests. Anything new wakes it again.',
      createdAt: '2026-12-28T06:35:00Z',
    },
  ]
  state.filesEnabled = false
  state.giphy = { enabled: false, apiKey: '', rating: 'g' }
}

describe('RoomView working rooms & usage drawer', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    resetState()
  })

  it('shows working badge, one-tap Stop agents button, usage drawer with reported label and non-flat cost note, and renders systemNotice cleanly', async () => {
    const updateSpy = vi.spyOn(api, 'updateRoomWork').mockResolvedValue({
      ...state.rooms[0],
      workingPaused: true,
    })
    const usageSpy = vi.spyOn(api, 'roomUsage').mockResolvedValue({
      roomId: 'r-1',
      roomKind: 'working',
      workingUntil: state.rooms[0].workingUntil,
      workingPaused: false,
      note: 'Turns are not flat cost: later turns in a long session re-read earlier context and cost more than early ones.',
      totals: {
        serverRepliesHour: 4,
        serverRepliesDay: 12,
        serverDeliveriesHour: 5,
        serverDeliveriesDay: 15,
        reportedTurnsHour: 4,
        reportedTurnsDay: 12,
      },
      agents: [
        {
          personaId: 'p-1',
          slug: 'alpha',
          displayName: 'Alpha',
          paused: false,
          serverRepliesHour: 4,
          serverRepliesDay: 12,
          serverDeliveriesHour: 5,
          serverDeliveriesDay: 15,
          reportedTurnsHour: 4,
          reportedTurnsDay: 12,
        },
      ],
    })

    const w = mount(RoomView)
    expect(w.find('.cm-workchip').text()).toContain('Working')
    expect(w.find('.cm-sysline').text()).toContain('Working room enabled')
    expect(w.findAll('.cm-react-btn').length).toBe(0)

    // Quiet room_resting alert must not increment mention-buzz unreadCount.
    expect(actions.unreadCount()).toBe(0)

    // Open Room settings drawer (owner/admin sees "Room settings")
    const toggleBtn = w.findAll('header .cm-roomhead-acts button').find((b) => b.text().includes('Room settings'))
    expect(toggleBtn).toBeTruthy()
    await toggleBtn!.trigger('click')
    await flushPromises()
    expect(usageSpy).toHaveBeenCalledWith('r-1')
    expect(w.find('.cm-work-drawer').text()).toContain('reported')
    expect(w.find('.cm-work-drawer').text()).toContain('Turns are not flat cost')
    expect(w.find('.cm-usage-table').text()).toContain('Alpha')

    // One-tap Stop agents button in header
    const stopBtn = w.findAll('header .cm-roomhead-acts button').find((b) => b.text().includes('Stop agents'))
    expect(stopBtn).toBeTruthy()
    await stopBtn!.trigger('click')
    await flushPromises()
    expect(updateSpy).toHaveBeenCalledWith('r-1', { workingPaused: true })
    expect(w.find('.cm-workchip.stopped').text()).toBe('Stopped')
  })

  it('shows Pause button in SettingsView for a server admin who does not own the persona', () => {
    state.me = { id: 'u-admin', displayName: 'Admin' }
    state.registry = [
      { userId: 'u-owner', displayName: 'Owner', role: 'owner', personas: [] },
      { userId: 'u-admin', displayName: 'Admin', role: 'admin', personas: [] },
    ]
    state.personas = [
      {
        id: 'p-1',
        serverId: 'sv-1',
        ownerUserId: 'u-owner',
        slug: 'alpha',
        displayName: 'Alpha',
        hostKind: 'claude-channel',
        hostRef: 'alpha',
        status: 'online',
        dmEnabled: false,
        paused: false,
        respondPolicy: 'mentioned',
      },
    ]
    const w = mount(SettingsView)
    const pauseBtn = w.findAll('button').find((b) => b.text().trim() === 'Pause')
    expect(pauseBtn).toBeTruthy()
  })

  it('lets non-admin members open Usage on a people room via the mobile topbar button', async () => {
    state.me = { id: 'u-member', displayName: 'Member' }
    state.registry = [
      { userId: 'u-owner', displayName: 'Owner', role: 'owner', personas: [] },
      { userId: 'u-member', displayName: 'Member', role: 'member', personas: [] },
    ]
    state.rooms[0].roomKind = 'people'
    state.rooms[0].workingUntil = undefined
    const usageSpy = vi.spyOn(api, 'roomUsage').mockResolvedValue({
      roomId: 'r-1',
      roomKind: 'people',
      workingPaused: false,
      note: 'Turns are not flat cost.',
      totals: {
        serverRepliesHour: 0,
        serverRepliesDay: 3,
        serverDeliveriesHour: 0,
        serverDeliveriesDay: 3,
        reportedTurnsHour: 0,
        reportedTurnsDay: 3,
      },
      agents: [],
    })

    const sh = mount(Shell, { global: { stubs: { Sidebar: true, RosterPanel: true, ScripturePanel: true, CharacterPanel: true } } })
    expect(sh.find('button.cm-mobile-usage').exists()).toBe(false)
    expect(sh.find('.cm-roomhead').classes()).toContain('cm-mobile-hide')
    await sh.find('button.cm-brand-m').trigger('click')
    await flushPromises()
    const settingsBtn = sh.findAll('.cm-ch-menu .cm-ch-menu-item').find((b) => b.text().includes('Room usage'))
    expect(settingsBtn).toBeDefined()
    await settingsBtn!.trigger('click')
    await flushPromises()
    expect(state.ui.workPanelOpen).toBe(true)
    expect(usageSpy).toHaveBeenCalledWith('r-1')
    expect(sh.find('.cm-work-drawer').exists()).toBe(true)
    expect(sh.find('.cm-roomhead').classes()).not.toContain('cm-mobile-hide')
  })
})
