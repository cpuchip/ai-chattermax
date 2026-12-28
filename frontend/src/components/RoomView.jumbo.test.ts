import { describe, it, expect, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state } from '../store'
import { osReducedMotion, setMotionOff } from '../lib/animatedEmoji'

describe('RoomView jumbo animated emoji messages', () => {
  beforeEach(() => {
    window.localStorage.clear()
    osReducedMotion.value = false
    setMotionOff(false)
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.filesEnabled = false
    state.filesAvailable = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  it('renders 1-5 emoji-only messages large with AnimatedEmoji, keeps mixed text and 6+ emoji small and still', async () => {
    state.messages = {
      r1: [
        { id: 'm1', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: '🦊', ts: '2026-12-28T02:30:00Z' },
        { id: 'm2', roomId: 'r1', senderId: 'u1', sender: 'Alice', senderKind: 'human', body: '🎉 🥳 🥦', ts: '2026-12-28T02:31:00Z' },
        { id: 'm3', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'yay 🦊', ts: '2026-12-28T02:32:00Z' },
        { id: 'm4', roomId: 'r1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: '🦊🦊🦊🦊🦊🦊', ts: '2026-12-28T02:33:00Z' },
      ],
    }

    const w = mount(RoomView)
    await flushPromises()
    const msgs = w.findAll('.cm-msg')

    // m1: single animated fox -> jumbo, 48px
    expect(msgs[0].find('.cm-emoji-jumbo').exists()).toBe(true)
    expect(msgs[0].find('.cm-bubble').exists()).toBe(false)
    expect(msgs[0].find('img.cm-anim-emoji').attributes('width')).toBe('48')

    // m2: 3 emojis (2 animated + 1 static fallback) -> jumbo, 40px
    expect(msgs[1].find('.cm-emoji-jumbo').exists()).toBe(true)
    expect(msgs[1].findAll('img.cm-anim-emoji')).toHaveLength(2)
    expect(msgs[1].find('.cm-anim-emoji-fallback').text()).toBe('🥦')
    expect(msgs[1].find('img.cm-anim-emoji').attributes('width')).toBe('40')

    // m3: mixed text + emoji -> normal bubble, NO AnimatedEmoji
    expect(msgs[2].find('.cm-bubble').exists()).toBe(true)
    expect(msgs[2].find('.cm-emoji-jumbo').exists()).toBe(false)
    expect(msgs[2].find('img.cm-anim-emoji').exists()).toBe(false)

    // m4: 6 emojis -> normal bubble, NO AnimatedEmoji
    expect(msgs[3].find('.cm-bubble').exists()).toBe(true)
    expect(msgs[3].find('.cm-emoji-jumbo').exists()).toBe(false)
    expect(msgs[3].find('img.cm-anim-emoji').exists()).toBe(false)
  })
})
