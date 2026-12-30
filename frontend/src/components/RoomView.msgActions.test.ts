import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions, OFFLINE_SEND_NOTICE } from '../store'
import { api } from '../api'

describe('Message actions: edit, delete, pins, and message links', () => {
  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.dms = []
    state.currentDMId = ''
    state.messages = {
      r1: [
        {
          id: 'm1',
          num: 1,
          roomId: 'r1',
          senderId: 'u1',
          sender: 'Alice',
          senderKind: 'human',
          body: 'Original line',
          ts: '2026-12-28T01:00:00Z',
        },
        {
          id: 'm2',
          num: 2,
          roomId: 'r1',
          senderId: 'u2',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Bob line',
          ts: '2026-12-28T01:01:00Z',
        },
        {
          id: 'm3',
          num: 3,
          roomId: 'r1',
          senderId: 'system',
          sender: 'Chattermax',
          senderKind: 'system',
          body: 'Card answered: Yes',
          ts: '2026-12-28T01:02:00Z',
        },
      ],
    }
    state.drafts = {}
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('allows author to inline-edit with helper note, saves edited text, shows (edited), and blocks editing others or system messages', async () => {
    const editSpy = vi.spyOn(api as unknown as Record<string, (...args: unknown[]) => unknown>, 'editRoomMessage').mockResolvedValue({
      id: 'm1',
      num: 1,
      roomId: 'r1',
      senderId: 'u1',
      sender: 'Alice',
      senderKind: 'human',
      body: 'Revised line',
      ts: '2026-12-28T01:00:00Z',
      editedAt: '2026-12-28T01:05:00Z',
    })

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    // Open More actions on own message m1.
    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    const editBtn = m1Row.find('button[data-action="edit"]')
    expect(editBtn.exists()).toBe(true)
    await editBtn.trigger('click')

    // Inline editor must tell the user edits don't notify or wake anyone.
    expect(m1Row.text()).toContain("Edits don't notify or wake anyone")
    const editor = m1Row.find('textarea.cm-edit-input')
    expect(editor.exists()).toBe(true)
    await editor.setValue('Revised line')
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()

    expect(editSpy).toHaveBeenCalledWith('r1', 'm1', 'Revised line', '')
    expect(m1Row.text()).toContain('Revised line')
    expect(m1Row.text()).toContain('(edited)')

    // Bob's message m2 and system message m3 must NOT offer Edit to Alice.
    const m2Row = w.find('[data-msg-id="m2"]')
    await m2Row.find('button[aria-label="More actions"]').trigger('click')
    expect(m2Row.find('button[data-action="edit"]').exists()).toBe(false)
    // Alice IS server owner so she CAN delete m2.
    expect(m2Row.find('button[data-action="delete"]').exists()).toBe(true)

    const m3Row = w.find('[data-msg-id="m3"]')
    expect(m3Row.find('button[aria-label="More actions"]').exists()).toBe(false)
    expect(m3Row.find('button[data-action="edit"]').exists()).toBe(false)

    w.unmount()
  })

  it('renders deleted messages as a short line with no bubble, attachments, or quoted old text', async () => {
    state.messages.r1 = [
      {
        id: 'm1',
        num: 1,
        roomId: 'r1',
        senderId: 'u1',
        sender: 'Alice',
        senderKind: 'human',
        body: '',
        ts: '2026-12-28T01:00:00Z',
        deletedAt: '2026-12-28T01:05:00Z',
      } as never,
      {
        id: 'm2',
        num: 2,
        roomId: 'r1',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Replying to that',
        ts: '2026-12-28T01:06:00Z',
        replyTo: { id: 'm1', num: 1, sender: 'Alice', senderKind: 'human', quote: '', deleted: true } as never,
      },
    ]

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const m1Row = w.find('[data-msg-id="m1"]')
    expect(m1Row.find('.cm-deleted-line').text()).toBe('Message deleted')
    expect(m1Row.find('.cm-bubble').exists()).toBe(false)
    expect(m1Row.find('button[aria-label="More actions"]').exists()).toBe(false)

    const m2Row = w.find('[data-msg-id="m2"]')
    expect(m2Row.find('.cm-quote-txt').text()).toBe('Message deleted')

    w.unmount()
  })

  it('supports pins drawer open/close, pin button, and copy link with ?room=&msg=', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })
    const pinSpy = vi.spyOn(api as unknown as Record<string, (...args: unknown[]) => unknown>, 'pinMessage').mockResolvedValue({
      roomId: 'r1',
      messageId: 'm1',
      pinnedBy: 'u1',
      pinnedByName: 'Alice',
      pinnedAt: '2026-12-28T01:10:00Z',
      message: state.messages.r1[0],
    })

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="pin"]').trigger('click')
    await flushPromises()
    expect(pinSpy).toHaveBeenCalledWith('r1', 'm1')

    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="copy-link"]').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining('?room=r1&msg=m1'))

    await w.find('button.cm-pins-btn').trigger('click')
    await flushPromises()
    expect(w.find('.cm-pins-panel').exists()).toBe(true)

    w.unmount()
  })

  it('Up-arrow in empty composer starts editing own last message and Escape cancels edit without propagating', async () => {
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const ta = w.find('textarea.cm-input')
    await ta.trigger('keydown', { key: 'ArrowUp' })
    await flushPromises()

    const editor = w.find('[data-msg-id="m1"] textarea.cm-edit-input')
    expect(editor.exists()).toBe(true)

    let docSawEscape = false
    const onDocEsc = (e: KeyboardEvent) => {
      if (e.key === 'Escape') docSawEscape = true
    }
    document.addEventListener('keydown', onDocEsc)
    await editor.trigger('keydown', { key: 'Escape' })
    await flushPromises()
    document.removeEventListener('keydown', onDocEsc)

    expect(w.find('textarea.cm-edit-input').exists()).toBe(false)
    expect(docSawEscape).toBe(false)
    w.unmount()
  })

  it('loads permalink window outside last 50 with Jump to newest, and shows identical neutral error on 404', async () => {
    vi.spyOn(api, 'listRoomPins').mockResolvedValue({ pins: [], limit: 25 })
    vi.spyOn(api, 'roomMessagesAround').mockResolvedValueOnce({
      room: { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      targetId: 'm-old',
      messages: [
        {
          id: 'm-old',
          num: 5,
          roomId: 'r1',
          senderId: 'u2',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Ancient message #5',
          ts: '2026-12-27T01:00:00Z',
        },
      ],
      hasOlder: true,
      hasNewer: true,
      changeSeq: 3,
    })

    const ok = await actions.openMessageLink('r1', 'm-old')
    expect(ok).toBe(true)
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    expect(w.text()).toContain('Ancient message #5')
    expect(w.find('.cm-jump-btn').text()).toContain('Viewing older messages')

    vi.spyOn(api, 'roomMessagesAround').mockRejectedValueOnce(Object.assign(new Error('message not found'), { status: 404 }))
    const failed = await actions.openMessageLink('r-secret', 'm-secret')
    expect(failed).toBe(false)
    await flushPromises()
    expect(w.text()).toContain('Message not found.')

    w.unmount()
  })

  it('closes the edit box cleanly when a live update confirms the edit after a dropped HTTP response', async () => {
    vi.spyOn(api, 'editRoomMessage').mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="edit"]').trigger('click')
    await m1Row.find('textarea.cm-edit-input').setValue('Saved despite drop')

    // Simulate WS message.edited arriving before/while HTTP response drops
    state.messages.r1[0] = {
      ...state.messages.r1[0],
      body: 'Saved despite drop',
      editedAt: '2026-12-28T01:06:00Z',
    }
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()

    expect(w.find('textarea.cm-edit-input').exists()).toBe(false)
    expect(m1Row.text()).toContain('Saved despite drop')
    expect(m1Row.text()).not.toContain('Failed to fetch')

    // Also handle WS arriving AFTER the fetch rejection
    vi.spyOn(api, 'editRoomMessage').mockRejectedValueOnce(new TypeError('Failed to fetch'))
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="edit"]').trigger('click')
    await m1Row.find('textarea.cm-edit-input').setValue('Saved slightly later')
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()
    expect(w.find('textarea.cm-edit-input').exists()).toBe(true)

    state.messages.r1[0] = {
      ...state.messages.r1[0],
      body: 'Saved slightly later',
      editedAt: '2026-12-28T01:07:00Z',
    }
    await flushPromises()
    expect(w.find('textarea.cm-edit-input').exists()).toBe(false)
    expect(m1Row.text()).not.toContain('Failed to fetch')

    w.unmount()
  })

  it('refuses delete while offline with offline notice and suppresses error when live delete confirms after dropped HTTP response', async () => {
    const deleteSpy = vi.spyOn(api, 'deleteRoomMessage')
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    // Case 1: offline delete shows offline notice without prompting or calling API
    state.connected = false
    state.sendError = ''
    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="delete"]').trigger('click')
    await flushPromises()
    expect(confirmSpy).not.toHaveBeenCalled()
    expect(deleteSpy).not.toHaveBeenCalled()
    expect(state.sendError).toBe(OFFLINE_SEND_NOTICE)

    // Case 2: online delete whose HTTP response drops after WS already delivered deletedAt
    state.connected = true
    state.sendError = ''
    deleteSpy.mockImplementationOnce(async () => {
      state.messages.r1[0] = {
        ...state.messages.r1[0],
        body: '',
        deletedAt: '2026-12-28T01:08:00Z',
      }
      throw new TypeError('Failed to fetch')
    })
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="delete"]').trigger('click')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    expect(deleteSpy).toHaveBeenCalledTimes(1)
    expect(state.sendError).toBe('')

    w.unmount()
  })

  it('keeps the room edit box open and preserves newer typed words when a late live update matches only the earlier failed save', async () => {
    vi.spyOn(api, 'editRoomMessage').mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="edit"]').trigger('click')
    await m1Row.find('textarea.cm-edit-input').setValue('First saved text')
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()
    expect(m1Row.text()).toContain('Failed to fetch')

    // User keeps typing newer words while the late live update for the first save arrives
    await m1Row.find('textarea.cm-edit-input').setValue('First saved text plus more')
    state.messages.r1[0] = {
      ...state.messages.r1[0],
      body: 'First saved text',
      editedAt: '2026-12-28T01:09:00Z',
    }
    await flushPromises()

    const editor = m1Row.find('textarea.cm-edit-input')
    expect(editor.exists()).toBe(true)
    expect((editor.element as HTMLTextAreaElement).value).toBe('First saved text plus more')
    expect(m1Row.text()).not.toContain('Failed to fetch')

    w.unmount()
  })

  it('F5: shows both newest saved text and user draft on 409 edit_conflict until user chooses Save mine anyway or Keep newer text', async () => {
    const phoneMsg = {
      ...state.messages.r1[0],
      body: 'Phone newer edit text',
      editedAt: '2026-12-29T12:00:00Z',
    }
    const editSpy = vi.spyOn(api, 'editRoomMessage')
      .mockRejectedValueOnce(
        Object.assign(new Error('This message was edited on another device.'), {
          status: 409,
          data: {
            error: 'This message was edited on another device.',
            code: 'edit_conflict',
            message: phoneMsg,
          },
        }),
      )
      .mockResolvedValueOnce({
        ...phoneMsg,
        body: 'PC chosen edit text',
        editedAt: '2026-12-29T12:01:00Z',
      })

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const m1Row = w.find('[data-msg-id="m1"]')
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="edit"]').trigger('click')
    await m1Row.find('textarea.cm-edit-input').setValue('PC chosen edit text')
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()

    // First call sent original expectedEditedAt ('')
    expect(editSpy).toHaveBeenNthCalledWith(1, 'r1', 'm1', 'PC chosen edit text', '')
    // Both versions MUST stay visible until the person chooses
    expect(m1Row.find('.cm-edit-conflict').exists()).toBe(true)
    expect(m1Row.find('.cm-edit-conflict-latest').text()).toContain('Phone newer edit text')
    expect((m1Row.find('textarea.cm-edit-input').element as HTMLTextAreaElement).value).toBe('PC chosen edit text')

    // Click "Save mine anyway" -> retries with Phone's editedAt and closes edit box cleanly
    await m1Row.find('button.cm-edit-use-mine').trigger('click')
    await flushPromises()

    expect(editSpy).toHaveBeenNthCalledWith(2, 'r1', 'm1', 'PC chosen edit text', '2026-12-29T12:00:00Z')
    expect(m1Row.find('textarea.cm-edit-input').exists()).toBe(false)
    expect(state.messages.r1[0].body).toBe('PC chosen edit text')

    // Second conflict: click "Keep newer text" -> closes edit box and keeps server's newest text
    const phoneMsg2 = {
      ...state.messages.r1[0],
      body: 'Phone second edit',
      editedAt: '2026-12-29T12:05:00Z',
    }
    editSpy.mockRejectedValueOnce(
      Object.assign(new Error('This message was edited on another device.'), {
        status: 409,
        data: {
          error: 'This message was edited on another device.',
          code: 'edit_conflict',
          message: phoneMsg2,
        },
      }),
    )
    await m1Row.find('button[aria-label="More actions"]').trigger('click')
    await m1Row.find('button[data-action="edit"]').trigger('click')
    await m1Row.find('textarea.cm-edit-input').setValue('PC discarded draft')
    await m1Row.find('button.cm-edit-save').trigger('click')
    await flushPromises()

    expect(m1Row.find('.cm-edit-conflict-latest').text()).toContain('Phone second edit')
    // Pressing Enter while conflict is showing must NOT fire another edit call
    const callsBeforeEnter = editSpy.mock.calls.length
    await m1Row.find('textarea.cm-edit-input').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(editSpy).toHaveBeenCalledTimes(callsBeforeEnter)
    // Clearing draft disables "Save mine anyway" and keeps conflict visible
    await m1Row.find('textarea.cm-edit-input').setValue('   ')
    await flushPromises()
    expect((m1Row.find('button.cm-edit-use-mine').element as HTMLButtonElement).disabled).toBe(true)
    expect(m1Row.find('.cm-edit-conflict').exists()).toBe(true)

    await m1Row.find('button.cm-edit-keep-newer').trigger('click')
    await flushPromises()

    expect(m1Row.find('textarea.cm-edit-input').exists()).toBe(false)
    expect(state.messages.r1[0].body).toBe('Phone second edit')
    w.unmount()
  })
})
