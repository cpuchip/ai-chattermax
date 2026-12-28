import { describe, it, expect, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import RosterPanel from './RosterPanel.vue'
import { state } from '../store'

describe('RosterPanel T649 honest agent status', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.currentRoomId = 'r1'
    state.typing = {}
    state.cast = {}
    state.dndCharacters = {}
    state.personas = [
      { id: 'p-work', serverId: 's1', ownerUserId: 'u1', slug: 'builder', displayName: 'Builder', hostKind: 'mcp', status: 'active', respondPolicy: 'mentioned', roomIds: ['r1'], dmEnabled: false },
      { id: 'p-free', serverId: 's1', ownerUserId: 'u1', slug: 'reviewer', displayName: 'Reviewer', hostKind: 'mcp', status: 'active', respondPolicy: 'mentioned', roomIds: ['r1'], dmEnabled: false },
      { id: 'p-unk', serverId: 's1', ownerUserId: 'u1', slug: 'quietbot', displayName: 'QuietBot', hostKind: 'mcp', status: 'active', respondPolicy: 'mentioned', roomIds: ['r1'], dmEnabled: false },
      { id: 'p-off', serverId: 's1', ownerUserId: 'u1', slug: 'sleeper', displayName: 'Sleeper', hostKind: 'mcp', status: 'active', respondPolicy: 'mentioned', roomIds: ['r1'], dmEnabled: false },
    ]
    state.roster = {
      r1: [
        { id: 'u1', name: 'Alice', kind: 'human' },
        { id: 'p-work', name: 'Builder', kind: 'persona', status: 'working', statusNote: 'rendering shot 4' },
        { id: 'p-free', name: 'Reviewer', kind: 'persona', status: 'free' },
        { id: 'p-unk', name: 'QuietBot', kind: 'persona' },
      ],
    }
  })

  it('shows working (with plain note), free, not here, and NO word when status is unknown', () => {
    const w = mount(RosterPanel)
    const rows = w.findAll('.cm-rrow')
    const rowFor = (name: string) => rows.find((r) => r.find('.cm-rname').text() === name)

    const workRow = rowFor('Builder')!
    expect(workRow.find('.cm-agent-state').text()).toBe('working')
    expect(workRow.text()).toContain('rendering shot 4')

    const freeRow = rowFor('Reviewer')!
    expect(freeRow.find('.cm-agent-state').text()).toBe('free')

    // Unknown status: NO status pill at all (never "reachable" or guessed).
    const unkRow = rowFor('QuietBot')!
    expect(unkRow.find('.cm-agent-state').exists()).toBe(false)

    const offRow = rowFor('Sleeper')!
    expect(offRow.find('.cm-agent-state').text()).toBe('not here')
  })
})
