import { describe, it, expect, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import Login from './components/Login.vue'
import Shell from './components/Shell.vue'
import BridgeModal from './components/BridgeModal.vue'
import AlertsView from './components/AlertsView.vue'
import { state } from './store'

describe('Ship bridge branding', () => {
  beforeEach(() => {
    state.loading = false
    state.authMode = 'dev'
    state.me = null
    state.connected = true
    state.error = ''
    state.servers = [{ id: 's1', slug: 'bridge', name: 'Bridge Crew', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.personas = []
    state.registry = []
    state.notifications = []
    state.ui.view = 'chat'
    state.ui.drawer = false
    state.ui.rosterOpen = false
  })

  it('Login renders AI Chattermax and the ship name without LCARS', () => {
    state.error = 'Invalid invite link'
    const wrapper = mount(Login)
    const text = wrapper.text()
    expect(text).toContain('AI Chattermax')
    expect(text).toContain('USS Stuffleberry')
    expect(text.toLowerCase()).not.toContain('lcars')
    expect(wrapper.find('img[src="/ship-badge-128.png"]').exists()).toBe(true)
    expect(wrapper.find('.cm-err').text()).toBe('Invalid invite link')
  })

  it('Shell reflects real connection state (LINK OK vs LINK LOST)', () => {
    state.me = { id: 'u1', displayName: 'Captain Avery' }
    state.connected = true
    const online = mount(Shell)
    expect(online.find('.cm-readout').text()).toContain('LINK OK')
    expect(online.find('.cm-readout').classes()).not.toContain('offline')
    expect(online.find('.cm-rosterhead').classes()).not.toContain('offline')
    expect(online.find('.cm-sidebar-foot').text()).toContain('Log out')
    expect(online.text().toLowerCase()).not.toContain('lcars')

    state.connected = false
    const offline = mount(Shell)
    expect(offline.find('.cm-readout').text()).toContain('LINK LOST')
    expect(offline.find('.cm-readout').classes()).toContain('offline')
    expect(offline.find('.cm-rosterhead').classes()).toContain('offline')
    expect(offline.find('.cm-offline-tag').exists()).toBe(true)
  })

  it('BridgeModal renders dialog role, title, slots, and emits close', async () => {
    const wrapper = mount(BridgeModal, {
      props: { title: 'New Channel' },
      slots: { default: '<p>Body text</p>', footer: '<button>Create</button>' },
    })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('New Channel')
    expect(wrapper.text()).toContain('Body text')
    await wrapper.find('button[aria-label="Close"]').trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('AlertsView renders empty state and unread mentions cleanly', () => {
    const empty = mount(AlertsView)
    expect(empty.find('.cm-empty').exists()).toBe(true)

    state.notifications = [{
      id: 'n1', kind: 'mention', roomId: 'r1', roomName: 'general',
      messageId: 'm1', from: 'Navigator Vega', snippet: 'Drift check ready',
      createdAt: '2026-12-26T04:00:00Z',
    }]
    const populated = mount(AlertsView)
    expect(populated.find('.cm-alert.unread').exists()).toBe(true)
    expect(populated.text()).toContain('Mark all read')
  })
})
