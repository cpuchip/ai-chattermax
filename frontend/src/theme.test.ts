import { describe, it, expect, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import Login from './components/Login.vue'
import Shell from './components/Shell.vue'
import RoomView from './components/RoomView.vue'
import RosterPanel from './components/RosterPanel.vue'
import BridgeModal from './components/BridgeModal.vue'
import AlertsView from './components/AlertsView.vue'
import AttachmentList from './components/AttachmentList.vue'
import { state, noteServerVersion } from './store'

describe('Ship bridge branding', () => {
  beforeEach(() => {
    state.loading = false
    state.authMode = 'dev'
    state.me = null
    state.connected = true
    state.restarting = false
    state.restartNote = ''
    state.sendError = ''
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

    state.restarting = true
    state.restartNote = 'Back in a minute'
    const restarting = mount(Shell)
    expect(restarting.find('.cm-readout').text()).toContain('Back in a minute')
    expect(restarting.find('.cm-readout').text()).not.toContain('LINK LOST')
    expect(restarting.find('.cm-offline-tag').exists()).toBe(false)
    expect(restarting.find('.cm-restart-tag').text()).toContain('Back in a minute')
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
    expect(populated.text()).toContain('Back')
  })

  it('RoomView renders message #num, reply quote, and reply bar', async () => {
    state.me = { id: 'u1', displayName: 'Alex' }
    state.messages.r1 = [
      { id: 'm1', num: 41, senderId: 'p1', sender: 'Alpha Bot', senderKind: 'persona', body: 'Deploy tonight?', ts: '2026-12-28T01:00:00Z' },
      {
        id: 'm2', num: 42, senderId: 'u1', sender: 'Alex', senderKind: 'human', body: 'Yes', ts: '2026-12-28T01:01:00Z',
        replyTo: { id: 'm1', num: 41, sender: 'Alpha Bot', senderKind: 'persona', quote: 'Deploy tonight?' },
      },
    ]
    const wrapper = mount(RoomView)
    expect(wrapper.text()).toContain('#41')
    expect(wrapper.text()).toContain('#42')
    expect(wrapper.find('.cm-quote').text()).toContain('Alpha Bot #41')
    expect(wrapper.find('.cm-quote').text()).toContain('Deploy tonight?')
    await wrapper.find('button[aria-label="Reply"]').trigger('click')
    expect(wrapper.find('.cm-reply-bar').text()).toContain('Replying to Alpha Bot #41')
    state.replyTarget = null
    state.messages.r1 = []
  })

  it('RoomView folds long messages and toggles Show more / Show less, and tracks unread divider + Jump to newest', async () => {
    state.me = { id: 'u1', displayName: 'Alex' }
    const longBody = Array.from({ length: 16 }, (_, i) => `Line ${i + 1}: detailed status update for the room.`).join('\n')
    state.messages.r1 = [
      { id: 'm1', num: 1, senderId: 'p1', sender: 'NPC Ally', senderKind: 'persona', body: longBody, ts: '2026-12-28T01:00:00Z' },
    ]
    const wrapper = mount(RoomView)
    expect(wrapper.find('.cm-bubble.folded').exists()).toBe(true)
    const foldBtn = wrapper.find('.cm-fold-btn')
    expect(foldBtn.exists()).toBe(true)
    expect(foldBtn.text()).toContain('Show more')
    await foldBtn.trigger('click')
    expect(wrapper.find('.cm-bubble.folded').exists()).toBe(false)
    expect(wrapper.find('.cm-fold-btn').text()).toContain('Show less')

    // Simulate user scrolled up (not at bottom), then a new message from another user arrives
    const scroller = wrapper.find('.cm-msgs').element as HTMLDivElement
    Object.defineProperty(scroller, 'scrollHeight', { value: 1200, configurable: true })
    Object.defineProperty(scroller, 'clientHeight', { value: 400, configurable: true })
    scroller.scrollTop = 100
    await wrapper.find('.cm-msgs').trigger('scroll')
    state.messages.r1.push({
      id: 'm2', num: 2, senderId: 'u2', sender: 'Sam', senderKind: 'human', body: 'New message while reading up', ts: '2026-12-28T01:01:00Z',
    })
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.cm-unread-line').exists()).toBe(true)
    expect(wrapper.find('.cm-jump-btn').exists()).toBe(true)
    expect(wrapper.find('.cm-jump-btn').text()).toContain('1 new')
    state.messages.r1 = []
  })

  it('RosterPanel distinguishes working, free, unknown, and not here agents', () => {
    state.personas = [
      { id: 'p1', serverId: 's1', ownerUserId: 'u1', slug: 'alpha', displayName: 'Alpha Bot', hostKind: 'pg', status: 'active', dmEnabled: true, respondPolicy: 'mentioned', roomIds: ['r1'] },
      { id: 'p2', serverId: 's1', ownerUserId: 'u1', slug: 'beta', displayName: 'Beta Bot', hostKind: 'pg', status: 'active', dmEnabled: true, respondPolicy: 'mentioned', roomIds: ['r1'] },
      { id: 'p3', serverId: 's1', ownerUserId: 'u1', slug: 'gamma', displayName: 'Gamma Bot', hostKind: 'pg', status: 'active', dmEnabled: false, respondPolicy: 'mentioned', roomIds: ['r1'] },
      { id: 'p4', serverId: 's1', ownerUserId: 'u1', slug: 'delta', displayName: 'Delta Bot', hostKind: 'pg', status: 'active', dmEnabled: false, respondPolicy: 'mentioned', roomIds: ['r1'] },
    ]
    state.roster.r1 = [
      { id: 'p1', name: 'Alpha Bot', kind: 'persona', status: 'free' },
      { id: 'p2', name: 'Beta Bot', kind: 'persona' },
      { id: 'p4', name: 'Delta Bot', kind: 'persona' },
    ]
    state.typingPersonas.r1 = { p2: Date.now() + 5000 }
    const wrapper = mount(RosterPanel)
    const text = wrapper.text()
    expect(text).toContain('Alpha Bot')
    expect(text).toContain('free')
    expect(text).toContain('Beta Bot')
    expect(text).toContain('working')
    expect(text).toContain('Gamma Bot')
    expect(text).toContain('not here')
    expect(text).toContain('Delta Bot')
    expect(text).not.toContain('reachable')
    state.roster.r1 = []
    state.typingPersonas.r1 = {}
  })

  it('RoomView @ autocomplete excludes self, clears stale channel notices on switch/send, and keeps scroll pinned on notice', async () => {
    state.me = { id: 'u1', displayName: 'Alex' }
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'main-game', name: 'main-game', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'side-table', name: 'side-table', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.roster.r1 = [
      { id: 'u1', name: 'Alex', kind: 'human' },
      { id: 'u2', name: 'Sam', kind: 'human' },
    ]
    state.personas = [
      { id: 'p1', serverId: 's1', ownerUserId: 'u1', slug: 'dm-assistant', displayName: 'DM Assistant', hostKind: 'pg', status: 'active', dmEnabled: true, respondPolicy: 'mentioned', roomIds: ['r1'] },
    ]
    state.registry = [
      { userId: 'u1', displayName: 'Alex', role: 'owner', personas: [] },
      { userId: 'u2', displayName: 'Sam', role: 'member', personas: [] },
    ]
    state.messages.r1 = [
      { id: 'm1', num: 1, senderId: 'u1', sender: 'Alex', senderKind: 'human', body: 'Hello', ts: '2026-12-28T01:00:00Z' },
    ]
    const wrapper = mount(RoomView)

    // 1. @ autocomplete excludes self ("Alex")
    const ta = wrapper.find('textarea.cm-input')
    await ta.setValue('@')
    ;(ta.element as HTMLTextAreaElement).setSelectionRange(1, 1)
    await ta.trigger('input')
    const acTexts = wrapper.findAll('.cm-ac-item .l').map((n) => n.text())
    expect(acTexts).not.toContain('@Alex')
    expect(acTexts[0]).toBe('@Sam')

    // 2. Duplicate room header carries mobile-hide class on normal rooms
    expect(wrapper.find('.cm-roomhead').classes()).toContain('cm-mobile-hide')

    // 3. Notice appearing while nearBottom keeps scroll pinned to bottom
    const scroller = wrapper.find('.cm-msgs').element as HTMLDivElement
    let curScrollHeight = 1000
    Object.defineProperty(scroller, 'scrollHeight', { get: () => curScrollHeight, configurable: true })
    Object.defineProperty(scroller, 'clientHeight', { value: 400, configurable: true })
    scroller.scrollTop = 600
    await wrapper.find('.cm-msgs').trigger('scroll')
    curScrollHeight = 1080
    state.channelNotice.r1 = 'DM Assistant is not connected right now.'
    await wrapper.vm.$nextTick()
    await wrapper.vm.$nextTick()
    expect(scroller.scrollTop).toBe(1080)

    // 4. Switching away clears the stale channel notice from the old channel
    state.currentRoomId = 'r2'
    await wrapper.vm.$nextTick()
    expect(state.channelNotice.r1).toBeUndefined()
    state.currentRoomId = 'r1'
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.cm-notice-bar').exists()).toBe(false)

    state.roster.r1 = []
    state.messages.r1 = []
    state.channelNotice = {}
  })

  it('reserves image height via width/height/aspect-ratio and emits media-load', async () => {
    const w = mount(AttachmentList, {
      props: {
        attachments: [{
          id: 'a1', kind: 'image', name: 'cat.jpg', mime: 'image/jpeg',
          size: 4096, url: '/api/files/a1', thumbUrl: '/api/files/a1?thumb=1',
          width: 800, height: 600,
        }],
      },
    })
    const img = w.find('img.cm-att-img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('width')).toBe('800')
    expect(img.attributes('height')).toBe('600')
    expect(img.attributes('style')).toContain('800 / 600')
    await img.trigger('load')
    expect(w.emitted('media-load')).toHaveLength(1)
  })

  it('shows quiet reload line when server version changes and hides mobile Alerts subtitle', async () => {
    state.serverVersion = ''
    state.updateAvailable = false
    noteServerVersion('v1-aaaa')
    expect(state.updateAvailable).toBe(false)
    noteServerVersion('v1-aaaa')
    expect(state.updateAvailable).toBe(false)
    noteServerVersion('v2-bbbb')
    expect(state.updateAvailable).toBe(true)

    state.ui.view = 'chat'
    const sh = mount(Shell)
    expect(sh.find('.cm-app.has-update').exists()).toBe(true)
    expect(sh.find('.cm-version-bar').text()).toContain('There’s a newer version')
    expect(sh.find('.cm-version-reload').text()).toBe('reload')

    state.ui.view = 'alerts'
    const av = mount(AlertsView)
    expect(av.find('.cm-roomhead .topic.cm-mobile-hide').exists()).toBe(true)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    expect(state.ui.view).toBe('chat')

    state.serverVersion = ''
    state.updateAvailable = false
  })
})
