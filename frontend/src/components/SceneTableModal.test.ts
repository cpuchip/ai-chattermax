import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'
import SceneRoomView from './SceneRoomView.vue'
import { state, actions, applyMessageDeleteToState } from '../store'
import { api, type ApiError, type Room, type SceneDefinition, type SceneTableDetail } from '../api'
import { clearAllDeviceDrafts } from '../lib/drafts'

function makeRoom(overrides: Partial<Room> = {}): Room {
  return {
    id: 'room-1',
    serverId: 'sv-1',
    slug: 'bridge',
    name: 'Bridge',
    visibility: 'public',
    hasScene: true,
    roomKind: 'working',
    workingPaused: false,
    stops: [],
    ...overrides,
  }
}

function makeScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [{ name: 'room-base', file: '', z: 1 }],
    places: [
      { name: 'table-ideas', kind: 'table', x: 218, y: 195, w: 228, h: 310, z: 10, label: 'Ideas', open: true },
      { name: 'table-pictures', kind: 'table', x: 10, y: 268, w: 172, h: 372, z: 10, label: 'Pictures', open: false },
      { name: 'intercom', kind: 'figure', x: 1284, y: 476, w: 50, h: 238, z: 14, label: 'Intercom' },
      { name: 'kettle', kind: 'figure', x: 62, y: 545, w: 128, h: 190, z: 14, label: 'Kettle' },
      { name: 'shelf', kind: 'figure', x: 103, y: 186, w: 77, h: 44, z: 14, label: 'Shelf' },
      { name: 'chair-1', kind: 'chair', x: 353, y: 588, w: 235, h: 245, z: 24, label: 'Chair 1' },
    ],
  }
}

function makeDetail(overrides: Partial<SceneTableDetail> = {}): SceneTableDetail {
  return {
    table: { id: 'table-ideas', name: 'Ideas', open: true, itemCount: 2, noteCount: 2, faintCount: 1 },
    items: [
      {
        id: 'item-1',
        table: 'table-ideas',
        refKind: 'picture',
        refId: 'pic-1',
        addedByKind: 'human',
        addedById: 'u-alice',
        addedByName: 'Alice',
        addedAt: '2026-12-30T05:00:00Z',
        title: 'hull-sketch.png',
        fileUrl: '/api/files/pic-1',
        pictureNoteCount: 2,
      },
      {
        id: 'item-2',
        table: 'table-ideas',
        refKind: 'task',
        refId: 'task-gone',
        addedByKind: 'persona',
        addedById: 'agent-1',
        addedByName: 'Helper',
        addedAt: '2026-12-30T05:01:00Z',
        missing: true,
        missingText: 'No longer there',
      },
    ],
    notes: [
      {
        id: 'note-faint',
        table: 'table-ideas',
        text: 'Draft summary from chat',
        saidByKind: 'human',
        saidById: 'u-alice',
        saidByName: 'Alice',
        writtenByKind: 'persona',
        writtenById: 'agent-1',
        writtenByName: 'Helper',
        sourceMessage: 'msg-1',
        sourceStatus: 'edited',
        sourceExcerpt: 'Original chat message',
        state: 'faint',
        version: 1,
        at: '2026-12-30T05:02:00Z',
      },
      {
        id: 'note-firm',
        table: 'table-ideas',
        text: 'Keep buttons at 44 px',
        saidByKind: 'human',
        saidById: 'u-bob',
        saidByName: 'Bob',
        writtenByKind: 'human',
        writtenById: 'u-bob',
        writtenByName: 'Bob',
        sourceMessage: 'msg-2',
        sourceStatus: 'deleted',
        state: 'firm',
        version: 2,
        tappedBy: 'Bob',
        editedAt: '2026-12-30T05:03:00Z',
        editedByName: 'Alice',
        at: '2026-12-30T05:01:00Z',
      },
    ],
    history: {
      items: [
        {
          id: 'item-old',
          table: 'table-ideas',
          refKind: 'question',
          refId: 'card-old',
          addedByKind: 'persona',
          addedById: 'agent-1',
          addedByName: 'Helper',
          addedAt: '2026-12-30T04:00:00Z',
          removedAt: '2026-12-30T04:30:00Z',
          removedByName: 'Alice',
          title: 'Old question?',
        },
      ],
      notes: [
        {
          id: 'note-old',
          table: 'table-ideas',
          text: 'Retired note',
          saidByKind: 'human',
          saidById: 'u-alice',
          saidByName: 'Alice',
          writtenByKind: 'human',
          writtenById: 'u-alice',
          writtenByName: 'Alice',
          state: 'firm',
          version: 1,
          at: '2026-12-30T04:00:00Z',
          removedAt: '2026-12-30T04:35:00Z',
          removedByName: 'Bob',
        },
      ],
    },
    ...overrides,
  }
}

