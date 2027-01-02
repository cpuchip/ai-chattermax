import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import WaitsForMeView from './WaitsForMeView.vue'
import { state, actions } from '../store'

describe('Waits for me age ticks forward live', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2027-01-02T10:00:00Z'))
    vi.restoreAllMocks()
    vi.spyOn(actions, 'loadMeOpen').mockResolvedValue(undefined)
    state.me = { id: 'u-bob', displayName: 'Bob' }
    state.servers = [{ id: 's1', slug: 's1', name: 'Alpha', ownerUserId: 'u-alice' }]
    state.currentServerId = 's1'
    state.openScope = 'server'
    state.openLoading = false
    state.openFocusCardId = ''
    state.openFocusNotice = ''
    state.openBoard = {
      serverId: 's1',
      waitingCount: 1,
      generatedAt: '2027-01-02T10:00:00Z',
      waitsForYou: [{
        kind: 'task',
        group: 'waits_for_you',
        id: 't-age-1',
        serverId: 's1',
        serverName: 'Alpha',
        roomId: 'r1',
        roomName: 'general',
        roomVisibility: 'public',
        roomKind: 'people',
        roomStopped: false,
        title: 'Check latch',
        needed: 'Take task',
        state: 'open',
        waiterCount: 0,
        countsOnBadge: true,
        createdAt: '2027-01-02T10:00:00Z',
        updatedAt: '2027-01-02T10:00:00Z',
      }],
      stuck: [],
      working: [],
      finishedWeek: [],
    }
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('advances displayed age from now to 3m and 1h while the view stays open', async () => {
    const w = mount(WaitsForMeView)
    await flushPromises()

    expect(w.find('.cm-wait-age').text()).toBe('now')

    await vi.advanceTimersByTimeAsync(3 * 60_000)
    await flushPromises()
    expect(w.find('.cm-wait-age').text()).toBe('3m')

    await vi.advanceTimersByTimeAsync(57 * 60_000)
    await flushPromises()
    expect(w.find('.cm-wait-age').text()).toBe('1h')

    w.unmount()
  })
})
