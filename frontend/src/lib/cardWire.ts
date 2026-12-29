// Translation helpers between Chattermax's server CardView shape and the
// question-card wire shape.

export interface ServerCardWaiter {
  id: string
  name: string
}

export interface ServerCardAnswer {
  by: string
  byId: string
  choice: string
  note?: string
  at: string
  piece_id?: string
  piece_version?: number
}

export interface ServerCardPieceRef {
  id?: string
  version?: number
  title?: string
  latest?: number
}

export interface ServerCard {
  id: string
  roomId?: string
  rev: number
  kind: 'question' | 'task'
  title: string
  text?: string
  choices: string[]
  owner?: string
  ownerPersonaId?: string
  waitingOnIds?: string[]
  waitingOn: ServerCardWaiter[]
  level?: string
  stopped?: string
  state: 'open' | 'answered' | 'withdrawn'
  answers?: ServerCardAnswer[]
  piece?: ServerCardPieceRef
}

export interface GuestPerson {
  id: string
  name: string
}

export interface GuestAnswer {
  by: GuestPerson
  choice: string
  note?: string
  at: string
}

export interface GuestQuestion {
  id: string
  version: number
  title: string
  text?: string
  choices: string[]
  owner?: GuestPerson
  waiting_on: GuestPerson[]
  state: 'open' | 'answered' | 'withdrawn'
  answers?: GuestAnswer[]
  piece?: ServerCardPieceRef
}

export type GuestTap =
  | { choice: string | null; note: string; version: number }
  | { undo: true; version: number }

export type TranslatedTapRequest =
  | { kind: 'answer'; body: { rev: number; choice: string; note: string } }
  | { kind: 'undo'; body: { rev: number } }

export function cardToGuestQuestion(card: ServerCard): GuestQuestion {
  const out: GuestQuestion = {
    id: card.id,
    version: card.rev,
    title: card.title,
    choices: [...card.choices],
    waiting_on: (card.waitingOn ?? []).map((w) => ({ id: w.id, name: w.name })),
    state: card.state,
  }
  if (card.text) out.text = card.text
  if (card.owner || card.ownerPersonaId) {
    out.owner = { id: card.ownerPersonaId ?? '', name: card.owner ?? '' }
  }
  if (card.answers && card.answers.length > 0) {
    out.answers = card.answers.map((a) => {
      const row: GuestAnswer = {
        by: { id: a.byId, name: a.by },
        choice: a.choice,
        at: a.at,
      }
      if (a.note) row.note = a.note
      return row
    })
  }
  if (card.piece && (card.piece.id || card.piece.version || card.piece.title || card.piece.latest)) {
    out.piece = { ...card.piece }
  }
  return out
}

export function guestQuestionToCard(q: GuestQuestion): Partial<ServerCard> {
  const out: Partial<ServerCard> = {
    id: q.id,
    rev: q.version,
    kind: 'question',
    title: q.title,
    choices: [...q.choices],
    waitingOnIds: (q.waiting_on ?? []).map((w) => w.id),
    waitingOn: (q.waiting_on ?? []).map((w) => ({ id: w.id, name: w.name })),
    state: q.state,
  }
  if (q.text !== undefined) out.text = q.text
  if (q.owner) {
    out.ownerPersonaId = q.owner.id
    out.owner = q.owner.name
  }
  if (q.answers) {
    out.answers = q.answers.map((a) => {
      const row: ServerCardAnswer = {
        by: a.by.name,
        byId: a.by.id,
        choice: a.choice,
        at: a.at,
      }
      if (a.note !== undefined) row.note = a.note
      return row
    })
  }
  if (q.piece) out.piece = { ...q.piece }
  return out
}

export function guestTapToServerRequest(tap: GuestTap): TranslatedTapRequest {
  if ('undo' in tap && tap.undo) {
    return { kind: 'undo', body: { rev: tap.version } }
  }
  const choice = String((tap as { choice?: string | null }).choice ?? '').trim()
  const note = String((tap as { note?: string }).note ?? '').trim()
  if (choice.toLowerCase() === 'later') {
    throw new Error('"Later" is never sent to the server as an answer')
  }
  if (!choice && !note) {
    throw new Error('Choose a button or write an answer')
  }
  return { kind: 'answer', body: { rev: tap.version, choice, note } }
}

const CARD_ANSWERED_RE = /^Card answered: ("(?:\\.|[^"\\])*") \(card [0-9a-fA-F-]{36}\)\. Use chattermax_card_read to read the answers\.$/

/**
 * Formats a server-authored system notice for human eyes while leaving the
 * underlying wire `body` intact for agents.
 */
export function formatSystemNoticeForPerson(msg: { body: string; humanBody?: string }): string {
  if (msg.humanBody) return msg.humanBody
  const m = CARD_ANSWERED_RE.exec((msg.body || '').trim())
  if (!m) return msg.body
  try {
    const title = JSON.parse(m[1]) as string
    if (typeof title === 'string' && title.length > 0) return `Answered: ${title}`
  } catch {
    // Fall back to raw body if quote cannot be decoded.
  }
  return msg.body
}