describe('SceneRoomView + SceneTableModal (Slice 2)', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      media: '',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.registry = []
    state.sceneTables = {}
    state.sceneTableLoading = {}
    state.messages['room-1'] = [
      {
        id: 'msg-1',
        roomId: 'room-1',
        senderKind: 'human',
        senderId: 'u-bob',
        sender: 'Bob',
        body: 'Keep the table list simple',
        ts: '2026-12-30T05:00:00Z',
        attachments: [{ id: 'pic-2', kind: 'image', name: 'bow.png', url: '/api/files/pic-2', mime: 'image/png', sizeBytes: 120 }],
      } as any,
    ]
    state.cards['room-1'] = [
      { id: 'card-1', roomId: 'room-1', title: 'Which sail?', state: 'open' } as any,
    ]
    state.tasks['room-1'] = [
      { id: 'task-1', roomId: 'room-1', title: 'Paint the hull', state: 'in_progress' } as any,
    ]
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      tables: [
        { id: 'table-ideas', name: 'Ideas', open: true, itemCount: 2, noteCount: 2, faintCount: 1 },
        { id: 'table-pictures', name: 'Pictures', open: false, itemCount: 0, noteCount: 0, faintCount: 0 },
      ],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
  })

  it('shows real table counts, omits decorative Intercom/Kettle/Shelf buttons, and lists table notes in remove confirmation', async () => {
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    // Open table displays live counts from server summary; dark table displays Not in use yet.
    expect(wrapper.find('[data-testid="scene-place-table-ideas"]').text()).toContain('2 items · 2 notes · 1 faint')
    expect(wrapper.find('[data-testid="scene-place-table-pictures"]').text()).toContain('Not in use yet')

    // Intercom, Kettle, Shelf are decorative and not rendered as clickable buttons.
    expect(wrapper.find('[data-testid="scene-list-intercom"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-list-kettle"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-list-shelf"]').exists()).toBe(false)

    // Remove scene dialog mentions the active items and sticky notes on the tables.
    await wrapper.find('[data-testid="scene-edit-btn"]').trigger('click')
    await wrapper.find('[data-testid="scene-editor-remove"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-editor-remove-dialog"]').text()).toContain(
      'This also deletes 2 notes and 2 things on the tables, with their history.',
    )

    wrapper.unmount()
  })

  it('opens open table overlay, refuses dark table, handles items/notes/409 confirm conflict/attribution/history', async () => {
    const detail = makeDetail()
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(detail)
    const addItemSpy = vi.spyOn(api, 'addSceneTableItem').mockResolvedValue({ item: detail.items[0] })
    const createNoteSpy = vi.spyOn(api, 'createSceneStickyNote').mockResolvedValue({ note: detail.notes[1] })
    const conflictErr = Object.assign(new Error('note changed since you saw it'), { status: 409 }) as ApiError
    const confirmSpy = vi.spyOn(api, 'confirmSceneStickyNote')
      .mockRejectedValueOnce(conflictErr)
      .mockResolvedValueOnce({ note: { ...detail.notes[0], state: 'firm', version: 2, tappedBy: 'Alice' } })

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    // Dark table does not open modal.
    await wrapper.find('[data-testid="scene-list-table-pictures"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-table-modal"]').exists()).toBe(false)

    // Open table opens modal and loads live items, missing placeholder, faint & firm notes, source badges.
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal = wrapper.find('[data-testid="scene-table-modal"]')
    expect(modal.exists()).toBe(true)
    expect(modal.text()).toContain('hull-sketch.png')
    expect(modal.text()).toContain('No longer there')
    expect(modal.text()).toContain('Faint · tap Confirm to make firm')
    expect(modal.text()).toContain('Source message was edited')
    expect(modal.text()).toContain('Source message was deleted')
    expect(modal.find('[data-testid="sticky-changed-badge"]').exists()).toBe(true)

    // Confirming faint note with stale version shows 409 review warning and refreshes table.
    await modal.find('[data-testid="sticky-confirm-note-faint"]').trigger('click')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledWith('room-1', 'table-ideas', 'note-faint', 1)
    expect(modal.find('[data-testid="table-error"]').text()).toContain('changed while you were looking')

    // Second confirm succeeds.
    await modal.find('[data-testid="sticky-confirm-note-faint"]').trigger('click')
    await flushPromises()
    expect(modal.find('[data-testid="table-info"]').text()).toContain('Note confirmed')

    // Put a task from this channel on the table by reference.
    await modal.find('[data-testid="table-add-item-toggle"]').trigger('click')
    await modal.find('[data-testid="pick-task-task-1"]').trigger('click')
    await flushPromises()
    expect(addItemSpy).toHaveBeenCalledWith('room-1', 'table-ideas', 'task', 'task-1')

    // Attributing a note to someone else requires selecting a source message.
    await modal.find('[data-testid="sticky-note-input"]').setValue('Simple wins')
    await modal.find('[data-testid="sticky-quote-toggle"]').setValue(true)
    await modal.find('form.cm-sticky-form').trigger('submit')
    expect(createNoteSpy).not.toHaveBeenCalled()
    expect(modal.find('[data-testid="table-error"]').text()).toContain('Pick a message')

    await modal.find('[data-testid="sticky-source-select"]').setValue('msg-1')
    await modal.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(createNoteSpy).toHaveBeenCalledWith(
      'room-1',
      'table-ideas',
      {
        text: 'Simple wins',
        saidByKind: 'human',
        saidById: 'u-bob',
        sourceMessage: 'msg-1',
      },
      expect.any(String),
    )

    // History view shows taken-off items and notes with who removed them.
    await modal.find('[data-testid="table-history-toggle"]').trigger('click')
    await nextTick()
    const hist = modal.find('[data-testid="table-history-view"]')
    expect(hist.text()).toContain('Old question?')
    expect(hist.text()).toContain('taken off by Alice')
    expect(hist.text()).toContain('Retired note')
    expect(hist.text()).toContain('taken off by Bob')

    // Close button dismisses modal.
    await modal.find('[data-testid="table-close-btn"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-table-modal"]').exists()).toBe(false)

    wrapper.unmount()
  })

  it('opens table full screen on phone layout (<=820px)', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width: 820px'),
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(makeDetail())
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()

    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="scene-table-modal"]').classes()).toContain('is-phone')
    expect(wrapper.find('.cm-table-sheet').classes()).toContain('is-phone')

    wrapper.unmount()
  })

  it('shows changed by Bob, First said by Alice, confirmed by Bob, and total notes/items with history in Remove scene dialog', async () => {
    const detail = makeDetail({
      notes: [
        {
          id: 'note-bob-changed',
          table: 'table-ideas',
          text: 'Alice hates blue',
          saidByKind: 'human',
          saidById: 'u-alice',
          saidByName: 'Alice',
          writtenByKind: 'persona',
          writtenById: 'agent-1',
          writtenByName: 'Helper',
          sourceMessage: 'msg-1',
          sourceStatus: 'ok',
          sourceExcerpt: 'I like blue',
          state: 'firm',
          version: 3,
          tappedBy: 'Bob',
          editedAt: '2026-12-30T05:05:00Z',
          editedByKind: 'human',
          editedById: 'u-bob',
          editedByName: 'Bob',
          at: '2026-12-30T05:01:00Z',
        },
      ],
    })
    state.roomScenes['room-1'].tableTotals = { totalNotes: 12, totalItems: 4 }
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(detail)

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    // Remove scene dialog states the exact count of notes and things including history.
    await wrapper.find('[data-testid="scene-edit-btn"]').trigger('click')
    await wrapper.find('[data-testid="scene-editor-remove"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-editor-remove-dialog"]').text()).toContain(
      'This also deletes 12 notes and 4 things on the tables, with their history.',
    )
    await wrapper.find('[data-testid="scene-editor-remove-cancel"]').trigger('click')
    await wrapper.find('[data-testid="scene-editor-close"]').trigger('click')

    // Open table and verify attribution on Alice's note changed by Bob.
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const card = wrapper.find('[data-testid="sticky-note-note-bob-changed"]')
    expect(card.find('[data-testid="sticky-changed-badge"]').text()).toBe('changed by Bob')
    expect(card.text()).toContain('First said by Alice')
    expect(card.text()).toContain('confirmed by Bob')
    expect(card.text()).toContain('Source: “I like blue”')
    expect(card.text()).not.toContain('confirmed by Alice')

    wrapper.unmount()
  })

  it('drops deleted source text and updates edited source text live in both open table and history', async () => {
    const detail = makeDetail({
      notes: [
        {
          id: 'note-live',
          table: 'table-ideas',
          text: 'Alice prefers blue',
          saidByKind: 'human',
          saidById: 'u-alice',
          saidByName: 'Alice',
          writtenByKind: 'persona',
          writtenById: 'agent-1',
          writtenByName: 'Helper',
          sourceMessage: 'msg-1',
          sourceStatus: 'ok',
          sourceExcerpt: 'I like blue',
          state: 'firm',
          version: 2,
          tappedBy: 'Alice',
          at: '2026-12-30T05:01:00Z',
        },
      ],
      history: {
        items: [],
        notes: [
          {
            id: 'note-hist',
            table: 'table-ideas',
            text: 'Earlier note from same message',
            saidByKind: 'human',
            saidById: 'u-alice',
            saidByName: 'Alice',
            writtenByKind: 'persona',
            writtenById: 'agent-1',
            writtenByName: 'Helper',
            sourceMessage: 'msg-1',
            sourceStatus: 'ok',
            sourceExcerpt: 'I like blue',
            state: 'firm',
            version: 2,
            tappedBy: 'Alice',
            at: '2026-12-30T04:50:00Z',
            removedAt: '2026-12-30T05:00:00Z',
            removedByName: 'Alice',
          },
        ],
      },
    })
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(detail)

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()

    const modal = wrapper.find('[data-testid="scene-table-modal"]')
    expect(modal.text()).toContain('Source: “I like blue”')

    // 1. Source message edited live -> open table and history both take the new text immediately.
    ;(actions as unknown as { handleHistoryForTest: (ch: string, m: any[], u?: any[], c?: boolean) => void }).handleHistoryForTest(
      'room-1',
      [],
      [{
        id: 'msg-1',
        roomId: 'room-1',
        senderKind: 'human',
        senderId: 'u-alice',
        sender: 'Alice',
        body: 'I like green now',
        ts: '2026-12-30T05:00:00Z',
        editedAt: '2026-12-30T05:10:00Z',
      }],
      true,
    )
    await nextTick()
    expect(modal.text()).toContain('Source message was edited')
    expect(modal.text()).toContain('I like green now')
    expect(modal.text()).not.toContain('I like blue')

    // Check history view reflects the edited source text too.
    await modal.find('[data-testid="table-history-toggle"]').trigger('click')
    await nextTick()
    expect(modal.find('[data-testid="table-history-view"]').text()).toContain('I like green now')
    expect(modal.find('[data-testid="table-history-view"]').text()).not.toContain('I like blue')

    // 2. Source message deleted live -> both history and open table drop the text immediately.
    applyMessageDeleteToState('room-1', 'msg-1', '2026-12-30T05:12:00Z')
    await nextTick()
    expect(modal.find('[data-testid="table-history-view"]').text()).toContain('Source message was deleted')
    expect(modal.find('[data-testid="table-history-view"]').text()).not.toContain('I like green now')

    await modal.find('[data-testid="table-history-toggle"]').trigger('click')
    await nextTick()
    expect(modal.text()).toContain('Source message was deleted')
    expect(modal.text()).not.toContain('I like green now')
    expect(modal.text()).not.toContain('I like blue')
    expect(state.sceneTables['room-1:table-ideas'].notes[0].sourceExcerpt).toBe('')
    expect(state.sceneTables['room-1:table-ideas'].history.notes[0].sourceExcerpt).toBe('')

    wrapper.unmount()
  })

  it('preserves words typed during slow submitNote/saveEdit, keeps both versions on 409, persists per-user table drafts, reuses Idempotency-Key on retry, and hides Failed to fetch', async () => {
    localStorage.clear()
    const detail = makeDetail()
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(detail)

    // 1. submitNote: late answer only clears what was sent, preserving newly typed words & changed quote choice.
    let resolveCreate!: (v: { note: any }) => void
    const createCalls: Array<{ text: string; key?: string }> = []
    vi.spyOn(api, 'createSceneStickyNote').mockImplementation((_r, _t, body, idemKey) => {
      createCalls.push({ text: body.text, key: idemKey })
      return new Promise((res) => { resolveCreate = res })
    })

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal = wrapper.find('[data-testid="scene-table-modal"]')

    const input = modal.find('[data-testid="sticky-note-input"]')
    await input.setValue('first thought')
    await modal.find('form.cm-sticky-form').trigger('submit')
    // While POST is in flight, user keeps typing and enables quote mode
    await input.setValue('first thought SECOND')
    await modal.find('[data-testid="sticky-quote-toggle"]').setValue(true)
    resolveCreate({ note: detail.notes[1] })
    await flushPromises()

    expect((input.element as HTMLTextAreaElement).value).toBe('SECOND')
    expect((modal.find('[data-testid="sticky-quote-toggle"]').element as HTMLInputElement).checked).toBe(true)

    // 3. Per-person table draft survives Close / Escape / reopen, and does not leak to another user.
    await modal.find('[data-testid="table-close-btn"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="scene-table-modal"]').exists()).toBe(false)

    // Reopen as Alice -> "SECOND" is back!
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal2 = wrapper.find('[data-testid="scene-table-modal"]')
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('SECOND')

    // Another user (Bob) must NOT see Alice's draft; switching back to Alice restores it; clearAllDeviceDrafts wipes it on sign-out.
    state.me = { id: 'u-bob', displayName: 'Bob' }
    await nextTick()
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('')
    state.me = { id: 'u-alice', displayName: 'Alice' }
    await nextTick()
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('SECOND')
    clearAllDeviceDrafts()
    state.me = { id: 'u-bob', displayName: 'Bob' }
    await nextTick()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    await nextTick()
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('')

    // 4 & 5. Lost answer (Failed to fetch) shows calm message (never "Failed to fetch") and reuses Idempotency-Key on retry;
    // changing the text rotates the Idempotency-Key.
    const idemKeys: Array<string | undefined> = []
    vi.spyOn(api, 'createSceneStickyNote').mockImplementation(async (_r, _t, _body, idemKey) => {
      idemKeys.push(idemKey)
      if (idemKeys.length === 1) throw new TypeError('Failed to fetch')
      return { note: detail.notes[1] }
    })
    await modal2.find('[data-testid="sticky-quote-toggle"]').setValue(false)
    await modal2.find('[data-testid="sticky-note-input"]').setValue('retry me')
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()

    const errTxt = modal2.find('[data-testid="table-error"]').text()
    expect(errTxt).not.toContain('Failed to fetch')
    expect(errTxt).toContain('No answer from the server. Your words are still here.')
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('retry me')

    // Retry same text -> reuses EXACT same Idempotency-Key
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(idemKeys[0]).toBeTruthy()
    expect(idemKeys[1]).toBe(idemKeys[0])

    // Submit again after success (or changed text) -> fresh Idempotency-Key
    await modal2.find('[data-testid="sticky-note-input"]').setValue('brand new text')
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(idemKeys[2]).toBeTruthy()
    expect(idemKeys[2]).not.toBe(idemKeys[0])

    // 2a. saveEdit on 409 Conflict keeps BOTH versions visible and keeps user's text in the box with updated version.
    const updatedServerNote = { ...detail.notes[1], text: 'Server newer text', version: 5, editedByName: 'Bob' }
    const conflictErr = Object.assign(new Error('note changed since you saw it'), { status: 409 }) as ApiError
    const updateSpy = vi.spyOn(api, 'updateSceneStickyNote')
      .mockRejectedValueOnce(conflictErr)
      .mockResolvedValueOnce({ note: { ...updatedServerNote, text: 'My edit words', version: 6 } })
    vi.spyOn(api, 'getSceneTable').mockResolvedValue({ ...detail, notes: [detail.notes[0], updatedServerNote] })

    await modal2.find('[data-testid="sticky-edit-note-firm"]').trigger('click')
    await modal2.find('[data-testid="sticky-edit-input"]').setValue('My edit words')
    await modal2.find('[data-testid="sticky-edit-save"]').trigger('click')
    await flushPromises()

    // Editor stays open with user's text AND shows server's newest saved text!
    expect((modal2.find('[data-testid="sticky-edit-input"]').element as HTMLTextAreaElement).value).toBe('My edit words')
    expect(modal2.find('[data-testid="sticky-edit-conflict"]').text()).toContain('Server newer text')

    // Saving again sends the updated version (5)!
    await modal2.find('[data-testid="sticky-edit-save"]').trigger('click')
    await flushPromises()
    expect(updateSpy).toHaveBeenLastCalledWith('room-1', 'table-ideas', 'note-firm', 'My edit words', 5)

    // 2b. saveEdit slow response while hand types more keeps editor open with newly typed text & bumped version.
    let resolveEdit!: (v: { note: any }) => void
    vi.spyOn(api, 'updateSceneStickyNote').mockImplementationOnce(() => new Promise((res) => { resolveEdit = res }))
    await modal2.find('[data-testid="sticky-edit-note-firm"]').trigger('click')
    await modal2.find('[data-testid="sticky-edit-input"]').setValue('first edit')
    await modal2.find('[data-testid="sticky-edit-save"]').trigger('click')
    await modal2.find('[data-testid="sticky-edit-input"]').setValue('first edit EXTRA')
    resolveEdit({ note: { ...updatedServerNote, text: 'first edit', version: 7 } })
    await flushPromises()
    expect(modal2.find('[data-testid="sticky-edit-input"]').exists()).toBe(true)
    expect((modal2.find('[data-testid="sticky-edit-input"]').element as HTMLTextAreaElement).value).toBe('first edit EXTRA')

    wrapper.unmount()
    localStorage.clear()
  })

  it('keeps the sticky note Idempotency-Key with the draft across modal close and reopen, and rotates it when text changes or after success', async () => {
    localStorage.clear()
    const detail = makeDetail()
    vi.spyOn(api, 'getSceneTable').mockResolvedValue(detail)

    const sentKeys: Array<{ text: string; key?: string }> = []
    vi.spyOn(api, 'createSceneStickyNote').mockImplementation(async (_r, _t, body, idemKey) => {
      sentKeys.push({ text: body.text, key: idemKey })
      if (sentKeys.length === 1) throw new TypeError('Failed to fetch')
      return { note: detail.notes[1] }
    })

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal1 = wrapper.find('[data-testid="scene-table-modal"]')

    // 1. Submit note -> lost response (Failed to fetch)
    await modal1.find('[data-testid="sticky-note-input"]').setValue('hold the door')
    await modal1.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(sentKeys).toHaveLength(1)
    expect(sentKeys[0].key).toBeTruthy()

    // 2. Close the table modal completely and reopen it fresh
    await modal1.find('[data-testid="table-close-btn"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="scene-table-modal"]').exists()).toBe(false)

    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal2 = wrapper.find('[data-testid="scene-table-modal"]')
    expect((modal2.find('[data-testid="sticky-note-input"]').element as HTMLTextAreaElement).value).toBe('hold the door')

    // 3. Submit again after reopen -> MUST reuse exact same Idempotency-Key so server deduplicates
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(sentKeys).toHaveLength(2)
    expect(sentKeys[1].key).toBe(sentKeys[0].key)

    // 4. After success, the stored key is cleared: submitting the same text as a new note gets a fresh key
    await modal2.find('[data-testid="sticky-note-input"]').setValue('hold the door')
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(sentKeys).toHaveLength(3)
    expect(sentKeys[2].key).toBeTruthy()
    expect(sentKeys[2].key).not.toBe(sentKeys[0].key)

    // 5. If the user closes, reopens, and edits the failed draft before retrying -> rotates key (no 409 conflict)
    vi.spyOn(api, 'createSceneStickyNote').mockImplementationOnce(async (_r, _t, body, idemKey) => {
      sentKeys.push({ text: body.text, key: idemKey })
      throw new TypeError('Failed to fetch')
    })
    await modal2.find('[data-testid="sticky-note-input"]').setValue('draft before edit')
    await modal2.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    const failedKey = sentKeys[3].key
    expect(failedKey).toBeTruthy()

    await modal2.find('[data-testid="table-close-btn"]').trigger('click')
    await nextTick()
    await wrapper.find('[data-testid="scene-list-table-ideas"]').trigger('click')
    await flushPromises()
    const modal3 = wrapper.find('[data-testid="scene-table-modal"]')
    await modal3.find('[data-testid="sticky-note-input"]').setValue('draft after edit')
    await modal3.find('form.cm-sticky-form').trigger('submit')
    await flushPromises()
    expect(sentKeys[4].key).toBeTruthy()
    expect(sentKeys[4].key).not.toBe(failedKey)

    wrapper.unmount()
    localStorage.clear()
  })
})
