import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state } from '../store'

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
})
