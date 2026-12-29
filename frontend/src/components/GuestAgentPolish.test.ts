import { describe, it, expect, beforeEach, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import SettingsView from './SettingsView.vue'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { api } from '../api'

function seedState() {
  state.me = { id: 'u-maya', displayName: 'Maya' }
  state.connected = true
  state.servers = [
    { id: 'sv-shared', slug: 'crew-studio', name: 'Crew Studio', ownerUserId: 'u-host' },
    { id: 'sv-own', slug: 'maya', name: "Maya's Server", ownerUserId: 'u-maya' },
  ]
  state.currentServerId = 'sv-shared'
  state.rooms = [
    {
      id: 'r-ws',
      serverId: 'sv-shared',
      slug: 'workshop',
      name: 'workshop',
      visibility: 'public',
      roomKind: 'working',
      workingUntil: '2026-12-28T14:30:00Z',
    },
  ]
  state.currentRoomId = 'r-ws'
  state.currentDMId = ''
  state.personas = []
  state.dms = []
  state.registry = [
    { userId: 'u-maya', displayName: 'Maya', role: 'member', personas: [] },
    { userId: 'u-host', displayName: 'Host', role: 'owner', personas: [] },
  ]
  state.notifications = []
  state.messages = {
    'r-ws': [
      {
        id: 'm-1',
        num: 1,
        roomId: 'r-ws',
        senderId: 'u-host',
        sender: 'Chattermax',
        senderKind: 'system',
        systemNotice: true,
        body: 'Working room enabled until 14:30 UTC by Host.',
        ts: '2026-12-28T06:30:00Z',
      },
    ],
  }
  state.ui.view = 'chat'
  state.ui.drawer = true
}

describe('Guest agent onboarding polish', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    seedState()
  })

  it('Sidebar shows full server name for narrow drawer, renames Personas to Agents, and offers Connect an agent', async () => {
    const openAttach = vi.spyOn(actions, 'openAttach').mockImplementation(() => {})
    const w = mount(Sidebar)
    expect(w.find('.cm-drawer-server-name').text()).toBe('Crew Studio')
    expect(w.text()).toContain('Agents')
    expect(w.text()).not.toContain('Personas')
    const btn = w.find('.cm-connect-agent-pill')
    expect(btn.exists()).toBe(true)
    expect(btn.text()).toContain('Connect an agent')
    await btn.trigger('click')
    expect(openAttach).toHaveBeenCalledTimes(1)
    w.unmount()
  })

  it('Settings places Connect an agent right under Account and folds manual creation into Advanced without internal names', () => {
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    const w = mount(SettingsView)
    const text = w.text()
    expect(text.indexOf('Account')).toBeLessThan(text.indexOf('Agents in Crew Studio'))
    expect(text.indexOf('Agents in Crew Studio')).toBeLessThan(text.indexOf('Server — Crew Studio'))
    const adv = w.find('details.cm-advanced-fold')
    expect(adv.exists()).toBe(true)
    expect(adv.attributes('open')).toBeUndefined()
    expect(text).not.toContain('pg-ai-stewards')
    expect(text).not.toContain('Host ref')
    w.unmount()
  })

  it('RoomView formats working-room UTC system notice times in the reader local timezone', () => {
    const w = mount(RoomView)
    const sys = w.find('.cm-sysline-txt')
    expect(sys.exists()).toBe(true)
    expect(sys.text()).not.toContain('UTC')
    expect(sys.text()).toContain('Working room enabled until ')
    expect(sys.text()).toContain('by Host.')
    w.unmount()
  })

  it('Settings keeps admin Pause and Rooms controls on another member agent', async () => {
    state.me = { id: 'u-host', displayName: 'Host' }
    state.personas = [
      {
        id: 'p-guest',
        serverId: 'sv-shared',
        ownerUserId: 'u-maya',
        slug: 'pip',
        displayName: 'Pip',
        hostKind: 'attach',
        hostRef: 'pip',
        status: 'online',
        dmEnabled: false,
        respondPolicy: 'mentioned',
        paused: false,
      },
    ]
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    vi.spyOn(api, 'personaGrants').mockResolvedValue([
      {
        id: 'r-ws',
        serverId: 'sv-shared',
        slug: 'workshop',
        name: 'workshop',
        visibility: 'public',
        grantWriteMode: 'write',
      },
    ])

    const w = mount(SettingsView)
    const card = w.find('[data-persona-id="p-guest"]')
    expect(card.exists()).toBe(true)
    const pauseBtn = card.findAll('button').find((b) => b.text() === 'Pause')
    const roomsBtn = card.findAll('button').find((b) => b.text() === 'Rooms')
    expect(pauseBtn?.exists()).toBe(true)
    expect(roomsBtn?.exists()).toBe(true)

    await roomsBtn!.trigger('click')
    await flushPromises()
    const roomsPanel = card.find('[data-testid="admin-persona-rooms"]')
    expect(roomsPanel.exists()).toBe(true)
    expect(roomsPanel.text()).toContain('#workshop')
    expect(roomsPanel.text()).toContain('Take out')
    w.unmount()
  })

  it('Settings keeps per-room May and Responds to controls (including Passive) under Manage', async () => {
    state.personas = [
      {
        id: 'p-mine',
        serverId: 'sv-shared',
        ownerUserId: 'u-maya',
        slug: 'pip',
        displayName: 'Pip',
        hostKind: 'attach',
        hostRef: 'pip',
        status: 'online',
        dmEnabled: false,
        respondPolicy: 'mentioned',
        paused: false,
      },
    ]
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    vi.spyOn(api, 'personaGrants').mockResolvedValue([
      {
        id: 'r-ws',
        serverId: 'sv-shared',
        slug: 'workshop',
        name: 'workshop',
        visibility: 'public',
        grantWriteMode: 'react',
        roomRespondPolicy: 'passive',
        writeModeByName: 'Host',
      },
    ])
    vi.spyOn(api, 'personaKeys').mockResolvedValue([])

    const w = mount(SettingsView)
    const card = w.find('[data-persona-id="p-mine"]')
    const manageBtn = card.findAll('button').find((b) => b.text() === 'Manage')
    expect(manageBtn?.exists()).toBe(true)
    await manageBtn!.trigger('click')
    await flushPromises()

    const maySelect = card.find('select[aria-label="May in #workshop"]')
    const policySelect = card.find('select[aria-label="Responds to in #workshop"]')
    expect(maySelect.exists()).toBe(true)
    expect((maySelect.element as HTMLSelectElement).value).toBe('react')
    expect(policySelect.exists()).toBe(true)
    expect((policySelect.element as HTMLSelectElement).value).toBe('passive')
    expect(card.text()).toContain('Set by Host')
    w.unmount()
  })
})
