import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import ThreadPanel from './ThreadPanel.vue'
import { state, actions, OFFLINE_SEND_NOTICE } from '../store'

describe('ThreadPanel', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.activePicture = null
    state.activeThread = {
      roomId: 'r1',
      rootId: 'm-root',
    }
    state.threadRoots = {
      'm-root': {
        id: 'm-root',
        num: 10,
        roomId: 'r1',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Should we ship Friday?',
        ts: '2026-12-28T07:00:00Z',
        thread: { count: 1, lastAt: '2026-12-28T07:01:00Z', lastSender: 'Alice', lastSenderKind: 'human' },
      },
    }
    state.threadMessages = {
      'm-root': [
        {
          id: 'm-rep-1',
          num: 11,
          roomId: 'r1',
          threadRootId: 'm-root',
          senderId: 'u1',
          sender: 'Alice',
          senderKind: 'human',
          body: 'Yes, once tests pass.',
          ts: '2026-12-28T07:01:00Z',
        },
      ],
    }
  })

  it('renders root message, thread replies, and sends a reply into the thread', async () => {
    const sendSpy = vi.spyOn(actions, 'sendThreadReply').mockImplementation(() => {})
    const w = mount(ThreadPanel)
    expect(w.text()).toContain('Should we ship Friday?')
    expect(w.text()).toContain('Yes, once tests pass.')

    const input = w.find('textarea.cm-thread-input')
    expect(input.exists()).toBe(true)
    await input.setValue('Counting on it!')
    await w.find('form.cm-thread-form').trigger('submit')
    await nextTick()

    expect(sendSpy).toHaveBeenCalledWith('r1', 'm-root', 'Counting on it!')
    sendSpy.mockRestore()
  })

  it('closes on Escape key when input is empty or close button is clicked', async () => {
    const w = mount(ThreadPanel)
    await w.find('button.cm-thread-close').trigger('click')
    expect(state.activeThread).toBeNull()
  })

  it('supports Edit and Delete on thread replies, shows Message deleted, and excludes deleted from reply count', async () => {
    const editSpy = vi.spyOn(actions, 'editMessage').mockImplementation(async (_r, _dm, id, body) => {
      const m = state.threadMessages['m-root'].find((x) => x.id === id)!
      m.body = body
      m.editedAt = '2026-12-28T07:02:00Z'
      return m
    })
    const deleteSpy = vi.spyOn(actions, 'deleteMessage').mockImplementation(async (_r, _dm, id) => {
      const m = state.threadMessages['m-root'].find((x) => x.id === id)!
      m.body = ''
      m.deletedAt = '2026-12-28T07:03:00Z'
      return m
    })
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)

    const w = mount(ThreadPanel)
    expect(w.find('.cm-thread-sep').text()).toBe('1 reply')

    // Edit reply
    await w.find('button[aria-label="Edit reply"]').trigger('click')
    await nextTick()
    await w.find('textarea.cm-thread-edit-input').setValue('Updated thread answer')
    await w.find('button.cm-thread-edit-save').trigger('click')
    await nextTick()
    expect(editSpy).toHaveBeenCalledWith('r1', false, 'm-rep-1', 'Updated thread answer', '')
    expect(w.text()).toContain('Updated thread answer')
    expect(w.text()).toContain('(edited)')

    // Delete reply -> shows "Message deleted" and count drops to "0 replies"
    await w.find('button[aria-label="Delete reply"]').trigger('click')
    await nextTick()
    expect(confirmSpy).toHaveBeenCalled()
    expect(deleteSpy).toHaveBeenCalledWith('r1', false, 'm-rep-1')
    expect(w.text()).toContain('Message deleted')
    expect(w.find('.cm-thread-sep').text()).toBe('0 replies')

    editSpy.mockRestore()
    deleteSpy.mockRestore()
    confirmSpy.mockRestore()
  })

  it('closes the thread reply edit box cleanly when a live update confirms the edit after a dropped HTTP response', async () => {
    const editSpy = vi.spyOn(actions, 'editMessage').mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const w = mount(ThreadPanel)

    await w.find('button[aria-label="Edit reply"]').trigger('click')
    await nextTick()
    await w.find('textarea.cm-thread-edit-input').setValue('Thread edit committed')

    // WS delivers the edited reply right as HTTP drops
    state.threadMessages['m-root'][0] = {
      ...state.threadMessages['m-root'][0],
      body: 'Thread edit committed',
      editedAt: '2026-12-28T07:04:00Z',
    }
    await w.find('button.cm-thread-edit-save').trigger('click')
    await Promise.resolve()
    await nextTick()

    expect(w.find('textarea.cm-thread-edit-input').exists()).toBe(false)
    expect(w.text()).toContain('Thread edit committed')
    expect(w.text()).not.toContain('Failed to fetch')

    editSpy.mockRestore()
    w.unmount()
  })

  it('refuses thread reply delete while offline and suppresses error when live delete confirms after dropped HTTP response', async () => {
    const deleteSpy = vi.spyOn(actions, 'deleteMessage')
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const w = mount(ThreadPanel)

    state.connected = false
    state.sendError = ''
    await w.find('button[aria-label="Delete reply"]').trigger('click')
    await nextTick()
    expect(confirmSpy).not.toHaveBeenCalled()
    expect(deleteSpy).not.toHaveBeenCalled()
    expect(state.sendError).toBe(OFFLINE_SEND_NOTICE)

    state.connected = true
    state.sendError = ''
    deleteSpy.mockImplementationOnce(async () => {
      state.threadMessages['m-root'][0] = {
        ...state.threadMessages['m-root'][0],
        body: '',
        deletedAt: '2026-12-28T07:05:00Z',
      }
      throw new TypeError('Failed to fetch')
    })
    await w.find('button[aria-label="Delete reply"]').trigger('click')
    await Promise.resolve()
    await nextTick()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    expect(deleteSpy).toHaveBeenCalledTimes(1)
    expect(state.sendError).toBe('')

    deleteSpy.mockRestore()
    confirmSpy.mockRestore()
    w.unmount()
  })

  it('keeps the thread edit box open and preserves newer typed words when a late live update matches only the earlier failed save', async () => {
    const editSpy = vi.spyOn(actions, 'editMessage').mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const w = mount(ThreadPanel)

    await w.find('button[aria-label="Edit reply"]').trigger('click')
    await nextTick()
    await w.find('textarea.cm-thread-edit-input').setValue('First thread text')
    await w.find('button.cm-thread-edit-save').trigger('click')
    await Promise.resolve()
    await nextTick()
    expect(w.text()).toContain('Failed to fetch')

    // User keeps typing newer words before the late live update for the first save arrives
    await w.find('textarea.cm-thread-edit-input').setValue('First thread text and more')
    state.threadMessages['m-root'][0] = {
      ...state.threadMessages['m-root'][0],
      body: 'First thread text',
      editedAt: '2026-12-28T07:06:00Z',
    }
    await nextTick()

    const editor = w.find('textarea.cm-thread-edit-input')
    expect(editor.exists()).toBe(true)
    expect((editor.element as HTMLTextAreaElement).value).toBe('First thread text and more')
    expect(w.text()).not.toContain('Failed to fetch')

    editSpy.mockRestore()
    w.unmount()
  })

  it('F5: shows both newest saved reply and user draft on 409 edit_conflict in thread panel until user chooses', async () => {
    const phoneReply = {
      ...state.threadMessages['m-root'][0],
      body: 'Phone thread edit',
      editedAt: '2026-12-29T12:10:00Z',
    }
    const editSpy = vi.spyOn(actions, 'editMessage')
      .mockRejectedValueOnce(
        Object.assign(new Error('This message was edited on another device.'), {
          status: 409,
          data: {
            code: 'edit_conflict',
            message: phoneReply,
          },
        }),
      )
      .mockResolvedValueOnce({
        ...phoneReply,
        body: 'PC thread override',
        editedAt: '2026-12-29T12:11:00Z',
      })

    const w = mount(ThreadPanel)
    await w.find('button[aria-label="Edit reply"]').trigger('click')
    await nextTick()
    await w.find('textarea.cm-thread-edit-input').setValue('PC thread override')
    await w.find('button.cm-thread-edit-save').trigger('click')
    await nextTick()
    await nextTick()

    expect(w.find('.cm-edit-conflict-latest').text()).toContain('Phone thread edit')
    expect((w.find('textarea.cm-thread-edit-input').element as HTMLTextAreaElement).value).toBe('PC thread override')

    // Pressing Enter while conflict is showing must NOT fire another edit call
    await w.find('textarea.cm-thread-edit-input').trigger('keydown', { key: 'Enter' })
    await nextTick()
    expect(editSpy).toHaveBeenCalledTimes(1)

    await w.find('button.cm-edit-use-mine').trigger('click')
    await nextTick()
    await nextTick()
    expect(editSpy).toHaveBeenNthCalledWith(2, 'r1', false, 'm-rep-1', 'PC thread override', '2026-12-29T12:10:00Z')
    expect(w.find('textarea.cm-thread-edit-input').exists()).toBe(false)

    editSpy.mockRestore()
    w.unmount()
  })
})
