-- T652: edit & delete own messages, channel pins (max 25), and message change cursor.
-- Strictly additive: messages.body stays NOT NULL (emptied to '' on delete) so
-- Release 12 (3fe2370c) opens rooms holding edited, deleted, and pinned messages
-- cleanly without NULL scans or leaking deleted text.

CREATE SEQUENCE IF NOT EXISTS message_change_seq;

ALTER TABLE messages
  ADD COLUMN IF NOT EXISTS deleted_at timestamptz,
  ADD COLUMN IF NOT EXISTS deleted_by_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS deleted_by_persona_id uuid REFERENCES personas(id) ON DELETE SET NULL,
  ADD COLUMN IF NOT EXISTS change_seq bigint NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS ix_messages_room_change_seq
  ON messages (room_id, change_seq)
  WHERE change_seq > 0;

CREATE INDEX IF NOT EXISTS ix_messages_dm_change_seq
  ON messages (dm_id, change_seq)
  WHERE change_seq > 0;

CREATE TABLE IF NOT EXISTS room_pins (
  room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  message_id uuid NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  pinned_by  uuid REFERENCES users(id) ON DELETE SET NULL,
  pinned_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (room_id, message_id)
);

CREATE INDEX IF NOT EXISTS ix_room_pins_room_pinned
  ON room_pins (room_id, pinned_at DESC);
