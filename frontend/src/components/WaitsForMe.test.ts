import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import WaitsForMeView from './WaitsForMeView.vue'
import QuestionCard from './QuestionCard.vue'
import { actions, state } from '../store'
import { api } from '../api'

describe('Waits for me view and QuestionCard', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.servers = [{ id: 's1', slug: 'ship', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.openScope = 'server'
    state.openLoading = false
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
    expect(undoSpy).toHaveBeenCalledWith('c1', 1)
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
})
