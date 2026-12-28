-- T653: Threads beside the conversation (one level deep).
-- Strictly additive: adds nullable thread_root_id on messages so Release 12
-- and older binaries open channels containing threads untouched and still see
-- every thread answer as a normal reply via reply_to_id.

ALTER TABLE messages
  ADD COLUMN IF NOT EXISTS thread_root_id uuid REFERENCES messages(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS ix_messages_room_thread_root
  ON messages (room_id, thread_root_id, created_at ASC, id ASC)
  WHERE thread_root_id IS NOT NULL;
