import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import RosterPanel from './RosterPanel.vue'
import { state } from '../store'

describe('RosterPanel T649 honest agent status', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-28T06:12:00Z'))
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
        {
          id: 'p-work',
          name: 'Builder',
          kind: 'persona',
          status: 'working',
          statusNote: 'rendering shot 4',
          statusSince: '2026-12-28T06:00:00Z',
          statusExpiresAt: Date.now() + 150_000,
        },
        { id: 'p-free', name: 'Reviewer', kind: 'persona', status: 'free' },
        { id: 'p-unk', name: 'QuietBot', kind: 'persona' },
      ],
    }
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows working with elapsed minutes and plain note, expires after 150s with no frame, and hides unknown status', async () => {
    const w = mount(RosterPanel)
    const rowFor = (name: string) => w.findAll('.cm-rrow').find((r) => r.find('.cm-rname').text() === name)!

    const workRow = rowFor('Builder')
    expect(workRow.find('.cm-agent-state').text()).toBe('working, 12 min')
    expect(workRow.text()).toContain('rendering shot 4')

    const freeRow = rowFor('Reviewer')
    expect(freeRow.find('.cm-agent-state').text()).toBe('free')

    // Unknown status: NO status pill at all (never "reachable" or guessed).
    const unkRow = rowFor('QuietBot')
    expect(unkRow.find('.cm-agent-state').exists()).toBe(false)

    const offRow = rowFor('Sleeper')
    expect(offRow.find('.cm-agent-state').text()).toBe('not here')

    // Advance 155s with NO new frame: working + note expire automatically on the open page.
    vi.advanceTimersByTime(155_000)
    await nextTick()
    const expiredRow = rowFor('Builder')
    expect(expiredRow.find('.cm-agent-state').exists()).toBe(false)
    expect(expiredRow.text()).not.toContain('rendering shot 4')

    // A human typing with the same display name as an agent must NOT make the agent look "working".
    state.typing.r1 = { QuietBot: Date.now() + 5000 }
    await nextTick()
    expect(rowFor('QuietBot').find('.cm-agent-state').exists()).toBe(false)

    // After 150s expiry, if the agent later emits persona typing, it must NOT reuse the old start time or old note.
    state.typingPersonas = { r1: { 'p-work': Date.now() + 5000 } }
    await nextTick()
    const typingRow = rowFor('Builder')
    expect(typingRow.find('.cm-agent-state').text()).toBe('working')
    expect(typingRow.text()).not.toContain('12 min')
    expect(typingRow.text()).not.toContain('rendering shot 4')

    w.unmount()
  })
})
