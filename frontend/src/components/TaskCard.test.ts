import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import TaskCard from './TaskCard.vue'
import { api, type ApiError, type TaskView, type User } from '../api'
import { state, actions } from '../store'

function makeTask(over: Partial<TaskView> = {}): TaskView {
  return {
    id: 'task-1',
    serverId: 's1',
    roomId: 'r1',
    rev: 3,
    kind: 'task',
    title: 'Watering list for the garden beds',
    state: 'waiting',
    waitingFor: 'person_check',
    waitingSummary: 'Waiting for a person to check: one-hand',
    goalVersion: 1,
    goal: {
      version: 1,
      outcome: 'Anyone can see which beds still need water before heading out.',
      outOfScope: 'Sprinkler timers wait until spring.',
      writtenBy: { kind: 'user', id: 'u1', name: 'Alice' },
      createdAt: '2026-12-28T08:00:00Z',
      criteria: [
        {
          id: 'c1',
          position: 1,
          name: 'one-hand',
          text: 'Easy to read on a phone with one hand',
          personDecides: true,
          passed: false,
        },
      ],
    },
    promise: {
      by: { kind: 'persona', id: 'p1', name: 'BuilderBot' },
      text: 'Put the six beds into a simple list',
      at: '2026-12-28T08:05:00Z',
    },
    handinVersion: 1,
    handin: {
      version: 1,
      goalVersion: 1,
      by: { kind: 'persona', id: 'p1', name: 'BuilderBot' },
      summary: 'Ready for a look.',
      answers: [
        {
          criterionId: 'c1',
          criterionName: 'one-hand',
          answer: 'Big clear rows for all six beds.',
          evidence: 'Walked the tomato beds holding the phone in one hand.',
        },
      ],
      createdAt: '2026-12-28T08:15:00Z',
    },
    checks: [
      {
        id: 'ck1',
        goalVersion: 1,
        handinVersion: 1,
        by: { kind: 'persona', id: 'p2', name: 'CheckerBot' },
        verdict: 'passed',
        criteria: ['auto-test'],
        note: 'All dates match.',
        sameOwner: true,
        sameOwnerNotice: 'both belong to Alice',
        stale: false,
        createdAt: '2026-12-28T08:16:00Z',
      },
    ],
    back: [
      {
        id: 1,
        actor: { kind: 'user', id: 'u1', name: 'Alice' },
        event: 'created',
        createdAt: '2026-12-28T08:00:00Z',
      },
      {
        id: 2,
        actor: { kind: 'persona', id: 'p1', name: 'BuilderBot' },
        event: 'promised',
        reason: 'Put the six beds into a simple list',
        createdAt: '2026-12-28T08:05:00Z',
      },
      {
        id: 3,
        actor: { kind: 'persona', id: 'p1', name: 'BuilderBot' },
        event: 'handed_in',
        reason: 'Ready for a look.',
        createdAt: '2026-12-28T08:15:00Z',
      },
      {
        id: 4,
        actor: { kind: 'persona', id: 'p2', name: 'CheckerBot' },
        event: 'checked_passed',
        reason: 'All dates match.',
        createdAt: '2026-12-28T08:16:00Z',
      },
    ],
    builders: [{ kind: 'persona', id: 'p1', name: 'BuilderBot' }],
    use: 'used_today',
    createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
    disclaimer: 'Only a person decides when a rule says so.',
    createdAt: '2026-12-28T08:00:00Z',
    updatedAt: '2026-12-28T08:16:00Z',
    ...over,
  }
}

const alice: User = { id: 'u1', displayName: 'Alice' }
const bob: User = { id: 'u2', displayName: 'Bob' }

