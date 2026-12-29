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
    { userId: 'u-bob', displayName: 'Bob', role: 'admin', personas: [] },
    { userId: 'u-cora', displayName: 'Cora', role: 'member', personas: [] },
  ]
  state.personas = []
  state.dms = []
  state.drafts = {}
  state.sharedPage = null
  state.sharedPageEnabled = true
  state.sharedLoading = false
  state.sharedError = ''
  state.ui.view = 'shared'
  state.ui.drawer = false
}

const samplePage: SharedPageData = {
  serverId: 's-1',
  enabled: true,
  copyAge: 'today',
  teams: [
    { teamName: 'Alpha Team', copyAge: 'today' },
    { teamName: 'Beta Team', copyAge: 'older' },
  ],
  trialState: 'active',
  canDecideTrial: true,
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
      with: 'them',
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

  it('hides sidebar link when server has no key or trial, and shows it when enabled', async () => {
    state.sharedPageEnabled = false
    const hiddenWrap = mount(Sidebar)
    expect(hiddenWrap.find('.cm-shared-nav').exists()).toBe(false)

    state.sharedPageEnabled = true
    const openSharedSpy = vi.spyOn(actions, 'openShared').mockImplementation(() => {
      state.ui.view = 'shared'
    })
    const shownWrap = mount(Sidebar)
    const waitsBtn = shownWrap.find('.cm-waits-nav')
    const sharedBtn = shownWrap.find('.cm-shared-nav')
    expect(waitsBtn.exists()).toBe(true)
    expect(sharedBtn.exists()).toBe(true)
    expect(sharedBtn.text()).toContain("What we're building")
    await sharedBtn.trigger('click')
    expect(openSharedSpy).toHaveBeenCalledTimes(1)
  })

  it('renders per-team freshness, backup notice, sender-named cards, always-open against, and plain text only', async () => {
    state.sharedPage = samplePage
    const wrapper = mount(SharedPageView)
    await flushPromises()

    expect(wrapper.text()).toContain('Everybody on this server can read this page.')
    expect(wrapper.text()).toContain("Alpha Team's copy is from today")
    expect(wrapper.text()).toContain("Beta Team's copy is older than a day")
    expect(wrapper.text()).toContain('What was read stays read. Our backups keep a copy, and there is no end date for that yet.')
    expect(wrapper.text()).not.toContain('Our copy')

    // Sender team name is shown alongside with-who so "the other team" is never ambiguous.
    expect(wrapper.text()).toContain('From Alpha Team · Both teams')
    expect(wrapper.text()).toContain('From Alpha Team · With the other team')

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

  it('shows weekday, Keep it, and two-step Stop sharing only to owner/admin, never plain members', async () => {
    // Plain member sees no Keep it and no Stop sharing buttons.
    state.sharedPage = { ...samplePage, trialState: 'review', canDecideTrial: false, reviewUntilWeekday: '' }
    const memberWrap = mount(SharedPageView)
    await flushPromises()
    expect(memberWrap.find('.cm-shared-trial').exists()).toBe(false)
    expect(memberWrap.find('.cm-shared-stop-btn').exists()).toBe(false)

    // Owner/admin sees weekday, Keep it, and two-step Stop sharing confirmation.
    state.sharedPage = { ...samplePage, trialState: 'review', canDecideTrial: true, reviewUntilWeekday: 'Thursday', keepCount: 0 }
    const stopSpy = vi.spyOn(api, 'stopSharedPage').mockResolvedValue({
      serverId: 's-1',
      enabled: true,
      copyAge: 'none',
      teams: [],
      trialState: 'ended',
      canDecideTrial: true,
      lines: [],
    })
    const ownerWrap = mount(SharedPageView)
    await flushPromises()

    expect(ownerWrap.text()).toContain('Open until Thursday.')
    const btns = ownerWrap.findAll('.cm-shared-trial-acts button')
    expect(btns.map((b) => b.text())).toEqual(['Keep it', 'Stop sharing'])

    // Step 1: tapping Stop sharing opens confirmation without calling the API yet.
    await btns[1].trigger('click')
    expect(stopSpy).not.toHaveBeenCalled()
    expect(ownerWrap.find('.cm-shared-stop-warn').text()).toBe("The lines go away for everybody. This can't be taken back.")

    // Cancel ("Not now") closes confirmation with 0 API calls.
    await ownerWrap.find('.cm-shared-confirm-cancel').trigger('click')
    expect(stopSpy).not.toHaveBeenCalled()
    expect(ownerWrap.find('.cm-shared-stop-confirm').exists()).toBe(false)

    // Step 2: confirm ("Stop sharing") stops sharing and renders only "This trial has ended".
    await ownerWrap.findAll('.cm-shared-trial-acts button')[1].trigger('click')
    expect(ownerWrap.find('.cm-shared-confirm-go').text()).toBe('Stop sharing')
    await ownerWrap.find('.cm-shared-confirm-go').trigger('click')
    await flushPromises()

    expect(stopSpy).toHaveBeenCalledWith('s-1')
    expect(ownerWrap.find('.cm-shared-ended').text()).toBe('This trial has ended')
    expect(ownerWrap.find('.cm-shared-banner').exists()).toBe(false)
    expect(ownerWrap.find('.cm-shared-list').exists()).toBe(false)
    expect(ownerWrap.find('.cm-shared-trial').exists()).toBe(false)
  })

  it('shows Stop sharing for owner/admin even after trial is kept, and clears state on logout + sequence guard', async () => {
    state.sharedPage = { ...samplePage, trialState: 'kept', canDecideTrial: true }
    const keptWrap = mount(SharedPageView)
    await flushPromises()
    expect(keptWrap.find('.cm-shared-stop-btn').exists()).toBe(true)
    expect(keptWrap.find('.cm-shared-stop-btn').text()).toBe('Stop sharing')

    // Sequence guard: a slow GET resolving after a newer vote does not overwrite it.
    let resolveSlow!: (v: SharedPageData) => void
    const slowGet = new Promise<SharedPageData>((r) => { resolveSlow = r })
    vi.spyOn(api, 'sharedPage').mockReturnValueOnce(slowGet)
    vi.spyOn(api, 'voteSharedTrial').mockResolvedValueOnce({ ...samplePage, trialState: 'kept' })

    const pGet = actions.loadSharedPage('s-1')
    await actions.voteSharedTrial('keep')
    expect(state.sharedPage?.trialState).toBe('kept')
    resolveSlow({ ...samplePage, trialState: 'review' })
    await pGet
    expect(state.sharedPage?.trialState).toBe('kept')

    // Logout clears shared page state and exits shared view.
    vi.spyOn(api, 'logout').mockResolvedValueOnce(undefined)
    await actions.logout()
    expect(state.sharedPage).toBeNull()
    expect(state.sharedPageEnabled).toBe(false)
    expect(state.ui.view).toBe('chat')
  })

  it('shows owner-only key management in Settings and hides it for plain members', async () => {
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    vi.spyOn(api, 'sharedPage').mockResolvedValue(samplePage)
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
    expect(ownerWrap.text()).toContain("Alpha Team's copy is from today")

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

    // Twin: plain member Cora does NOT see the owner key card.
    state.me = { id: 'u-cora', displayName: 'Cora' }
    const memberWrap = mount(SettingsView)
    await flushPromises()
    expect(memberWrap.find('.cm-shared-keys-card').exists()).toBe(false)
  })

  it('clears lines immediately on a second open page when shared.lines arrives after Stop sharing', async () => {
    const { Gateway } = await import('../gateway')
    state.sharedPage = { ...samplePage, trialState: 'active', canDecideTrial: true }
    state.sharedPageEnabled = true
    state.ui.view = 'shared'

    const wrap = mount(SharedPageView)
    await flushPromises()
    expect(wrap.findAll('.cm-shared-card')).toHaveLength(2)

    // Open stop confirm dialog on the second tab, then simulate the server pushing shared.lines after another tab stopped sharing.
    await wrap.find('.cm-shared-stop-btn').trigger('click')
    expect(wrap.find('.cm-shared-stop-confirm').exists()).toBe(true)

    const endedPage: SharedPageData = {
      ...samplePage,
      enabled: true,
      trialState: 'ended',
      lines: [],
      teams: [],
      copyAge: 'none',
    }
    const spy = vi.spyOn(api, 'sharedPage').mockResolvedValueOnce(endedPage)

    const gw = new Gateway({
      onSharedLinesChanged: (serverId) => {
        if (state.currentServerId !== serverId) return
        void actions.loadSharedPage(serverId)
      },
    })
    ;(gw as unknown as { handle: (data: string) => void }).handle(JSON.stringify({
      type: 'shared.lines',
      serverId: 's-1',
    }))
    await flushPromises()

    expect(spy).toHaveBeenCalledWith('s-1')
    expect(wrap.findAll('.cm-shared-card')).toHaveLength(0)
    expect(wrap.find('.cm-shared-stop-confirm').exists()).toBe(false)
    expect(wrap.text()).toContain('This trial has ended')
  })

  it('defines 44px touch targets and reduced-motion rules in ship.css', async () => {
    const fsMod = (await import(/* @vite-ignore */ ('node:fs' as string))) as {
      readFileSync: (p: string, enc: string) => string
    }
    const css = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(css).toContain('.cm-shared-nav')
    expect(css).toContain('.cm-shared-stop-btn')
    expect(css).toContain('.cm-shared-ask')
    expect(css).toContain('list-style: none;')
    expect(css).toContain("content: '- ';")
    expect(css).toContain('min-height: var(--ship-touch-min)')
    expect(css).toContain('@media (prefers-reduced-motion: reduce)')
  })
})
