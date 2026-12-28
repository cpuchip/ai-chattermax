import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import AlertsView from './AlertsView.vue'
import RoomView from './RoomView.vue'
import ThreadPanel from './ThreadPanel.vue'
import { state, actions } from '../store'
import { api, type Message, type Notification } from '../api'

function makeMsg(id: string, roomId: string, body: string, extra: Partial<Message> = {}): Message {
  return {
    id,
    roomId,
    senderId: 'u2',
    sender: 'Bob',
    senderKind: 'human',
    body,
    ts: '2026-12-28T12:00:00Z',
    ...extra,
  }
}

describe('Alerts jump and IME composition autocomplete', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [
      { id: 's1', slug: 'main', name: 'Main', ownerUserId: 'u1' },
      { id: 's2', slug: 'side', name: 'Side', ownerUserId: 'u1' },
    ]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.dms = []
    state.personas = [
      { id: 'p1', serverId: 's1', ownerUserId: 'u1', slug: 'beacon', displayName: 'Beacon', hostKind: 'external', status: 'active', dmEnabled: true, respondPolicy: 'mentioned', roomIds: ['r1'] },
      { id: 'p2', serverId: 's1', ownerUserId: 'u1', slug: 'scout', displayName: 'Scout', hostKind: 'external', status: 'active', dmEnabled: true, respondPolicy: 'mentioned', roomIds: ['r1'] },
    ]
    state.registry = [{ userId: 'u1', displayName: 'Alice', role: 'owner', personas: [] }]
    state.roster = { r1: [{ id: 'p1', name: 'Beacon', kind: 'persona' }] }
    state.commands = [{ name: 'roll', args: '<dice>', help: 'Roll dice' }]
    state.messages = { r1: [] }
    state.drafts = {}
    state.viewingAround = {}
    state.highlightMessageId = ''
    state.highlightChannelId = ''
    state.highlightThreadMessageId = ''
    state.threadNotice = ''
    state.linkError = ''
    state.activeThread = null
    state.threadRoots = {}
    state.threadMessages = {}
    state.notifications = []
    state.ui.view = 'chat'
    vi.spyOn(api, 'readNotifications').mockResolvedValue(undefined)
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 50 })
    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [] })
    vi.spyOn(api, 'dndRoomCharacters').mockResolvedValue({ campaign: '', characters: [] })
    vi.spyOn(api, 'personas').mockResolvedValue(state.personas)
    vi.spyOn(api, 'registry').mockResolvedValue(state.registry)
    vi.spyOn(api, 'listDMs').mockResolvedValue([])
    vi.spyOn(api, 'server').mockResolvedValue({ id: 's2', slug: 'side', name: 'Side', ownerUserId: 'u1' })
    vi.spyOn(api, 'bridgeConfig').mockResolvedValue({ enabled: false })
    vi.spyOn(api, 'giphyConfig').mockResolvedValue({ enabled: false, apiKey: '', rating: 'g' })
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('openNotification switches servers, jumps to older message, opens threads, flags deleted messages, and handles resting notices', async () => {
    const s1Room = state.rooms[0]
    const s2Room = { id: 'r2', serverId: 's2', slug: 'other', name: 'other', visibility: 'public' }
    vi.spyOn(api, 'rooms').mockImplementation(async (sid) => (sid === 's2' ? [s2Room] : [s1Room]))
    const olderMsg = makeMsg('m-old', 'r2', 'hello from server 2')
    const delMsg = makeMsg('m-del', 'r1', '', { deletedAt: '2026-12-28T13:00:00Z' })
    vi.spyOn(api, 'roomMessagesAround').mockImplementation(async (roomId, msgId) => {
      if (roomId === 'r2' && msgId === 'm-old') {
        return { room: s2Room, targetId: 'm-old', messages: [olderMsg], hasOlder: true, hasNewer: true, changeSeq: 5 }
      }
      if (roomId === 'r1' && msgId === 'm-del') {
        return { room: s1Room, targetId: 'm-del', messages: [delMsg], hasOlder: false, hasNewer: false, changeSeq: 6 }
      }
      throw Object.assign(new Error('not found'), { status: 404 })
    })

    // 1. Cross-server older message alert switches server and sets highlightMessageId.
    const nOther: Notification = {
      id: 'n1', kind: 'mention', serverId: 's2', roomId: 'r2', roomName: 'other',
      messageId: 'm-old', from: 'Bob', snippet: 'hello from server 2', createdAt: '2026-12-28T12:00:00Z',
    }
    await actions.openNotification(nOther)
    expect(state.currentServerId).toBe('s2')
    expect(state.currentRoomId).toBe('r2')
    expect(state.viewingAround['r2']).toBe(true)
    expect(state.highlightMessageId).toBe('m-old')
    expect(state.linkError).toBe('')

    // 2. Deleted message alert shows "Message deleted" in AlertsView and sets plain sentence when opened.
    const nDel: Notification = {
      id: 'n2', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
      messageId: 'm-del', from: 'Bob', snippet: '', createdAt: '2026-12-28T12:01:00Z',
    }
    state.notifications = [nDel]
    const aw = mount(AlertsView)
    expect(aw.text()).toContain('Message deleted')
    aw.unmount()

    await actions.openNotification(nDel)
    expect(state.linkError).toBe('That message was deleted.')

    // 3. Thread alert opens the thread and sets highlightThreadMessageId so ThreadPanel flashes that reply.
    const rootMsg = makeMsg('m-root', 'r1', 'root message')
    const replyMsg = makeMsg('m-rep', 'r1', 'answer in thread', { threadRootId: 'm-root' })
    vi.spyOn(api, 'getThread').mockResolvedValue({ root: rootMsg, messages: [replyMsg], total: 1 })
    const tw = mount(ThreadPanel)
    const nThread: Notification = {
      id: 'n3', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
      messageId: 'm-rep', threadRootId: 'm-root', from: 'Bob', snippet: 'answer in thread', createdAt: '2026-12-28T12:02:00Z',
    }
    await actions.openNotification(nThread)
    await flushPromises()
    expect(state.activeThread?.rootId).toBe('m-root')
    expect(tw.find('[data-thread-msg-id="m-rep"]').classes()).toContain('cm-flash')
    tw.unmount()

    // 4. Notice without a message ("resting") opens the room with no error.
    const nRest: Notification = {
      id: 'n4', kind: 'room_resting', serverId: 's2', roomId: 'r2', roomName: 'other',
      messageId: '', from: 'Chattermax', snippet: 'Room is resting.', createdAt: '2026-12-28T12:03:00Z',
    }
    await actions.openNotification(nRest)
    expect(state.currentServerId).toBe('s2')
    expect(state.currentRoomId).toBe('r2')
    expect(state.linkError).toBe('')
  })

  it('RoomView autocomplete filters live during IME composition and completes @ and / on tap without losing text', async () => {
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    const w = mount(RoomView)
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    const el = ta.element as HTMLTextAreaElement

    // Simulate "@" then IME composition "be"
    el.value = '@be'
    el.setSelectionRange(3, 3)
    await ta.trigger('compositionstart')
    await ta.trigger('input')
    await flushPromises()
    expect(w.findAll('.cm-ac-item .l').map((n) => n.text())).toEqual(['@Beacon'])

    // Tap @Beacon while composing
    await w.find('.cm-ac-item').trigger('mousedown')
    await flushPromises()
    expect(el.value).toBe('@Beacon ')
    expect(el.selectionStart).toBe(8)

    // Compose trailing word and submit
    el.value = '@Beacon hello'
    el.setSelectionRange(13, 13)
    await ta.trigger('input')
    await w.find('form.cm-composer').trigger('submit')
    expect(sendSpy).toHaveBeenCalledWith('@Beacon hello', undefined)

    // Same for "/" command while composing
    el.value = '/ro'
    el.setSelectionRange(3, 3)
    await ta.trigger('compositionstart')
    await ta.trigger('input')
    await flushPromises()
    expect(w.findAll('.cm-ac-item .l').map((n) => n.text())).toEqual(['/roll'])
    await w.find('.cm-ac-item').trigger('mousedown')
    await flushPromises()
    expect(el.value).toBe('/roll ')
    w.unmount()
  })

  it('ThreadPanel composer updates draft live during IME composition so Reply is enabled and keeps the word', async () => {
    const rootMsg = makeMsg('m-root', 'r1', 'root')
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': rootMsg }
    state.threadMessages = { 'm-root': [] }
    const sendSpy = vi.spyOn(actions, 'sendThreadReply').mockImplementation(() => {})

    const w = mount(ThreadPanel)
    const ta = w.find('textarea.cm-thread-input')
    const el = ta.element as HTMLTextAreaElement
    el.value = 'composedword'
    await ta.trigger('compositionstart')
    await ta.trigger('input')
    await flushPromises()

    expect((w.find('button.cm-thread-submit').element as HTMLButtonElement).disabled).toBe(false)
    await w.find('form.cm-thread-form').trigger('submit')
    expect(sendSpy).toHaveBeenCalledWith('r1', 'm-root', 'composedword')
    w.unmount()
  })

  it('offline send (a): keeps text, pictures, and reply mark in main chat, thread, and edit fields with exact notice that clears on reconnect', async () => {
    const offlineMsg = "No connection right now. Your text is still here, send it when you're back online."
    state.connected = false
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'other', name: 'other', visibility: 'public' },
    ]
    const ownMsg = makeMsg('m-own', 'r1', 'original text', { senderId: 'u1', sender: 'Alice' })
    state.messages = { r1: [ownMsg], r2: [] }
    state.pendingAttachments = {
      r1: [{ id: 'att-1', kind: 'image', name: 'photo.jpg', url: '/api/files/att-1' }],
    }
    state.replyTarget = { channel: 'r1', id: 'm-own', num: 1, sender: 'Alice', quote: 'original text' }
    const editSpy = vi.spyOn(actions, 'editMessage').mockResolvedValue(ownMsg)

    // 1. Main chat: submit and Enter while offline keep text, picture, reply mark, zero local-* msg, and show exact sentence.
    const rw = mount(RoomView)
    await flushPromises()
    const ta = rw.find('textarea.cm-input')
    ;(ta.element as HTMLTextAreaElement).value = 'hold this draft'
    await ta.trigger('input')
    await rw.find('form.cm-composer').trigger('submit')
    await flushPromises()

    expect((ta.element as HTMLTextAreaElement).value).toBe('hold this draft')
    expect(state.pendingAttachments['r1']?.length).toBe(1)
    expect(state.replyTarget?.id).toBe('m-own')
    expect(state.messages['r1'].some((m) => m.id.startsWith('local-'))).toBe(false)
    expect(rw.text()).toContain(offlineMsg)

    // Enter key while offline also preserves everything.
    await ta.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect((ta.element as HTMLTextAreaElement).value).toBe('hold this draft')
    expect(state.messages['r1'].some((m) => m.id.startsWith('local-'))).toBe(false)

    // Switching rooms and returning preserves the draft text & pending picture.
    state.currentRoomId = 'r2'
    await flushPromises()
    state.currentRoomId = 'r1'
    await flushPromises()
    expect((rw.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('hold this draft')
    expect(state.pendingAttachments['r1']?.length).toBe(1)

    // Edit field in RoomView while offline keeps edit open & shows exact sentence.
    const mRow = rw.find('[data-msg-id="m-own"]')
    await mRow.find('button[aria-label="More actions"]').trigger('click')
    await mRow.find('button[data-action="edit"]').trigger('click')
    await flushPromises()
    const editTa = rw.find('textarea.cm-edit-input')
    expect(editTa.exists()).toBe(true)
    ;(editTa.element as HTMLTextAreaElement).value = 'edited while offline'
    await editTa.trigger('input')
    await rw.find('button.cm-edit-save').trigger('click')
    await flushPromises()
    expect(editSpy).not.toHaveBeenCalled()
    expect(rw.find('textarea.cm-edit-input').exists()).toBe(true)
    expect(rw.find('.cm-edit-err').text()).toBe(offlineMsg)

    // Reconnecting clears both notices automatically!
    state.connected = true
    await flushPromises()
    expect(state.sendError).toBe('')
    expect(rw.find('.cm-edit-err').exists()).toBe(false)
    rw.unmount()

    // 2. ThreadPanel: Reply (button + Enter) and Edit Reply while offline keep text and show exact sentence, clearing on reconnect.
    state.connected = false
    const ownReply = makeMsg('tr-own', 'r1', 'reply text', { senderId: 'u1', sender: 'Alice', threadRootId: 'm-own' })
    state.activeThread = { roomId: 'r1', rootId: 'm-own' }
    state.threadRoots = { 'm-own': ownMsg }
    state.threadMessages = { 'm-own': [ownReply] }

    const tw = mount(ThreadPanel)
    await flushPromises()
    const tta = tw.find('textarea.cm-thread-input')
    ;(tta.element as HTMLTextAreaElement).value = 'thread draft offline'
    await tta.trigger('input')
    await tw.find('form.cm-thread-form').trigger('submit')
    await flushPromises()
    expect((tta.element as HTMLTextAreaElement).value).toBe('thread draft offline')
    expect(state.threadMessages['m-own'].length).toBe(1)
    expect(tw.text()).toContain(offlineMsg)

    // Thread edit while offline
    await tw.find('button[aria-label="Edit reply"]').trigger('click')
    await flushPromises()
    const tEdit = tw.find('textarea.cm-thread-edit-input')
    ;(tEdit.element as HTMLTextAreaElement).value = 'edited reply offline'
    await tEdit.trigger('input')
    await tw.find('button.cm-thread-edit-save').trigger('click')
    await flushPromises()
    expect(editSpy).not.toHaveBeenCalled()
    expect(tw.find('.cm-thread-edit-err').text()).toBe(offlineMsg)

    // Reconnect clears thread offline notices automatically!
    state.connected = true
    await flushPromises()
    expect(tw.text()).not.toContain(offlineMsg)
    tw.unmount()
  })

  it('round 2: thread alert resumes auto-scroll at bottom, gives up on missing target in thread & main list, distinguishes >100-old thread reply, and send trims end only', async () => {
    const rootMsg = makeMsg('m-root', 'r1', 'root')
    const rep1 = makeMsg('m-rep-1', 'r1', 'first reply', { threadRootId: 'm-root' })
    const rep2 = makeMsg('m-rep-2', 'r1', 'second reply', { threadRootId: 'm-root' })
    state.activeThread = { roomId: 'r1', rootId: 'm-root' }
    state.threadRoots = { 'm-root': rootMsg }
    state.threadMessages = { 'm-root': [rep1, rep2] }
    state.threadLoading = false
    state.highlightThreadMessageId = 'm-rep-1'

    const tw = mount(ThreadPanel)
    await flushPromises()
    const body = tw.find('.cm-thread-body').element as HTMLElement
    let scrollTop = 0
    let scrollHeight = 600
    Object.defineProperty(body, 'clientHeight', { configurable: true, value: 300 })
    Object.defineProperty(body, 'scrollHeight', { configurable: true, get: () => scrollHeight })
    Object.defineProperty(body, 'scrollTop', {
      configurable: true,
      get: () => scrollTop,
      set: (v: number) => { scrollTop = v },
    })

    // Scroll to bottom -> jumpedInThread releases -> next reply scrolls into view!
    scrollTop = 300
    await tw.find('.cm-thread-body').trigger('scroll')
    scrollHeight = 800
    state.threadMessages['m-root'].push(makeMsg('m-rep-3', 'r1', 'brand new reply', { threadRootId: 'm-root' }))
    await flushPromises()
    expect(scrollTop).toBe(800)

    // Missing target in loaded thread (e.g. deleted reply): highlightThreadMessageId clears so scrolling never gets stuck.
    state.highlightThreadMessageId = 'm-nonexistent-reply'
    await flushPromises()
    expect(state.highlightThreadMessageId).toBe('')
    tw.unmount()

    // Main list: missing target in loaded room list clears highlightMessageId so new messages still scroll in.
    state.activeThread = null
    state.messages = { r1: [rootMsg] }
    state.highlightChannelId = 'r1'
    state.highlightMessageId = 'm-thread-only-not-in-main'
    const rw = mount(RoomView)
    await flushPromises()
    expect(state.highlightMessageId).toBe('')
    rw.unmount()

    // Long thread (>100 newer replies): alert for an older reply not in thread list probes messages/around.
    const oldReply = makeMsg('m-old-rep', 'r1', 'very old answer', { threadRootId: 'm-root' })
    vi.spyOn(api, 'getThread').mockResolvedValue({
      root: rootMsg,
      messages: [rep1, rep2], // oldReply is older than newest 100
      total: 112,
    })
    vi.spyOn(api, 'roomMessagesAround').mockResolvedValue({
      room: { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      targetId: 'm-old-rep',
      hasOlder: false,
      hasNewer: true,
      changeSeq: 1,
      messages: [oldReply],
    })
    const nLong: Notification = {
      id: 'n-long', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'general',
      messageId: 'm-old-rep', threadRootId: 'm-root', from: 'Bob', snippet: '@Alice very old answer',
      createdAt: '2026-12-28T12:00:00Z',
    }
    await actions.openNotification(nLong)
    await flushPromises()
    expect(state.threadNotice).toBe('That answer is further back than this thread shows.')
    expect(state.highlightThreadMessageId).toBe('')

    // send() trims ONLY at the end (preserves leading code indent and leading space before "/").
    state.messages = { r1: [] }
    actions.send('    code first\nsecond   ')
    expect(state.messages.r1.at(-1)?.body).toBe('    code first\nsecond')
    actions.send(' /help  ')
    expect(state.messages.r1.at(-1)?.body).toBe(' /help')
  })

  it('round 2: wake-up liveness check holds Send, Thread Reply, and Edit Save with delayed Checking… label', async () => {
    vi.useFakeTimers()
    try {
      const offlineMsg = "No connection right now. Your text is still here, send it when you're back online."
      let resolveCheck!: (ok: boolean) => void
      let checking = true
      const isCheckingSpy = vi.spyOn(actions as unknown as Record<string, (...a: unknown[]) => unknown>, 'isCheckingLiveness').mockImplementation(() => checking)
      const waitSpy = vi.spyOn(actions as unknown as Record<string, (...a: unknown[]) => unknown>, 'waitForLiveness').mockImplementation(
        () => new Promise<boolean>((r) => { resolveCheck = r }),
      )
      const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
      const editSpy = vi.spyOn(actions, 'editMessage').mockResolvedValue(makeMsg('m-own', 'r1', 'edited', { senderId: 'u1', sender: 'Alice' }))

      state.rooms = [
        { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
        { id: 'r2', serverId: 's1', slug: 'other', name: 'other', visibility: 'public' },
      ]
      const ownMsg = makeMsg('m-own', 'r1', 'original', { senderId: 'u1', sender: 'Alice' })
      state.messages = { r1: [ownMsg], r2: [] }
      state.pendingAttachments = {
        r1: [{ id: 'att-1', kind: 'image', name: 'pic.png', url: '/api/files/att-1' }],
      }
      state.replyTarget = { channel: 'r1', id: 'm-own', num: 1, sender: 'Alice', quote: 'original' }

      const rw = mount(RoomView)
      await flushPromises()
      const ta = rw.find('textarea.cm-input')
      ;(ta.element as HTMLTextAreaElement).value = 'wake msg'
      await ta.trigger('input')

      // Tap Send while liveness check is open -> waits; second press/Enter does nothing.
      await rw.find('form.cm-composer').trigger('submit')
      await rw.find('form.cm-composer').trigger('submit')
      await ta.trigger('keydown', { key: 'Enter' })
      expect(sendSpy).not.toHaveBeenCalled()
      expect(waitSpy).toHaveBeenCalledTimes(1)
      // Under 300ms: label still says "Send"
      vi.advanceTimersByTime(150)
      await flushPromises()
      expect(rw.find('button.cm-send').text()).toBe('Send')
      // After 300ms: label shows "Checking…"
      vi.advanceTimersByTime(200)
      await flushPromises()
      expect(rw.find('button.cm-send').text()).toBe('Checking…')

      // No answer -> resolves false -> offline sentence shown, text + picture + reply mark stay!
      checking = false
      resolveCheck(false)
      await flushPromises()
      expect(sendSpy).not.toHaveBeenCalled()
      expect((ta.element as HTMLTextAreaElement).value).toBe('wake msg')
      expect(state.pendingAttachments.r1?.length).toBe(1)
      expect(state.replyTarget?.id).toBe('m-own')
      expect(rw.text()).toContain(offlineMsg)

      // Room changed while checking -> nothing sent, text stays with original room!
      checking = true
      await rw.find('form.cm-composer').trigger('submit')
      state.currentRoomId = 'r2'
      await flushPromises()
      checking = false
      resolveCheck(true)
      await flushPromises()
      expect(sendSpy).not.toHaveBeenCalled()
      expect(state.drafts.r1).toBe('wake msg')

      // Back to r1, answer arrives -> sent exactly once!
      state.currentRoomId = 'r1'
      await flushPromises()
      checking = true
      await rw.find('form.cm-composer').trigger('submit')
      checking = false
      resolveCheck(true)
      await flushPromises()
      expect(sendSpy).toHaveBeenCalledTimes(1)
      expect(sendSpy).toHaveBeenCalledWith('wake msg', ['att-1'])

      // Edit Save while checking -> waits, no answer keeps edit open with offline sentence!
      const mRow = rw.find('[data-msg-id="m-own"]')
      await mRow.find('button[aria-label="More actions"]').trigger('click')
      await mRow.find('button[data-action="edit"]').trigger('click')
      await flushPromises()
      const eTa = rw.find('textarea.cm-edit-input')
      ;(eTa.element as HTMLTextAreaElement).value = 'edited wake'
      await eTa.trigger('input')
      checking = true
      await rw.find('button.cm-edit-save').trigger('click')
      vi.advanceTimersByTime(350)
      await flushPromises()
      expect(rw.find('button.cm-edit-save').text()).toBe('Checking…')
      checking = false
      resolveCheck(false)
      await flushPromises()
      expect(editSpy).not.toHaveBeenCalled()
      expect(rw.find('.cm-edit-err').text()).toBe(offlineMsg)
      rw.unmount()

      // Thread reply while checking -> waits, shows Checking… after 300ms, sends once on true!
      const sendReplySpy = vi.spyOn(actions, 'sendThreadReply').mockImplementation(() => {})
      state.activeThread = { roomId: 'r1', rootId: 'm-own' }
      state.threadRoots = { 'm-own': ownMsg }
      state.threadMessages = { 'm-own': [] }
      const tw = mount(ThreadPanel)
      await flushPromises()
      const tta = tw.find('textarea.cm-thread-input')
      ;(tta.element as HTMLTextAreaElement).value = 'thread wake'
      await tta.trigger('input')
      checking = true
      await tw.find('form.cm-thread-form').trigger('submit')
      await tw.find('form.cm-thread-form').trigger('submit')
      vi.advanceTimersByTime(350)
      await flushPromises()
      expect(tw.find('button.cm-thread-submit').text()).toBe('Checking…')
      checking = false
      resolveCheck(true)
      await flushPromises()
      expect(sendReplySpy).toHaveBeenCalledTimes(1)
      expect(sendReplySpy).toHaveBeenCalledWith('r1', 'm-own', 'thread wake')
      tw.unmount()

      isCheckingSpy.mockRestore()
      waitSpy.mockRestore()
    } finally {
      vi.useRealTimers()
    }
  })
})
