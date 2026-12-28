import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import SettingsView from './SettingsView.vue'
import { state } from '../store'
import { api } from '../api'

describe('SettingsView invite links', () => {
  beforeEach(() => {
    state.me = { id: 'u-owner', displayName: 'Owner', avatarUrl: '', mood: '' }
    state.servers = [
      { id: 's-1', slug: 'home', name: 'Home', ownerUserId: 'u-owner', joinToken: 'join-tok-1' },
    ]
    state.currentServerId = 's-1'
    state.currentServerToken = 'join-tok-1'
    state.rooms = []
    state.registry = []
    state.personas = []
    state.filesEnabled = false
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('shows the new-person 24-hour invite first with clear labels above both links', async () => {
    vi.spyOn(api, 'createInvite').mockResolvedValue({
      id: 'inv-1',
      serverId: 's-1',
      url: '/invite/tok-abc',
      token: 'tok-abc',
      expiresAt: '2026-12-29T21:00:00Z',
      createdAt: '2026-12-28T21:00:00Z',
    })
    const w = mount(SettingsView)
    await flushPromises()

    const html = w.text()
    const newPersonLabel = 'For somebody new: works once, for 24 hours'
    const existingLabel = 'For people who already have an account here'
    const iNew = html.indexOf(newPersonLabel)
    const iExisting = html.indexOf(existingLabel)

    expect(iNew).toBeGreaterThan(-1)
    expect(iExisting).toBeGreaterThan(-1)
    expect(iNew).toBeLessThan(iExisting)
    expect(html.toLowerCase()).not.toContain('1 hour')
    expect(html.toLowerCase()).not.toContain('one hour')

    const createBtn = w.findAll('button').find((b) => b.text() === 'Create one-use invite')
    expect(createBtn).toBeTruthy()
    await createBtn!.trigger('click')
    await flushPromises()

    expect(w.text()).toContain('Shown once. Valid for one person and 24 hours.')
    expect(w.text().toLowerCase()).not.toContain('one hour')
    w.unmount()
  })
})
