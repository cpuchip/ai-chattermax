import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import Shell from './Shell.vue'
import { state, actions } from '../store'
import type { Room } from '../api'

function makeWorkingRoom(overrides: Partial<Room> = {}): Room {
  return {
    id: 'r-1',
    serverId: 'sv-1',
    slug: 'bridge',
    name: 'Bridge',
    visibility: 'public',
    hasScene: false,
    roomKind: 'working',
    workingUntil: new Date(Date.now() + 3_600_000).toISOString(),
    workingPaused: false,
    stops: [],
    ...overrides,
  }
}

function resetState(roomOverrides: Partial<Room> = {}) {
  state.connected = true
  state.restarting = false
  state.sendError = ''
  state.ui.view = 'chat'
  state.ui.drawer = false
  state.ui.rosterOpen = false
  state.ui.workPanelOpen = false
  state.ui.channelMenuOpen = false
  state.ui.setupSceneConfirmRoomId = ''
  state.me = { id: 'u-owner', displayName: 'Owner' }
  state.servers = [{ id: 'sv-1', slug: 'crew', name: 'Crew', ownerUserId: 'u-owner' }]
  state.currentServerId = 'sv-1'
  state.rooms = [makeWorkingRoom(roomOverrides)]
  state.currentRoomId = 'r-1'
  state.currentDMId = ''
  state.roomViewMode = {}
  state.registry = [{ userId: 'u-owner', displayName: 'Owner', role: 'owner', personas: [] }]
  state.messages = { 'r-1': [] }
  state.filesEnabled = false
  state.giphy = { enabled: false, apiKey: '', rating: 'g' }
}

function stubMatchMedia(isPhone: boolean) {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: isPhone && query.includes('max-width: 820px'),
    media: query,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }))
}

describe('RoomView Stop safety, Set up room confirmation, and failure recovery', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    resetState()
  })

  it('places Stop agents before Set up room on desktop so removing Stop never shifts Set up room into Stop', () => {
    stubMatchMedia(false)
    const w = mount(RoomView)
    const btns = w.findAll('header .cm-roomhead-acts button')
    const stopIdx = btns.findIndex((b) => b.classes().includes('cm-work-stop-btn'))
    const setupIdx = btns.findIndex((b) => b.attributes('data-testid') === 'room-setup-scene')
    expect(stopIdx).toBeGreaterThanOrEqual(0)
    expect(setupIdx).toBeGreaterThan(stopIdx)
  })

  it('on phone, keeps Set up room out of the header while stopping or stopped and only in the channel menu', async () => {
    stubMatchMedia(true)
    let resolveStop!: (r: Room) => void
    vi.spyOn(actions, 'updateRoomWork').mockImplementation(
      () => new Promise<Room>((resolve) => { resolveStop = resolve }),
    )
    const sh = mount(Shell, {
      global: { stubs: { Sidebar: true, RosterPanel: true, ScripturePanel: true, CharacterPanel: true } },
    })
    await flushPromises()

    // While working on phone, Set up room is NOT in the room header
    expect(sh.find('[data-testid="room-setup-scene"]').exists()).toBe(false)
    const stopBtn = sh.find('button.cm-work-stop-btn')
    expect(stopBtn.exists()).toBe(true)

    // Tap Stop: while request is in flight (being stopped), Set up room is STILL not in the header
    await stopBtn.trigger('click')
    expect(sh.find('[data-testid="room-setup-scene"]').exists()).toBe(false)

    // Once stopped, Stop disappears and Set up room STILL does not appear in the header
    const stoppedRoom = makeWorkingRoom({
      workingPaused: true,
      stops: [{ userId: 'u-owner', name: 'Owner', stoppedAt: '2026-12-29T14:00:00Z' }],
    })
    state.rooms = [stoppedRoom]
    resolveStop(stoppedRoom)
    await flushPromises()
    expect(sh.find('button.cm-work-stop-btn').exists()).toBe(false)
    expect(sh.find('[data-testid="room-setup-scene"]').exists()).toBe(false)

    // It IS available in the channel menu
    await sh.find('button.cm-brand-m').trigger('click')
    const menuItem = sh.findAll('.cm-ch-menu-item').find((b) => b.text().includes('Set up room'))
    expect(menuItem?.exists()).toBe(true)
  })

  it('asks once before setting up a room from both header and channel menu', async () => {
    stubMatchMedia(false)
    const saveSpy = vi.spyOn(actions, 'saveRoomScene').mockResolvedValue({
      exists: true,
      canEdit: true,
      chairs: [],
      here: [],
    })
    const sh = mount(Shell, {
      global: { stubs: { Sidebar: true, RosterPanel: true, ScripturePanel: true, CharacterPanel: true } },
    })
    await flushPromises()

    // First tap on header "Set up room" asks once and does NOT save yet
    await sh.find('[data-testid="room-setup-scene"]').trigger('click')
    await flushPromises()
    expect(saveSpy).not.toHaveBeenCalled()
    expect(sh.find('[data-testid="room-setup-scene-dialog"]').exists()).toBe(true)

    // Cancel closes without saving
    await sh.find('[data-testid="room-setup-scene-cancel"]').trigger('click')
    await flushPromises()
    expect(saveSpy).not.toHaveBeenCalled()
    expect(sh.find('[data-testid="room-setup-scene-dialog"]').exists()).toBe(false)

    // First tap from channel menu ALSO asks once without saving
    await sh.find('button.cm-brand-m').trigger('click')
    const menuItem = sh.findAll('.cm-ch-menu-item').find((b) => b.text().includes('Set up room'))
    expect(menuItem?.exists()).toBe(true)
    await menuItem!.trigger('click')
    await flushPromises()
    expect(saveSpy).not.toHaveBeenCalled()
    expect(sh.find('[data-testid="room-setup-scene-dialog"]').exists()).toBe(true)

    // Confirming inside the dialog sets up the room once
    await sh.find('[data-testid="room-setup-scene-confirm"]').trigger('click')
    await flushPromises()
    expect(saveSpy).toHaveBeenCalledTimes(1)
    expect(sh.find('[data-testid="room-setup-scene-dialog"]').exists()).toBe(false)
  })

  it('shows exact failed Stop notice in chat view and clears it on next success or when the line is back', async () => {
    stubMatchMedia(true)
    const workSpy = vi.spyOn(actions, 'updateRoomWork')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(makeWorkingRoom({
        workingPaused: true,
        stops: [{ userId: 'u-owner', name: 'Owner', stoppedAt: '2026-12-29T14:00:00Z' }],
      }))
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w = mount(RoomView)
    await flushPromises()

    // 1. Failed Stop shows exact message even when Room settings drawer is closed
    await w.find('button.cm-work-stop-btn').trigger('click')
    await flushPromises()
    const errBar = w.find('[data-testid="room-work-err"]')
    expect(errBar.exists()).toBe(true)
    expect(errBar.text()).toContain('The agents are NOT stopped. Try again.')
    expect(errBar.text()).not.toContain('Failed to fetch')

    // 2. Next successful Stop clears the failure line
    await w.find('button.cm-work-stop-btn').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="room-work-err"]').exists()).toBe(false)

    // 3. Failed Stop while offline clears automatically when the line comes back
    state.connected = false
    await w.find('button.cm-work-stop-btn').trigger('click')
    await flushPromises()
    expect(workSpy).toHaveBeenCalledTimes(3)
    expect(w.find('[data-testid="room-work-err"]').text()).toContain('The agents are NOT stopped. Try again.')

    state.connected = true
    await flushPromises()
    expect(w.find('[data-testid="room-work-err"]').exists()).toBe(false)
  })
})
