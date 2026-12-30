import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { api, type TaskView } from '../api'
import { state, upsertTask } from '../store'

function makeTask(over: Partial<TaskView> = {}): TaskView {
  return {
    id: 't1',
    serverId: 's1',
    roomId: 'r1',
    rev: 1,
    kind: 'task',
    title: 'Ship the task card',
    state: 'waiting',
    waitingFor: 'promise',
    waitingSummary: 'Waiting for somebody to promise',
    goalVersion: 1,
    goal: {
      version: 1,
      outcome: 'Card appears in chat and flips on tap',
      writtenBy: { kind: 'user', id: 'u1', name: 'Alice' },
      createdAt: '2026-12-28T08:10:00Z',
      criteria: [
        { id: 'c1', position: 1, name: 'worked', text: 'Card appears in chat and flips on tap', personDecides: true, passed: false },
      ],
    },
    handinVersion: 0,
    checks: [],
    back: [
      { id: 1, actor: { kind: 'user', id: 'u1', name: 'Alice' }, event: 'created', createdAt: '2026-12-28T08:10:00Z' },
    ],
    builders: [],
    use: 'used_today',
    createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
    createdAt: '2026-12-28T08:10:00Z',
    updatedAt: '2026-12-28T08:10:00Z',
    ...over,
  }
}

