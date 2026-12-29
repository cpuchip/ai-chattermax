import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import RosterPanel from './RosterPanel.vue'
import RoomGrantOptions from './RoomGrantOptions.vue'
import { state } from '../store'
import { api } from '../api'

function resetState(overrides: {
  peopleOnly?: boolean
  roomKind?: 'people' | 'working'
  personaCount?: number
  role?: string
} = {}) {
  state.ui.view = 'chat'
  state.ui.drawer = false
  state.ui.rosterOpen = false
  state.ui.workPanelOpen = false
  state.me = { id: 'u-owner', displayName: 'Alice' }
  state.servers = [{ id: 'sv-1', slug: 'crew', name: 'Crew', ownerUserId: overrides.role === 'member' ? 'u-other' : 'u-owner' }]
  state.currentServerId = 'sv-1'
  state.rooms = [
    {
      id: 'r-1',
      serverId: 'sv-1',
      slug: 'chat',
      name: 'chat',
      visibility: 'public',
      roomKind: overrides.roomKind ?? 'people',
      peopleOnly: overrides.peopleOnly ?? true,
      workingPaused: false,
    },
  ]
  state.currentRoomId = 'r-1'
  state.currentDMId = ''
  state.registry = [{ userId: 'u-owner', displayName: 'Alice', role: overrides.role ?? 'owner', personas: [] }]
  const count = overrides.personaCount ?? 2
  state.personas = [
    { id: 'p-1', serverId: 'sv-1', ownerUserId: 'u-owner', slug: 'cora', displayName: 'Cora', hostKind: 'attach', status: 'active', dmEnabled: false, respondPolicy: 'mention', roomIds: count >= 1 ? ['r-1'] : [] },
    { id: 'p-2', serverId: 'sv-1', ownerUserId: 'u-owner', slug: 'erin', displayName: 'Erin', hostKind: 'attach', status: 'active', dmEnabled: false, respondPolicy: 'mention', roomIds: count >= 2 ? ['r-1'] : [] },
  ]
  state.roster = { 'r-1': [] }
  state.cast = { 'r-1': [] }
  state.messages = { 'r-1': [] }
  state.drafts = {}
  state.filesEnabled = false
  state.giphy = { enabled: false, apiKey: '', rating: 'g' }
}

