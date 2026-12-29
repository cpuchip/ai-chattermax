import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import Sidebar from './Sidebar.vue'
import WaitsForMeView from './WaitsForMeView.vue'
import BridgeView from './BridgeView.vue'
import { api } from '../api'
import { resetBridgeDoor, syncBridgeDoor } from '../lib/bridge'
import { actions, state } from '../store'

describe('Bridge door + Waits for me consistency and Bridge talk markdown', () => {
  beforeEach(() => {
    resetBridgeDoor()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 'ship', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r-gen', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' }]
    state.currentRoomId = 'r-gen'
    state.ui.view = 'chat'
    state.bridgeEnabled = true
    state.openScope = 'server'
    state.openAllWaitingCount = 0
    state.openLoading = false
    state.openFocusNotice = ''
    state.openBoard = {
      serverId: 's1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-29T17:00:00Z',
    }
    state.messages = {}
    state.personas = []
    state.notifications = []
  })

  afterEach(() => {
    vi.restoreAllMocks()
    resetBridgeDoor()
  })

  it('names board vs chat items in both the Bridge menu door and Waits for me when only board items wait', async () => {
    vi.spyOn(api, 'meOpen').mockResolvedValue(state.openBoard!)
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T17:00:00Z',
      status: 'ok',
      me: 'Alice',
      sample: false,
      has_more: false,
      items: [
        { id: '1', title: 'Approve chart', level: 'needs_answer', owner: 'Cora', waiting_on: 'Alice', updated_at: '2026-12-29T17:00:00Z' },
        { id: '2', title: 'Pick lamp', level: 'needs_answer', owner: 'Cora', waiting_on: 'Alice', updated_at: '2026-12-29T17:00:00Z' },
      ],
    } as never)

    const sidebar = mount(Sidebar)
    await flushPromises()

    const door = sidebar.find('button.cm-bridge-door')
    expect(door.text()).toContain('2 on the board')
    expect(door.text()).not.toContain('2 waiting for you')

    const openBridgeSpy = vi.spyOn(actions, 'openBridge').mockImplementation(() => {})
    const waits = mount(WaitsForMeView)
    await flushPromises()

    expect(waits.text()).toContain('Nothing in chat is waiting for you right now.')
    expect(waits.text()).not.toContain('Nothing is waiting for you right now.')
    const boardBtn = waits.find('.cm-waits-bridge-link')
    expect(boardBtn.exists()).toBe(true)
    expect(boardBtn.text()).toContain('2 on the Bridge board')
    await boardBtn.trigger('click')
    expect(openBridgeSpy).toHaveBeenCalledTimes(1)

    sidebar.unmount()
    waits.unmount()
  })

  it('renders markdown in the Bridge talking strip with the same renderer as rooms and strips scripts', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-29T17:00:00Z',
      status: 'ok',
      me: 'Alice',
      sample: false,
      has_more: false,
      items: [],
    } as never)
    vi.spyOn(api, 'meOpen').mockResolvedValue(state.openBoard!)
    state.messages['r-gen'] = [
      {
        id: 'm1',
        roomId: 'r-gen',
        sender: 'Cora',
        senderKind: 'persona',
        body: 'Check **bold** and `code` <script>window.__talkXss=1</script>',
        ts: '2026-12-29T17:05:00Z',
      } as never,
    ]

    const w = mount(BridgeView)
    await flushPromises()

    const txt = w.find('.cm-bridge-talk-txt')
    expect(txt.exists()).toBe(true)
    expect(txt.classes()).not.toContain('md')
    expect(txt.find('strong').text()).toBe('bold')
    expect(txt.find('code').text()).toBe('code')
    expect(txt.text()).not.toContain('**')
    expect(txt.html()).not.toContain('<script')

    w.unmount()
  })

  it('shows Not sent and Put it back on unconfirmed General strip sends and restores text into the strip input', async () => {
    vi.useFakeTimers()
    try {
      state.connected = true
      state.messages['r-gen'] = []
      ;(actions as unknown as { resetPendingSendsForTest?: () => void }).resetPendingSendsForTest?.()
      vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
        enabled: true,
        as_of: '2026-12-29T17:00:00Z',
        status: 'ok',
        me: 'Alice',
        sample: false,
        has_more: false,
        items: [],
      } as never)
      vi.spyOn(api, 'meOpen').mockResolvedValue(state.openBoard!)

      const w = mount(BridgeView)
      await flushPromises()

      const input = w.find('input.cm-bridge-talk-input')
      await input.setValue('bridge strip message')
      await w.find('form.cm-bridge-talk-form').trigger('submit')
      await flushPromises()
      expect((input.element as HTMLInputElement).value).toBe('')

      // After 10s unconfirmed, strip must show Not sent + Put it back
      vi.advanceTimersByTime(10_100)
      await flushPromises()
      const row = w.find('.cm-bridge-talk-row')
      expect(row.exists()).toBe(true)
      expect(row.text()).toContain('Not sent')
      const btn = row.find('button.cm-unsent-btn')
      expect(btn.exists()).toBe(true)
      expect(btn.text()).toBe('Put it back')

      // User started typing something else before clicking Put it back -> restored behind it
      await input.setValue('new thought')
      await btn.trigger('click')
      await flushPromises()
      expect((input.element as HTMLInputElement).value).toBe('new thought bridge strip message')
      expect(state.messages['r-gen'].some((m) => m.id.startsWith('local-'))).toBe(false)

      w.unmount()
    } finally {
      ;(actions as unknown as { resetPendingSendsForTest?: () => void }).resetPendingSendsForTest?.()
      vi.useRealTimers()
    }
  })
})
