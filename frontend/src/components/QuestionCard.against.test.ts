import { describe, it, expect } from 'vitest'
import { mount } from '@vue/test-utils'
import QuestionCard from './QuestionCard.vue'
import type { CardView, User } from '../api'

const me: User = { id: 'u1', displayName: 'Alice' }

function makeCard(overrides: Partial<CardView> = {}): CardView {
  return {
    id: 'c1',
    serverId: 's1',
    roomId: 'r1',
    rev: 1,
    kind: 'question',
    title: 'Move the watch bell?',
    text: 'Moving the bell closer to the rail cuts the echo.',
    choices: ['Move it', 'Leave it'],
    owner: 'Cora',
    waitingOnIds: ['u1'],
    waitingOn: [{ id: 'u1', name: 'Alice' }],
    level: 'needs_answer',
    state: 'open',
    answers: [],
    disclaimer: 'A tap decides about the work.',
    createdAt: '2026-12-29T05:00:00Z',
    updatedAt: '2026-12-29T05:00:00Z',
    ...overrides,
  }
}

describe('QuestionCard suggest and against', () => {
  it('renders What speaks against it always open between body and buttons, and marks only the suggested choice with same button classes', () => {
    const w = mount(QuestionCard, {
      props: {
        me,
        card: makeCard({
          suggest: 'Move it',
          against: 'The rail takes rain directly, so the clapper may rust sooner.',
        }),
      },
    })

    const against = w.find('.cm-qcard-against')
    expect(against.exists()).toBe(true)
    expect(against.text()).toContain('What speaks against it')
    expect(against.text()).toContain('The rail takes rain directly, so the clapper may rust sooner.')

    // Order in DOM: body -> against -> actions
    const html = w.html()
    expect(html.indexOf('cm-qcard-body')).toBeLessThan(html.indexOf('cm-qcard-against'))
    expect(html.indexOf('cm-qcard-against')).toBeLessThan(html.indexOf('cm-qcard-actions'))

    const btns = w.findAll('.cm-qcard-choice')
    expect(btns).toHaveLength(2)
    expect(btns[0].find('.cm-qcard-suggest-tag').text()).toBe('suggested')
    expect(btns[1].find('.cm-qcard-suggest-tag').exists()).toBe(false)
    // Same button classes so size and color stay identical
    expect(btns[0].classes()).toEqual(btns[1].classes())
    w.unmount()
  })

  it('omits the against block and suggested tag cleanly when absent', () => {
    const w = mount(QuestionCard, {
      props: {
        me,
        card: makeCard(),
      },
    })
    expect(w.find('.cm-qcard-against').exists()).toBe(false)
    expect(w.find('.cm-qcard-suggest-tag').exists()).toBe(false)
    w.unmount()
  })
})