describe('TaskCard (tasks with a goal)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    state.tasks = {}
    state.me = alice
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('shows plain sentence (never short name) on front and person check buttons only for a non-builder person', async () => {
    const task = makeTask()
    const checkSpy = vi.spyOn(actions, 'checkTask').mockResolvedValue({ ...task, state: 'finished', rev: 4 })

    const w = mount(TaskCard, { props: { task, me: alice } })
    expect(w.find('.cm-task-title').text()).toBe('Watering list for the garden beds')
    expect(w.find('.cm-task-state').text()).toBe('Waiting')
    expect(w.find('.cm-task-next').text()).toBe('Waiting for you: Easy to read on a phone with one hand')
    expect(w.text()).not.toContain('one-hand')
    const btns = w.findAll('.cm-task-actions button').map((b) => b.text())
    expect(btns).toEqual(['Pass', 'Hand back'])

    await w.find('.cm-task-actions button').trigger('click')
    await flushPromises()
    expect(checkSpy).toHaveBeenCalledWith(
      'task-1',
      {
        goalVersion: 1,
        handinVersion: 1,
        rev: 3,
        verdict: 'passed',
        criteria: ['one-hand'],
      },
      expect.any(String),
    )

    // No signed-in person (me = null) -> ZERO action buttons.
    const anon = mount(TaskCard, { props: { task, me: null } })
    expect(anon.find('.cm-task-actions').exists()).toBe(false)

    // Viewer who is a builder cannot check their own work -> ZERO action buttons and names goal author.
    const selfBuilder = mount(TaskCard, {
      props: {
        task: makeTask({
          goal: {
            ...makeTask().goal!,
            writtenBy: { kind: 'user', id: 'u2', name: 'Bob' },
          },
          builders: [{ kind: 'user', id: 'u1', name: 'Alice' }],
        }),
        me: alice,
      },
    })
    expect(selfBuilder.find('.cm-task-actions').exists()).toBe(false)
    expect(selfBuilder.find('.cm-task-next').text()).toBe('Waiting for Bob: Easy to read on a phone with one hand')
  })

  it('turns over with plain wording, compact More answers, and history folded to last 2 with All N toggle', async () => {
    const task = makeTask()
    const w = mount(TaskCard, { props: { task, me: alice } })

    expect(w.find('.cm-task-front').exists()).toBe(true)
    expect(w.find('.cm-task-back').exists()).toBe(false)

    await w.find('.cm-task-card').trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()

    expect(w.find('.cm-task-front').exists()).toBe(false)
    expect(w.find('.cm-task-back').exists()).toBe(true)
    const backText = w.find('.cm-task-back').text()

    // Plain language: no v1, no Hand-in v1, no Evidence, no checked: passed, no short criterion name.
    expect(backText).not.toContain('v1')
    expect(backText).not.toContain('Hand-in v1')
    expect(backText).not.toContain('Evidence')
    expect(backText).not.toContain('checked: passed')
    expect(backText).not.toContain('one-hand')
    expect(backText).toContain('Anyone can see which beds still need water before heading out.')
    expect(backText).toContain('Easy to read on a phone with one hand')
    expect(backText).toContain('Big clear rows for all six beds.')
    expect(backText).toContain('both belong to Alice')
    expect(backText).toContain('BuilderBot')
    expect(backText).toContain('said yes')

    // How I checked is tucked behind "More" until tapped.
    expect(backText).not.toContain('How I checked:')
    const moreBtn = w.find('.cm-task-answer .cm-task-more-btn')
    expect(moreBtn.text()).toBe('More')
    await moreBtn.trigger('click')
    expect(w.find('.cm-task-back').text()).toContain('How I checked:')
    expect(w.find('.cm-task-back').text()).toContain('Walked the tomato beds holding the phone in one hand.')

    // History starts folded to last 2 entries with "All 4" button.
    expect(w.findAll('.cm-task-history li').length).toBe(2)
    const allHistBtn = w.find('section[aria-label="History"] .cm-task-more-btn')
    expect(allHistBtn.text()).toBe('All 4')
    await allHistBtn.trigger('click')
    expect(w.findAll('.cm-task-history li').length).toBe(4)

    // Flip back to front via Front button.
    await w.find('.cm-task-flip-btn').trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(w.find('.cm-task-front').exists()).toBe(true)
  })

  it('mentions goal changes only when version > 1', async () => {
    const t2 = makeTask({
      goalVersion: 2,
      goal: { ...makeTask().goal!, version: 2 },
      handin: { ...makeTask().handin!, goalVersion: 2, version: 2 },
    })
    const w = mount(TaskCard, { props: { task: t2, me: alice } })
    await w.find('.cm-task-flip-btn').trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(w.find('.cm-task-back').text()).toContain('goal changed once')
    expect(w.find('.cm-task-back').text()).toContain('Handed in again by BuilderBot')
  })

  it('hides promise button from goal author and allows another person to promise', async () => {
    const openTask = makeTask({
      waitingFor: 'promise',
      waitingSummary: 'Waiting for somebody to promise',
      promise: undefined,
      handinVersion: 0,
      handin: undefined,
      checks: [],
      builders: [],
    })
    const wAuthor = mount(TaskCard, { props: { task: openTask, me: alice } })
    expect(wAuthor.find('.cm-task-actions').exists()).toBe(false)

    const promiseSpy = vi.spyOn(actions, 'promiseTask').mockResolvedValue({ ...openTask, state: 'in_progress', rev: 4 })
    const wOther = mount(TaskCard, { props: { task: openTask, me: bob } })
    expect(wOther.findAll('.cm-task-actions button').map((b) => b.text())).toEqual(["I'll take it"])
    await wOther.find('.cm-task-actions button').trigger('click')
    await wOther.find('form.cm-task-form').trigger('submit')
    await flushPromises()
    expect(promiseSpy).toHaveBeenCalledWith('task-1', 'Taking this on')
  })

  it('handles 409 stale task on check by refreshing store and displaying the notice', async () => {
    const staleTask = makeTask({ rev: 3 })
    const freshTask = makeTask({ rev: 4, waitingSummary: 'Waiting for a second pair of eyes' })
    state.tasks.r1 = [staleTask]

    const err409 = new Error('stale') as ApiError
    err409.status = 409
    err409.data = { error: 'task changed', task: freshTask }
    vi.spyOn(api, 'checkTask').mockRejectedValue(err409)

    const w = mount(TaskCard, { props: { task: staleTask, me: alice } })
    await w.find('.cm-task-actions button').trigger('click')
    await flushPromises()

    expect(state.tasks.r1[0].rev).toBe(4)
    expect(w.find('.cm-task-err').text()).toContain('task changed before your check went through')
  })

  it('renders all server-supplied strings strictly as plain text (no HTML injection)', async () => {
    const evil = '<img src=x onerror=alert(1)><script>window.__xss=1</script>'
    const task = makeTask({
      title: evil,
      waitingSummary: evil,
      face: { line: evil },
      goal: {
        version: 1,
        outcome: evil,
        outOfScope: evil,
        writtenBy: { kind: 'user', id: 'u9', name: evil },
        createdAt: '2026-12-28T08:00:00Z',
        criteria: [
          { id: 'c1', position: 1, name: 'k1', text: evil, personDecides: true, passed: false },
        ],
      },
      promise: { by: { kind: 'persona', id: 'p1', name: evil }, text: evil, at: '2026-12-28T08:05:00Z' },
      handin: {
        version: 1,
        goalVersion: 1,
        by: { kind: 'persona', id: 'p1', name: evil },
        summary: evil,
        answers: [{ criterionId: 'c1', criterionName: 'k1', answer: evil, evidence: evil }],
        createdAt: '2026-12-28T08:15:00Z',
      },
      checks: [
        {
          id: 'ck1',
          goalVersion: 1,
          handinVersion: 1,
          by: { kind: 'user', id: 'u2', name: evil },
          verdict: 'handed_back',
          note: evil,
          sameOwnerNotice: evil,
          createdAt: '2026-12-28T08:16:00Z',
        },
      ],
      back: [
        { id: 1, actor: { kind: 'user', id: 'u1', name: evil }, event: 'created', reason: evil, createdAt: '2026-12-28T08:00:00Z' },
      ],
      disclaimer: evil,
    })

    const w = mount(TaskCard, { props: { task, me: alice } })
    expect(w.element.querySelectorAll('script, img').length).toBe(0)
    expect(w.find('.cm-task-title').text()).toBe(evil)

    await w.find('.cm-task-flip-btn').trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()
    await w.find('.cm-task-answer .cm-task-more-btn').trigger('click')
    expect(w.element.querySelectorAll('script, img').length).toBe(0)
    expect(w.find('.cm-task-back').text()).toContain(evil)
  })

  it('shows honest asked wording without locking Bob out, caps rules at 3 with unique names after remove+add, and offers Change/Remove goal and Remove task on the back', async () => {
    // 1. Asked Cora -> honest wording and Bob is still offered "I'll take it".
    const askedTask = makeTask({
      promise: undefined,
      handin: undefined,
      handinVersion: 0,
      waitingFor: 'promise',
      waitingSummary: 'Waiting for somebody to promise',
      asked: { kind: 'persona', id: 'p9', name: 'Cora' },
    })
    const wBob = mount(TaskCard, { props: { task: askedTask, me: bob } })
    expect(wBob.text()).toContain('Cora was asked. Anybody can still take it.')
    expect(wBob.findAll('button').some((b) => /take it/i.test(b.text()))).toBe(true)

    // 2. Goal form: max 3 rules; remove rule-2 then add rule -> unique names, never duplicate "rule-3".
    const openTask = makeTask({
      goal: undefined,
      goalVersion: 0,
      promise: undefined,
      handin: undefined,
      handinVersion: 0,
      waitingFor: 'goal',
      waitingSummary: 'Waiting for a goal',
      builders: [],
    })
    const setGoalSpy = vi.spyOn(actions, 'setTaskGoal').mockResolvedValue(openTask)
    const wGoal = mount(TaskCard, { props: { task: openTask, me: bob } })
    await wGoal.findAll('button').find((b) => /write goal/i.test(b.text()))!.trigger('click')
    await wGoal.find('textarea').setValue('It works')
    const addBtn = () => wGoal.findAll('button').find((b) => /add another rule/i.test(b.text()))
    await addBtn()!.trigger('click')
    await addBtn()!.trigger('click')
    // At 3 rules, "+ Add another rule" disappears.
    expect(addBtn()).toBeUndefined()
    let inputs = wGoal.findAll('.cm-task-crit-edit > input')
    await inputs[1].setValue('Second rule')
    await inputs[2].setValue('Third rule')
    // Remove second row, then add another row.
    const remBtns = wGoal.findAll('.cm-task-crit-edit button').filter((b) => b.text() === 'Remove')
    await remBtns[1].trigger('click')
    await addBtn()!.trigger('click')
    inputs = wGoal.findAll('.cm-task-crit-edit > input')
    await inputs[2].setValue('Fourth rule')
    await wGoal.find('form.cm-task-form').trigger('submit')
    await flushPromises()
    expect(setGoalSpy).toHaveBeenCalledTimes(1)
    const sentNames = setGoalSpy.mock.calls[0][1].criteria.map((c) => c.name)
    expect(sentNames.length).toBe(3)
    expect(new Set(sentNames).size).toBe(sentNames.length)

    // 3. Back of card: goal author / task creator sees Change goal, Remove goal, and Remove task.
    const wBack = mount(TaskCard, { props: { task: makeTask({ builders: [] }), me: alice } })
    await wBack.find('.cm-task-flip-btn').trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()
    const backLabels = wBack.findAll('button').map((b) => b.text())
    expect(backLabels).toContain('Change goal')
    expect(backLabels).toContain('Remove goal')
    expect(backLabels).toContain('Remove task')
  })

  it('keeps Pass off the front when multiple rules are open, and aligns input maxlengths to server limits', async () => {
    const multiTask = makeTask({
      goal: {
        version: 1,
        outcome: 'Three rules hold',
        writtenBy: { kind: 'user', id: 'u1', name: 'Alice' },
        createdAt: '2026-12-28T08:00:00Z',
        criteria: [
          { id: 'c1', position: 1, name: 'a', text: 'Rule one holds', personDecides: true, passed: false },
          { id: 'c2', position: 2, name: 'b', text: 'Rule two holds', personDecides: true, passed: false },
          { id: 'c3', position: 3, name: 'c', text: 'Rule three holds', personDecides: true, passed: false },
        ],
      },
    })
    const checkSpy = vi.spyOn(actions, 'checkTask').mockResolvedValue({ ...multiTask, state: 'finished', rev: 4 })
    const w = mount(TaskCard, { props: { task: multiTask, me: bob } })
    expect(w.text()).toContain('Waiting for you: 3 things to check')
    expect(w.findAll('button').some((b) => b.text() === 'Pass')).toBe(false)
    expect(w.findAll('button').some((b) => b.text() === 'Check rules')).toBe(true)

    // Flip to back via "Check rules", then Pass sends the exact 3 rendered rules.
    await w.findAll('button').find((b) => b.text() === 'Check rules')!.trigger('click')
    vi.advanceTimersByTime(300)
    await flushPromises()
    await w.findAll('button').find((b) => b.text() === 'Pass')!.trigger('click')
    await flushPromises()
    expect(checkSpy).toHaveBeenCalledWith(
      'task-1',
      expect.objectContaining({
        verdict: 'passed',
        criteria: ['a', 'b', 'c'],
      }),
      expect.any(String),
    )

    // Promise and stuck inputs use maxlength 240 (matching server TaskMaxLineRunes).
    const open = makeTask({ promise: undefined, handin: undefined, handinVersion: 0, waitingFor: 'promise' })
    const wProm = mount(TaskCard, { props: { task: open, me: bob } })
    await wProm.findAll('button').find((b) => /take it/i.test(b.text()))!.trigger('click')
    expect(wProm.find('input').attributes('maxlength')).toBe('240')
  })
})
