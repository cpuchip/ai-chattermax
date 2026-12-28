import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'

describe('RoomView human typing indicator', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-28T06:00:00Z'))
    state.me = { id: 'u-1', displayName: 'Alice' }
    state.connected = true
    state.currentServerId = 's-1'
    state.currentRoomId = 'r-1'
    state.currentDMId = ''
    state.rooms = [
      { id: 'r-1', serverId: 's-1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r-2', serverId: 's-1', slug: 'design', name: 'design', visibility: 'public' },
    ]
    state.messages = { 'r-1': [], 'r-2': [] }
    state.roster = { 'r-1': [], 'r-2': [] }
    state.typing = {}
    state.drafts = {}
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('throttles typing frames to 3s and stops on empty, send, channel switch, hidden tab, and silence', async () => {
    const sendTyping = vi.spyOn(actions, 'sendTyping').mockImplementation(() => {})
    const sendMsg = vi.spyOn(actions, 'send').mockImplementation(() => {})

    const wrapper = mount(RoomView, {
      global: { stubs: { EmojiPicker: true, GifPicker: true, AttachmentList: true, AnimatedEmoji: true } },
    })

    const ta = wrapper.find('textarea.cm-input')

    // Slash commands do not broadcast typing.
    await ta.setValue('/roll 1d20')
    expect(sendTyping).not.toHaveBeenCalled()

    // Normal text sends typing immediately, then throttles within 3s.
    await ta.setValue('h')
    expect(sendTyping).toHaveBeenCalledTimes(1)
    expect(sendTyping).toHaveBeenLastCalledWith(false, 'r-1')

    vi.advanceTimersByTime(1500)
    await ta.setValue('hello')
    expect(sendTyping).toHaveBeenCalledTimes(1)

    vi.advanceTimersByTime(1600)
    await ta.setValue('hello world')
    expect(sendTyping).toHaveBeenCalledTimes(2)
    expect(sendTyping).toHaveBeenLastCalledWith(false, 'r-1')

    // Clearing the box stops typing immediately.
    await ta.setValue('')
    expect(sendTyping).toHaveBeenCalledTimes(3)
    expect(sendTyping).toHaveBeenLastCalledWith(true, 'r-1')

    // Typing again, then switching channels stops typing on the previous channel.
    await ta.setValue('draft')
    expect(sendTyping).toHaveBeenCalledTimes(4)
    expect(sendTyping).toHaveBeenLastCalledWith(false, 'r-1')
    state.currentRoomId = 'r-2'
    await nextTick()
    expect(sendTyping).toHaveBeenCalledTimes(5)
    expect(sendTyping).toHaveBeenLastCalledWith(true, 'r-1')

    // Typing in r-2, then hiding the tab stops typing immediately.
    await ta.setValue('in design')
    expect(sendTyping).toHaveBeenCalledTimes(6)
    expect(sendTyping).toHaveBeenLastCalledWith(false, 'r-2')
    Object.defineProperty(document, 'hidden', { configurable: true, value: true })
    document.dispatchEvent(new Event('visibilitychange'))
    expect(sendTyping).toHaveBeenCalledTimes(7)
    expect(sendTyping).toHaveBeenLastCalledWith(true, 'r-2')
    Object.defineProperty(document, 'hidden', { configurable: true, value: false })

    // Typing again and pausing 4s stops automatically.
    await ta.setValue('pause test')
    expect(sendTyping).toHaveBeenCalledTimes(8)
    vi.advanceTimersByTime(4000)
    expect(sendTyping).toHaveBeenCalledTimes(9)
    expect(sendTyping).toHaveBeenLastCalledWith(true, 'r-2')

    // Typing and submitting stops typing immediately.
    await ta.setValue('send me')
    expect(sendTyping).toHaveBeenCalledTimes(10)
    await wrapper.find('form.cm-composer').trigger('submit')
    expect(sendMsg).toHaveBeenCalledWith('send me', undefined)
    expect(sendTyping).toHaveBeenCalledTimes(11)
    expect(sendTyping).toHaveBeenLastCalledWith(true, 'r-2')

    wrapper.unmount()
  })
})
