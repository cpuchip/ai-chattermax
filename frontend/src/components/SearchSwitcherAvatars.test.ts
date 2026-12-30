import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'
import Shell from './Shell.vue'
import SearchModal from './SearchModal.vue'
import SettingsView from './SettingsView.vue'
import Sidebar from './Sidebar.vue'
import RoomView from './RoomView.vue'
import ThreadPanel from './ThreadPanel.vue'
import RosterPanel from './RosterPanel.vue'
import { safeAvatarUrl } from '../lib/avatar'
import { state, actions } from '../store'
import { api } from '../api'

function resetState() {
  state.me = { id: 'u-alice', displayName: 'Alice' }
  state.connected = true
  state.restarting = false
  state.filesEnabled = true
  state.servers = [{ id: 's1', slug: 'ship', name: 'Bridge Ship', ownerUserId: 'u-alice' }]
  state.currentServerId = 's1'
  state.rooms = [
    { id: 'r-gen', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
    { id: 'r-ops', serverId: 's1', slug: 'ops', name: 'ops', visibility: 'private' },
  ]
  state.dms = [
    { id: 'dm-bob', kind: 'user', otherKind: 'human', otherId: 'u-bob', otherName: 'Bob' },
  ]
  state.currentRoomId = 'r-gen'
  state.currentDMId = ''
  state.messages = { 'r-gen': [], 'r-ops': [] }
  state.roster = { 'r-gen': [{ id: 'u-alice', name: 'Alice', kind: 'human' }] }
  state.registry = [{ userId: 'u-alice', displayName: 'Alice', role: 'owner', personas: [] }]
  state.personas = []
  state.notifications = []
  state.pins = {}
  state.tasks = {}
  state.threadRoots = {}
  state.threadMessages = {}
  state.activeThread = null
  state.highlightThreadMessageId = ''
  state.ui.view = 'chat'
  state.ui.drawer = false
  state.ui.rosterOpen = false
  state.ui.searchOpen = false
  state.ui.switcherOpen = false
}

describe('Search, Quick Switcher, and Profile Pictures', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    resetState()
  })
  afterEach(() => {
    state.ui.searchOpen = false
    state.ui.switcherOpen = false
  })

  it('opens QuickSwitcher on Ctrl+K / Cmd+K, filters channels and DMs, and jumps on Enter', async () => {
    const selectRoomSpy = vi.spyOn(actions, 'selectRoom').mockResolvedValue()
    const selectDMSpy = vi.spyOn(actions, 'selectDM').mockResolvedValue()

    const w = mount(Shell, {
      global: {
        stubs: {
          RoomView: true,
          RosterPanel: true,
          SettingsView: true,
          AttachAgentView: true,
          AlertsView: true,
          BridgeView: true,
          ScripturePanel: true,
          CharacterPanel: true,
          PicturePanel: true,
          ThreadPanel: true,
        },
      },
    })

    // Ctrl+K opens switcher
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, cancelable: true }))
    await nextTick()
    expect(state.ui.switcherOpen).toBe(true)
    expect(w.find('.cm-switcher-modal').exists()).toBe(true)

    const input = w.find('input.cm-switcher-input')
    await input.setValue('bob')
    await nextTick()
    expect(w.findAll('.cm-switcher-item')).toHaveLength(1)
    expect(w.find('.cm-switcher-item').text()).toContain('Bob')

    await w.find('.cm-switcher-bg').trigger('keydown', { key: 'Enter' })
    await nextTick()
    expect(selectDMSpy).toHaveBeenCalledWith('dm-bob')
    expect(state.ui.switcherOpen).toBe(false)

    // Cmd+K opens switcher and jumps to locked room
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', metaKey: true, cancelable: true }))
    await nextTick()
    await w.find('input.cm-switcher-input').setValue('ops')
    await nextTick()
    await w.find('.cm-switcher-item').trigger('click')
    expect(selectRoomSpy).toHaveBeenCalledWith('r-ops')
    w.unmount()
  })

  it('opens SearchModal on Ctrl+Shift+F and topbar button, and never steals plain Ctrl+F', async () => {
    const w = mount(Shell, {
      global: {
        stubs: {
          RoomView: true,
          RosterPanel: true,
          SettingsView: true,
          AttachAgentView: true,
          AlertsView: true,
          BridgeView: true,
          ScripturePanel: true,
          CharacterPanel: true,
          PicturePanel: true,
          ThreadPanel: true,
        },
      },
    })

    // Plain Ctrl+F MUST NOT open SearchModal
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'f', ctrlKey: true, shiftKey: false, cancelable: true }))
    await nextTick()
    expect(state.ui.searchOpen).toBe(false)

    // Ctrl+Shift+F opens SearchModal
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'F', ctrlKey: true, shiftKey: true, cancelable: true }))
    await nextTick()
    expect(state.ui.searchOpen).toBe(true)
    expect(w.find('.cm-search-modal').exists()).toBe(true)

    // Esc closes SearchModal in capture phase without triggering a document Escape listener
    // (such as an open ThreadPanel or PicturePanel underneath).
    const docEsc = vi.fn()
    document.addEventListener('keydown', docEsc)
    try {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
      await nextTick()
      expect(state.ui.searchOpen).toBe(false)
      expect(docEsc).not.toHaveBeenCalled()
    } finally {
      document.removeEventListener('keydown', docEsc)
    }

    // Same for QuickSwitcher: Escape is consumed in capture phase before reaching document listeners.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k', ctrlKey: true, cancelable: true }))
    await nextTick()
    expect(state.ui.switcherOpen).toBe(true)
    const docEsc2 = vi.fn()
    document.addEventListener('keydown', docEsc2)
    try {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
      await nextTick()
      expect(state.ui.switcherOpen).toBe(false)
      expect(docEsc2).not.toHaveBeenCalled()
    } finally {
      document.removeEventListener('keydown', docEsc2)
    }

    // Topbar search button opens SearchModal
    await w.find('button.cm-search-btn').trigger('click')
    await nextTick()
    expect(state.ui.searchOpen).toBe(true)
    w.unmount()
  })

  it('runs cross-room search with filters, shows room/thread badges, and jumps to clicked hit', async () => {
    const searchSpy = vi.spyOn(api, 'searchServer').mockResolvedValue({
      hits: [
        {
          id: 'm-thread-1',
          roomId: 'r-ops',
          roomName: 'ops',
          roomVisibility: 'private',
          threadRootId: 'm-root-1',
          sender: 'Bob',
          senderId: 'u-bob',
          senderKind: 'human',
          body: 'Found the anchor line in the thread',
          ts: '2026-12-29T00:10:00Z',
        },
      ],
    })
    const openHitSpy = vi.spyOn(actions, 'openSearchHit').mockResolvedValue()

    state.ui.searchOpen = true
    const w = mount(SearchModal)
    await w.find('input.cm-search-input').setValue('anchor')
    await w.find('button.cm-search-filter-btn').trigger('click')
    await w.find('.cm-search-filters input[type="text"]').setValue('Bob')
    await w.find('form.cm-search-form').trigger('submit')
    await flushPromises()

    expect(searchSpy).toHaveBeenCalledWith(
      's1',
      expect.objectContaining({ q: 'anchor', sender: 'Bob', limit: 50 }),
      expect.any(AbortSignal),
    )
    expect(w.find('.cm-search-room').text()).toContain('ops')
    expect(w.find('.cm-search-thread-tag').text()).toBe('Thread')

    await w.find('button.cm-search-hit').trigger('click')
    expect(openHitSpy).toHaveBeenCalledWith(expect.objectContaining({ id: 'm-thread-1', threadRootId: 'm-root-1' }))

    // Scoping to current room resets back to 'all' and omits roomId when switching into a DM
    // (even though state.currentRoomId remains populated).
    await w.find('select.cm-search-scope').setValue('room')
    state.currentDMId = 'dm-bob'
    await nextTick()
    expect((w.find('select.cm-search-scope').element as HTMLSelectElement).value).toBe('all')
    searchSpy.mockClear()
    await w.find('form.cm-search-form').trigger('submit')
    await flushPromises()
    expect(searchSpy).toHaveBeenCalledWith(
      's1',
      expect.objectContaining({ q: 'anchor', roomId: undefined }),
      expect.any(AbortSignal),
    )
    w.unmount()
  })

  it('uploads and removes a custom profile picture in Settings and renders it in Sidebar', async () => {
    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])
    const upSpy = vi.spyOn(api, 'uploadMyAvatar').mockResolvedValue({
      id: 'u-alice',
      displayName: 'Alice',
      avatarUrl: '/api/avatars/av_0123456789abcdef0123456789abcdef.jpg',
    })
    const delSpy = vi.spyOn(api, 'deleteMyAvatar').mockResolvedValue({
      id: 'u-alice',
      displayName: 'Alice',
    })

    const wSet = mount(SettingsView)
    const wSide = mount(Sidebar)
    await flushPromises()

    expect(wSet.find('button.cm-avatar-upload').text()).toContain('Upload picture')
    expect(wSet.find('button.cm-avatar-remove').exists()).toBe(false)
    expect(wSide.find('.cm-user-ava img.cm-ava-img').exists()).toBe(false)

    const file = new File([new Uint8Array([1, 2, 3])], 'me.png', { type: 'image/png' })
    const fileInput = wSet.find('input[type="file"]').element as HTMLInputElement
    Object.defineProperty(fileInput, 'files', { value: [file], configurable: true })
    await wSet.find('input[type="file"]').trigger('change')
    await flushPromises()

    expect(upSpy).toHaveBeenCalledTimes(1)
    expect(state.me?.avatarUrl).toBe('/api/avatars/av_0123456789abcdef0123456789abcdef.jpg')
    expect(wSet.find('.cm-avatar-preview img.cm-ava-img').attributes('src')).toBe('/api/avatars/av_0123456789abcdef0123456789abcdef.jpg')
    expect(wSide.find('.cm-user-ava img.cm-ava-img').attributes('src')).toBe('/api/avatars/av_0123456789abcdef0123456789abcdef.jpg')
    expect(wSet.find('button.cm-avatar-remove').exists()).toBe(true)

    await wSet.find('button.cm-avatar-remove').trigger('click')
    await flushPromises()
    expect(delSpy).toHaveBeenCalledTimes(1)
    expect(state.me?.avatarUrl).toBeUndefined()
    expect(wSide.find('.cm-user-ava img.cm-ava-img').exists()).toBe(false)

    wSet.unmount()
    wSide.unmount()
  })

  it('never renders img tags for foreign or Google avatar URLs across the page, and renders own managed /api/avatars URLs', async () => {
    const foreignUrl = 'https://pictures.example.org/eye.png'
    const googleUrl = 'https://lh3.googleusercontent.com/photo.jpg'
    const ownUrl = '/api/avatars/av_0123456789abcdef0123456789abcdef.jpg'

    expect(safeAvatarUrl(foreignUrl)).toBe('')
    expect(safeAvatarUrl(googleUrl)).toBe('')
    expect(safeAvatarUrl('javascript:alert(1)')).toBe('')
    expect(safeAvatarUrl('/api/avatars/../etc/passwd')).toBe('')
    expect(safeAvatarUrl(ownUrl)).toBe(ownUrl)

    vi.spyOn(api, 'listInvites').mockResolvedValue([])
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, rating: 'g' })
    vi.spyOn(api, 'dndCampaigns').mockResolvedValue([])

    // Inject foreign/Google URLs directly into state to verify frontend defense-in-depth.
    state.me = { id: 'u-alice', displayName: 'Alice', avatarUrl: googleUrl }
    state.messages['r-gen'] = [
      {
        id: 'm1',
        roomId: 'r-gen',
        sender: 'Watcher',
        senderId: 'p-1',
        senderKind: 'persona',
        senderAvatar: foreignUrl,
        body: 'hello from agent',
        ts: '2026-12-29T00:10:00Z',
      },
      {
        id: 'm2',
        roomId: 'r-gen',
        sender: 'Alice',
        senderId: 'u-alice',
        senderKind: 'human',
        senderAvatar: ownUrl,
        body: 'hello with own picture',
        ts: '2026-12-29T00:11:00Z',
      },
    ]
    state.roster['r-gen'] = [
      { id: 'u-alice', name: 'Alice', kind: 'human', avatar: googleUrl },
      { id: 'u-bob', name: 'Bob', kind: 'human', avatar: ownUrl },
    ]
    state.activeThread = { roomId: 'r-gen', rootId: 'm1' }
    state.threadRoots['m1'] = state.messages['r-gen'][0]
    state.threadMessages['m1'] = [state.messages['r-gen'][1]]

    const wSide = mount(Sidebar)
    const wSet = mount(SettingsView)
    const wRoom = mount(RoomView)
    const wThread = mount(ThreadPanel)
    const wRoster = mount(RosterPanel)
    await flushPromises()

    // Foreign & Google URLs NEVER appear as <img src> anywhere in the DOM!
    for (const w of [wSide, wSet, wRoom, wThread, wRoster]) {
      const srcs = w.findAll('img').map((el) => el.attributes('src') ?? '')
      expect(srcs.some((s) => s.includes('pictures.example.org') || s.includes('googleusercontent.com'))).toBe(false)
    }
    // Settings shows plain note about uploading own picture vs letter fallback.
    expect(wSet.text()).toContain('Upload your own picture here; otherwise your letter is shown.')
    // TWIN MAY: Valid own managed URL IS rendered in RoomView, ThreadPanel, and RosterPanel!
    expect(wRoom.findAll('img.cm-ava-img').some((el) => el.attributes('src') === ownUrl)).toBe(true)
    expect(wThread.findAll('img.cm-ava-img').some((el) => el.attributes('src') === ownUrl)).toBe(true)
    expect(wRoster.findAll('img.cm-roster-ava').some((el) => el.attributes('src') === ownUrl)).toBe(true)

    wSide.unmount()
    wSet.unmount()
    wRoom.unmount()
    wThread.unmount()
    wRoster.unmount()
  })

  it('uses .cm-switch-btn for sidebar Jump to channel without overriding .cm-jump-btn width', async () => {
    const wSide = mount(Sidebar)
    await flushPromises()
    const switchBtn = wSide.find('button.cm-switch-btn')
    expect(switchBtn.exists()).toBe(true)
    expect(switchBtn.text()).toContain('Jump to channel...')
    expect(wSide.find('.cm-jump-btn').exists()).toBe(false)
    wSide.unmount()

    // Ensure no .cm-jump-btn rule in ship.css sets width: 100% (keeps Jump to newest pill compact).
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as { readFileSync: (p: string, enc: string) => string }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    const jumpBlocks = shipCss.match(/\.cm-jump-btn\s*\{[^}]*\}/g) ?? []
    expect(jumpBlocks.length).toBeGreaterThan(0)
    for (const block of jumpBlocks) {
      expect(block).not.toMatch(/\bwidth\s*:\s*100%/i)
    }
    const switchBlocks = shipCss.match(/\.cm-switch-btn\s*\{[^}]*\}/g) ?? []
    expect(switchBlocks.length).toBe(1)
    expect(switchBlocks[0]).toMatch(/\bwidth\s*:\s*100%/i)
  })

  it('keeps search hit buttons non-shrinking so snippets do not collapse to 0 px when many hits overflow', async () => {
    const sevenHits = Array.from({ length: 7 }, (_, i) => ({
      id: `m-${i + 1}`,
      roomId: 'r-gen',
      roomName: 'general',
      roomVisibility: 'public',
      senderKind: 'human',
      senderId: 'u-alice',
      sender: 'Alice',
      body: `Coat ${i + 1} of clear varnish dried cleanly overnight.`,
      ts: `2026-12-30T19:0${i}:00Z`,
    }))
    vi.spyOn(api, 'searchServer').mockResolvedValue({ hits: sevenHits })

    const w = mount(SearchModal)
    await w.find('input.cm-search-input').setValue('clear varnish')
    await w.find('form.cm-search-form').trigger('submit')
    await flushPromises()

    const hitEls = w.findAll('.cm-search-hit')
    expect(hitEls).toHaveLength(7)
    for (let i = 0; i < 7; i++) {
      expect(hitEls[i].find('.cm-search-snippet').text()).toContain(`Coat ${i + 1} of clear varnish`)
    }
    w.unmount()

    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as { readFileSync: (p: string, enc: string) => string }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    const hitRule = shipCss.match(/\.cm-search-hit\s*\{[^}]*\}/)?.[0] ?? ''
    expect(hitRule).toMatch(/\b(flex\s*:\s*none|flex-shrink\s*:\s*0)\b/i)

    const formRule = shipCss.match(/\.cm-search-form\s*\{[^}]*\}/)?.[0] ?? ''
    expect(formRule).toMatch(/\b(flex\s*:\s*none|flex-shrink\s*:\s*0)\b/i)

    const resultsRule = shipCss.match(/\.cm-search-results\s*\{[^}]*\}/)?.[0] ?? ''
    expect(resultsRule).toMatch(/\bmin-height\s*:\s*0\b/i)

    const switcherItemRule = shipCss.match(/\.cm-switcher-item\s*\{[^}]*\}/)?.[0] ?? ''
    expect(switcherItemRule).toMatch(/\b(flex\s*:\s*none|flex-shrink\s*:\s*0)\b/i)
  })
})
