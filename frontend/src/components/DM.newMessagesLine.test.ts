import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { actions, state } from '../store'
import type { Message } from '../api'

function m(num: number): Message {
  return {
    id: `d-${num}`,
    num,
    roomId: 'dm1',
    senderId: 'u-bob',
    sender: 'Bob',
    senderKind: 'human',
    body: `Line ${num}`,
    ts: new Date(Date.UTC(2026, 11, 29, 12, 0, num)).toISOString(),
  } as Message
}

describe('New messages line in a direct conversation', () => {
  const origWS = globalThis.WebSocket

  beforeEach(() => {
    localStorage.clear()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class {
      readyState = 1
      send() {}
      close() {}
    }
    state.me = { id: 'u-alice', displayName: 'Alice' } as never
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u-alice' }] as never
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }] as never
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.messages = { r1: [], dm1: [1, 2, 3, 4].map(m) }
    state.viewingAround = {}
    state.dmUnread = {}
    state.dmHasUnreadDot = {}
    state.dms = [{
      id: 'dm1',
      kind: 'user_user',
      otherId: 'u-bob',
      otherName: 'Bob',
      otherKind: 'human',
      lastMessageId: 'd-4',
      lastMessageNum: 4,
      lastMessageByOther: true,
    }] as never
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' } as never
    state.shipOpen = false
  })

  afterEach(() => {
    vi.restoreAllMocks()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = origWS
  })

  it('stands above the first one not read yet', async () => {
    localStorage.setItem('cm.lastRead.dm1', 'd-2')
    const w = mount(RoomView)
    await flushPromises()
    actions.selectDM('dm1')
    await flushPromises()
    expect(w.text()).toContain('Line 4')
    expect(w.findAll('.cm-unread-line').length).toBe(1)
    expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-4')
    w.unmount()
  })

  it('also when the lines only arrive after opening (page was reloaded)', async () => {
    localStorage.setItem('cm.lastRead.dm1', 'd-2')
    state.messages = { r1: [] }
    const w = mount(RoomView)
    await flushPromises()
    actions.selectDM('dm1')
    await flushPromises()
    // Reconnect / syncDMs arriving before history must also preserve the mark
    localStorage.setItem('cm.dmReadInit.u-alice', '1')
    actions.syncDMs(state.dms)
    await flushPromises()
    state.messages.dm1 = [1, 2, 3, 4].map(m)
    await flushPromises()
    expect(w.text()).toContain('Line 4')
    expect(w.findAll('.cm-unread-line').length).toBe(1)
    expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-4')
    w.unmount()
  })

  it('shows New messages above three messages that arrive while the page is hidden with the DM open, then updates mark on return', async () => {
    let isHidden = false
    const origHidden = Object.getOwnPropertyDescriptor(document, 'hidden')
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => isHidden })
    try {
      localStorage.setItem('cm.dmReadInit.u-alice', '1')
      state.messages = { r1: [], dm1: [1, 2].map(m) }
      const w = mount(RoomView)
      await flushPromises()
      actions.selectDM('dm1')
      await flushPromises()
      expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-2')
      expect(w.findAll('.cm-unread-line').length).toBe(0)

      // Hide the page with dm1 open, then receive three messages + dm.added frames
      isHidden = true
      state.messages.dm1 = [1, 2, 3, 4, 5].map(m)
      actions.applyDMAdded({
        id: 'dm1',
        kind: 'user_user',
        otherId: 'u-bob',
        otherName: 'Bob',
        otherKind: 'human',
        lastMessageId: 'd-5',
        lastMessageNum: 5,
        lastMessageByOther: true,
      }, true)
      await flushPromises()

      // Read mark must NOT advance while page is hidden
      expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-2')
      expect(state.dmUnread.dm1).toBe(1)

      // Look at the page again: "New messages" stands above Line 3, number clears, and mark advances to d-5
      isHidden = false
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()

      expect(w.text()).toContain('Line 5')
      expect(w.findAll('.cm-unread-line').length).toBe(1)
      const html = w.html()
      expect(html.indexOf('New messages')).toBeGreaterThan(html.indexOf('Line 2'))
      expect(html.indexOf('New messages')).toBeLessThan(html.indexOf('Line 3'))
      expect(state.dmUnread.dm1 ?? 0).toBe(0)
      expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-5')
      expect(localStorage.getItem('cm.lastReadNum.dm1')).toBe('5')
      w.unmount()
    } finally {
      if (origHidden) Object.defineProperty(document, 'hidden', origHidden)
      else Object.defineProperty(document, 'hidden', { configurable: true, get: () => false })
    }
  })

  it('advances cm.lastRead and cm.lastReadNum when closing the roster drawer over an open DM', async () => {
    localStorage.setItem('cm.dmReadInit.u-alice', '1')
    state.messages = { r1: [], dm1: [1, 2].map(m) }
    const w = mount(RoomView)
    await flushPromises()
    actions.selectDM('dm1')
    await flushPromises()
    expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-2')
    expect(localStorage.getItem('cm.lastReadNum.dm1')).toBe('2')

    // Open roster drawer while on dm1; a new message arrives
    state.ui.rosterOpen = true
    await flushPromises()
    state.messages.dm1 = [1, 2, 3].map(m)
    actions.applyDMAdded({
      id: 'dm1',
      kind: 'user_user',
      otherId: 'u-bob',
      otherName: 'Bob',
      otherKind: 'human',
      lastMessageId: 'd-3',
      lastMessageNum: 3,
      lastMessageByOther: true,
    }, true)
    await flushPromises()
    expect(state.dmUnread.dm1).toBe(1)
    expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-2')
    expect(localStorage.getItem('cm.lastReadNum.dm1')).toBe('2')

    // Close roster drawer: unread clears, "New messages" stands above Line 3, and saved read mark advances to d-3
    state.ui.rosterOpen = false
    await flushPromises()
    expect(state.dmUnread.dm1 ?? 0).toBe(0)
    expect(w.findAll('.cm-unread-line').length).toBe(1)
    expect(localStorage.getItem('cm.lastRead.dm1')).toBe('d-3')
    expect(localStorage.getItem('cm.lastReadNum.dm1')).toBe('3')

    // Reload sync with d-3 must NOT light a false dot
    actions.syncDMs([{
      id: 'dm1',
      kind: 'user_user',
      otherId: 'u-bob',
      otherName: 'Bob',
      otherKind: 'human',
      lastMessageId: 'd-3',
      lastMessageNum: 3,
      lastMessageByOther: true,
    }] as never)
    await flushPromises()
    expect(Boolean(state.dmHasUnreadDot.dm1)).toBe(false)
    w.unmount()
  })
})
