-- Native decision cards in chat (T646 Slice 1: questions with buttons).
-- Numbered 0015 so it stays clear of 0013 (T624 part 2) and 0014 (T642);
-- migrations are tracked by filename so order is safe either way.

-- Allow server-authored system messages while keeping the original
-- "exactly one sender" CHECK constraint intact so older binaries (Release 8)
-- still read rooms containing card wake notices without NULL scan errors.
ALTER TABLE messages
  ADD COLUMN IF NOT EXISTS sender_system boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS system_target_persona_id uuid REFERENCES personas(id) ON DELETE SET NULL;

CREATE TABLE IF NOT EXISTS cards (
  id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  server_id          uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  room_id            uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  rev                integer NOT NULL DEFAULT 1 CHECK (rev >= 1),
  kind               text NOT NULL DEFAULT 'question' CHECK (kind IN ('question')),
  title              text NOT NULL,
  body               text NOT NULL DEFAULT '',
  choices            text[] NOT NULL CHECK (cardinality(choices) >= 1 AND cardinality(choices) <= 3),
  owner_persona_id   uuid REFERENCES personas(id) ON DELETE SET NULL,
  owner_persona_name text NOT NULL,
  waiting_on_ids     uuid[] NOT NULL CHECK (cardinality(waiting_on_ids) >= 1),
  level              text NOT NULL DEFAULT 'needs_answer' CHECK (level IN ('roadblock', 'needs_answer', 'none')),
  stopped            text NOT NULL DEFAULT '',
  state              text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'answered', 'withdrawn')),
  piece_id           text,
  piece_version      integer,
  piece_title        text,
  choice_pieces      jsonb NOT NULL DEFAULT '{}'::jsonb,
  pending_until      timestamptz,
  notified_at        timestamptz,
  wake_status        text NOT NULL DEFAULT '' CHECK (wake_status IN ('', 'sent', 'persona_removed', 'key_revoked', 'persona_deleted')),
  wake_message_id    uuid REFERENCES messages(id) ON DELETE SET NULL,
  created_by_kind    text NOT NULL CHECK (created_by_kind IN ('persona')),
  created_by_id      uuid NOT NULL,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  persona_updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_cards_room_created
  ON cards (room_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_cards_owner_state_created
  ON cards (owner_persona_id, state, created_at);

CREATE INDEX IF NOT EXISTS ix_cards_pending_wake
  ON cards (pending_until)
  WHERE state = 'answered' AND notified_at IS NULL;

CREATE TABLE IF NOT EXISTS card_answers (
  card_id       uuid NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
  user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  choice        text NOT NULL,
  piece_id      text,
  piece_version integer,
  note          text NOT NULL DEFAULT '',
  answered_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((piece_id IS NULL) = (piece_version IS NULL)),
  PRIMARY KEY (card_id, user_id)
);

CREATE TABLE IF NOT EXISTS card_events (
  id         bigserial PRIMARY KEY,
  card_id    uuid NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
  actor_kind text NOT NULL CHECK (actor_kind IN ('persona', 'user', 'system')),
  actor_id   uuid,
  event      text NOT NULL CHECK (event IN ('created', 'edited', 'withdrawn', 'answered', 'undone', 'wake_sent', 'wake_failed')),
  detail     jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_card_events_card
  ON card_events (card_id, id);
