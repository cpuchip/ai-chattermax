import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import Shell from './Shell.vue'
import { state } from '../store'

describe('Escape closes the phone drawer', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 's-1', slug: 's1', name: 'Bridge', ownerUserId: 'u-alice' }]
    state.currentServerId = 's-1'
    state.rooms = [{ id: 'r-1', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r-1'
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.searchOpen = false
    state.ui.switcherOpen = false
    state.activePicture = null
    state.shipOpen = false
  })

  it('closes the open drawer on Escape without leaving Alerts on the first press, and leaves higher overlays first', async () => {
    const sh = mount(Shell, {
      global: {
        stubs: {
          Sidebar: true,
          RoomView: true,
          RosterPanel: true,
          ScripturePanel: true,
          CharacterPanel: true,
          SearchModal: true,
          QuickSwitcher: true,
          PicturePanel: true,
          CallBar: true,
          CallButton: true,
        },
      },
    })

    // 1. Open drawer in chat view -> Escape closes it
    state.ui.drawer = true
    await sh.vm.$nextTick()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    expect(state.ui.drawer).toBe(false)

    // 2. Open drawer while on Alerts -> first Escape closes drawer only, second Escape leaves Alerts
    state.ui.view = 'alerts'
    state.ui.drawer = true
    await sh.vm.$nextTick()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    expect(state.ui.drawer).toBe(false)
    expect(state.ui.view).toBe('alerts')
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    expect(state.ui.view).toBe('chat')

    // 3. When search modal is open on top, Escape does not swallow the drawer underneath
    state.ui.drawer = true
    state.ui.searchOpen = true
    await sh.vm.$nextTick()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    expect(state.ui.drawer).toBe(true)

    sh.unmount()
  })
})
