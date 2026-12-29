import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import ThreadPanel from './ThreadPanel.vue'
import Sidebar from './Sidebar.vue'
import { state, actions } from '../store'
import { api, type Message, type Notification } from '../api'
import { isElementUncovered, isUserAttending, resetAttentionForTest } from '../lib/attention'

function makeMsg(id: string, roomId: string, body: string, extra: Partial<Message> = {}): Message {
  return {
    id,
    roomId,
    senderId: 'u2',
    sender: 'Bob',
    senderKind: 'human',
    body,
    ts: '2026-12-28T23:00:00Z',
    ...extra,
  }
}

describe('Called by name highlight, sidebar/room call indicators, reload New messages, and thread draft persistence', () => {
  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice Mercer' }
    state.connected = true
    state.restarting = false
    state.restartNote = ''
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'ops', name: 'ops', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.personas = []
    state.registry = [
      { userId: 'u1', displayName: 'Alice Mercer', role: 'owner', personas: [] },
      { userId: 'u2', displayName: 'Bob Stone', role: 'member', personas: [] },
    ]
    state.messages = { r1: [], r2: [] }
    state.drafts = {}
    state.threadDrafts = {}
    state.pendingAttachments = {}
    state.notifications = []
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
    resetAttentionForTest()
    state.replyTarget = null
    state.channelNotice = {}
    state.unsentThreadNotice = {}
    state.sendError = ''
    state.linkError = ''
    state.threadNotice = ''
    state.activeThread = null
    state.threadRoots = {}
    state.threadMessages = {}
    state.viewingAround = {}
    actions.resetRoomUnreadsForTest()
    state.highlightMessageId = ''
    state.highlightChannelId = ''
    state.highlightThreadMessageId = ''
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 50 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
    vi.spyOn(api, 'readNotifications').mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('highlights messages that call me with gold edge, @ badge, sr-only calls you, gold @Name label; never own messages; other @names have no gold; folded long messages still recognisable', async () => {
    const longLines = Array.from({ length: 18 }, (_, i) => `Detail line ${i + 1} with lots of context`).join('\n')
    state.messages.r1 = [
      makeMsg('m-calls', 'r1', 'Hey @Alice and @Bob please check this', { num: 1, callsMe: true }),
      makeMsg('m-other', 'r1', 'Hey @Bob only you', { num: 2, callsMe: false }),
      makeMsg('m-own', 'r1', 'I am @Alice talking to myself', { num: 3, senderId: 'u1', sender: 'Alice Mercer', callsMe: true }),
      makeMsg('m-ambig', 'r1', 'Hey @Alice but server did not ring bell', { num: 4, callsMe: false }),
      makeMsg('m-long', 'r1', `${longLines}\nFinal line for @Alice`, { num: 5, callsMe: true }),
    ]
    const w = mount(RoomView)
    await flushPromises()

    // m-calls: gold edge class, @ badge + sr-only "calls you", gold label on @Alice, non-gold on @Bob
    const callsRow = w.find('[data-msg-id="m-calls"]')
    expect(callsRow.classes()).toContain('calls-me')
    expect(callsRow.find('.cm-calls-me-badge').text()).toContain('@')
    expect(callsRow.find('.cm-calls-me-badge .sr-only').text()).toBe('calls you')
    expect(callsRow.findAll('.cm-mention-me').map((n) => n.text())).toEqual(['@Alice'])
    expect(callsRow.findAll('.cm-mention:not(.cm-mention-me)').map((n) => n.text())).toEqual(['@Bob'])

    // m-other: no gold edge, no gold label, @Bob has subtle .cm-mention
    const otherRow = w.find('[data-msg-id="m-other"]')
    expect(otherRow.classes()).not.toContain('calls-me')
    expect(otherRow.find('.cm-calls-me-badge').exists()).toBe(false)
    expect(otherRow.find('.cm-mention-me').exists()).toBe(false)
    expect(otherRow.findAll('.cm-mention').map((n) => n.text())).toEqual(['@Bob'])

    // m-own: own messages NEVER get calls-me or gold label even if flag were set
    const ownRow = w.find('[data-msg-id="m-own"]')
    expect(ownRow.classes()).not.toContain('calls-me')
    expect(ownRow.find('.cm-calls-me-badge').exists()).toBe(false)
    expect(ownRow.find('.cm-mention-me').exists()).toBe(false)

    // m-ambig: server said callsMe=false -> bell & gold edge NEVER contradict (no gold edge, no gold label!)
    const ambigRow = w.find('[data-msg-id="m-ambig"]')
    expect(ambigRow.classes()).not.toContain('calls-me')
    expect(ambigRow.find('.cm-mention-me').exists()).toBe(false)

    // m-long: folded bubble still shows calls-me class, gold edge, and @ badge from outside
    const longRow = w.find('[data-msg-id="m-long"]')
    expect(longRow.classes()).toContain('calls-me')
    expect(longRow.find('.cm-bubble.folded').exists()).toBe(true)
    expect(longRow.find('.cm-calls-me-badge').exists()).toBe(true)
    w.unmount()
  })

  it('highlights thread replies calling me the same way', async () => {
    const root = makeMsg('m-root', 'r1', 'Thread start', { num: 1 })
    const callReply = makeMsg('m-tr1', 'r1', 'Could @Alice review this?', { num: 2, threadRootId: 'm-root', callsMe: true })
    const plainReply = makeMsg('m-tr2', 'r1', 'Just @Bob here', { num: 3, threadRootId: 'm-root', callsMe: false })
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': root }
    state.threadMessages = { 'm-root': [callReply, plainReply] }

    const tw = mount(ThreadPanel)
    await flushPromises()
    const tr1 = tw.find('[data-thread-msg-id="m-tr1"]')
    expect(tr1.classes()).toContain('calls-me')
    expect(tr1.find('.cm-calls-me-badge').exists()).toBe(true)
    expect(tr1.find('.cm-calls-me-badge .sr-only').text()).toBe('calls you')
    expect(tr1.findAll('.cm-mention-me').map((n) => n.text())).toEqual(['@Alice'])

    const tr2 = tw.find('[data-thread-msg-id="m-tr2"]')
    expect(tr2.classes()).not.toContain('calls-me')
    expect(tr2.find('.cm-mention-me').exists()).toBe(false)
    tw.unmount()
  })

  it('shows gold unread call counts in Sidebar, offscreen "1 message calls you" button in RoomView, and clears both when jumped/seen', async () => {
    const n1: Notification = {
      id: 'notif-1', kind: 'mention', serverId: 's1', roomId: 'r2', roomName: 'ops',
      messageId: 'm-ops-1', from: 'Bob', snippet: '@Alice help in ops', createdAt: '2026-12-28T23:00:00Z',
    }
    const n2: Notification = {
      id: 'notif-2', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
      messageId: 'm-old-call', from: 'Bob', snippet: '@Alice older call', createdAt: '2026-12-28T22:55:00Z',
    }
    const nThread: Notification = {
      id: 'notif-t', kind: 'thread', serverId: 's1', roomId: 'r2', roomName: 'ops',
      messageId: 'm-ops-t', threadRootId: 'm-ops-r', from: 'Bob', snippet: 'thread reply', createdAt: '2026-12-28T23:01:00Z',
    }
    state.notifications = [n1, n2, nThread]

    // Sidebar shows gold badge "1" on r1 and "1" on r2 (kind=thread does NOT count as a call)
    const sb = mount(Sidebar)
    await flushPromises()
    const pills = sb.findAll('.cm-nav-scroll .cm-pill')
    const r1Pill = pills.find((p) => p.text().includes('general'))!
    const r2Pill = pills.find((p) => p.text().includes('ops'))!
    expect(r1Pill.find('.cm-room-calls-badge').text()).toBe('1')
    expect(r2Pill.find('.cm-room-calls-badge').text()).toBe('1')

    // In r1, m-old-call is NOT in loaded messages (lies outside the viewport) -> "1 message calls you" button appears
    state.messages.r1 = [makeMsg('m-new', 'r1', 'recent message', { num: 50 })]
    const rw = mount(RoomView)
    await flushPromises()
    const jumpCallBtn = rw.find('button.cm-calls-jump-btn')
    expect(jumpCallBtn.exists()).toBe(true)
    expect(jumpCallBtn.text()).toContain('1 message calls you')

    // Clicking jumps via openNotification and marks it read (both sidebar badge and bell unread count clear!)
    const openSpy = vi.spyOn(actions, 'openNotification').mockImplementation(async (n) => {
      n.readAt = new Date().toISOString()
    })
    await jumpCallBtn.trigger('click')
    await flushPromises()
    expect(openSpy).toHaveBeenCalledWith(n2)
    expect(rw.find('button.cm-calls-jump-btn').exists()).toBe(false)
    expect(r1Pill.find('.cm-room-calls-badge').exists()).toBe(false)
    rw.unmount()
    sb.unmount()
  })

  it('shows New messages line after reload above first unread, and persists thread composer draft across reload', async () => {
    // Extra A: saved lastRead is m-1, page reloads (state.messages.r1 starts empty), then history arrives with m-1, m-2, m-3
    localStorage.setItem('cm.lastRead.r1', 'm-1')
    state.messages.r1 = []
    const rw = mount(RoomView)
    await flushPromises()
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [
      makeMsg('m-1', 'r1', 'already read', { num: 1 }),
      makeMsg('m-2', 'r1', 'first unread after reload', { num: 2 }),
      makeMsg('m-3', 'r1', 'second unread after reload', { num: 3 }),
    ])
    await flushPromises()
    expect(rw.find('.cm-unread-line').exists()).toBe(true)
    expect(rw.text()).toContain('New messages')
    rw.unmount()

    // Extra B: thread composer draft persists across reload
    const root = makeMsg('m-root', 'r1', 'root', { num: 1 })
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': root }
    state.threadMessages = { 'm-root': [] }
    const tw1 = mount(ThreadPanel)
    await flushPromises()
    const tta1 = tw1.find('textarea.cm-thread-input')
    ;(tta1.element as HTMLTextAreaElement).value = 'half written thread draft'
    await tta1.trigger('input')
    await flushPromises()
    tw1.unmount()

    // Simulate reload: clear in-memory threadDrafts, call hydrateDrafts, remount ThreadPanel
    state.threadDrafts = {}
    actions.hydrateDrafts()
    const tw2 = mount(ThreadPanel)
    await flushPromises()
    expect((tw2.find('textarea.cm-thread-input').element as HTMLTextAreaElement).value).toBe('half written thread draft')
    tw2.unmount()

    // Putting back an unsent thread reply also persists its text across reload
    actions.resetPendingSendsForTest()
    state.threadDrafts = {}
    state.threadMessages = { 'm-root': [] }
    actions.sendThreadReply('r1', 'm-root', 'unsent thread text')
    const localReply = state.threadMessages['m-root'][0]
    expect(localReply.id.startsWith('local-')).toBe(true)
    actions.putBackUnsent(localReply.id)
    state.threadDrafts = {}
    actions.hydrateDrafts()
    expect(state.threadDrafts['m-root']).toBe('unsent thread text')
    actions.resetPendingSendsForTest()
  })

  it('escapes HTML safely in thread mentions, keeps emails untouched, and handles agent calls and code/quotes consistently', async () => {
    const root = makeMsg('m-root', 'r1', 'Start', { num: 1 })
    const xssReply = makeMsg('m-xss', 'r1', '<img src=x onerror=alert(1)> mail alice@example.com for @Alice', {
      num: 2, threadRootId: 'm-root', callsMe: true,
    })
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': root }
    state.threadMessages = { 'm-root': [xssReply] }
    const tw = mount(ThreadPanel)
    await flushPromises()
    const tr = tw.find('[data-thread-msg-id="m-xss"]')
    expect(tr.find('img').exists()).toBe(false)
    expect(tr.text()).toContain('<img src=x onerror=alert(1)>')
    expect(tr.findAll('.cm-mention-me').map((n) => n.text())).toEqual(['@Alice'])
    expect(tr.findAll('.cm-mention').map((n) => n.text())).toEqual(['@Alice'])
    tw.unmount()

    // Agent calling me gets calls-me class alongside persona class, and code/quote messages still get calls-me when server says callsMe=true
    state.messages.r1 = [
      makeMsg('m-agent', 'r1', 'Ready for @Alice. Mail bob@example.com', { num: 1, senderId: 'p1', sender: 'Helper', senderKind: 'persona', callsMe: true }),
      makeMsg('m-code', 'r1', 'Literal `@Alice` in code', { num: 2, callsMe: true }),
    ]
    const rw = mount(RoomView)
    await flushPromises()
    const ag = rw.find('[data-msg-id="m-agent"]')
    expect(ag.classes()).toContain('calls-me')
    expect(ag.find('.cm-bubble.persona').exists()).toBe(true)
    expect(ag.findAll('.cm-mention-me').map((n) => n.text())).toEqual(['@Alice'])
    expect(ag.findAll('.cm-mention').map((n) => n.text())).toEqual(['@Alice'])

    const cd = rw.find('[data-msg-id="m-code"]')
    expect(cd.classes()).toContain('calls-me')
    expect(cd.find('.cm-calls-me-badge').exists()).toBe(true)
    expect(cd.find('code').text()).toBe('@Alice')
    rw.unmount()
  })

  it('shows 50+ in bell, sidebar, and offscreen button when notifications hit the 50-row cap, and enforces focus/idle/cover attention rules', async () => {
    const fifty: Notification[] = Array.from({ length: 50 }, (_, i) => ({
      id: `n-${i}`, kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
      messageId: `m-old-${i}`, from: 'Bob', snippet: `@Alice call ${i}`, createdAt: '2026-12-28T23:00:00Z',
    }))
    state.notifications = fifty
    state.notificationsCapped = true
    state.notificationsCappedRooms = { r1: true }

    expect(actions.unreadCountLabel()).toBe('50+')
    const sb = mount(Sidebar)
    await flushPromises()
    const r1Pill = sb.findAll('.cm-nav-scroll .cm-pill').find((p) => p.text().includes('general'))!
    expect(r1Pill.find('.cm-room-calls-badge').text()).toBe('50+')
    sb.unmount()

    state.messages.r1 = [makeMsg('m-recent', 'r1', 'recent', { num: 999 })]
    const rw = mount(RoomView)
    await flushPromises()
    expect(rw.find('button.cm-calls-jump-btn').text()).toContain('50+ messages call you')
    rw.unmount()

    // Focus guard: without document focus, isUserAttending() is false
    const hasFocusSpy = vi.spyOn(document, 'hasFocus').mockReturnValue(false)
    resetAttentionForTest(Date.now())
    expect(isUserAttending()).toBe(false)
    hasFocusSpy.mockReturnValue(true)
    expect(isUserAttending()).toBe(true)

    // Idle guard: 70 s with no user activity -> isUserAttending() is false; activity wakes it
    resetAttentionForTest(Date.now() - 70_000)
    expect(isUserAttending()).toBe(false)
    window.dispatchEvent(new MouseEvent('mousemove'))
    expect(isUserAttending()).toBe(true)

    // Cover guard: elementFromPoint returning an overlay outside el -> uncovered is false
    const el = document.createElement('div')
    const cover = document.createElement('div')
    el.getBoundingClientRect = () => ({ top: 100, bottom: 160, left: 10, right: 300, width: 290, height: 60, x: 10, y: 100, toJSON: () => ({}) }) as DOMRect
    const cRect = { top: 0, bottom: 500, left: 0, right: 360, width: 360, height: 500, x: 0, y: 0, toJSON: () => ({}) } as DOMRect
    const origEfp = document.elementFromPoint
    document.elementFromPoint = () => cover
    expect(isElementUncovered(el, cRect)).toBe(false)
    document.elementFromPoint = () => el
    expect(isElementUncovered(el, cRect)).toBe(true)
    document.elementFromPoint = origEfp
  })
})
