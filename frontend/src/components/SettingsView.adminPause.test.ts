import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import SettingsView from './SettingsView.vue'
import { state, actions } from '../store'
import { api, type Persona, type Room } from '../api'

function makePersona(overrides: Partial<Persona> = {}): Persona {
  return {
    id: 'p-1',
    serverId: 's-1',
    ownerUserId: 'u-member',
    slug: 'scout',
    displayName: 'Scout',
    hostKind: 'external',
    hostRef: 'scout-host',
    status: 'active',
    dmEnabled: true,
    paused: false,
    respondPolicy: 'mentioned',
    roomIds: ['r-gen'],
    ...overrides,
  }
}

function makeRoom(overrides: Partial<Room> = {}): Room {
  return {
    id: 'r-gen',
    serverId: 's-1',
    slug: 'general',
    name: 'General',
    visibility: 'public',
    roomKind: 'people',
    ...overrides,
  }
}

describe('SettingsView admin pause & agent rooms', () => {
  beforeEach(() => {
    state.me = { id: 'u-member', displayName: 'Morgan', avatarUrl: '', mood: '' }
    state.servers = [
      { id: 's-1', slug: 'shared', name: 'Shared', ownerUserId: 'u-owner', joinToken: '' },
    ]
    state.currentServerId = 's-1'
    state.currentServerToken = ''
    state.rooms = [makeRoom()]
    state.registry = [
      { userId: 'u-owner', displayName: 'Owner', role: 'owner', personas: [] },
      { userId: 'u-admin', displayName: 'Casey', role: 'admin', personas: [] },
      { userId: 'u-member', displayName: 'Morgan', role: 'member', personas: [] },
      { userId: 'u-other', displayName: 'Avery', role: 'member', personas: [] },
    ]
    state.personas = []
    state.filesEnabled = false
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('hides Resume for agent owner when paused by an admin and names who paused', async () => {
    state.personas = [
      makePersona({
        paused: true,
        pausedByUserId: 'u-admin',
        pausedByName: 'Casey',
        pausedByAdmin: true,
      }),
    ]
    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    expect(card.text()).toContain(
      'Paused by Casey. Only somebody who runs this server can switch it on again.',
    )
    const buttons = card.findAll('button').map((b) => b.text())
    expect(buttons).not.toContain('Resume')
    expect(buttons).not.toContain('Pause')
    expect(buttons).not.toContain('Rooms')
    w.unmount()
  })

  it('twin: shows Resume for agent owner when they paused their own agent', async () => {
    const p = makePersona({
      paused: true,
      pausedByUserId: 'u-member',
      pausedByName: 'Morgan',
      pausedByAdmin: false,
    })
    state.personas = [p]
    const spy = vi.spyOn(api, 'setPersonaPaused').mockResolvedValue({
      ...p,
      paused: false,
      pausedByUserId: undefined,
      pausedByName: undefined,
      pausedByAdmin: false,
    })

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    expect(card.text()).toContain('Paused by Morgan.')
    expect(card.text()).not.toContain('Only somebody who runs this server')
    const resumeBtn = card.findAll('button').find((b) => b.text() === 'Resume')
    expect(resumeBtn).toBeTruthy()
    await resumeBtn!.trigger('click')
    await flushPromises()

    expect(spy).toHaveBeenCalledWith('p-1', false)
    expect(card.find('.cm-pause-note').exists()).toBe(false)
    w.unmount()
  })

  it('twin: server admin/owner sees who paused and CAN Resume even if another admin paused', async () => {
    state.me = { id: 'u-owner', displayName: 'Owner', avatarUrl: '', mood: '' }
    const p = makePersona({
      paused: true,
      pausedByUserId: 'u-departed-admin',
      pausedByName: 'Casey',
      pausedByAdmin: true,
    })
    state.personas = [p]
    const spy = vi.spyOn(api, 'setPersonaPaused').mockResolvedValue({
      ...p,
      paused: false,
      pausedByUserId: undefined,
      pausedByName: undefined,
      pausedByAdmin: false,
    })

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    expect(card.text()).toContain(
      'Paused by Casey. Only somebody who runs this server can switch it on again.',
    )
    const resumeBtn = card.findAll('button').find((b) => b.text() === 'Resume')
    expect(resumeBtn).toBeTruthy()
    await resumeBtn!.trigger('click')
    await flushPromises()

    expect(spy).toHaveBeenCalledWith('p-1', false)
    expect(card.findAll('button').map((b) => b.text())).toContain('Pause')
    w.unmount()
  })

  it('does not show Rooms or Pause to an unrelated non-admin member', async () => {
    state.me = { id: 'u-other', displayName: 'Avery', avatarUrl: '', mood: '' }
    state.personas = [makePersona()]

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    expect(card.findAll('button').length).toBe(0)
    expect(card.text()).toContain('owned by another crew member')
    w.unmount()
  })

  it('lets owner/admin inspect visible Rooms on another person agent, omits unseen locked rooms, and asks by name before Take out', async () => {
    state.me = { id: 'u-admin', displayName: 'Casey', avatarUrl: '', mood: '' }
    const p = makePersona({ roomIds: ['r-gen'] })
    state.personas = [p]

    const visibleRoom = makeRoom({ id: 'r-gen', slug: 'general', name: 'General' })
    const hiddenRoom = makeRoom({
      id: 'r-priv',
      slug: '',
      name: "a room you can't see",
      visibility: 'private',
    })
    let currentGrants: Room[] = [visibleRoom, hiddenRoom]
    const listSpy = vi.spyOn(api, 'personaGrants').mockImplementation(async () => [...currentGrants])
    const revokeSpy = vi.spyOn(api, 'revokeGrant').mockImplementation(async (_pid, rid) => {
      currentGrants = currentGrants.filter((r) => r.id !== rid)
    })

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    const roomsBtn = card.findAll('button').find((b) => b.text() === 'Rooms')
    expect(roomsBtn).toBeTruthy()
    await roomsBtn!.trigger('click')
    await flushPromises()

    expect(listSpy).toHaveBeenCalledWith('p-1')
    const panel = card.find('[data-testid="admin-persona-rooms"]')
    expect(panel.exists()).toBe(true)
    expect(panel.text()).toContain('#General')
    // Locked room wins: outside admin does not see unseen rooms at all, not even masked, and gets no Take out button for them.
    expect(panel.text()).not.toContain("a room you can't see")
    const rows = panel.findAll('.cm-mrow')
    expect(rows.length).toBe(1)

    // First tap on Take out MUST ask first by name and MUST NOT revoke yet.
    await rows[0].find('button').trigger('click')
    await flushPromises()

    expect(revokeSpy).not.toHaveBeenCalled()
    expect(rows[0].text()).toContain('Take Scout out of #General?')

    // Tapping Cancel MUST NOT revoke.
    const cancelBtn = rows[0].findAll('button').find((b) => b.text() === 'Cancel')
    expect(cancelBtn).toBeTruthy()
    await cancelBtn!.trigger('click')
    await flushPromises()
    expect(revokeSpy).not.toHaveBeenCalled()

    // Twin: tapping Take out then confirming revokes #General.
    await rows[0].find('button').trigger('click')
    await flushPromises()
    const confirmBtn = rows[0].findAll('button').find((b) => b.text() === 'Take out')
    expect(confirmBtn).toBeTruthy()
    await confirmBtn!.trigger('click')
    await flushPromises()

    expect(revokeSpy).toHaveBeenCalledWith('p-1', 'r-gen')
    expect(panel.text()).not.toContain('#General')
    expect(panel.text()).toContain('Not in any room.')
    w.unmount()
  })

  it('refuses to leak or show a Take out button for an unseen locked room in admin Rooms panel, while owner Manage keeps masked Take out', async () => {
    state.me = { id: 'u-admin', displayName: 'Casey', avatarUrl: '', mood: '' }
    state.personas = [makePersona({ roomIds: ['r-hidden'] })]
    vi.spyOn(api, 'personaGrants').mockResolvedValue([
      makeRoom({ id: 'r-hidden', slug: '', name: 'Should Never Appear', visibility: 'private' }),
    ])

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    await card.findAll('button').find((b) => b.text() === 'Rooms')!.trigger('click')
    await flushPromises()

    const panel = card.find('[data-testid="admin-persona-rooms"]')
    expect(panel.text()).not.toContain('Should Never Appear')
    expect(panel.text()).not.toContain("a room you can't see")
    expect(panel.findAll('button').filter((b) => b.text() === 'Take out').length).toBe(0)
    expect(panel.text()).toContain('Not in any room.')
    w.unmount()

    // Twin: agent's OWN owner in Manage panel keeps seeing "a room you can't see" and Take out.
    state.me = { id: 'u-member', displayName: 'Morgan', avatarUrl: '', mood: '' }
    vi.spyOn(api, 'personaKeys').mockResolvedValue([])
    const wOwn = mount(SettingsView)
    await flushPromises()
    const ownCard = wOwn.find('[data-persona-id="p-1"]')
    await ownCard.findAll('button').find((b) => b.text() === 'Manage')!.trigger('click')
    await flushPromises()
    expect(ownCard.text()).toContain("a room you can't see")
    expect(ownCard.text()).not.toContain('Should Never Appear')
    expect(ownCard.findAll('button').some((b) => b.text() === 'Take out')).toBe(true)
    wOwn.unmount()
  })

  it('shows error without falsely claiming "Not in any room." when loading Rooms fails', async () => {
    state.me = { id: 'u-admin', displayName: 'Casey', avatarUrl: '', mood: '' }
    state.personas = [makePersona({ roomIds: ['r-gen'] })]
    vi.spyOn(api, 'personaGrants').mockRejectedValue(new Error('network down'))

    const w = mount(SettingsView)
    await flushPromises()

    const card = w.find('[data-persona-id="p-1"]')
    await card.findAll('button').find((b) => b.text() === 'Rooms')!.trigger('click')
    await flushPromises()

    const panel = card.find('[data-testid="admin-persona-rooms"]')
    expect(panel.text()).toContain('network down')
    expect(panel.text()).not.toContain('Not in any room.')
    w.unmount()
  })

  it('actions.setPersonaPaused syncs pauser fields onto state.personas and state.registry', async () => {
    const p = makePersona()
    state.personas = [p]
    state.registry[2].personas = [{ ...p }]
    vi.spyOn(api, 'setPersonaPaused').mockResolvedValue({
      ...p,
      paused: true,
      pausedByUserId: 'u-admin',
      pausedByName: 'Casey',
      pausedByAdmin: true,
    })

    await actions.setPersonaPaused('p-1', true)
    expect(state.personas[0].pausedByName).toBe('Casey')
    expect(state.personas[0].pausedByAdmin).toBe(true)
    expect(state.registry[2].personas[0].pausedByName).toBe('Casey')
    expect(state.registry[2].personas[0].pausedByAdmin).toBe(true)
  })
})
