import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises, enableAutoUnmount } from '@vue/test-utils'
import WaitsForMeView from './WaitsForMeView.vue'
import AlertsView from './AlertsView.vue'
import QuestionCard from './QuestionCard.vue'
import Sidebar from './Sidebar.vue'
import { actions, state } from '../store'
import { loadCardDraft } from '../lib/drafts'
import { api } from '../api'
import { formatSystemNoticeForPerson } from '../lib/cardWire'

describe('Waits for me view and QuestionCard', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 'ship', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.openScope = 'server'
    state.openLoading = false
    state.openFocusCardId = ''
    state.openFocusNotice = ''
    state.notifications = []
    state.notificationsCapped = false
    state.notificationsCappedRooms = {}
    state.openBoard = {
      serverId: 's1',
      waitingCount: 1,
      waitsForYou: [
        {
          id: 'c1',
          kind: 'card',
          group: 'waits_for_you',
          serverId: 's1',
          serverName: 'Ship',
          roomId: 'r1',
          roomName: 'bridge',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: 'Pick launch time',
          needed: 'Waiting for your answer',
          state: 'open',
          waiterCount: 3,
          countsOnBadge: true,
          createdAt: '2026-12-29T00:00:00Z',
          updatedAt: '2026-12-29T00:00:00Z',
          card: {
            id: 'c1',
            serverId: 's1',
            roomId: 'r1',
            rev: 1,
            kind: 'question',
            title: 'Pick launch time',
            text: 'Morning or evening?',
            choices: ['Morning', 'Evening'],
            owner: 'Cora',
            waitingOnIds: ['u1'],
            waitingOn: [{ id: 'u1', name: 'Alice' }],
            level: 'roadblock',
            state: 'open',
            answers: [],
            disclaimer: 'A tap decides about the work.',
            createdAt: '2026-12-29T00:00:00Z',
            updatedAt: '2026-12-29T00:00:00Z',
          },
        },
      ],
      stuck: [
        {
          id: 't2',
          kind: 'task',
          group: 'stuck',
          serverId: 's1',
          serverName: 'Ship',
          roomId: 'r1',
          roomName: 'bridge',
          roomVisibility: 'public',
          roomKind: 'working',
          roomStopped: true,
          title: 'Fix radio',
          needed: 'Stuck: waiting for part',
          state: 'stuck',
          waiterCount: 0,
          countsOnBadge: false,
          createdAt: '2026-12-29T00:00:00Z',
          updatedAt: '2026-12-29T00:00:00Z',
        },
      ],
      working: [
        {
          id: 't3',
          kind: 'task',
          group: 'working',
          serverId: 's1',
          serverName: 'Ship',
          roomId: 'r1',
          roomName: 'bridge',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: 'Paint hull',
          needed: 'Being worked on by Bob',
          state: 'in_progress',
          waiterCount: 0,
          countsOnBadge: false,
          createdAt: '2026-12-29T00:00:00Z',
          updatedAt: '2026-12-29T00:00:00Z',
        },
      ],
      finishedWeek: [
        {
          id: 't4',
          kind: 'task',
          group: 'finished_week',
          serverId: 's1',
          serverName: 'Ship',
          roomId: 'r1',
          roomName: 'bridge',
          roomVisibility: 'public',
          roomKind: 'people',
          roomStopped: false,
          title: 'Clean deck',
          needed: 'Finished',
          state: 'finished',
          waiterCount: 0,
          countsOnBadge: false,
          createdAt: '2026-12-28T00:00:00Z',
          updatedAt: '2026-12-29T00:00:00Z',
        },
      ],
      generatedAt: '2026-12-29T00:10:00Z',
    }
    vi.spyOn(actions, 'loadMeOpen').mockResolvedValue()
    vi.spyOn(api, 'meOpen').mockResolvedValue(state.openBoard!)
  })

  enableAutoUnmount(afterEach)

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('renders the four groups in order with blocker counts and stopped pill', async () => {
    const w = mount(WaitsForMeView)
    await flushPromises()
    const heads = w.findAll('.cm-waits-h').map((h) => h.text())
    expect(heads[0]).toContain('Waits for you')
    expect(heads[1]).toContain('Stuck')
    expect(heads[2]).toContain('Being worked on')
    expect(heads[3]).toContain('Finished this week')
    expect(w.text()).toContain('3 others wait for this')
    expect(w.text()).toContain('Stopped')
    expect(w.text()).toContain('Morning')
    expect(w.text()).toContain('Evening')
    expect(w.text()).toContain('Later')

    // Quiet groups (Being worked on & Finished this week) have no buttons inside the row.
    const workingRow = w.find('.cm-wait-row.grp-working')
    const finishedRow = w.find('.cm-wait-row.grp-finished_week')
    expect(workingRow.findAll('button')).toHaveLength(1) // only the quiet #room text link
    expect(finishedRow.findAll('button')).toHaveLength(1)
  })

  it('uses waitingCount for the Waits for you header badge and ignores Escape while typing in a textarea', async () => {
    state.openBoard!.waitingCount = 0
    state.ui.view = 'waits'
    const w = mount(WaitsForMeView, { attachTo: document.body })
    await flushPromises()
    expect(w.find('.cm-waits-group.is-primary .cm-waits-cnt').exists()).toBe(false)

    await w.find('.cm-qcard-note-toggle').trigger('click')
    const ta = w.find('textarea')
    ta.element.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(state.ui.view).toBe('waits')
    w.unmount()
  })

  it('answers a question card inline and supports undo during pending window', async () => {
    const ansSpy = vi.spyOn(api, 'answerCard').mockResolvedValue({
      ...state.openBoard!.waitsForYou[0].card!,
      state: 'answered',
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Morning', note: 'early', at: new Date().toISOString() }],
      pendingUntil: new Date(Date.now() + 45000).toISOString(),
    })
    const undoSpy = vi.spyOn(api, 'undoCardAnswer').mockResolvedValue({
      ...state.openBoard!.waitsForYou[0].card!,
      state: 'open',
      answers: [],
    })

    const w = mount(QuestionCard, {
      props: { card: state.openBoard!.waitsForYou[0].card!, me: state.me },
    })
    await w.find('.cm-qcard-note-toggle').trigger('click')
    await w.find('textarea').setValue('early')
    await w.find('.cm-qcard-choice').trigger('click')
    await flushPromises()
    expect(ansSpy).toHaveBeenCalledWith('c1', 1, 'Morning', 'early')

    await w.setProps({
      card: {
        ...state.openBoard!.waitsForYou[0].card!,
        state: 'answered',
        answers: [{ by: 'Alice', byId: 'u1', choice: 'Morning', note: 'early', at: new Date().toISOString() }],
        pendingUntil: new Date(Date.now() + 45000).toISOString(),
      },
    })
    const undoBtn = w.find('.cm-qcard-undo')
    expect(undoBtn.exists()).toBe(true)
    await undoBtn.trigger('click')
    await flushPromises()
    expect(undoSpy).toHaveBeenCalledWith('c1', 1, expect.any(String))
  })

  it('folds card locally on Later without calling the server, and sends note-only with choice=null', async () => {
    const ansSpy = vi.spyOn(api, 'answerCard').mockResolvedValue({
      ...state.openBoard!.waitsForYou[0].card!,
      state: 'answered',
      answers: [{ by: 'Alice', byId: 'u1', choice: '', note: 'hold till Tuesday', at: new Date().toISOString() }],
    })

    const w = mount(WaitsForMeView)
    expect(w.find('.cm-qcard').exists()).toBe(true)
    await w.find('button.cm-qcard-quiet').trigger('click') // Later
    await flushPromises()
    expect(ansSpy).not.toHaveBeenCalled()
    expect(w.find('.cm-qcard').exists()).toBe(false)
    expect(w.text()).toContain('Set aside for now')
    await w.find('button.cm-wait-quiet-btn').trigger('click') // Show
    await flushPromises()
    expect(w.find('.cm-qcard').exists()).toBe(true)

    await w.find('.cm-qcard-note-toggle').trigger('click')
    await w.find('textarea').setValue('hold till Tuesday')
    await w.find('.cm-qcard-note-send').trigger('click')
    await flushPromises()
    expect(ansSpy).toHaveBeenCalledWith('c1', 1, null, 'hold till Tuesday')
  })

  it('MUST A: updates bell unreadCount immediately on answer and undo without touching unrelated alerts', async () => {
    state.notifications = [
      { id: 'n1', kind: 'decision_card', serverId: 's1', roomId: 'r1', roomName: 'ops', cardId: 'c1', cardTitle: 'Ship tonight?', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z' },
      { id: 'n2', kind: 'mention', serverId: 's1', roomId: 'r1', roomName: 'ops', messageId: 'm9', from: 'Bob', snippet: '@Alice check this', createdAt: '2026-12-29T00:01:00Z' },
    ]
    expect(actions.unreadCount()).toBe(2)
    vi.spyOn(api, 'answerCard').mockResolvedValue({
      ...state.openBoard!.waitsForYou[0].card!,
      state: 'answered',
      answers: [{ by: 'Alice', byId: 'u1', choice: 'Morning', at: new Date().toISOString() }],
      pendingUntil: new Date(Date.now() + 45000).toISOString(),
    })
    vi.spyOn(api, 'undoCardAnswer').mockResolvedValue({
      ...state.openBoard!.waitsForYou[0].card!,
      state: 'open',
      answers: [],
    })
    vi.spyOn(api, 'notifications').mockImplementation(async () => state.notifications.map((n) => ({ ...n })))

    await actions.answerCard('c1', 1, 'Morning', '')
    expect(actions.unreadCount()).toBe(1)
    expect(state.notifications.find((n) => n.id === 'n1')?.readAt).toBeTruthy()
    expect(state.notifications.find((n) => n.id === 'n2')?.readAt).toBeFalsy()

    await actions.undoCardAnswer('c1', 1)
    expect(actions.unreadCount()).toBe(2)
    expect(state.notifications.find((n) => n.id === 'n1')?.readAt).toBeFalsy()
  })

  it('MUST B: decision alert opens Waits for me, switches to All for another server, focuses card, or reports when gone', async () => {
    vi.mocked(actions.loadMeOpen).mockRestore()
    state.servers = [
      { id: 's1', slug: 's1', name: 'One', ownerUserId: 'u1' },
      { id: 's2', slug: 's2', name: 'Two', ownerUserId: 'u1' },
    ]
    state.currentServerId = 's1'
    state.openScope = 'server'
    vi.spyOn(api, 'readNotifications').mockResolvedValue(undefined)
    const cardTwo = {
      id: 'c2',
      kind: 'card' as const,
      serverId: 's2',
      serverName: 'Two',
      roomId: 'r2',
      roomName: 'secret',
      roomVisibility: 'private',
      roomKind: 'people',
      roomStopped: false,
      title: 'Other server question?',
      needed: 'Waiting for your answer',
      who: 'Cora',
      state: 'open',
      group: 'waits_for_you' as const,
      waiterCount: 0,
      countsOnBadge: true,
      createdAt: '2026-12-29T00:00:00Z',
      updatedAt: '2026-12-29T00:00:00Z',
      card: {
        id: 'c2', serverId: 's2', roomId: 'r2', rev: 1, kind: 'question' as const, title: 'Other server question?',
        text: '', choices: ['Yes', 'No'], owner: 'Cora', waitingOnIds: ['u1'], waitingOn: [{ id: 'u1', name: 'Alice' }],
        level: 'normal' as const, disclaimer: '', state: 'open' as const, answers: [], createdAt: '2026-12-29T00:00:00Z', updatedAt: '2026-12-29T00:00:00Z',
      },
    }
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: '', waitingCount: 1, waitsForYou: [cardTwo], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T00:00:00Z',
    })

    await actions.openNotification({
      id: 'n-other', kind: 'decision_card', serverId: 's2', roomId: 'r2', roomName: 'secret',
      roomVisibility: 'private', cardId: 'c2', cardTitle: 'Other server question?', messageId: '',
      from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z',
    })
    expect(state.ui.view).toBe('waits')
    expect(state.openScope).toBe('all')

    const w = mount(WaitsForMeView, { attachTo: document.body })
    await flushPromises()
    expect(w.find('.cm-wait-row[data-card-id="c2"].is-focused').exists()).toBe(true)
    w.unmount()

    // Twin: gone card shows one-sentence notice.
    vi.spyOn(api, 'meOpen').mockResolvedValue({
      serverId: '', waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T00:00:00Z',
    })
    await actions.openNotification({
      id: 'n-gone', kind: 'decision_card', serverId: 's1', roomId: 'r1', roomName: 'ops',
      cardId: 'c-missing', cardTitle: 'Gone?', messageId: '',
      from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z',
    })
    const wGone = mount(WaitsForMeView)
    await flushPromises()
    expect(wGone.find('.cm-waits-notice').text()).toBe('That question is no longer waiting for you.')
    wGone.unmount()
  })

  it('MUST C and Alerts S1/S2: draws friendly card-answered line and alert title + lock icon', async () => {
    const raw = 'Card answered: "Ship tonight?" (card 11111111-2222-3333-4444-555555555555). Use chattermax_card_read to read the answers.'
    expect(formatSystemNoticeForPerson({ body: raw, humanBody: 'Alice answered: Ship tonight?' })).toBe('Alice answered: Ship tonight?')
    expect(formatSystemNoticeForPerson({ body: raw })).toBe('Answered: Ship tonight?')
    expect(formatSystemNoticeForPerson({ body: raw })).not.toContain('chattermax_card_read')
    expect(formatSystemNoticeForPerson({ body: 'Room paused by Alice.' })).toBe('Room paused by Alice.')

    state.notifications = [
      { id: 'n-priv', kind: 'decision_card', serverId: 's1', roomId: 'r2', roomName: 'vault', roomVisibility: 'private', cardId: 'c2', cardTitle: 'Lock the hatch?', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z' },
      { id: 'n-pub', kind: 'decision_card', serverId: 's1', roomId: 'r1', roomName: 'ops', roomVisibility: 'public', cardId: 'c3', cardTitle: '', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z' },
    ]
    const w = mount(AlertsView)
    const rows = w.findAll('.cm-alert')
    expect(rows[0].text()).toContain('Lock the hatch?')
    expect(rows[0].text()).toContain('🔒 vault')
    expect(rows[1].text()).toContain('A decision is waiting for you')
    expect(rows[1].text()).toContain('# ops')
    w.unmount()
  })

  it('openAlerts refreshes notifications so live-pushed decision_card alerts get fresh cardTitle', async () => {
    state.notifications = [
      { id: 'n-live', kind: 'decision_card', serverId: 's1', roomId: 'r1', roomName: 'ops', cardId: 'c9', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z' },
    ]
    const nSpy = vi.spyOn(api, 'notifications').mockResolvedValue([
      { id: 'n-live', kind: 'decision_card', serverId: 's1', roomId: 'r1', roomName: 'ops', cardId: 'c9', cardTitle: 'Fresh live title?', messageId: '', from: 'Chattermax', snippet: 'A decision is waiting for you', createdAt: '2026-12-29T00:00:00Z' },
    ])

    actions.openAlerts()
    await flushPromises()
    expect(nSpy).toHaveBeenCalledTimes(1)
    expect(state.ui.view).toBe('alerts')
    expect(state.notifications[0].cardTitle).toBe('Fresh live title?')
  })

  it('keeps total waiting badge across servers and shows other-server empty prompt with Show all', async () => {
    vi.mocked(actions.loadMeOpen).mockRestore()
    state.servers = [
      { id: 's1', slug: 'alice', name: 'Alice Home', ownerUserId: 'u1' },
      { id: 's2', slug: 'bob', name: 'Bob Ship', ownerUserId: 'u2' },
    ]
    state.currentServerId = 's1'
    state.openScope = 'server'
    state.openBoard = null
    state.openAllWaitingCount = 0

    const emptyBoard = {
      serverId: 's1', waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T00:00:00Z',
    }
    const otherBoard = {
      serverId: '', waitingCount: 7, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T00:00:00Z',
    }
    const meOpenSpy = vi.spyOn(api, 'meOpen').mockImplementation(async (serverId?: string) => {
      return serverId === 's1' ? emptyBoard : otherBoard
    })

    await actions.loadMeOpen('server')
    await flushPromises()

    // 1. Menu badge always counts all servers even while filtered to s1.
    const wSide = mount(Sidebar)
    const badge = wSide.find('.cm-waits-nav .cm-room-calls-badge')
    expect(badge.exists()).toBe(true)
    expect(badge.text()).toBe('7')
    expect(badge.attributes('aria-label')).toBe('7 waiting for you')

    // 2. Completely empty on this server, 7 waiting on other servers.
    const wEmpty = mount(WaitsForMeView)
    await flushPromises()
    expect(wEmpty.text()).toContain('Nothing on this server. 7 wait for you on other servers.')
    expect(wEmpty.text()).not.toContain('Nothing is waiting for you right now.')
    const showAllBtn = wEmpty.find('button.cm-waits-show-all')
    expect(showAllBtn.exists()).toBe(true)
    expect(showAllBtn.text()).toBe('Show all')

    // Clicking Show all switches scope to all and reloads without serverId.
    await showAllBtn.trigger('click')
    await flushPromises()
    expect(state.openScope).toBe('all')
    expect(meOpenSpy).toHaveBeenCalledWith(undefined)

    // 3. Back on s1 with 1 non-waiting item ("Being worked on"), 0 waiting on s1, 7 on other servers.
    state.openScope = 'server'
    meOpenSpy.mockImplementation(async (serverId?: string) => {
      if (serverId === 's1') {
        return {
          serverId: 's1',
          waitingCount: 0,
          waitsForYou: [],
          stuck: [],
          working: [
            {
              id: 't-local', kind: 'task', group: 'working', serverId: 's1', serverName: 'Alice Home',
              roomId: 'r1', roomName: 'general', roomVisibility: 'public', roomKind: 'people', roomStopped: false,
              title: 'Local task', needed: 'Working', state: 'in_progress', waiterCount: 0, countsOnBadge: false,
              createdAt: '2026-12-29T00:00:00Z', updatedAt: '2026-12-29T00:00:00Z',
            },
          ],
          finishedWeek: [],
          generatedAt: '2026-12-29T00:00:00Z',
        }
      }
      return otherBoard
    })
    await actions.loadMeOpen('server')
    const wPartial = mount(WaitsForMeView)
    await flushPromises()
    expect(wPartial.find('.cm-waits-group.is-primary').text()).toContain('Nothing on this server. 7 wait for you on other servers.')
    expect(wPartial.find('.cm-waits-group.is-primary button.cm-waits-show-all').exists()).toBe(true)

    // 4. Twin: really nothing waits anywhere -> plain sentence, no Show all button, no badge.
    meOpenSpy.mockImplementation(async (serverId?: string) => ({
      serverId: serverId ?? '', waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '2026-12-29T00:00:00Z',
    }))
    await actions.loadMeOpen('server')
    await flushPromises()
    expect(wSide.find('.cm-waits-nav .cm-room-calls-badge').exists()).toBe(false)
    const wNone = mount(WaitsForMeView)
    await flushPromises()
    expect(wNone.text()).toContain('Nothing is waiting for you right now.')
    expect(wNone.find('button.cm-waits-show-all').exists()).toBe(false)
  })

  it('clears stale network error banner when live card update confirms the user already answered', async () => {
    const baseCard = {
      id: 'c-drop-err',
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'question',
      title: 'Drop response',
      text: 'Ship it or hold?',
      choices: ['Ship it', 'Hold'],
      owner: 'Cora',
      waitingOnIds: ['u1'],
      waitingOn: [{ id: 'u1', name: 'Alice' }],
      level: 'needs_answer',
      state: 'open',
      answers: [] as Array<{ byId: string; by: string; choice: string; note?: string; at: string }>,
      disclaimer: 'A tap decides about the work.',
      createdAt: '2026-12-29T00:00:00Z',
      updatedAt: '2026-12-29T00:00:00Z',
    }
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(new Error('Failed to fetch'))
    const w = mount(QuestionCard, {
      props: { card: baseCard, me: state.me },
    })
    await flushPromises()

    await w.find('.cm-qcard-choice').trigger('click')
    await flushPromises()
    expect(w.find('.cm-qcard-err').text()).toContain('Failed to fetch')

    // Server had committed and WS delivers the updated card with Alice's answer.
    await w.setProps({
      card: {
        ...baseCard,
        answers: [{ byId: 'u1', by: 'Alice', choice: 'Ship it', at: '2026-12-29T00:05:00Z' }],
        pendingUntil: new Date(Date.now() + 60_000).toISOString(),
      },
    })
    await flushPromises()

    expect(w.find('.cm-qcard-answered').exists()).toBe(true)
    expect(w.find('.cm-qcard-err').exists()).toBe(false)
    w.unmount()
  })

  it('keeps local note draft intact when 409 answer_changed updates the live card prop during conflict', async () => {
    const baseCard = {
      id: 'c-conflict-draft',
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'question',
      title: 'Conflict draft',
      text: 'Ship it or hold?',
      choices: ['Ship it', 'Hold'],
      owner: 'Cora',
      waitingOnIds: ['u1'],
      waitingOn: [{ id: 'u1', name: 'Alice' }],
      level: 'needs_answer',
      state: 'open',
      answers: [] as Array<{ byId: string; by: string; choice: string; note?: string; at: string }>,
      disclaimer: 'A tap decides about the work.',
      createdAt: '2026-12-29T00:00:00Z',
      updatedAt: '2026-12-29T00:00:00Z',
    }
    const freshCard = {
      ...baseCard,
      rev: 2,
      answers: [{ byId: 'u1', by: 'Alice', choice: 'Hold', at: '2026-12-29T00:06:00Z' }],
      pendingUntil: new Date(Date.now() + 60_000).toISOString(),
    }
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(
      Object.assign(new Error('answer changed'), { status: 409, data: { code: 'answer_changed', card: freshCard } }),
    )
    const w = mount(QuestionCard, {
      props: { card: baseCard, me: state.me },
    })
    await flushPromises()

    await w.find('.cm-qcard-note-toggle').trigger('click')
    await w.find('.cm-qcard-note-input').setValue('Keep my typed reason')
    expect(loadCardDraft('u1', 'c-conflict-draft')).toBe('Keep my typed reason')
    await w.find('.cm-qcard-choice').trigger('click')
    await flushPromises()

    // Parent updates card prop with freshCard from 409 conflict
    await w.setProps({ card: freshCard })
    await flushPromises()

    expect(w.find('.cm-qcard-conflict').exists()).toBe(true)
    expect(loadCardDraft('u1', 'c-conflict-draft')).toBe('Keep my typed reason')
    w.unmount()
  })

  it('preserves a different typed note in QuestionCard when another device answers or late save confirms older note', async () => {
    const baseCard = {
      id: 'c-other-device-note',
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'question',
      title: 'Other device note',
      text: 'Ship it or hold?',
      choices: ['Ship it', 'Hold'],
      owner: 'Cora',
      waitingOnIds: ['u1'],
      waitingOn: [{ id: 'u1', name: 'Alice' }],
      level: 'needs_answer',
      state: 'open',
      answers: [] as Array<{ byId: string; by: string; choice: string; note?: string; at: string }>,
      disclaimer: 'A tap decides about the work.',
      createdAt: '2026-12-29T00:00:00Z',
      updatedAt: '2026-12-29T00:00:00Z',
    }
    vi.spyOn(api, 'answerCard').mockRejectedValueOnce(new Error('Failed to fetch'))
    const w = mount(QuestionCard, {
      props: { card: baseCard, me: state.me },
    })
    await flushPromises()

    // User opens note, types a note, clicks Ship it -> HTTP response drops
    await w.find('.cm-qcard-note-toggle').trigger('click')
    await w.find('.cm-qcard-note-input').setValue('First note')
    await w.find('.cm-qcard-choice').trigger('click')
    await flushPromises()
    expect(w.find('.cm-qcard-err').text()).toContain('Failed to fetch')

    // User keeps typing a longer note while the live answer arrives with only the older note (or from phone)
    await w.find('.cm-qcard-note-input').setValue('First note plus extra detail')
    expect(loadCardDraft('u1', 'c-other-device-note')).toBe('First note plus extra detail')

    await w.setProps({
      card: {
        ...baseCard,
        rev: 2,
        answers: [{ byId: 'u1', by: 'Alice', choice: 'Ship it', note: 'First note', at: '2026-12-29T00:07:00Z' }],
        pendingUntil: new Date(Date.now() + 60_000).toISOString(),
      },
    })
    await flushPromises()

    // Stale error clears, but the newer typed note must NOT be wiped
    expect(w.find('.cm-qcard-err').exists()).toBe(false)
    expect(loadCardDraft('u1', 'c-other-device-note')).toBe('First note plus extra detail')
    w.unmount()
  })

  it('keeps an unfinished PC note as a draft when phone answers and closes the card, and brings it back on Undo', async () => {
    const openCard = {
      id: 'c-phone-close',
      serverId: 's1',
      roomId: 'r1',
      rev: 1,
      kind: 'question',
      title: 'Phone close while typing',
      text: 'Deploy tonight?',
      choices: ['Yes', 'Wait'],
      owner: 'Cora',
      waitingOnIds: ['u1'],
      waitingOn: [{ id: 'u1', name: 'Alice' }],
      level: 'needs_answer',
      state: 'open' as const,
      answers: [] as Array<{ byId: string; by: string; choice: string; note?: string; at: string }>,
      disclaimer: 'A tap decides about the work.',
      createdAt: '2026-12-29T00:00:00Z',
      updatedAt: '2026-12-29T00:00:00Z',
    }
    const w = mount(QuestionCard, {
      props: { card: openCard, me: state.me },
    })
    await flushPromises()

    // Alice starts writing a careful note on PC
    await w.find('.cm-qcard-note-toggle').trigger('click')
    await w.find('.cm-qcard-note-input').setValue('Hold until port seal passes pressure check')
    expect(loadCardDraft('u1', 'c-phone-close')).toBe('Hold until port seal passes pressure check')

    // Phone answers the card (with no note), closing the card into 'answered' with 60s Undo window
    const answeredCard = {
      ...openCard,
      rev: 2,
      state: 'answered' as const,
      answers: [{ byId: 'u1', by: 'Alice', choice: 'Yes', note: '', at: '2026-12-29T00:10:00Z' }],
      pendingUntil: new Date(Date.now() + 60_000).toISOString(),
    }
    await w.setProps({ card: answeredCard })
    await flushPromises()

    // Unfinished words MUST stay saved as a draft while Undo is possible
    expect(loadCardDraft('u1', 'c-phone-close')).toBe('Hold until port seal passes pressure check')

    // Alice clicks Undo (card returns to 'open' with no answer) -> unfinished words come right back!
    await w.setProps({
      card: {
        ...openCard,
        rev: 3,
        state: 'open' as const,
        answers: [],
        pendingUntil: undefined,
      },
    })
    await flushPromises()

    const restoredInput = w.find('.cm-qcard-note-input')
    expect(restoredInput.exists()).toBe(true)
    expect((restoredInput.element as HTMLTextAreaElement).value).toBe('Hold until port seal passes pressure check')
    w.unmount()
  })

  it('keeps the Waits for me header non-shrinking and opaque above the scrolling body on phone', async () => {
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    const mainRule = /\.cm-main\s*\{([^}]*)\}/.exec(shipCss)?.[1] ?? ''
    const roomheadRule = /\.cm-roomhead\s*\{([^}]*)\}/.exec(shipCss)?.[1] ?? ''
    const waitsHeadRule = /\.cm-waits-head\s*\{([^}]*)\}/.exec(shipCss)?.[1] ?? ''
    const msgsRule = /\.cm-msgs\s*\{([^}]*)\}/.exec(shipCss)?.[1] ?? ''
    const waitsBodyRule = /\.cm-waits-body\s*\{([^}]*)\}/.exec(shipCss)?.[1] ?? ''

    expect(mainRule).toMatch(/min-height:\s*0/)
    expect(roomheadRule).toMatch(/flex:\s*none|flex-shrink:\s*0/)
    expect(waitsHeadRule).toMatch(/flex:\s*none|flex-shrink:\s*0/)
    expect(waitsHeadRule).toMatch(/background:\s*var\(--ship-navy-header\)/)
    expect(waitsHeadRule).toMatch(/z-index:\s*\d+/)
    expect(msgsRule).toMatch(/min-height:\s*0/)
    expect(waitsBodyRule).toMatch(/min-height:\s*0/)
  })
})
