import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { resetGiphyMemoryCache } from '../lib/giphy'

describe('RoomView GIF integration', () => {
  beforeEach(() => {
    resetGiphyMemoryCache()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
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

  it('hides both + and GIF buttons when neither file store nor GIPHY key is configured', () => {
    const w = mount(RoomView)
    expect(w.find('button.cm-attach-btn').exists()).toBe(false)
    expect(w.find('button.cm-gif-btn').exists()).toBe(false)
  })

  it('hides GIF button when GIPHY key is whitespace only', () => {
    state.giphy = { enabled: true, apiKey: '   ', rating: 'g' }
    const w = mount(RoomView)
    expect(w.find('button.cm-gif-btn').exists()).toBe(false)
  })

  it('shows both + and GIF buttons in a room when configured, and hides both in a DM', async () => {
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: true, apiKey: 'fake-key', rating: 'g' }
    const w = mount(RoomView)
    expect(w.find('button.cm-attach-btn').exists()).toBe(true)
    expect(w.find('button.cm-gif-btn').exists()).toBe(true)

    state.currentDMId = 'dm1'
    await flushPromises()
    expect(w.find('button.cm-attach-btn').exists()).toBe(false)
    expect(w.find('button.cm-gif-btn').exists()).toBe(false)
  })

  it('sends selected GIF immediately through actions.send with empty body', async () => {
    state.giphy = { enabled: true, apiKey: 'fake-key', rating: 'g' }
    const spy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    const w = mount(RoomView)
    const picker = w.findComponent({ name: 'GifPicker' })
    expect(picker.exists()).toBe(true)
    picker.vm.$emit('select', { provider: 'giphy', externalId: 'wave1', title: 'Wave' })
    await flushPromises()
    expect(spy).toHaveBeenCalledWith('', undefined, [{ provider: 'giphy', externalId: 'wave1', title: 'Wave' }])
    spy.mockRestore()
  })
})
