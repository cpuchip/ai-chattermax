import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import Shell from './Shell.vue'
import { state, actions } from '../store'

describe('Bridge per-server switch and top bar title', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [
      { id: 's1', slug: 's1', name: 'Workshop', ownerUserId: 'u1' },
      { id: 's2', slug: 's2', name: 'Other', ownerUserId: 'u1' },
    ]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.messages = { r1: [] }
    state.connected = true
    state.filesEnabled = false
    state.filesAvailable = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
    ;(state as unknown as Record<string, unknown>).bridgeEnabled = false
  })

  it('hides the Bridge button and ignores openBridge when disabled for this server', async () => {
    const w = mount(Shell)
    await flushPromises()
    expect(w.text()).not.toContain('Bridge')
    expect(w.findComponent({ name: 'BridgeView' }).exists()).toBe(false)

    ;(actions as unknown as { openBridge: () => void }).openBridge()
    await flushPromises()
    expect(state.ui.view).toBe('chat')
    expect(w.findComponent({ name: 'BridgeView' }).exists()).toBe(false)
  })

  it('shows the Bridge button and displays Bridge in the top line when enabled and open', async () => {
    ;(state as unknown as Record<string, unknown>).bridgeEnabled = true
    const w = mount(Shell)
    await flushPromises()
    const btn = w.find('button.cm-bridge-door')
    expect(btn.exists()).toBe(true)
    expect(btn.text()).toContain('Bridge')

    await btn.trigger('click')
    await flushPromises()
    expect(state.ui.view).toBe('bridge')
    expect(w.findComponent({ name: 'BridgeView' }).exists()).toBe(true)
    expect(w.find('.cm-brand-m-txt').text()).toBe('Bridge')
    expect(w.find('.cm-readout').text()).toContain('Bridge')
    expect(w.find('.cm-readout').text()).not.toContain('#general')
  })
})
