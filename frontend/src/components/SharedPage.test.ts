import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import SharedPageView from './SharedPageView.vue'
import SettingsView from './SettingsView.vue'
import Sidebar from './Sidebar.vue'
import { state, actions } from '../store'
import { api, type SharedPageView as SharedPageData } from '../api'

function resetStore() {
  state.me = { id: 'u-alice', displayName: 'Alice' }
  state.servers = [{ id: 's-1', slug: 'alpha', name: 'Alpha Server', ownerUserId: 'u-alice' }]
  state.currentServerId = 's-1'
  state.rooms = [
    { id: 'r-gen', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public' },
    { id: 'r-dev', serverId: 's-1', slug: 'workshop', name: 'workshop', visibility: 'public' },
  ]
  state.currentRoomId = 'r-dev'
  state.currentDMId = ''
  state.registry = [
    { userId: 'u-alice', displayName: 'Alice', role: 'owner', personas: [] },
    { userId: 'u-bob', displayName: 'Bob', role: 'member', personas: [] },
  ]
  state.personas = []
  state.dms = []
  state.drafts = {}
  state.sharedPage = null
  state.sharedLoading = false
  state.sharedError = ''
  state.ui.view = 'shared'
  state.ui.drawer = false
}

const samplePage: SharedPageData = {
  serverId: 's-1',
  copyAge: 'today',
  trialState: 'active',
  lines: [
    {
      ref: 'ref0000000000001',
      teamName: 'Alpha Team',
      title: 'Pick launch window <img src=x onerror=alert(1)>',
      with: 'both',
      state: 'waiting',
      waits: 'a_person',
      question: {
        text: 'Which day works better? https://example.org/plan',
        choices: ['Tuesday', 'Thursday'],
        against: 'Thursday leaves less time to check results.',
      },
      notes: [
        { text: 'Check https://example.org/notes <script>bad()</script>' },
      ],
    },
    {
      ref: 'ref0000000000002',
      teamName: 'Alpha Team',
      title: 'Faster start on ordinary laptops',
      with: 'us',
      state: 'working',
      waits: 'nobody',
      question: null,
      notes: [],
    },
  ],
}

describe('SharedPageView ("What we\'re building")', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    resetStore()
  })

  it('shows sidebar navigation entry right beside Waits for me', async () => {
    const openSharedSpy = vi.spyOn(actions, 'openShared').mockImplementation(() => {
      state.ui.view = 'shared'
    })
    const wrapper = mount(Sidebar)
    const waitsBtn = wrapper.find('.cm-waits-nav')
    const sharedBtn = wrapper.find('.cm-shared-nav')
    expect(waitsBtn.exists()).toBe(true)
    expect(sharedBtn.exists()).toBe(true)
    expect(sharedBtn.text()).toContain("What we're building")
    await sharedBtn.trigger('click')
    expect(openSharedSpy).toHaveBeenCalledTimes(1)
  })

  it('renders banner, coarse freshness, always-open against, read-only choices, and plain text only', async () => {
    state.sharedPage = samplePage
    const wrapper = mount(SharedPageView)
    await flushPromises()

    expect(wrapper.text()).toContain('Everybody on this server can read this page.')
    expect(wrapper.text()).toContain('Our copy is from today')
    expect(wrapper.text()).toContain('What was read stays read. Chat backups are kept for 30 days.')

    // Question choices are plain list items (not answer buttons) and against is always open (no <details>).
    const choices = wrapper.findAll('.cm-shared-choice')
    expect(choices.map((c) => c.text())).toEqual(['Tuesday', 'Thursday'])
    expect(wrapper.find('.cm-shared-q button').exists()).toBe(false)
    expect(wrapper.find('details').exists()).toBe(false)
    expect(wrapper.find('.cm-shared-against-h').text()).toBe('What speaks against it')
    expect(wrapper.find('.cm-shared-against-p').text()).toBe('Thursday leaves less time to check results.')
    expect(wrapper.find('.cm-shared-q-owner').text()).toBe('Alpha Team asks this on its own board.')

    // Plain text only: no injected HTML tags and no auto-linked <a> elements.
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('script').exists()).toBe(false)
    expect(wrapper.find('a').exists()).toBe(false)
    expect(wrapper.text()).toContain('<img src=x onerror=alert(1)>')
    expect(wrapper.text()).toContain('https://example.org/notes')

    // Older copy renders coarse "older than a day" message.
    state.sharedPage = { ...samplePage, copyAge: 'older' }
    await flushPromises()
    expect(wrapper.text()).toContain('Our copy is older than a day')
  })

  it('Ask about it puts the line title into #general draft and never sends', async () => {
    state.sharedPage = samplePage
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    vi.spyOn(actions, 'selectRoom').mockImplementation((id: string) => {
      state.currentRoomId = id
      state.ui.view = 'chat'
    })
    const wrapper = mount(SharedPageView)
    await flushPromises()

    const askBtns = wrapper.findAll('.cm-shared-ask')
    expect(askBtns.length).toBe(2)
    await askBtns[1].trigger('click')

    expect(state.currentRoomId).toBe('r-gen')
    expect(state.ui.view).toBe('chat')
    expect(state.drafts['r-gen']).toBe('Faster start on ordinary laptops: ')
    expect(sendSpy).not.toHaveBeenCalled()
  })

  it('shows 7-day Keep it / Let it go review and closes cleanly when trial ends', async () => {
    state.sharedPage = { ...samplePage, trialState: 'review', keepCount: 0 }
    const voteSpy = vi.spyOn(api, 'voteSharedTrial').mockResolvedValue({
      serverId: 's-1',
      copyAge: 'none',
      trialState: 'ended',
      lines: [],
    })
    const wrapper = mount(SharedPageView)
    await flushPromises()

    const voteBtns = wrapper.findAll('.cm-shared-vote-btn')
    expect(voteBtns.map((b) => b.text())).toEqual(['Keep it', 'Let it go'])

    await voteBtns[1].trigger('click')
    await flushPromises()

    expect(voteSpy).toHaveBeenCalledWith('s-1', 'let_go')
    expect(wrapper.find('.cm-shared-ended').text()).toBe('This trial has ended')
    expect(wrapper.find('.cm-shared-banner').exists()).toBe(false)
    expect(wrapper.find('.cm-shared-list').exists()).toBe(false)
    expect(wrapper.find('.cm-shared-trial').exists()).toBe(false)
  })

  it('shows owner-only key management in Settings and hides it for plain members', async () => {
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    const listSpy = vi.spyOn(api, 'listSharedLineKeys').mockResolvedValue({
      keys: [
        {
          id: 'k-1',
          serverId: 's-1',
          teamName: 'Alpha Team',
          keyPrefix: 'cmsl_1234567',
          createdBy: 'u-alice',
          createdAt: '2026-06-01T00:00:00Z',
          copyAge: 'today',
        },
      ],
    })
    const createSpy = vi.spyOn(api, 'createSharedLineKey').mockResolvedValue({
      key: {
        id: 'k-2',
        serverId: 's-1',
        teamName: 'Beta Team',
        keyPrefix: 'cmsl_abcdef0',
        createdBy: 'u-alice',
        createdAt: '2026-06-01T00:00:00Z',
        copyAge: 'none',
      },
      secret: 'cmsl_secret_shown_once_value',
    })
    const revokeSpy = vi.spyOn(api, 'revokeSharedLineKey').mockResolvedValue(undefined)

    const ownerWrap = mount(SettingsView)
    await flushPromises()
    expect(listSpy).toHaveBeenCalledWith('s-1')
    expect(ownerWrap.find('.cm-shared-keys-card').exists()).toBe(true)
    expect(ownerWrap.text()).toContain('Alpha Team')

    await ownerWrap.find('#cm-shared-team-input').setValue('Beta Team')
    await ownerWrap.find('.cm-shared-keys-card .cm-shared-key-btn').trigger('click')
    await flushPromises()
    expect(createSpy).toHaveBeenCalledWith('s-1', 'Beta Team')
    expect(ownerWrap.text()).toContain('cmsl_secret_shown_once_value')

    const takeBackBtn = ownerWrap.findAll('.cm-shared-key-row button').find((b) => b.text() === 'Take back')
    expect(takeBackBtn).toBeDefined()
    await takeBackBtn!.trigger('click')
    await flushPromises()
    expect(revokeSpy).toHaveBeenCalledWith('s-1', 'k-1')

    // Twin: plain member Bob does NOT see the owner key card.
    state.me = { id: 'u-bob', displayName: 'Bob' }
    const memberWrap = mount(SettingsView)
    await flushPromises()
    expect(memberWrap.find('.cm-shared-keys-card').exists()).toBe(false)
  })

  it('defines 44px touch targets and reduced-motion rules in ship.css', async () => {
    const fsMod = (await import(/* @vite-ignore */ ('node:fs' as string))) as {
      readFileSync: (p: string, enc: string) => string
    }
    const css = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(css).toContain('.cm-shared-nav')
    expect(css).toContain('.cm-shared-ask')
    expect(css).toContain('min-height: var(--ship-touch-min)')
    expect(css).toContain('@media (prefers-reduced-motion: reduce)')
  })
})
