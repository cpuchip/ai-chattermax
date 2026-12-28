import { describe, expect, it } from 'vitest'
import { cardToGuestQuestion, guestQuestionToCard, guestTapToServerRequest } from './cardWire'

describe('cardWire translation', () => {
  it('translates server card to guest question shape and back', () => {
    const serverCard = {
      id: 'c-1',
      roomId: 'r-1',
      rev: 3,
      kind: 'question' as const,
      title: 'Which blue?',
      text: 'Line 1\nLine 2',
      choices: ['Warm', 'Cool'],
      owner: 'Bob',
      ownerPersonaId: 'p-1',
      waitingOnIds: ['u-1', 'u-2'],
      waitingOn: [
        { id: 'u-1', name: 'Alice' },
        { id: 'u-2', name: 'Cora' },
      ],
      level: 'needs_answer',
      stopped: '',
      state: 'answered' as const,
      answers: [
        { by: 'Alice', byId: 'u-1', choice: 'Warm', note: 'looks calm', at: '2026-12-28T05:00:00Z' },
      ],
      piece: { id: 'pc-1', version: 2, title: 'Stage', latest: 3 },
    }

    const q = cardToGuestQuestion(serverCard)
    expect(q).toEqual({
      id: 'c-1',
      version: 3,
      title: 'Which blue?',
      text: 'Line 1\nLine 2',
      choices: ['Warm', 'Cool'],
      owner: { id: 'p-1', name: 'Bob' },
      waiting_on: [
        { id: 'u-1', name: 'Alice' },
        { id: 'u-2', name: 'Cora' },
      ],
      state: 'answered',
      answers: [
        { by: { id: 'u-1', name: 'Alice' }, choice: 'Warm', note: 'looks calm', at: '2026-12-28T05:00:00Z' },
      ],
      piece: { id: 'pc-1', version: 2, title: 'Stage', latest: 3 },
    })

    const back = guestQuestionToCard(q)
    expect(back.id).toBe('c-1')
    expect(back.rev).toBe(3)
    expect(back.waitingOn).toEqual(serverCard.waitingOn)
    expect(back.answers?.[0]).toEqual(serverCard.answers[0])
    expect(back.piece).toEqual(serverCard.piece)
  })

  it('translates answer and undo taps and rejects Later or empty own-words', () => {
    expect(guestTapToServerRequest({ choice: 'Warm', note: '', version: 2 })).toEqual({
      kind: 'answer',
      body: { rev: 2, choice: 'Warm', note: '' },
    })
    expect(guestTapToServerRequest({ choice: '', note: 'hold until Friday', version: 2 })).toEqual({
      kind: 'answer',
      body: { rev: 2, choice: '', note: 'hold until Friday' },
    })
    expect(guestTapToServerRequest({ choice: null, note: 'hold until Monday', version: 2 })).toEqual({
      kind: 'answer',
      body: { rev: 2, choice: '', note: 'hold until Monday' },
    })
    expect(guestTapToServerRequest({ undo: true, version: 2 })).toEqual({
      kind: 'undo',
      body: { rev: 2 },
    })
    expect(() => guestTapToServerRequest({ choice: 'Later', note: '', version: 2 })).toThrow()
    expect(() => guestTapToServerRequest({ choice: '', note: '   ', version: 2 })).toThrow()
  })
})
