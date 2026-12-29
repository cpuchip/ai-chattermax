import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'

describe('RoomView phone action sheet (< 760px) — real button presses, grouping, and working header', () => {
  const origWidth = window.innerWidth
  const origClipboard = navigator.clipboard

  beforeEach(() => {
    Object.defineProperty(window, 'innerWidth', { value: 360, configurable: true, writable: true })
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.replyTarget = null
    state.sendError = ''
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'engineering', name: 'engineering', visibility: 'public' }]
    state.messages = {
      r1: [
        {
          id: 'm1',
          num: 1,
          roomId: 'r1',
          senderId: 'u1',
          sender: 'Alice',
          senderKind: 'human',
          body: 'Check https://example.com for details',
          ts: '2026-12-28T08:00:00Z',
        },
      ],
    }
    state.pins = { r1: [] }
  })

  afterEach(() => {
    Object.defineProperty(window, 'innerWidth', { value: origWidth, configurable: true, writable: true })
    Object.defineProperty(navigator, 'clipboard', { value: origClipboard, configurable: true })
    vi.restoreAllMocks()
  })

  it('presses every emoji and all 7 sheet buttons and verifies every real effect', async () => {
    const reactSpy = vi.spyOn(actions, 'toggleReaction').mockImplementation(() => {})
    const threadSpy = vi.spyOn(actions, 'openThread').mockResolvedValue(undefined)
    const pinSpy = vi.spyOn(actions, 'pinMessage').mockResolvedValue({
      roomId: 'r1',
      messageId: 'm1',
      pinnedAt: '2026-12-28T08:01:00Z',
      message: state.messages.r1[0],
    })
    const deleteSpy = vi.spyOn(actions, 'deleteMessage').mockResolvedValue(state.messages.r1[0])
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)

    let clipboardOk = true
    const writeText = vi.fn(async () => {
      if (!clipboardOk) throw new Error('denied')
    })
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })

    const w = mount(RoomView)

    // Link click must NOT open sheet
    await w.find('.cm-bubble a').trigger('click')
    await nextTick()
    expect(w.find('.cm-msg-sheet').exists()).toBe(false)

    // 1. Press EVERY emoji in the sheet and verify toggleReaction(m1, emoji) + sheet closes
    const expectedEmojis = ['👍', '❤️', '😂', '🎉', '👀', '🤔']
    for (const emoji of expectedEmojis) {
      await w.find('.cm-bubble').trigger('click')
      await nextTick()
      await w.find(`button.cm-sheet-emoji[aria-label="React ${emoji}"]`).trigger('click')
      await nextTick()
      expect(reactSpy).toHaveBeenCalledWith('m1', emoji)
      expect(w.find('.cm-msg-sheet').exists()).toBe(false)
    }

    // 2. Reply
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Reply'))!.trigger('click')
    await nextTick()
    expect(state.replyTarget?.id).toBe('m1')
    expect(w.find('.cm-msg-sheet').exists()).toBe(false)

    // 3. Thread
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Thread'))!.trigger('click')
    await nextTick()
    expect(threadSpy).toHaveBeenCalledWith('r1', expect.objectContaining({ id: 'm1' }))
    expect(w.find('.cm-msg-sheet').exists()).toBe(false)

    // 4. Edit
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Edit'))!.trigger('click')
    await nextTick()
    expect(w.find('textarea.cm-edit-input').exists()).toBe(true)
    await w.find('button.cm-edit-cancel').trigger('click')
    await nextTick()

    // 5. Pin
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Pin'))!.trigger('click')
    await nextTick()
    expect(pinSpy).toHaveBeenCalledWith('r1', 'm1')

    // 6. Copy link (success -> shows "Link copied", refusal -> honest message)
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Copy link'))!.trigger('click')
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()
    expect(writeText).toHaveBeenCalledTimes(1)
    expect(w.text()).toContain('Link copied')

    clipboardOk = false
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Copy link'))!.trigger('click')
    await nextTick()
    await new Promise((r) => setTimeout(r, 10))
    await nextTick()
    expect(state.sendError).toMatch(/could not copy/i)

    // 7. Delete
    await w.find('.cm-bubble').trigger('click')
    await nextTick()
    await w.findAll('.cm-sheet-item').find((b) => b.text().includes('Delete'))!.trigger('click')
    await nextTick()
    expect(confirmSpy).toHaveBeenCalled()
    expect(deleteSpy).toHaveBeenCalledWith('r1', false, 'm1')

    // 8. Cancel + keyboard/SR ⋯
    await w.find('button.cm-msg-a11y-more').trigger('click')
    await nextTick()
    expect(w.find('.cm-msg-sheet').exists()).toBe(true)
    await w.find('.cm-sheet-item.cancel').trigger('click')
    await nextTick()
    expect(w.find('.cm-msg-sheet').exists()).toBe(false)
  })

  it('shows (edited) and keyboard/SR actions button on grouped follow-up messages', async () => {
    state.messages = {
      r1: [
        { id: 'g1', num: 1, roomId: 'r1', senderId: 'u1', sender: 'Alice', senderKind: 'human', body: 'First', ts: '2026-12-28T08:00:00Z' },
        { id: 'g2', num: 2, roomId: 'r1', senderId: 'u1', sender: 'Alice', senderKind: 'human', body: 'Second edited', ts: '2026-12-28T08:02:00Z', editedAt: '2026-12-28T08:02:30Z' },
      ],
    }
    const w = mount(RoomView)
    await nextTick()
    const rows = w.findAll('.cm-msg')
    expect(rows[1].classes()).toContain('grouped')
    expect(rows[1].find('.cm-edited-grouped').exists()).toBe(true)
    const groupedA11y = rows[1].find('button.cm-msg-a11y-grouped')
    expect(groupedA11y.exists()).toBe(true)
    await groupedA11y.trigger('click')
    await nextTick()
    expect(w.find('.cm-msg-sheet').exists()).toBe(true)
    expect(w.find('.cm-sheet-meta').text()).toContain('#2')
  })
})
