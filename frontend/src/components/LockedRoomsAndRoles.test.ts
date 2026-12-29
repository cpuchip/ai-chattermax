import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import SettingsView from './SettingsView.vue'
import { actions, state } from '../store'
import { api } from '../api'

describe('Locked room members panel & server role controls', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-owner', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u-owner' }]
    state.currentServerId = 's1'
    state.currentServerToken = 'tok'
    state.rooms = [
      { id: 'r-pub', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r-priv', serverId: 's1', slug: 'vault', name: 'vault', visibility: 'private' },
    ]
    state.currentRoomId = 'r-priv'
    state.currentDMId = ''
    state.messages = { 'r-pub': [], 'r-priv': [] }
    state.pins = { 'r-pub': [], 'r-priv': [] }
    state.tasks = { 'r-pub': [], 'r-priv': [] }
    state.roster = { 'r-pub': [], 'r-priv': [] }
    state.registry = [
      { userId: 'u-owner', displayName: 'Alice', role: 'owner', personas: [] },
      { userId: 'u-bob', displayName: 'Bob', role: 'member', personas: [] },
      { userId: 'u-cora', displayName: 'Cora', role: 'admin', personas: [] },
    ]
    state.personas = [
      {
        id: 'p-quill',
        serverId: 's1',
        ownerUserId: 'u-owner',
        slug: 'quill',
        displayName: 'Quill',
        hostKind: 'claude',
        status: 'active',
        dmEnabled: true,
        respondPolicy: 'mentioned',
      },
      {
        id: 'p-bob1',
        serverId: 's1',
        ownerUserId: 'u-bob',
        slug: 'bob1',
        displayName: 'BobBot1',
        hostKind: 'claude',
        status: 'active',
        dmEnabled: true,
        respondPolicy: 'mentioned',
      },
      {
        id: 'p-bob2',
        serverId: 's1',
        ownerUserId: 'u-bob',
        slug: 'bob2',
        displayName: 'BobBot2',
        hostKind: 'claude',
        status: 'active',
        dmEnabled: true,
        respondPolicy: 'mentioned',
      },
    ]
    state.roomMembers = {
      'r-priv': {
        roomId: 'r-priv',
        visibility: 'private',
        canManage: true,
        members: [{ userId: 'u-owner', displayName: 'Alice', role: 'owner' }],
        personas: [],
      },
    }
    state.ui.membersPanelOpen = false
    state.ui.workPanelOpen = false
    state.pinsOpen = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  it('starts Add selectors empty (Choose...), resets after each add, and hides controls for plain members', async () => {
    const addMemberSpy = vi.spyOn(api, 'addRoomMember').mockResolvedValue({
      roomId: 'r-priv',
      visibility: 'private',
      canManage: true,
      members: [
        { userId: 'u-owner', displayName: 'Alice', role: 'owner' },
        { userId: 'u-bob', displayName: 'Bob', role: 'member' },
      ],
      personas: [],
    })
    const addPersonaSpy = vi.spyOn(api, 'addRoomPersona').mockResolvedValue({
      roomId: 'r-priv',
      visibility: 'private',
      canManage: true,
      members: [
        { userId: 'u-owner', displayName: 'Alice', role: 'owner' },
        { userId: 'u-bob', displayName: 'Bob', role: 'member' },
      ],
      personas: [{ ...state.personas[0], ownerName: 'Alice', ownerInRoom: true }],
    })
    vi.spyOn(api, 'roomMembers').mockResolvedValue(state.roomMembers['r-priv'])
    vi.spyOn(api, 'personas').mockResolvedValue(state.personas)
    vi.spyOn(api, 'registry').mockResolvedValue(state.registry)

    const w = mount(RoomView)
    expect(w.find('button.cm-members-btn').exists()).toBe(true)
    await w.find('button.cm-members-btn').trigger('click')
    await flushPromises()
    expect(w.find('.cm-members-panel').exists()).toBe(true)
    expect(w.findAll('button.cm-members-rm')).toHaveLength(0)

    // Both selects MUST start empty ("Choose...") with Add buttons disabled.
    const personSel = w.find('select[aria-label="Choose a server member to add"]')
    const personaSel = w.find('select[aria-label="Choose an agent to add"]')
    expect((personSel.element as HTMLSelectElement).value).toBe('')
    expect((personaSel.element as HTMLSelectElement).value).toBe('')
    expect((w.findAll('button.cm-members-add-btn')[0].element as HTMLButtonElement).disabled).toBe(true)
    expect((w.findAll('button.cm-members-add-btn')[1].element as HTMLButtonElement).disabled).toBe(true)

    // Clicking disabled Add button does nothing.
    await w.findAll('button.cm-members-add-btn')[0].trigger('click')
    expect(addMemberSpy).not.toHaveBeenCalled()

    // Select Bob, add -> succeeds and resets select back to empty!
    await personSel.setValue('u-bob')
    expect((w.findAll('button.cm-members-add-btn')[0].element as HTMLButtonElement).disabled).toBe(false)
    await w.findAll('button.cm-members-add-btn')[0].trigger('click')
    await flushPromises()
    expect(addMemberSpy).toHaveBeenCalledWith('r-priv', 'u-bob')
    expect((personSel.element as HTMLSelectElement).value).toBe('')
    expect((w.findAll('button.cm-members-add-btn')[0].element as HTMLButtonElement).disabled).toBe(true)

    // Select Quill, add -> succeeds and resets select back to empty!
    await personaSel.setValue('p-quill')
    await w.findAll('button.cm-members-add-btn')[1].trigger('click')
    await flushPromises()
    expect(addPersonaSpy).toHaveBeenCalledWith('r-priv', 'p-quill')
    expect((personaSel.element as HTMLSelectElement).value).toBe('')
    expect(w.find('.cm-members-panel').text()).toContain('Bob')
    expect(w.find('.cm-members-panel').text()).toContain('Quill')

    // Plain member sees who is in the room, without Add/Remove buttons.
    state.me = { id: 'u-bob', displayName: 'Bob' }
    state.roomMembers['r-priv'] = {
      roomId: 'r-priv',
      visibility: 'private',
      canManage: false,
      members: [
        { userId: 'u-owner', displayName: 'Alice', role: 'owner' },
        { userId: 'u-bob', displayName: 'Bob', role: 'member' },
      ],
      personas: [{ ...state.personas[0], ownerName: 'Alice', ownerInRoom: true }],
    }
    await flushPromises()
    expect(w.findAll('button.cm-members-add-btn')).toHaveLength(0)
    expect(w.findAll('button.cm-members-rm')).toHaveLength(0)
    w.unmount()
  })

  it('asks before removing a person (naming their agents) or leaving own row, and marks agents whose owner is not in the room', async () => {
    const removeMemberSpy = vi.spyOn(api, 'removeRoomMember').mockResolvedValue()
    const removePersonaSpy = vi.spyOn(api, 'removeRoomPersona').mockResolvedValue()
    state.roomMembers['r-priv'] = {
      roomId: 'r-priv',
      visibility: 'private',
      canManage: true,
      members: [
        { userId: 'u-owner', displayName: 'Alice', role: 'owner' },
        { userId: 'u-cora', displayName: 'Cora', role: 'admin' },
        { userId: 'u-bob', displayName: 'Bob', role: 'member' },
      ],
      personas: [
        { ...state.personas[1], ownerName: 'Bob', ownerInRoom: true },
        { ...state.personas[2], ownerName: 'Bob', ownerInRoom: true },
        {
          id: 'p-legacy',
          serverId: 's1',
          ownerUserId: 'u-erin',
          slug: 'legacy',
          displayName: 'LegacyBot',
          hostKind: 'claude',
          status: 'active',
          dmEnabled: false,
          respondPolicy: 'mentioned',
          ownerName: 'Erin',
          ownerInRoom: false,
        },
      ],
    }
    vi.spyOn(api, 'roomMembers').mockResolvedValue(state.roomMembers['r-priv'])
    vi.spyOn(api, 'personas').mockResolvedValue(state.personas)
    vi.spyOn(api, 'registry').mockResolvedValue(state.registry)

    const w = mount(RoomView)
    await w.find('button.cm-members-btn').trigger('click')
    await flushPromises()

    // Pre-existing agent whose owner is not in room shows clear badge.
    expect(w.find('.cm-owner-out-badge').text()).toContain('owner not in this room')

    // Own row (Alice, since Cora is also admin) says "Leave", and tapping it asks "Leave this room?" without calling API.
    const rmButtons = w.findAll('button.cm-members-rm')
    expect(rmButtons[0].text()).toBe('Leave')
    await rmButtons[0].trigger('click')
    expect(removeMemberSpy).not.toHaveBeenCalled()
    expect(w.find('.cm-members-confirm-txt').text()).toBe('Leave this room?')
    await w.find('button.cm-members-cancel').trigger('click')
    expect(w.find('.cm-members-confirm').exists()).toBe(false)

    // Tapping Remove on Bob (who owns 2 agents in room) does NOT remove immediately (even on double-tap!)
    // and asks with exact wording naming the 2 agents.
    const bobRm = rmButtons[2]
    await bobRm.trigger('click')
    await bobRm.trigger('click')
    expect(removeMemberSpy).not.toHaveBeenCalled()
    expect(w.find('.cm-members-confirm-txt').text()).toBe("Take Bob and their 2 agents out? They can't read here any more.")

    // Confirming calls removeRoomMember once.
    await w.find('button.cm-members-confirm-go').trigger('click')
    await flushPromises()
    expect(removeMemberSpy).toHaveBeenCalledTimes(1)
    expect(removeMemberSpy).toHaveBeenCalledWith('r-priv', 'u-bob')

    // Removing pre-existing LegacyBot asks first, then calls removeRoomPersona.
    const legacyRm = w.findAll('button.cm-members-rm').at(-1)!
    await legacyRm.trigger('click')
    expect(removePersonaSpy).not.toHaveBeenCalled()
    expect(w.find('.cm-members-confirm-txt').text()).toContain('LegacyBot')
    await w.find('button.cm-members-confirm-go').trigger('click')
    await flushPromises()
    expect(removePersonaSpy).toHaveBeenCalledWith('r-priv', 'p-legacy')
    w.unmount()
  })

  it('lets server owner change non-owner roles in Settings, snaps select back on failure, and hides selects for non-owners', async () => {
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    const roleSpy = vi.spyOn(api, 'updateServerMemberRole').mockResolvedValue({
      userId: 'u-bob',
      displayName: 'Bob',
      role: 'admin',
    })

    const w = mount(SettingsView)
    await flushPromises()
    const selects = w.findAll('select.cm-role-sel')
    expect(selects).toHaveLength(2)
    expect(selects.map((s) => s.attributes('aria-label'))).toEqual(['Role for Bob', 'Role for Cora'])

    await selects[0].setValue('admin')
    await flushPromises()
    expect(roleSpy).toHaveBeenCalledWith('s1', 'u-bob', 'admin')
    expect(state.registry.find((m) => m.userId === 'u-bob')?.role).toBe('admin')

    // Rejected role change snaps DOM select back to previous role.
    roleSpy.mockRejectedValueOnce(new Error('cannot demote the last owner or admin of a locked room'))
    await selects[0].setValue('member')
    await flushPromises()
    expect((selects[0].element as HTMLSelectElement).value).toBe('admin')
    expect(w.text()).toContain('cannot demote')
    w.unmount()

    // Non-owner sees zero role selects.
    state.me = { id: 'u-bob', displayName: 'Bob' }
    const wBob = mount(SettingsView)
    await flushPromises()
    expect(wBob.findAll('select.cm-role-sel')).toHaveLength(0)
    wBob.unmount()
  })

  it('onUnsubscribed clears openBoard and roomNotifPrefs for the removed room and refreshes open items while keeping sibling rooms intact', async () => {
    vi.useFakeTimers()
    try {
      state.me = { id: 'u-erin', displayName: 'Erin' }
      state.currentServerId = 's1'
      state.currentRoomId = 'r-pub'
      state.rooms = [
        { id: 'r-pub', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
        { id: 'r-priv', serverId: 's1', slug: 'vault', name: 'vault', visibility: 'private' },
      ]
      state.roomNotifPrefs = {
        'r-pub': { roomId: 'r-pub', roomKind: 'people', mode: 'called', summary: 'called' },
        'r-priv': { roomId: 'r-priv', roomKind: 'people', mode: 'silent', summary: 'silent' },
      }
      state.notifications = [
        { id: 'n-pub', kind: 'mention', roomId: 'r-pub', roomName: 'general', messageId: 'm1', from: 'Alice', snippet: 'hi', createdAt: '2026-12-29T00:00:00Z' },
        { id: 'n-priv', kind: 'mention', roomId: 'r-priv', roomName: 'vault', messageId: 'm2', from: 'Alice', snippet: 'secret', createdAt: '2026-12-29T00:00:00Z' },
      ]
      const makeOpenItem = (id: string, roomId: string, group: 'waits_for_you' | 'stuck' | 'working' | 'finished_week', countsOnBadge: boolean) => ({
        id,
        kind: 'card' as const,
        group,
        serverId: 's1',
        serverName: 'Harbor',
        roomId,
        roomName: roomId === 'r-priv' ? 'vault' : 'general',
        roomVisibility: roomId === 'r-priv' ? 'private' : 'public',
        roomKind: 'people' as const,
        roomStopped: false,
        title: `Item ${id}`,
        needed: 'Waiting',
        state: 'open',
        waiterCount: 0,
        countsOnBadge,
        createdAt: '2026-12-29T00:00:00Z',
        updatedAt: '2026-12-29T00:00:00Z',
      })
      state.openBoard = {
        serverId: 's1',
        waitingCount: 2,
        waitsForYou: [
          makeOpenItem('c-pub', 'r-pub', 'waits_for_you', true),
          makeOpenItem('c-priv', 'r-priv', 'waits_for_you', true),
        ],
        stuck: [makeOpenItem('t-priv-stuck', 'r-priv', 'stuck', false)],
        working: [
          makeOpenItem('t-pub-work', 'r-pub', 'working', false),
          makeOpenItem('t-priv-work', 'r-priv', 'working', false),
        ],
        finishedWeek: [makeOpenItem('c-priv-done', 'r-priv', 'finished_week', false)],
        generatedAt: '2026-12-29T00:00:00Z',
      }

      const refreshedBoard = {
        serverId: 's1',
        waitingCount: 1,
        waitsForYou: [makeOpenItem('c-pub', 'r-pub', 'waits_for_you', true)],
        stuck: [],
        working: [makeOpenItem('t-pub-work', 'r-pub', 'working', false)],
        finishedWeek: [],
        generatedAt: '2026-12-29T00:00:01Z',
      }
      const meOpenSpy = vi.spyOn(api, 'meOpen').mockResolvedValue(refreshedBoard)

      // MUST: removed room disappears synchronously from openBoard, roomNotifPrefs, rooms, and notifications.
      actions.handleUnsubscribedForTest('r-priv')

      expect(state.rooms.map((r) => r.id)).toEqual(['r-pub'])
      expect(state.roomNotifPrefs['r-priv']).toBeUndefined()
      expect(state.openBoard?.waitingCount).toBe(1)
      expect(state.openBoard?.waitsForYou.map((i) => i.id)).toEqual(['c-pub'])
      expect(state.openBoard?.stuck).toEqual([])
      expect(state.openBoard?.working.map((i) => i.id)).toEqual(['t-pub-work'])
      expect(state.openBoard?.finishedWeek).toEqual([])
      expect(state.notifications.map((n) => n.id)).toEqual(['n-pub'])

      // TWIN: sibling room pref and items stay intact, and authoritative refresh fires at once.
      expect(state.roomNotifPrefs['r-pub']?.mode).toBe('called')
      vi.advanceTimersByTime(10)
      await flushPromises()
      expect(meOpenSpy).toHaveBeenCalledTimes(1)
      expect(meOpenSpy).toHaveBeenCalledWith('s1')
    } finally {
      vi.useRealTimers()
    }
  })
})