describe('RoomView tasks integration', () => {
  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 'ship', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.dms = [{ id: 'dm1', kind: 'dm', otherId: 'u2', otherName: 'Bob', otherKind: 'human' }]
    state.currentDMId = ''
    state.roster = {
      r1: [
        { id: 'u1', name: 'Alice', kind: 'human' },
        { id: 'u2', name: 'Bob', kind: 'human' },
        { id: 'p1', name: 'BuilderBot', kind: 'persona' },
      ],
    }
    state.personas = []
    state.registry = []
    state.messages = {
      r1: [
        {
          id: 'm1',
          num: 7,
          roomId: 'r1',
          senderId: 'u2',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Can we make tasks show up as cards right here in chat?',
          ts: '2026-12-28T08:05:00Z',
        },
      ],
      dm1: [
        {
          id: 'dm-m1',
          dmId: 'dm1',
          senderId: 'u2',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Hello in DM',
          ts: '2026-12-28T08:05:00Z',
        },
      ],
    }
    state.tasks = { r1: [] }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('opens "Make this a task" from the message menu with exactly three questions and renders the created card in chat', async () => {
    const created = makeTask({ sourceMessageId: 'm1' })
    const createSpy = vi.spyOn(api, 'createRoomTask').mockResolvedValue(created)

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    // Open desktop More actions menu -> Make this a task.
    await w.find('button[aria-label="More actions"]').trigger('click')
    const menuItem = w.find('.cm-more-pop button[data-action="make-task"]')
    expect(menuItem.exists()).toBe(true)
    expect(menuItem.text()).toBe('Make this a task')

    // Click "Make this a task".
    await menuItem.trigger('click')
    await flushPromises()

    // Modal has strictly three questions.
    const labels = w.findAll('#make-task-form label.cm-label').map((l) => l.text())
    expect(labels).toEqual([
      '1. What',
      '2. How do we know it worked',
      '3. Who takes it (optional)',
    ])

    await w.find('#mt-what').setValue('Ship the task card')
    await w.find('#mt-how').setValue('Card appears in chat and flips on tap')
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()

    expect(createSpy).toHaveBeenCalledWith(
      'r1',
      {
        title: 'Ship the task card',
        sourceMessageId: 'm1',
        reason: undefined,
        faceLine: undefined,
        goal: {
          outcome: 'Card appears in chat and flips on tap',
          criteria: [{ name: 'worked', text: 'Card appears in chat and flips on tap', personDecides: true }],
        },
      },
      expect.any(String),
    )

    // Task card stands in chat right after message m1 and lights up once.
    const card = w.find('[data-task-id="t1"]')
    expect(card.exists()).toBe(true)
    expect(card.classes()).toContain('highlight')
    expect(card.text()).toContain('Ship the task card')
    expect(card.text()).toContain('Waiting for somebody to take it')
    w.unmount()
  })

  it('blocks self-promise with goal in MakeTaskModal and allows self-promise without goal', async () => {
    const createdNoGoal = makeTask({ goalVersion: 0, goal: undefined, waitingFor: 'goal', waitingSummary: 'Waiting for a goal' })
    const promised = {
      ...createdNoGoal,
      rev: 2,
      state: 'in_progress' as const,
      promise: { by: { kind: 'user', id: 'u1', name: 'Alice' }, text: 'Taking this on', at: '2026-12-28T08:11:00Z' },
    }
    const createSpy = vi.spyOn(api, 'createRoomTask').mockResolvedValue(createdNoGoal)
    const promiseSpy = vi.spyOn(api, 'promiseTask').mockResolvedValue(promised)

    const w = mount(RoomView, { attachTo: document.body })
    await w.find('button[aria-label="More actions"]').trigger('click')
    await w.find('.cm-more-pop button[data-action="make-task"]').trigger('click')
    await flushPromises()

    await w.find('#mt-how').setValue('It passes tests')
    await w.find('#mt-who').setValue('me')
    await flushPromises()
    expect(w.find('.cm-mt-note.warn').exists()).toBe(true)
    const submitBtn = w.find('button[form="make-task-form"]')
    expect((submitBtn.element as HTMLButtonElement).disabled).toBe(true)

    // Clear question 2 -> now allowed to take it myself.
    await w.find('#mt-how').setValue('')
    await flushPromises()
    expect((submitBtn.element as HTMLButtonElement).disabled).toBe(false)
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()

    expect(createSpy).toHaveBeenCalledTimes(1)
    expect(promiseSpy).toHaveBeenCalledWith('t1', 'Taking this on')
    w.unmount()
  })

  it('reuses the already-created task when taking it fails once in MakeTaskModal', async () => {
    const createdNoGoal = makeTask({ id: 't-retry', goalVersion: 0, goal: undefined, waitingFor: 'goal' })
    const promised = {
      ...createdNoGoal,
      rev: 2,
      state: 'in_progress' as const,
      promise: { by: { kind: 'user', id: 'u1', name: 'Alice' }, text: 'Taking this on', at: '2026-12-28T08:11:00Z' },
    }
    const createSpy = vi.spyOn(api, 'createRoomTask').mockResolvedValue(createdNoGoal)
    const promiseSpy = vi.spyOn(api, 'promiseTask')
      .mockRejectedValueOnce(new Error('network dropped'))
      .mockResolvedValueOnce(promised)

    const w = mount(RoomView, { attachTo: document.body })
    await w.find('button[aria-label="More actions"]').trigger('click')
    await w.find('.cm-more-pop button[data-action="make-task"]').trigger('click')
    await flushPromises()
    expect(w.find('#mt-what').attributes('maxlength')).toBe('160')
    await w.find('#mt-who').setValue('me')
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()
    expect(createSpy).toHaveBeenCalledTimes(1)
    expect(promiseSpy).toHaveBeenCalledTimes(1)
    expect(w.find('#make-task-form').exists()).toBe(true)

    // Retry submit: must NOT create a second task, only retry promise.
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()
    expect(createSpy).toHaveBeenCalledTimes(1)
    expect(promiseSpy).toHaveBeenCalledTimes(2)
    expect(w.find('#make-task-form').exists()).toBe(false)
    w.unmount()
  })

  it('drops tasks that return 404 when probing missing cards after reconnect', async () => {
    const gone = makeTask({ id: 't-gone', title: 'Removed offline' })
    const kept = makeTask({ id: 't-kept', title: 'Stays around' })
    state.tasks = { r1: [gone, kept] }

    vi.spyOn(api, 'listRoomTasks').mockResolvedValue({ tasks: [kept] })
    vi.spyOn(api, 'getTask').mockRejectedValue(Object.assign(new Error('task not found'), { status: 404 }))

    const { actions } = await import('../store')
    await actions.loadRoomTasks('r1')
    await flushPromises()
    expect(state.tasks.r1.map((t) => t.id)).toEqual(['t-kept'])
  })

  it('shows "Make this a task" in the phone action sheet, hides it in DMs, and merges live task.changed updates monotonically', async () => {
    // Phone action sheet (opened via a11y Message actions button).
    const wSheet = mount(RoomView, { attachTo: document.body })
    await wSheet.find('button[aria-label="Message actions"]').trigger('click')
    const sheetBtn = wSheet.find('.cm-msg-sheet button[data-action="make-task"]')
    expect(sheetBtn.exists()).toBe(true)
    expect(sheetBtn.text()).toBe('Make this a task')
    await sheetBtn.trigger('click')
    await flushPromises()
    expect(wSheet.find('#make-task-form').exists()).toBe(true)
    wSheet.unmount()

    // DMs must not offer "Make this a task".
    state.currentDMId = 'dm1'
    const wDm = mount(RoomView)
    await wDm.find('button[aria-label="More actions"]').trigger('click')
    expect(wDm.find('.cm-more-pop button[data-action="make-task"]').exists()).toBe(false)
    await wDm.find('button[aria-label="Message actions"]').trigger('click')
    expect(wDm.find('.cm-msg-sheet button[data-action="make-task"]').exists()).toBe(false)
    wDm.unmount()

    state.currentDMId = ''
    upsertTask('r1', makeTask({ rev: 2, title: 'Rev 2 title' }))
    upsertTask('r1', makeTask({ rev: 1, title: 'Stale rev 1 title' }))
    expect(state.tasks.r1[0].title).toBe('Rev 2 title')

    upsertTask('r1', makeTask({ rev: 3, title: 'Rev 3 title', state: 'finished', waitingSummary: 'Finished' }))
    const w = mount(RoomView)
    expect(w.find('[data-task-id="t1"]').text()).toContain('Rev 3 title')
    expect(w.find('[data-task-id="t1"]').text()).toContain('Finished')
    w.unmount()
  })

  it('shows a small icon before "Make this a task" and tells two agents with the same name apart by their person', async () => {
    state.registry = [
      { userId: 'u1', displayName: 'Alice', role: 'owner', personas: [] },
      { userId: 'u2', displayName: 'Bob', role: 'member', personas: [] },
    ]
    state.personas = [
      {
        id: 'p-alice',
        serverId: 's1',
        ownerUserId: 'u1',
        slug: 'helper-a',
        displayName: 'Helper',
        hostKind: 'claude',
        status: 'online',
        dmEnabled: true,
        respondPolicy: 'mentions',
        roomIds: ['r1'],
      },
      {
        id: 'p-bob',
        serverId: 's1',
        ownerUserId: 'u2',
        slug: 'helper-b',
        displayName: 'Helper',
        hostKind: 'claude',
        status: 'online',
        dmEnabled: true,
        respondPolicy: 'mentions',
        roomIds: ['r1'],
      },
    ]
    state.roster = {
      r1: [
        { id: 'u1', name: 'Alice', kind: 'user', status: 'online' },
        { id: 'u2', name: 'Bob', kind: 'user', status: 'online' },
        { id: 'p-alice', name: 'Helper', kind: 'persona', status: 'online' },
        { id: 'p-bob', name: 'Helper', kind: 'persona', status: 'online' },
      ],
    }

    const createSpy = vi.spyOn(api, 'createRoomTask').mockResolvedValue(makeTask({ id: 't-dup' }))
    const w = mount(RoomView, { attachTo: document.body })

    // Desktop menu item carries a small SVG icon
    await w.find('button[aria-label="More actions"]').trigger('click')
    expect(w.find('.cm-more-pop button[data-action="make-task"] svg.cm-menu-icon').exists()).toBe(true)

    // Phone sheet item carries a small SVG icon and opens modal
    await w.find('button[aria-label="Message actions"]').trigger('click')
    expect(w.find('.cm-msg-sheet button[data-action="make-task"] svg.cm-menu-icon').exists()).toBe(true)
    await w.find('.cm-msg-sheet button[data-action="make-task"]').trigger('click')
    await flushPromises()

    const opts = w.findAll('#mt-who option').map((o) => ({ value: o.attributes('value'), text: o.text() }))
    expect(opts.some((o) => o.text === "Ask Helper (Alice's agent)")).toBe(true)
    expect(opts.some((o) => o.text === "Ask Helper (Bob's agent)")).toBe(true)

    // Selecting Bob's agent sends Bob's persona ID
    await w.find('#mt-who').setValue('ask:persona:p-bob')
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()
    expect(createSpy).toHaveBeenCalledWith(
      'r1',
      expect.objectContaining({
        asked: { kind: 'persona', id: 'p-bob' },
      }),
      expect.any(String),
    )
    w.unmount()
  })

  it('shows a plain sentence instead of "Failed to fetch" when creating or taking a task gets no answer', async () => {
    const createdNoGoal = makeTask({ id: 't-net', goalVersion: 0, goal: undefined, waitingFor: 'goal' })
    const createSpy = vi.spyOn(api, 'createRoomTask')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(createdNoGoal)
    const promiseSpy = vi.spyOn(api, 'promiseTask')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const w = mount(RoomView, { attachTo: document.body })
    await w.find('button[aria-label="More actions"]').trigger('click')
    await w.find('.cm-more-pop button[data-action="make-task"]').trigger('click')
    await flushPromises()
    await w.find('#mt-who').setValue('me')

    // 1. Network drop on createTask -> plain honest sentence, never raw "Failed to fetch".
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()
    const err1 = w.find('.cm-err').text()
    expect(err1).not.toContain('Failed to fetch')
    expect(err1).toContain("We don't know yet whether the task was saved")
    expect(createSpy).toHaveBeenCalledTimes(1)

    // 2. Retry succeeds creating, then promiseTask gets no answer -> plain sentence, never "Failed to fetch".
    await w.find('#make-task-form').trigger('submit')
    await flushPromises()
    const err2 = w.find('.cm-err').text()
    expect(err2).not.toContain('Failed to fetch')
    expect(err2).toContain('The task was saved')
    expect(promiseSpy).toHaveBeenCalledTimes(1)
    w.unmount()
  })
})
