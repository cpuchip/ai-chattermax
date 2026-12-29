import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import BridgeView from './BridgeView.vue'
import { actions, state } from '../store'
import { api } from '../api'

function setupBaseState() {
  state.me = { id: 'u1', displayName: 'Alice' }
  state.servers = [{ id: 's1', slug: 's1', name: 'Workshop', ownerUserId: 'u1' }]
  state.currentServerId = 's1'
  state.rooms = [
    { id: 'r-gen', serverId: 's1', slug: 'general', name: 'General', visibility: 'public' },
    { id: 'r-dev', serverId: 's1', slug: 'design', name: 'Design', visibility: 'public' },
  ]
  state.currentRoomId = 'r-gen'
  state.currentDMId = ''
  state.connected = true
  state.bridgeEnabled = true
  state.ui = { drawer: false, rosterOpen: false, view: 'bridge' }
  state.messages = {
    'r-gen': [
      { id: 'm1', num: 1, senderId: 'u2', sender: 'Mira', senderKind: 'persona', body: 'First message', ts: '2026-12-28T09:00:00Z' },
      { id: 'm2', num: 2, senderId: 'u2', sender: 'Owen', senderKind: 'persona', body: 'Second message', ts: '2026-12-28T09:01:00Z' },
      { id: 'm3', num: 3, senderId: 'u3', sender: 'Bea', senderKind: 'human', body: 'Third message', ts: '2026-12-28T09:02:00Z' },
      { id: 'm4', num: 4, senderId: 'u2', sender: 'Mira', senderKind: 'persona', body: 'Fourth message', ts: '2026-12-28T09:03:00Z' },
    ],
  }
}

describe('BridgeView anchored cards, inline Send answer, and #General talking strip', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    setupBaseState()
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: 's1',
      waitingCount: 0,
      waitsForYou: [],
      stuck: [],
      working: [],
      finishedWeek: [],
      generatedAt: '2026-12-28T09:05:00Z',
    })
  })

  it('shows "<Name> asks you" for a raised hand waiting on you, opens an inline card with Send answer, and sends only on submit', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-28T09:05:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [
        { id: '1', title: 'Lantern warmth', level: 'needs_answer', text: 'Amber or teal?', owner: 'Mira', owner_slug: 'mira', owner_room_id: 'r-gen', waiting_on: 'Alice', waiting_known: true },
        { id: '2', title: 'Dock sign', level: 'roadblock', stopped: 'Needs height', text: 'How tall?', owner: 'Mira', owner_slug: 'mira', owner_room_id: 'r-gen', waiting_on: 'Alice', waiting_known: true },
        { id: '3', title: 'Map draft', level: 'none', text: 'Refreshing lines', owner: 'Nora', owner_slug: 'nora', owner_room_id: 'r-gen', waiting_on: '' },
        { id: '4', title: 'Sound check', level: 'needs_answer', text: 'Too loud?', owner: 'Owen', owner_slug: 'owen', owner_room_id: 'r-gen', waiting_on: 'Bea', waiting_known: true },
      ],
    } as never)

    const sendSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)
    const w = mount(BridgeView)
    await flushPromises()

    // Figure label says "Mira asks you" and "Nora" for non-waiting
    const labels = w.findAll('.cm-bridge-name').map((n) => n.text())
    expect(labels).toContain('Mira asks you')
    expect(labels).toContain('Nora')

    // Click Mira in the room -> opens anchored card, does NOT send anything
    const miraImg = w.findAll('.cm-bridge-who')[0]
    await miraImg.trigger('click')
    await flushPromises()

    // Desktop: opens in right column (.cm-bridge-panel), keeping room uncovered
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    const panel = w.find('.cm-bridge-panel')
    expect(panel.exists()).toBe(true)
    expect(panel.text()).toContain('Lantern warmth')
    expect(panel.text()).toContain('1 of 2')
    expect(panel.find('button.cm-bridge-send-answer').text()).toBe('Send')
    expect(sendSpy).not.toHaveBeenCalled()

    // Step to 2 of 2
    await panel.find('button[aria-label="Next card"]').trigger('click')
    expect(w.find('.cm-bridge-panel').text()).toContain('Dock sign')
    expect(w.find('.cm-bridge-panel').text()).toContain('2 of 2')

    // Type answer and click Send answer -> sends to #General addressed to @mira
    await panel.find('input.cm-bridge-reply-input').setValue('Keep it 44 px tall')
    await panel.find('form.cm-bridge-reply-form').trigger('submit')
    expect(sendSpy).toHaveBeenCalledTimes(1)
    expect(sendSpy).toHaveBeenCalledWith('r-gen', '@mira, about "Dock sign": Keep it 44 px tall')

    // Escape steps back from the card
    await w.trigger('keydown.esc')
    await flushPromises()
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
  })

  it('shows calm message on own chair when nothing waits, and hides Send answer on someone else chair', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-28T09:05:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [
        { id: '4', title: 'Sound check', level: 'needs_answer', text: 'Too loud?', owner: 'Owen', owner_slug: 'owen', owner_room_id: 'r-gen', waiting_on: 'Bea', waiting_known: true },
      ],
    } as never)

    const w = mount(BridgeView)
    await flushPromises()

    // Chair 0 is Alice (you) with 0 waiting -> right column shows calm text
    const chairs = w.findAll('polygon[data-chair]')
    expect(chairs.length).toBe(2)
    await chairs[0].trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('Nothing waits for you.')
    expect(w.find('button.cm-bridge-send-answer').exists()).toBe(false)

    // Chair 1 is Bea -> shows Sound check in right column, NO Send answer button
    await chairs[1].trigger('click')
    await flushPromises()
    expect(w.find('.cm-bridge-pop').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('Sound check')
    expect(w.find('button.cm-bridge-send-answer').exists()).toBe(false)
  })

  it('shows last 3 messages of #General at the bottom and sends ordinary messages to #General', async () => {
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({
      enabled: true,
      as_of: '2026-12-28T09:05:00Z',
      status: 'ok',
      me: 'Alice',
      has_more: false,
      items: [],
    } as never)
    const sendSpy = vi.spyOn(actions, 'sendToRoom').mockReturnValue(true)

    const w = mount(BridgeView)
    await flushPromises()

    const rows = w.findAll('.cm-bridge-talk-row')
    expect(rows.length).toBe(3)
    expect(rows[0].text()).toContain('Second message')
    expect(rows[2].text()).toContain('Fourth message')

    await w.find('input.cm-bridge-talk-input').setValue('Hello from the Bridge')
    await w.find('form.cm-bridge-talk-form').trigger('submit')
    expect(sendSpy).toHaveBeenCalledWith('r-gen', 'Hello from the Bridge')
  })
})
