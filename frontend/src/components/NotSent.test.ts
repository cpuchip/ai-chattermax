import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import storeSrc from '../store.ts?raw'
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
    expect((state.replyTarget as { id?: string } | null)?.id).toBe('m-base')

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

  it('round 2: onError never deletes unsent/pending messages, jump+returnToLiveTail preserves them, and reload restores from drafts storage', async () => {
    const baseMsg = makeMsg('m-base', 'r1', 'hello', { num: 50, ts: '2026-12-28T22:05:00Z', senderId: 'u2', sender: 'Bob' })
    state.messages.r1 = [baseMsg]
    state.pendingAttachments = {
      r1: [{ id: 'att-r2', kind: 'image', name: 'keep.png', url: '/api/files/att-r2' }],
    }
    state.replyTarget = { channel: 'r1', id: 'm-base', num: 50, sender: 'Bob', quote: 'hello' }

    const rw = mount(RoomView)
    await flushPromises()
    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = 'survive errors'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    // 1. Server refusal marks pending message "Not sent" immediately instead of deleting it!
    ;(actions as unknown as { handleErrorForTest: (m: string) => void }).handleErrorForTest('could not send message')
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && m.body === 'survive errors')).toBe(true)
    expect(rw.text()).toContain('Not sent')
    expect(state.sendError).toBe('could not send message')

    // Unrelated error afterwards ("unknown command /nonsense") must NOT delete the unsent message!
    ;(actions as unknown as { handleErrorForTest: (m: string) => void }).handleErrorForTest('unknown command /nonsense')
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && m.body === 'survive errors')).toBe(true)
    expect(rw.text()).toContain('Not sent')

    // 2. Jump to older window (hasNewer: true), then returnToLiveTail -> unsent message is STILL there!
    const oldMsg = makeMsg('m-old', 'r1', 'ancient', { num: 1, ts: '2026-12-28T21:00:00Z', senderId: 'u2', sender: 'Bob' })
    vi.spyOn(api, 'roomMessagesAround').mockResolvedValue({
      room: { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      targetId: 'm-old',
      hasOlder: false,
      hasNewer: true,
      changeSeq: 1,
      messages: [oldMsg],
    })
    vi.spyOn(api, 'messages').mockResolvedValue([baseMsg])
    await actions.jumpToMessage('r1', false, 'm-old')
    await flushPromises()
    await actions.returnToLiveTail('r1', false)
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && m.body === 'survive errors')).toBe(true)
    expect(rw.text()).toContain('Not sent')

    // 3. Reload survival: wipe in-memory state (keeping localStorage), hydrateDrafts + history -> still there as Not sent!
    ;(actions as unknown as { resetPendingInMemoryForTest: () => void }).resetPendingInMemoryForTest()
    state.messages.r1 = []
    state.drafts = {}
    state.pendingAttachments = {}
    state.replyTarget = null
    actions.hydrateDrafts()
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [baseMsg])
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && m.body === 'survive errors')).toBe(true)
    expect(rw.text()).toContain('Not sent')

    // Put it back after reload restores text, picture, AND reply mark!
    await rw.find('button.cm-unsent-btn').trigger('click')
    await flushPromises()
    expect((ta.element as HTMLTextAreaElement).value).toBe('survive errors')
    expect(state.pendingAttachments.r1?.map((a) => a.id)).toEqual(['att-r2'])
    expect((state.replyTarget as { id?: string } | null)?.id).toBe('m-base')
    rw.unmount()
  })

  it('round 2: watermark blocks older identical message outside knownIds, inline /init matches cleanly, closed thread notifies room, and /me probes liveness', async () => {
    // Seed live tail watermark at #50 / 22:05:00Z
    const liveTip = makeMsg('m-50', 'r1', 'tip', { num: 50, ts: '2026-12-28T22:05:00Z', senderId: 'u2', sender: 'Bob' })
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [liveTip])

    // Jump back to #1..#5 so #40 is NOT in knownIds
    const oldWin = makeMsg('m-1', 'r1', 'first', { num: 1, ts: '2026-12-28T21:00:00Z', senderId: 'u2', sender: 'Bob' })
    state.viewingAround.r1 = true
    state.messages.r1 = [oldWin]

    // Send "ok" while viewing old window
    actions.send('ok')

    // History arrives with an OLDER "ok" (#40 at 22:04:00Z) -> must NOT falsely confirm the new send!
    state.viewingAround.r1 = false
    const olderOk = makeMsg('m-40', 'r1', 'ok', { num: 40, ts: '2026-12-28T22:04:00Z', senderId: 'u1', sender: 'Alice' })
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: Message[]) => void }).handleHistoryForTest('r1', [olderOk, liveTip])
    vi.advanceTimersByTime(10_100)
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && m.body === 'ok' && state.unsentIds[m.id])).toBe(true)

    // Inline /roll and /init rewrites (all inline commands in internal/gateway/inline.go) match cleanly without false Not sent!
    actions.send('I jump! /roll 1d6')
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('m-50b', 'r1', 'I jump! 🎲 `1d6` → [5] = **5**', { num: 51, ts: '2026-12-28T22:05:05Z' }),
    )
    actions.send('I am quick /init +2')
    ;(actions as unknown as { handleIncomingMessageForTest: (ch: string, m: Message) => void }).handleIncomingMessageForTest(
      'r1',
      makeMsg('m-51', 'r1', 'I am quick ⚔️ initiative [14] +2 = **16**', { num: 52, ts: '2026-12-28T22:05:10Z' }),
    )
    vi.advanceTimersByTime(11_000)
    await flushPromises()
    expect(state.messages.r1.some((m) => m.id.startsWith('local-') && (m.body.includes('/roll') || m.body.includes('/init')))).toBe(false)

    // Thread closed before 10s shows exact room notice, drops inflated optimistic reply count, and tapping opens the thread
    const root = makeMsg('m-52', 'r1', 'thread root', {
      num: 53, ts: '2026-12-28T22:05:12Z',
      thread: { count: 1, lastAt: '2026-12-28T22:05:12Z', lastSender: 'Bob', lastSenderKind: 'human' },
    })
    state.messages.r1.push(root)
    state.threadRoots['m-52'] = root
    state.threadMessages['m-52'] = [makeMsg('m-53', 'r1', 'first rep', { num: 54, threadRootId: 'm-52', senderId: 'u2', sender: 'Bob' })]
    state.activeThread = { roomId: 'r1', rootId: 'm-52' }
    actions.sendThreadReply('r1', 'm-52', 'closed before 10s')
    expect(root.thread?.count).toBe(2)
    actions.closeThread()
    vi.advanceTimersByTime(10_100)
    await flushPromises()
    expect(state.unsentThreadNotice.r1?.text).toBe("An answer in a thread wasn't sent.")
    expect(root.thread?.count).toBe(1)

    // Tapping the room notice opens that thread
    const openThreadSpy = vi.spyOn(actions, 'openThreadById').mockResolvedValue(undefined)
    const rwNotice = mount(RoomView)
    await flushPromises()
    expect(rwNotice.text()).toContain("An answer in a thread wasn't sent.")
    await rwNotice.find('button.cm-notice-link').trigger('click')
    expect(openThreadSpy).toHaveBeenCalledWith('r1', 'm-52')
    rwNotice.unmount()
    openThreadSpy.mockRestore()

    // Leading "/" command probes liveness; when dead, keeps text in composer and shows offline notice!
    const probeSpy = vi.spyOn(actions as unknown as Record<string, (...a: unknown[]) => unknown>, 'probeLiveness').mockResolvedValue(false)
    const hasGwSpy = vi.spyOn(actions as unknown as Record<string, (...a: unknown[]) => unknown>, 'hasGateway').mockReturnValue(true)
    const rw = mount(RoomView)
    await flushPromises()
    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = '/me waves'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()
    expect(probeSpy).toHaveBeenCalled()
    expect((ta.element as HTMLTextAreaElement).value).toBe('/me waves')
    expect(state.sendError).toContain('No connection right now.')
    rw.unmount()
    probeSpy.mockRestore()
    hasGwSpy.mockRestore()
  })

  it('guard: every state.messages[...] replacement in store.ts goes through setChannelMessages', () => {
    const lines = storeSrc.split('\n')
    const fnStart = lines.findIndex((l: string) => l.startsWith('function setChannelMessages('))
    expect(fnStart).toBeGreaterThan(-1)
    let fnEnd = lines.length
    for (let i = fnStart + 1; i < lines.length; i++) {
      if (lines[i].startsWith('}')) { fnEnd = i; break }
    }
    const illegal: string[] = []
    for (let i = 0; i < lines.length; i++) {
      if (/state\.messages\[[^\]]+\]\s*=/.test(lines[i]) && (i < fnStart || i > fnEnd)) {
        illegal.push(`store.ts:${i + 1}: ${lines[i].trim()}`)
      }
    }
    expect(illegal).toEqual([])
  })
})
