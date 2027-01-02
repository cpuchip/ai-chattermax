import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
// @ts-expect-error node types aren't part of the page's own build
import { readFileSync } from 'node:fs'
import Shell from './Shell.vue'
import { state } from '../store'
import { api } from '../api'

describe('Small release polish (360 topbar, 44 px attachment remove, deleted quote padding)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 's-1', slug: 's1', name: 'Bridge', ownerUserId: 'u-alice' }]
    state.currentServerId = 's-1'
    state.rooms = [{ id: 'r-1', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public', roomKind: 'people' }]
    state.currentRoomId = 'r-1'
    state.currentDMId = ''
    state.registry = [{ userId: 'u-alice', displayName: 'Alice', role: 'owner', personas: [] }]
    state.ui.view = 'chat'
    state.ui.workPanelOpen = false
    state.ui.channelMenuOpen = false
  })

  it('keeps room settings inside the channel menu instead of crowding the mobile topbar', async () => {
    vi.spyOn(api, 'roomUsage').mockResolvedValue({
      roomId: 'r-1',
      roomKind: 'people',
      workingPaused: false,
      note: '',
      totals: {
        serverRepliesHour: 0,
        serverRepliesDay: 0,
        serverDeliveriesHour: 0,
        serverDeliveriesDay: 0,
        reportedTurnsHour: 0,
        reportedTurnsDay: 0,
      },
      agents: [],
    })

    const sh = mount(Shell, {
      global: {
        stubs: {
          Sidebar: true,
          RoomView: true,
          RosterPanel: true,
          ScripturePanel: true,
          CharacterPanel: true,
          CallBar: true,
          CallButton: true,
        },
      },
    })

    // Topbar must not carry the redundant mobile usage button
    expect(sh.find('button.cm-mobile-usage').exists()).toBe(false)

    // Channel menu still exposes Room settings and opens the work panel
    await sh.find('button.cm-brand-m').trigger('click')
    await flushPromises()
    const menuItems = sh.findAll('.cm-ch-menu .cm-ch-menu-item')
    const settingsItem = menuItems.find((b) => b.text().includes('Room settings'))
    expect(settingsItem).toBeDefined()
    await settingsItem!.trigger('click')
    await flushPromises()
    expect(state.ui.workPanelOpen).toBe(true)

    sh.unmount()
  })

  it('gives .cm-att-x a 44 px target and pads italic .cm-quote-txt.deleted against right clipping', () => {
    const shipCss: string = readFileSync('src/styles/ship.css', 'utf8')
    const attXBlock = shipCss.match(/\.cm-att-x\s*\{[^}]*\}/)?.[0] ?? ''
    expect(attXBlock).toContain('min-width: 44px')
    expect(attXBlock).toContain('min-height: 44px')

    const delQuoteBlock = shipCss.match(/\.cm-quote-txt\.deleted\s*\{[^}]*\}/)?.[0] ?? ''
    expect(delQuoteBlock).toMatch(/padding-right:\s*[1-9]\d*px/)
  })
})
