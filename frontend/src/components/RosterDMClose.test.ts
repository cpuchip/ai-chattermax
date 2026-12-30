import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { api } from '../api'
import { state, actions } from '../store'
import RosterPanel from './RosterPanel.vue'

describe('RosterPanel mobile drawer closes when opening a DM', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-bob', displayName: 'Bob', mood: '' }
    state.currentServerId = 'srv-1'
    state.currentRoomId = 'room-porch'
    state.currentDMId = ''
    state.dms = []
    state.personas = []
    state.rooms = [{ id: 'room-porch', serverId: 'srv-1', slug: 'porch', name: 'porch', visibility: 'public', roomKind: 'people' }]
    state.roster = {
      'room-porch': [
        { kind: 'human', id: 'u-bob', name: 'Bob' },
        { kind: 'human', id: 'u-alice', name: 'Alice' },
      ],
    }
    state.cast = {}
    state.dndCharacters = {}
    state.typingPersonas = {}
    state.connected = true
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.rosterOpen = true
  })

  it('closes the mobile People roster drawer when tapping the envelope icon to open a DM', async () => {
    vi.spyOn(api, 'openDMWithUser').mockResolvedValue({
      id: 'dm-alice',
      kind: 'user_user',
      otherId: 'u-alice',
      otherName: 'Alice',
      otherKind: 'human',
    })

    const w = mount(RosterPanel)
    expect(w.find('.cm-rosterpanel.open').exists()).toBe(true)

    const dmBtn = w.find('button[aria-label="Message member"]')
    expect(dmBtn.exists()).toBe(true)
    await dmBtn.trigger('click')
    await flushPromises()

    expect(state.currentDMId).toBe('dm-alice')
    expect(state.ui.rosterOpen).toBe(false)
    expect(w.find('.cm-rosterpanel.open').exists()).toBe(false)
    w.unmount()
  })

  it('closes rosterOpen whenever selectDM is called directly', () => {
    state.ui.rosterOpen = true
    actions.selectDM('dm-direct')
    expect(state.currentDMId).toBe('dm-direct')
    expect(state.ui.rosterOpen).toBe(false)
  })
})
