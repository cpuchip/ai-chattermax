import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import ThreadPanel from './ThreadPanel.vue'
import { state, actions } from '../store'
import { api, type Message } from '../api'

function makeMsg(id: string, roomId: string, body: string, extra: Partial<Message> = {}): Message {
  return {
    id,
    roomId,
    senderId: 'u1',
    sender: 'Alice',
    senderKind: 'human',
    body,
    ts: '2026-12-28T22:00:00Z',
    ...extra,
  }
}

describe('Unconfirmed sends: Not sent after 10s, Put it back, late confirmation, and restart banner comma', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-28T22:00:00Z'))
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.restarting = false
    state.restartNote = ''
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.messages = { r1: [] }
    state.drafts = {}
    state.pendingAttachments = {}
    state.replyTarget = null
    state.channelNotice = {}
    state.sendError = ''
    state.linkError = ''
    state.threadNotice = ''
    state.activeThread = null
    state.threadRoots = {}
    state.threadMessages = {}
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 50 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
    ;(actions as unknown as { resetPendingSendsForTest?: () => void }).resetPendingSendsForTest?.()
  })

  afterEach(() => {
    ;(actions as unknown as { resetPendingSendsForTest?: () => void }).resetPendingSendsForTest?.()
    vi.useRealTimers()
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('uses a comma instead of a dash in the restarting banner', async () => {
    state.restarting = true
    state.connected = false
    state.restartNote = 'Back in a minute'
    const w = mount(RoomView)
    await flushPromises()
    const banner = w.find('.cm-notice-bar').text()
    expect(banner).toContain('Back in a minute, reconnecting')
    expect(banner).not.toContain('—')
    w.unmount()
  })

  it('confirmed messages never show Not sent (main chat and thread)', async () => {
    const rw = mount(RoomView)
    await flushPromises()
    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = 'quick hello'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    // Server confirms within 500ms
    vi.advanceTimersByTime(500)
    const confirmed = makeMsg('srv-1', 'r1', 'quick hello', { num: 1 })
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest('r1', confirmed)
    await flushPromises()

    vi.advanceTimersByTime(15_000)
    await flushPromises()
    expect(rw.text()).not.toContain('Not sent')
    expect(rw.text()).not.toContain('Put it back')
    expect(state.messages.r1.map((m) => m.id)).toEqual(['srv-1'])
    rw.unmount()

    // Thread reply confirmed before 10s never shows Not sent
    const root = makeMsg('m-root', 'r1', 'root', { num: 1 })
    state.messages.r1 = [root]
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': root }
    state.threadMessages = { 'm-root': [] }
    const tw = mount(ThreadPanel)
    await flushPromises()
    const tta = tw.find('textarea.cm-thread-input')
    ;(tta.element as HTMLTextAreaElement).value = 'quick reply'
    await tta.trigger('input')
    await tw.find('form.cm-thread-form').trigger('submit')
    await flushPromises()

    vi.advanceTimersByTime(500)
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('srv-t1', 'r1', 'quick reply', { num: 2, threadRootId: 'm-root' }),
    )
    await flushPromises()
    vi.advanceTimersByTime(15_000)
    await flushPromises()
    expect(tw.text()).not.toContain('Not sent')
    tw.unmount()
  })

  it('shows Not sent + Put it back after 10s, restores text + pictures + reply mark behind existing text, and handles late confirmation before & after put-back', async () => {
    const baseMsg = makeMsg('m-base', 'r1', 'Reply to me', { num: 1, senderId: 'u2', sender: 'Bob' })
    state.messages.r1 = [baseMsg]
    state.pendingAttachments = {
      r1: [{ id: 'att-1', kind: 'image', name: 'sunset.png', url: '/api/files/att-1' }],
    }
    state.replyTarget = { channel: 'r1', id: 'm-base', num: 1, sender: 'Bob', quote: 'Reply to me' }

    const rw = mount(RoomView)
    await flushPromises()
    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = 'my unsent text'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    // Composer cleared on send; message in list as local-*
    expect((ta.element as HTMLTextAreaElement).value).toBe('')
    expect(state.pendingAttachments.r1).toBeUndefined()
    expect(state.replyTarget).toBeNull()

    // At 9.9s: not yet marked "Not sent"
    vi.advanceTimersByTime(9900)
    await flushPromises()
    expect(rw.text()).not.toContain('Not sent')

    // At 10.0s: marked "Not sent" with "Put it back" button
    vi.advanceTimersByTime(200)
    await flushPromises()
    expect(rw.text()).toContain('Not sent')
    const putBackBtn = rw.find('button.cm-unsent-btn')
    expect(putBackBtn.exists()).toBe(true)
    expect(putBackBtn.text()).toBe('Put it back')

    // User started typing new text in the field before clicking Put it back
    ;(ta.element as HTMLTextAreaElement).value = 'already typing'
    await ta.trigger('input')
    await putBackBtn.trigger('click')
    await flushPromises()

    // Unsent row removed from list; text appended behind existing text without overwriting; picture + reply mark restored
    expect(state.messages.r1.some((m) => m.id.startsWith('local-'))).toBe(false)
    expect((ta.element as HTMLTextAreaElement).value).toBe('already typing\nmy unsent text')
    expect(state.pendingAttachments.r1?.map((a) => a.id)).toEqual(['att-1'])
    expect(state.replyTarget?.id).toBe('m-base')

    // Late confirmation arrives AFTER put-back: text stays in field, message appears, page says "It was sent after all."
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('srv-late', 'r1', 'my unsent text', {
        num: 2,
        attachments: [{ id: 'att-1', kind: 'image', name: 'sunset.png', url: '/api/files/att-1' }],
      }),
    )
    await flushPromises()
    expect((ta.element as HTMLTextAreaElement).value).toBe('already typing\nmy unsent text')
    expect(rw.text()).toContain('It was sent after all.')
    expect(state.messages.r1.some((m) => m.id === 'srv-late')).toBe(true)

    // Second unsent message: late confirmation arrives BEFORE put-back -> "Not sent" disappears and counts as sent
    ;(ta.element as HTMLTextAreaElement).value = 'second slow one'
    await ta.trigger('input')
    state.pendingAttachments.r1 = []
    state.replyTarget = null
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    vi.advanceTimersByTime(10_100)
    await flushPromises()
    expect(rw.text()).toContain('Not sent')

    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('srv-late-2', 'r1', 'second slow one', { num: 3 }),
    )
    await flushPromises()
    expect(rw.text()).not.toContain('Not sent')
    expect(state.messages.r1.some((m) => m.id === 'srv-late-2')).toBe(true)
    expect(state.messages.r1.some((m) => m.id.startsWith('local-'))).toBe(false)
    rw.unmount()
  })

  it('thread reply: Not sent after 10s, Put it back appends behind existing text and restores count, late confirm shows It was sent after all', async () => {
    const root = makeMsg('m-root', 'r1', 'root', { num: 1, thread: { count: 0, lastAt: '2026-12-28T22:00:00Z', lastSender: '', lastSenderKind: 'human' } })
    state.messages.r1 = [root]
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': root }
    state.threadMessages = { 'm-root': [] }

    const tw = mount(ThreadPanel)
    await flushPromises()
    const tta = tw.find('textarea.cm-thread-input')
    ;(tta.element as HTMLTextAreaElement).value = 'unsent thread answer'
    await tta.trigger('input')
    await tw.find('form.cm-thread-form').trigger('submit')
    await flushPromises()

    vi.advanceTimersByTime(10_100)
    await flushPromises()
    expect(tw.text()).toContain('Not sent')
    expect(tw.find('button.cm-unsent-btn').text()).toBe('Put it back')

    // User already typed something in thread composer -> Put it back appends behind it
    ;(tta.element as HTMLTextAreaElement).value = 'more thoughts'
    await tta.trigger('input')
    await tw.find('button.cm-unsent-btn').trigger('click')
    await flushPromises()

    expect(state.threadMessages['m-root'].length).toBe(0)
    expect(state.threadRoots['m-root'].thread?.count).toBe(0)
    expect((tta.element as HTMLTextAreaElement).value).toBe('more thoughts\nunsent thread answer')

    // Late confirmation after Put it back -> thread shows "It was sent after all." and keeps draft text
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('srv-tlate', 'r1', 'unsent thread answer', { num: 4, threadRootId: 'm-root' }),
    )
    await flushPromises()
    expect((tta.element as HTMLTextAreaElement).value).toBe('more thoughts\nunsent thread answer')
    expect(tw.text()).toContain('It was sent after all.')
    expect(state.threadMessages['m-root'].some((m) => m.id === 'srv-tlate')).toBe(true)
    tw.unmount()
  })

  it('preserves unsent message across reconnect history, ignores older identical messages, reconciles late history confirmation, and never auto-resends', async () => {
    const oldSame = makeMsg('srv-old', 'r1', 'same words', { num: 1 })
    state.messages.r1 = [oldSame]
    const rw = mount(RoomView)
    await flushPromises()

    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = 'same words'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    // Reconnect history arrives WITHOUT the new message (only oldSame) -> local-* stays intact!
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [oldSame])
    await flushPromises()
    expect(state.messages.r1.filter((m) => m.id.startsWith('local-')).length).toBe(1)

    // 10s passes -> shows "Not sent"
    vi.advanceTimersByTime(10_100)
    await flushPromises()
    expect(rw.text()).toContain('Not sent')

    // Click Put it back -> another history sync with only oldSame must NOT say "It was sent after all."
    await rw.find('button.cm-unsent-btn').trigger('click')
    await flushPromises()
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [oldSame])
    await flushPromises()
    expect(rw.text()).not.toContain('It was sent after all.')
    expect((ta.element as HTMLTextAreaElement).value).toBe('same words')

    // Later reconnect history DOES contain the new server message (srv-new) -> says "It was sent after all." and keeps draft!
    const srvNew = makeMsg('srv-new', 'r1', 'same words', { num: 2 })
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [oldSame, srvNew])
    await flushPromises()
    expect(rw.text()).toContain('It was sent after all.')
    expect((ta.element as HTMLTextAreaElement).value).toBe('same words')
    expect(state.messages.r1.map((m) => m.id)).toEqual(['srv-old', 'srv-new'])
    rw.unmount()
  })
})
