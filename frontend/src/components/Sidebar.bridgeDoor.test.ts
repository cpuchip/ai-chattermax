import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import { state, actions } from '../store'
import { api, type OpenBoard } from '../api'
import { refreshBridgeDoor, resetBridgeDoor, waitingForMeCount, type BridgeList } from '../lib/bridge'

describe('Bridge door in sidebar', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    resetBridgeDoor()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [
      { id: 's1', slug: 's1', name: 'Workshop', ownerUserId: 'u1' },
      { id: 's2', slug: 's2', name: 'Other', ownerUserId: 'u1' },
    ]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.personas = []
    state.dms = []
    state.registry = []
    state.connected = true
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
    state.bridgeEnabled = true
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: 's1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-28T09:00:00Z',
    })
  })

  it('counts only items waiting for the signed-in person on readable lists', () => {
    const ok: BridgeList = {
      asOf: '2026-12-28T09:00:00Z',
      status: 'ok',
      me: 'Alice',
      sample: false,
      hasMore: false,
      items: [
        { id: '1', title: 'One', level: 'needs_answer', stopped: '', text: '', shortened: false, owner: 'Mira', ownerSlug: 'mira', ownerRoomId: 'r1', waitingOn: 'Alice', waitingKnown: true, link: '', updatedAt: '' },
        { id: '2', title: 'Two', level: 'roadblock', stopped: 'Needs choice', text: '', shortened: false, owner: 'Owen', ownerSlug: 'owen', ownerRoomId: 'r1', waitingOn: 'Bea, alice', waitingKnown: true, link: '', updatedAt: '' },
        { id: '3', title: 'Three', level: 'needs_answer', stopped: '', text: '', shortened: false, owner: 'Nora', ownerSlug: 'nora', ownerRoomId: 'r1', waitingOn: 'Bea', waitingKnown: true, link: '', updatedAt: '' },
      ],
    }
    expect(waitingForMeCount(ok)).toBe(2)
    expect(waitingForMeCount({ ...ok, status: 'unknown' })).toBe(0)
    expect(waitingForMeCount({ ...ok, me: '' })).toBe(0)
    expect(waitingForMeCount(null)).toBe(0)
  })

  it('lights the door lamp and shows the count only when items wait for you', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-28T09:05:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [
        { id: '1', title: 'Lantern color', level: 'needs_answer', owner: 'Mira', waiting_on: 'Alice' },
        { id: '2', title: 'Gate timing', level: 'roadblock', stopped: 'Waiting', owner: 'Owen', waiting_on: 'Alice' },
      ],
    } as never)

    const w = mount(Sidebar)
    await flushPromises()

    const door = w.find('button.cm-bridge-door')
    expect(door.exists()).toBe(true)
    expect(door.classes()).toContain('waiting')
    expect(door.find('.cm-door-lamp.lit').exists()).toBe(true)
    expect(door.find('.cm-door-count').text()).toBe('2')
    expect(door.text()).toContain('2 waiting for you')

    const openSpy = vi.spyOn(actions, 'openBridge')
    await door.trigger('click')
    expect(openSpy).toHaveBeenCalledTimes(1)
  })

  it('keeps the door lamp off and hides the badge when calm or unreadable', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-28T09:05:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [
        { id: '3', title: 'Map refresh', level: 'none', owner: 'Nora', waiting_on: '' },
      ],
    } as never)

    const w = mount(Sidebar)
    await flushPromises()

    const door = w.find('button.cm-bridge-door')
    expect(door.exists()).toBe(true)
    expect(door.classes()).not.toContain('waiting')
    expect(door.find('.cm-door-lamp.lit').exists()).toBe(false)
    expect(door.find('.cm-door-count').exists()).toBe(false)
    expect(door.text()).toContain('All calm')
  })

  it('resets the door light immediately when switching servers', async () => {
    vi.spyOn(api, 'bridgeConfig').mockImplementation(async (serverId: string) => {
      if (serverId === 's1') {
        return {
          enabled: true,
          as_of: '2026-12-28T09:05:00Z',
          status: 'ok',
          me: 'Alice',
          has_more: false,
          items: [{ id: '1', title: 'Lantern color', level: 'needs_answer', owner: 'Mira', waiting_on: 'Alice' }],
        } as never
      }
      return { enabled: true, as_of: '', status: 'unknown', me: '', has_more: false, items: [] } as never
    })

    const w = mount(Sidebar)
    await flushPromises()
    expect(w.find('.cm-door-count').text()).toBe('1')

    state.currentServerId = 's2'
    await flushPromises()
    expect(w.find('.cm-door-lamp.lit').exists()).toBe(false)
    expect(w.find('.cm-door-count').exists()).toBe(false)
  })

  it('counts open cards from /api/me/open on the Bridge door even when the ticket list is empty on a room page', async () => {
    state.ui.view = 'chat'
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [],
    } as never)
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: 's1',
      waitingCount: 1,
      waitsForYou: [
        {
          id: 'card-door-1',
          kind: 'card',
          group: 'waits_for_you',
          serverId: 's1',
          serverName: 'Workshop',
          roomId: 'r1',
          roomName: 'general',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: 'Move the watch bell?',
          needed: 'Waiting for your answer',
          who: 'Cora',
          state: 'open',
          waiterCount: 1,
          countsOnBadge: true,
          pendingUndo: false,
          sourceMessageId: 'm-1',
          createdAt: '2026-12-29T06:00:00Z',
          updatedAt: '2026-12-29T06:00:00Z',
          card: {
            id: 'card-door-1',
            serverId: 's1',
            roomId: 'r1',
            rev: 1,
            kind: 'question',
            title: 'Move the watch bell?',
            text: 'Echo check.',
            choices: ['Move it', 'Keep it'],
            owner: 'Cora',
            waitingOnIds: ['u1'],
            waitingOn: [{ id: 'u1', name: 'Alice' }],
            level: 'needs_answer',
            state: 'open',
            answers: [],
            disclaimer: 'A tap decides about the work.',
            createdAt: '2026-12-29T06:00:00Z',
            updatedAt: '2026-12-29T06:00:00Z',
          },
        },
      ],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-29T06:00:00Z',
    })

    const w = mount(Sidebar)
    await flushPromises()

    const door = w.find('button.cm-bridge-door')
    expect(door.exists()).toBe(true)
    expect(door.classes()).toContain('waiting')
    expect(door.find('.cm-door-lamp.lit').exists()).toBe(true)
    expect(door.find('.cm-door-count').text()).toBe('1')
    expect(door.text()).toContain('1 waiting for you')
    expect(door.text()).not.toContain('All calm')

    // Next door poll (~60s later) must keep counting open cards and never flip back to "All calm"
    await refreshBridgeDoor()
    await flushPromises()
    expect(door.classes()).toContain('waiting')
    expect(door.find('.cm-door-lamp.lit').exists()).toBe(true)
    expect(door.find('.cm-door-count').text()).toBe('1')
    expect(door.text()).toContain('1 waiting for you')
    expect(door.text()).not.toContain('All calm')
  })

  it('never says All calm when /api/me/open fails (503) or when the ticket list is unreadable', async () => {
    // 1. Empty ticket list + /api/me/open fails (503) -> must NOT say "All calm"
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [],
    } as never)
    vi.spyOn(api, 'meOpen').mockRejectedValue(new Error('503 service unavailable'))

    const w1 = mount(Sidebar)
    await flushPromises()
    const door1 = w1.find('button.cm-bridge-door')
    expect(door1.text()).not.toContain('All calm')
    expect(door1.find('.cm-door-count').exists()).toBe(false)
    w1.unmount()

    // 2. Ticket list unreadable + /api/me/open empty -> must NOT say "All calm"
    resetBridgeDoor()
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '',
      status: 'unknown',
      me: 'Alice',
      has_more: false,
      items: [],
    } as never)
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: 's1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-29T06:00:00Z',
    })

    const w2 = mount(Sidebar)
    await flushPromises()
    const door2 = w2.find('button.cm-bridge-door')
    expect(door2.text()).not.toContain('All calm')
    w2.unmount()
  })

  it('updates the Bridge door in a room immediately when a question arrives or is answered without waiting for the 60s poll', async () => {
    state.ui.view = 'chat'
    state.openBoard = null
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T06:00:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [],
    } as never)

    const emptyBoard: OpenBoard = {
      serverId: 's1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-29T06:00:00Z',
    }
    const oneWaitingBoard: OpenBoard = {
      serverId: 's1',
      waitingCount: 1,
      waitsForYou: [
        {
          id: 'card-live-1',
          kind: 'card' as const,
          group: 'waits_for_you' as const,
          serverId: 's1',
          serverName: 'Workshop',
          roomId: 'r1',
          roomName: 'general',
          roomVisibility: 'public' as const,
          roomKind: 'people' as const,
          roomStopped: false,
          title: 'Pick launch time?',
          needed: 'Waiting for your answer',
          who: 'Cora',
          state: 'open',
          waiterCount: 1,
          countsOnBadge: true,
          pendingUndo: false,
          sourceMessageId: 'm-live-1',
          createdAt: '2026-12-29T06:01:00Z',
          updatedAt: '2026-12-29T06:01:00Z',
          card: {
            id: 'card-live-1',
            serverId: 's1',
            roomId: 'r1',
            rev: 1,
            kind: 'question' as const,
            title: 'Pick launch time?',
            text: 'Morning or afternoon?',
            choices: ['Morning', 'Afternoon'],
            owner: 'Cora',
            waitingOnIds: ['u1'],
            waitingOn: [{ id: 'u1', name: 'Alice' }],
            level: 'needs_answer' as const,
            state: 'open' as const,
            answers: [],
            disclaimer: 'A tap decides about the work.',
            createdAt: '2026-12-29T06:01:00Z',
            updatedAt: '2026-12-29T06:01:00Z',
          },
        },
      ],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-29T06:01:00Z',
    }

    let currentBoard: OpenBoard = emptyBoard
    vi.spyOn(api, 'meOpen').mockImplementation(async () => currentBoard)

    const w = mount(Sidebar)
    await flushPromises()
    const door = w.find('button.cm-bridge-door')
    expect(door.text()).toContain('All calm')
    expect(door.find('.cm-door-count').exists()).toBe(false)

    // New question arrives while standing in a room: loadMeOpen updates state.openBoard.
    currentBoard = oneWaitingBoard
    await actions.loadMeOpen('server')
    await flushPromises()
    expect(door.classes()).toContain('waiting')
    expect(door.find('.cm-door-count').text()).toBe('1')
    expect(door.text()).toContain('1 waiting for you')
    expect(door.text()).not.toContain('All calm')

    // Question is answered (here or on another device): loadMeOpen updates state.openBoard.
    currentBoard = emptyBoard
    await actions.loadMeOpen('server')
    await flushPromises()
    expect(door.classes()).not.toContain('waiting')
    expect(door.find('.cm-door-count').exists()).toBe(false)
    expect(door.text()).toContain('All calm')

    w.unmount()
  })
})
