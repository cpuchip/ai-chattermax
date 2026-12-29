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

    // Scroll up first so live-window trimming does not shrink the 500-message test fixture.
    const scrollerEl = w.find('.cm-msgs').element as HTMLElement
    Object.defineProperty(scrollerEl, 'scrollHeight', { configurable: true, value: 40000 })
    Object.defineProperty(scrollerEl, 'clientHeight', { configurable: true, value: 600 })
    Object.defineProperty(scrollerEl, 'scrollTop', { configurable: true, writable: true, value: 10000 })
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()
    spy.mockClear()

    // Add 1 more message (501st) and shift off m-1 so 500 messages (m-2..m-501) remain.
    // With a clear-all cache at 500, inserting m-501 wiped out m-2..m-500, forcing ~499
    // markdown re-parses on the very next render. With single-oldest eviction, m-2..m-500
    // stay cached and re-rendering causes 0 extra markdown parses.
    state.messages.r1.push(makeMsg(501))
    await flushPromises()
    spy.mockClear()
    // Trigger a shift to check cache retention.
    state.messages.r1.shift()
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(0)
    w.unmount()
  })

  it('does not re-render existing message rows on keystrokes, scroll toggles, new messages, edits, or reactions', async () => {
    const spy = vi.spyOn(markdown, 'renderMarkdown')
    state.messages.r1 = Array.from({ length: 600 }, (_, i) => makeMsg(i + 1))
    const w = mount(RoomView)
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(600)
    spy.mockClear()

    // 1. Typing 5 characters in the composer must not re-render any message row.
    const ta = w.find('textarea.cm-input')
    for (const val of ['h', 'he', 'hel', 'hell', 'hello']) {
      await ta.setValue(val)
    }
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(0)

    // 2. Scrolling away from bottom (toggling nearBottom) must not re-render any message row.
    const scrollerEl = w.find('.cm-msgs').element as HTMLElement
    Object.defineProperty(scrollerEl, 'scrollHeight', { configurable: true, value: 40000 })
    Object.defineProperty(scrollerEl, 'clientHeight', { configurable: true, value: 600 })
    Object.defineProperty(scrollerEl, 'scrollTop', { configurable: true, writable: true, value: 10000 })
    await w.find('.cm-msgs').trigger('scroll')
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(0)

    // 3. Appending 1 new live message must render ONLY that 1 new row (not the prior 600).
    state.messages.r1.push(makeMsg(601))
    await flushPromises()
    expect(spy).toHaveBeenCalledTimes(1)
    expect(w.find('[data-msg-id="m-601"]').exists()).toBe(true)
    spy.mockClear()

    // 4. Adding a reaction to m-10 must update m-10's chips without re-rendering other rows.
    const target = state.messages.r1.find((m) => m.id === 'm-10')!
    target.reactions = [{ emoji: '👍', reactorId: 'u2', reactor: 'Bob', reactorKind: 'human' }]
    await flushPromises()
    expect(w.find('[data-msg-id="m-10"] .cm-chip .n').text()).toBe('1')
    expect(w.find('[data-msg-id="m-10"] .cm-chip').attributes('title')).toContain('Bob')
    expect(spy).toHaveBeenCalledTimes(0)

    // 5. Editing m-10 must update ONLY m-10's rendered body (1 markdown render).
    target.body = 'Updated body for ten'
    target.editedAt = '2026-12-29T11:00:00Z'
    await flushPromises()
    expect(w.find('[data-msg-id="m-10"] .cm-bubble').text()).toContain('Updated body for ten')
    expect(spy).toHaveBeenCalledTimes(1)
    w.unmount()
  })

  it('keeps attachedTasks array references stable so task-anchored rows do not re-render on unrelated new messages', async () => {
    state.messages.r1 = Array.from({ length: 10 }, (_, i) => makeMsg(i + 1))
    state.tasks.r1 = [1, 2, 3].map((n) => ({
      id: `t-${n}`,
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'task',
      sourceMessageId: `m-${n}`,
      title: `Task ${n}`,
      state: 'waiting',
      waitingFor: 'promise',
      waitingSummary: 'Waiting',
      goalVersion: 1,
      handinVersion: 0,
      checks: [],
      back: [],
      builders: [],
      use: 'live',
      createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
      createdAt: new Date(Date.UTC(2026, 11, 29, 10, 1, n)).toISOString(),
      updatedAt: new Date(Date.UTC(2026, 11, 29, 10, 1, n)).toISOString(),
    }))
    const w = mount(RoomView)
    await flushPromises()
    const rows = w.findAllComponents({ name: 'RoomMessageRow' })
    const beforeTasksRef = rows[0].props('attachedTasks')

    state.messages.r1.push(makeMsg(11))
    await flushPromises()
    const rowsAfter = w.findAllComponents({ name: 'RoomMessageRow' })
    expect(rowsAfter[0].props('attachedTasks')).toBe(beforeTasksRef)
    w.unmount()
  })
})
