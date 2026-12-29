import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state } from '../store'
import * as markdown from '../lib/markdown'
import type { Message } from '../api'

function makeMsg(n: number, overrides: Partial<Message> = {}): Message {
  return {
    id: `m-${n}`,
    num: n,
    roomId: 'r1',
    senderId: n % 2 === 0 ? 'u2' : 'u3',
    sender: n % 2 === 0 ? 'Bob' : 'Cora',
    senderKind: 'human',
    body: `Message number ${n} with **bold** and \`code-${n}\``,
    ts: new Date(Date.UTC(2026, 11, 29, 10, 0, n)).toISOString(),
    ...overrides,
  }
}

describe('RoomView render cache and row isolation', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Evening Hall', ownerUserId: 'u2' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
    ]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.messages = { r1: [] }
    state.pins = {}
    state.tasks = {}
    state.cards = {}
    state.notifications = []
    state.viewingAround = {}
    state.drafts = {}
    state.filesEnabled = false
    state.filesAvailable = false
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('evicts only the oldest entry from the render cache at 500 instead of clearing all entries', async () => {
    const spy = vi.spyOn(markdown, 'renderMarkdown')
    state.messages.r1 = Array.from({ length: 500 }, (_, i) => makeMsg(i + 1))
    const w = mount(RoomView)
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(500)
    spy.mockClear()

    // Add 1 more message (501st) and shift off m-1 so 500 messages (m-2..m-501) remain.
    // With a clear-all cache at 500, inserting m-501 wiped out m-2..m-500, forcing ~499
    // markdown re-parses on the very next render. With single-oldest eviction, m-2..m-500
    // stay cached and re-rendering causes 0 extra markdown parses.
    state.messages.r1.push(makeMsg(501))
    await flushPromises()
    spy.mockClear()
    state.messages.r1.shift()
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(0)
    w.unmount()
  })
})
