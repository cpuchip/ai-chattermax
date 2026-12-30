import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import CustomEmojiSettings from './CustomEmojiSettings.vue'
import { api } from '../api'
import { actions, state } from '../store'
import { resetCustomEmojiCache, setCustomEmojiCache } from '../lib/customEmoji'
import { osReducedMotion, setMotionOff } from '../lib/animatedEmoji'

const FOX_EMOJI = {
  id: '11111111-1111-1111-1111-111111111111',
  serverId: 's1',
  name: 'yay-fox',
  mime: 'image/png',
  sizeBytes: 500,
  width: 64,
  height: 64,
  animated: false,
  createdAt: '2026-12-28T03:00:00Z',
  url: '/api/servers/22222222-2222-2222-2222-222222222222/emoji/11111111-1111-1111-1111-111111111111/file',
}

describe('RoomView composer emoji picker', () => {
  beforeEach(() => {
    window.localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.dms = [{ id: 'dm1', kind: 'dm', otherId: 'u2', otherName: 'Bob', otherKind: 'human' }]
    state.currentDMId = ''
    state.messages = { r1: [], dm1: [] }
    state.filesEnabled = false
    state.filesAvailable = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  it('inserts the chosen emoji at the cursor position in both rooms and DMs', async () => {
    const w = mount(RoomView)
    const ta = w.find('textarea.cm-input')
    await ta.setValue('hello world')
    ;(ta.element as HTMLTextAreaElement).setSelectionRange(5, 5)

    const picker = w.findComponent({ name: 'EmojiPicker' })
    expect(picker.exists()).toBe(true)
    picker.vm.$emit('select', ' 🦊')
    await flushPromises()
    expect((ta.element as HTMLTextAreaElement).value).toBe('hello 🦊 world')

    state.currentDMId = 'dm1'
    await flushPromises()
    expect(w.find('button[aria-label="Insert emoji"]').exists()).toBe(true)
    vi.restoreAllMocks()
  })

  it('replaces broken inline and jumbo custom emoji images with text and reacts to live list updates', async () => {
    resetCustomEmojiCache()
    setCustomEmojiCache('s1', [FOX_EMOJI])
    state.messages = {
      r1: [
        { id: 'm1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'hi :yay-fox:!', ts: '2026-12-28T03:00:00Z' },
        { id: 'm2', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: ':yay-fox:', ts: '2026-12-28T03:00:01Z' },
      ],
    }
    const w = mount(RoomView)
    await flushPromises()

    const inlineImg = w.find('img.cm-custom-emoji-inline')
    const jumboImg = w.find('img.cm-custom-emoji-jumbo')
    expect(inlineImg.exists()).toBe(true)
    expect(jumboImg.exists()).toBe(true)

    inlineImg.element.dispatchEvent(new Event('error'))
    jumboImg.element.dispatchEvent(new Event('error'))
    await flushPromises()

    expect(w.find('img.cm-custom-emoji-inline').exists()).toBe(false)
    expect(w.find('img.cm-custom-emoji-jumbo').exists()).toBe(false)
    expect(w.text()).toContain('hi :yay-fox:!')

    // Live add of a new emoji turns text into an image immediately without reload
    setCustomEmojiCache('s1', [{ ...FOX_EMOJI, name: 'fresh' }])
    state.messages.r1.push({ id: 'm3', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'look :fresh:', ts: '2026-12-28T03:00:02Z' })
    await flushPromises()
    expect(w.find('img.cm-custom-emoji-inline').exists()).toBe(true)

    // Live removal turns it back into text
    setCustomEmojiCache('s1', [])
    await flushPromises()
    expect(w.find('img.cm-custom-emoji-inline').exists()).toBe(false)
    expect(w.text()).toContain('look :fresh:')

    // In private messages (DMs), custom emoji stay plain text even when active on the open server
    setCustomEmojiCache('s1', [FOX_EMOJI])
    state.currentDMId = 'dm1'
    state.messages.dm1 = [
      { id: 'd1', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'hi :yay-fox:!', ts: '2026-12-28T03:00:03Z' },
      { id: 'd2', senderId: 'u2', sender: 'Bob', senderKind: 'human', body: ':yay-fox:', ts: '2026-12-28T03:00:04Z' },
    ]
    await flushPromises()
    expect(w.find('img.cm-custom-emoji-inline').exists()).toBe(false)
    expect(w.find('img.cm-custom-emoji-jumbo').exists()).toBe(false)
    expect(w.text()).toContain('hi :yay-fox:!')
    resetCustomEmojiCache()
  })

  it('renders custom emoji reaction chips in rooms, hides them when removed or in DMs, and falls back on error', async () => {
    resetCustomEmojiCache()
    setCustomEmojiCache('s1', [FOX_EMOJI])
    const key = `custom:${FOX_EMOJI.id}`
    state.currentDMId = ''
    state.messages.r1 = [
      {
        id: 'm-react',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Nice work',
        ts: '2026-12-28T03:00:00Z',
        reactions: [{ emoji: key, emojiName: 'yay-fox', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' }],
      },
    ]
    const w = mount(RoomView)
    await flushPromises()

    const chipImg = w.find('img.cm-chip-custom')
    expect(chipImg.exists()).toBe(true)
    expect(chipImg.attributes('alt')).toBe(':yay-fox:')

    // Broken image falls back cleanly to plain :name: text
    chipImg.element.dispatchEvent(new Event('error'))
    await flushPromises()
    expect(w.find('img.cm-chip-custom').exists()).toBe(false)
    expect(w.find('.cm-chip-custom-txt').text()).toBe(':yay-fox:')

    // Removed emoji hides the reaction chip cleanly (zero broken images, zero UUIDs)
    setCustomEmojiCache('s1', [])
    await flushPromises()
    expect(w.find('.cm-chip').exists()).toBe(false)
    expect(w.text()).not.toContain(FOX_EMOJI.id)

    // Hidden in DMs even when active on the current server
    setCustomEmojiCache('s1', [FOX_EMOJI])
    state.currentDMId = 'dm1'
    state.messages.dm1 = [
      {
        id: 'dm-react',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Hi',
        ts: '2026-12-28T03:00:05Z',
        reactions: [{ emoji: key, emojiName: 'yay-fox', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' }],
      },
    ]
    await flushPromises()
    expect(w.find('img.cm-chip-custom').exists()).toBe(false)
    expect(w.find('.cm-chip').exists()).toBe(false)
    resetCustomEmojiCache()
  })

  it('closes the reaction picker before the phone sheet on Escape and closes it on channel switch', async () => {
    const origWidth = window.innerWidth
    Object.defineProperty(window, 'innerWidth', { value: 360, configurable: true, writable: true })
    try {
      state.currentDMId = ''
      state.messages.r1 = [
        { id: 'm1', num: 1, senderId: 'u2', sender: 'Bob', senderKind: 'human', body: 'Hello', ts: '2026-12-28T03:00:00Z' },
      ]
      const w = mount(RoomView, { attachTo: document.body })
      await flushPromises()

      // Open phone sheet, then open full reaction picker overlay
      await w.find('.cm-bubble').trigger('click')
      await flushPromises()
      expect(w.find('.cm-msg-sheet').exists()).toBe(true)

      await w.find('button.cm-sheet-emoji-more').trigger('click')
      await flushPromises()
      expect(document.body.querySelector('[role="dialog"][aria-label="Pick a reaction"]')).not.toBeNull()

      // First Escape closes reaction picker ONLY, keeping phone sheet open
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
      await flushPromises()
      expect(document.body.querySelector('[role="dialog"][aria-label="Pick a reaction"]')).toBeNull()
      expect(w.find('.cm-msg-sheet').exists()).toBe(true)

      // Open reaction picker again, then switch channels -> both close
      await w.find('button.cm-sheet-emoji-more').trigger('click')
      await flushPromises()
      expect(document.body.querySelector('[role="dialog"][aria-label="Pick a reaction"]')).not.toBeNull()

      state.currentDMId = 'dm1'
      await flushPromises()
      expect(document.body.querySelector('[role="dialog"][aria-label="Pick a reaction"]')).toBeNull()
      expect(w.find('.cm-msg-sheet').exists()).toBe(false)
      w.unmount()
    } finally {
      Object.defineProperty(window, 'innerWidth', { value: origWidth, configurable: true, writable: true })
      document.body.innerHTML = ''
    }
  })

  it('draws animated emoji in reaction chips and inside sentences, respects motion off, falls back on error, and keeps unknown emoji plain', async () => {
    window.localStorage.clear()
    osReducedMotion.value = false
    setMotionOff(false)
    state.currentDMId = ''
    state.messages.r1 = [
      {
        id: 'm-anim',
        num: 1,
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'And this one 🦊 and 🥦 with `🍵` and https://example.com',
        ts: '2026-12-28T03:00:00Z',
        reactions: [
          { emoji: '🦊', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' },
          { emoji: '🥦', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' },
        ],
      },
    ]
    const w = mount(RoomView)
    await flushPromises()

    // Inline sentence picture + plain unknown + code stays plain
    const inlineAnim = w.find('img.cm-anim-emoji-inline')
    expect(inlineAnim.exists()).toBe(true)
    expect(inlineAnim.attributes('src')).toBe('/animated-emoji/cm-yay-fox.webp')
    expect(w.find('code').text()).toBe('🍵')
    expect(w.text()).toContain('🥦')

    // Reaction chip picture (20px) + plain unknown chip
    const chipAnim = w.find('.cm-chip img.cm-anim-emoji')
    expect(chipAnim.exists()).toBe(true)
    expect(chipAnim.attributes('width')).toBe('20')
    expect(chipAnim.attributes('height')).toBe('20')
    expect(chipAnim.attributes('src')).toBe('/animated-emoji/cm-yay-fox.webp')
    const chipTexts = w.findAll('.cm-chip').map((c) => c.text())
    expect(chipTexts.some((t) => t.includes('🥦'))).toBe(true)

    // Motion off switches both inline and chip to -still.webp
    setMotionOff(true)
    await flushPromises()
    expect(w.find('img.cm-anim-emoji-inline').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')
    expect(w.find('.cm-chip img.cm-anim-emoji').attributes('src')).toBe('/animated-emoji/cm-yay-fox-still.webp')

    // Error fallback replaces both with the plain Unicode character
    w.find('img.cm-anim-emoji-inline').element.dispatchEvent(new Event('error'))
    await w.find('.cm-chip img.cm-anim-emoji').trigger('error')
    await flushPromises()
    expect(w.find('img.cm-anim-emoji-inline').exists()).toBe(false)
    expect(w.find('.cm-chip img.cm-anim-emoji').exists()).toBe(false)
    expect(w.find('.cm-bubble').text()).toContain('And this one 🦊')
    expect(w.findAll('.cm-chip').some((c) => c.text().includes('🦊'))).toBe(true)
    setMotionOff(false)
  })

  it('refuses reaction toggles while offline without adding a phantom chip', async () => {
    state.currentDMId = ''
    state.connected = false
    state.sendError = ''
    state.messages.r1 = [
      {
        id: 'm-off-react',
        num: 2,
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Hello offline world',
        ts: '2026-12-29T03:00:00Z',
        reactions: [],
      },
    ]
    actions.toggleReaction('m-off-react', '👍')
    expect(state.messages.r1[0].reactions).toEqual([])
    expect(state.sendError).toContain('No connection right now')
    state.connected = true
    state.sendError = ''
  })

  it('refreshes CustomEmojiSettings live when custom emoji cache updates from another device', async () => {
    resetCustomEmojiCache()
    const listSpy = vi.spyOn(api, 'listCustomEmoji').mockResolvedValue({
      policy: 'members',
      canAdd: true,
      canManage: true,
      emojis: [],
    })
    const w = mount(CustomEmojiSettings, { props: { serverId: 's1' } })
    await flushPromises()
    expect(w.text()).not.toContain(':yay-fox:')

    // Another device uploads :yay-fox: -> gateway emoji.changed updates customEmoji cache
    setCustomEmojiCache('s1', [FOX_EMOJI])
    await flushPromises()
    expect(w.text()).toContain(':yay-fox:')
    // Must not re-fetch in a loop
    expect(listSpy).toHaveBeenCalledTimes(1)

    // Another device removes :yay-fox:
    setCustomEmojiCache('s1', [])
    await flushPromises()
    expect(w.text()).not.toContain(':yay-fox:')

    w.unmount()
    listSpy.mockRestore()
    resetCustomEmojiCache()
  })

  it('F6: rolls back an unconfirmed reaction on a dead line and tells the user', async () => {
    vi.useFakeTimers()
    try {
      state.currentDMId = ''
      state.connected = true
      state.sendError = ''
      state.messages.r1 = [
        {
          id: 'm-dead-react',
          num: 3,
          senderId: 'u2',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Dead line test',
          ts: '2026-12-29T04:00:00Z',
          reactions: [
            { emoji: '🔥', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' },
          ],
        },
      ]

      // 1. Adding 👍 on a half-open dead line (no server echo) rolls back after 6s and shows notice
      actions.toggleReaction('m-dead-react', '👍')
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '👍' && r.reactorId === 'u1')).toBe(true)

      vi.advanceTimersByTime(6_100)
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '👍' && r.reactorId === 'u1')).toBe(false)
      expect(state.sendError).toContain("Couldn't save that reaction")

      // 2. Removing 🔥 on a half-open dead line restores 🔥 after 6s and shows notice
      state.sendError = ''
      actions.toggleReaction('m-dead-react', '🔥')
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🔥' && r.reactorId === 'u1')).toBe(false)

      vi.advanceTimersByTime(6_100)
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🔥' && r.reactorId === 'u1')).toBe(true)
      expect(state.sendError).toContain("Couldn't save that reaction")

      // 3. Confirmed reaction (echo arrives before 6s) stays intact with zero error
      state.sendError = ''
      actions.toggleReaction('m-dead-react', '🎉')
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🎉' && r.reactorId === 'u1')).toBe(true)
      ;(actions as unknown as {
        handleReactionForTest: (ch: string, msgId: string, emoji: string, op: 'add' | 'remove', who: { id: string; name: string; kind: string }) => void
      }).handleReactionForTest('r1', 'm-dead-react', '🎉', 'add', { id: 'u1', name: 'Alice', kind: 'human' })

      vi.advanceTimersByTime(6_500)
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🎉' && r.reactorId === 'u1')).toBe(true)
      expect(state.sendError).toBe('')

      // 4. Reconnect history contradicting an optimistic reaction while viewingAround rolls back the chip and shows notice
      state.viewingAround.r1 = true
      state.sendError = ''
      actions.toggleReaction('m-dead-react', '👏')
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '👏' && r.reactorId === 'u1')).toBe(true)
      ;(actions as unknown as {
        handleHistoryForTest: (ch: string, msgs: typeof state.messages.r1) => void
      }).handleHistoryForTest('r1', [
        {
          ...state.messages.r1[0],
          reactions: [
            { emoji: '🔥', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' },
            { emoji: '🎉', reactorId: 'u1', reactor: 'Alice', reactorKind: 'human' },
          ],
        },
      ])
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '👏' && r.reactorId === 'u1')).toBe(false)
      expect(state.sendError).toContain("Couldn't save that reaction")
      state.viewingAround.r1 = false

      // 5. Quick double-tap (add then remove): earlier add echo updates baseline without clearing pending remove;
      // if remove is lost on the bad line, 6s timer rolls back to the confirmed add baseline and shows notice.
      state.sendError = ''
      actions.toggleReaction('m-dead-react', '🚀')
      actions.toggleReaction('m-dead-react', '🚀')
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🚀' && r.reactorId === 'u1')).toBe(false)
      ;(actions as unknown as {
        handleReactionForTest: (ch: string, msgId: string, emoji: string, op: 'add' | 'remove', who: { id: string; name: string; kind: string }) => void
      }).handleReactionForTest('r1', 'm-dead-react', '🚀', 'add', { id: 'u1', name: 'Alice', kind: 'human' })
      // Still optimistically removed while awaiting remove echo
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🚀' && r.reactorId === 'u1')).toBe(false)
      // Remove frame never arrives -> timer restores server-confirmed 'add' baseline + notice
      vi.advanceTimersByTime(6_100)
      expect(state.messages.r1[0].reactions?.some((r) => r.emoji === '🚀' && r.reactorId === 'u1')).toBe(true)
      expect(state.sendError).toContain("Couldn't save that reaction")
    } finally {
      vi.useRealTimers()
      state.viewingAround.r1 = false
      state.sendError = ''
    }
  })
})