describe('RoomView only people write here', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.spyOn(api, 'roomUsage').mockResolvedValue({
      roomId: 'r-1',
      roomKind: 'people',
      workingPaused: false,
      note: 'note',
      totals: { serverRepliesHour: 0, serverRepliesDay: 0, serverDeliveriesHour: 0, serverDeliveriesDay: 0, reportedTurnsHour: 0, reportedTurnsDay: 0 },
      agents: [],
    })
  })

  it('shows "Only people here." when no agents are granted into the room', () => {
    resetState({ peopleOnly: true, personaCount: 0 })
    const w = mount(RoomView)
    expect(w.find('.cm-workchip.people-only').text()).toBe('Only people here.')
  })

  it('shows singular wording for 1 granted agent and expands agent list on tap', async () => {
    resetState({ peopleOnly: true, personaCount: 1 })
    const w = mount(RoomView)
    const chip = w.find('button.cm-workchip.people-only')
    expect(chip.text()).toBe('Only people write here. 1 agent can read along.')
    await chip.trigger('click')
    expect(w.find('.cm-people-only-bar').text()).toContain('Cora')
  })

  it('shows plural wording for 2 granted agents and expands both names on tap', async () => {
    resetState({ peopleOnly: true, personaCount: 2 })
    const w = mount(RoomView)
    const chip = w.find('button.cm-workchip.people-only')
    expect(chip.text()).toBe('Only people write here. 2 agents can read along.')
    await chip.trigger('click')
    const bar = w.find('.cm-people-only-bar').text()
    expect(bar).toContain('Cora')
    expect(bar).toContain('Erin')
  })

  it('shows mutual-exclusion copy in Work & Usage drawer and calls updateRoomWork', async () => {
    resetState({ peopleOnly: false, roomKind: 'working', personaCount: 1 })
    const updateSpy = vi.spyOn(api, 'updateRoomWork').mockResolvedValue({
      ...state.rooms[0],
      roomKind: 'people',
      peopleOnly: true,
      workingUntil: undefined,
    })
    const w = mount(RoomView)
    await w.find('.cm-work-usage-btn').trigger('click')
    await flushPromises()
    expect(w.find('.cm-people-only-row').text()).toContain('Turning this on switches Working room off.')
    await w.find('.cm-people-only-toggle').trigger('click')
    await flushPromises()
    expect(updateSpy).toHaveBeenCalledWith('r-1', { peopleOnly: true })
  })

  it('shows composer hint quietly for passive, read-only, and react-only agents', async () => {
    resetState({ peopleOnly: true, personaCount: 1 })
    const w = mount(RoomView)
    expect(w.find('.cm-people-only-hint').exists()).toBe(false)
    const ta = w.find('textarea.cm-input')
    await ta.setValue('hello @Alice')
    expect(w.find('.cm-people-only-hint').exists()).toBe(false)
    await ta.setValue('hello @Cora what do you think?')
    expect(w.find('.cm-people-only-hint').text()).toBe('Cora can read here and react, but not answer.')

    // Read-only grant in a normal room.
    resetState({ peopleOnly: false, personaCount: 1 })
    state.personas[0].roomGrants = { 'r-1': { roomId: 'r-1', writeMode: 'read', effectiveRespondPolicy: 'mentioned' } }
    const wRead = mount(RoomView)
    await wRead.find('textarea.cm-input').setValue('hey @Cora')
    expect(wRead.find('.cm-people-only-hint').text()).toBe('Cora can read here but not answer.')

    // Passive grant in a normal room.
    resetState({ peopleOnly: false, personaCount: 1 })
    state.personas[0].roomGrants = { 'r-1': { roomId: 'r-1', writeMode: 'write', effectiveRespondPolicy: 'passive' } }
    const wPassive = mount(RoomView)
    await wPassive.find('textarea.cm-input').setValue('hey @Cora')
    expect(wPassive.find('.cm-people-only-hint').text()).toBe('Cora only looks in here when asked elsewhere.')
  })

  it('shows one-word grant badges in RosterPanel', () => {
    resetState({ peopleOnly: false, personaCount: 1 })
    state.personas[0].roomGrants = { 'r-1': { roomId: 'r-1', writeMode: 'react', effectiveRespondPolicy: 'passive' } }
    const w = mount(RosterPanel)
    const tags = w.findAll('.cm-agent-grant-tag').map((t) => t.text())
    expect(tags).toEqual(['reacts only', 'passive'])
  })

  it('uses a real role=switch toggle for Only people write here', async () => {
    resetState({ peopleOnly: false, roomKind: 'people', personaCount: 1 })
    const w = mount(RoomView)
    await w.find('.cm-work-usage-btn').trigger('click')
    await flushPromises()
    const sw = w.find('button[role="switch"].cm-people-only-toggle')
    expect(sw.exists()).toBe(true)
    expect(sw.attributes('aria-checked')).toBe('false')
    expect(w.find('.cm-switch-state').text()).toBe('Off')
  })

  it('folds RoomGrantOptions by default and emits updates', async () => {
    const w = mount(RoomGrantOptions, {
      props: { modelValue: { writeMode: 'write', respondPolicy: '' } },
    })
    expect(w.find('summary').text()).toBe('Read and write · Same as agent')
    const selects = w.findAll('select')
    await selects[0].setValue('react')
    expect(w.emitted('update:modelValue')?.[0]).toEqual([{ writeMode: 'react', respondPolicy: '' }])
    await selects[1].setValue('passive')
    expect(w.emitted('update:modelValue')?.[1]).toEqual([{ writeMode: 'write', respondPolicy: 'passive' }])
  })
})
