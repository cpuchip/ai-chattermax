-- Monotonic message number (#num) and optional reply target (reply_to_id).
-- Reversible:
--   DROP INDEX IF EXISTS ix_messages_reply_to;
--   ALTER TABLE messages DROP COLUMN IF EXISTS reply_to_id;
--   DROP INDEX IF EXISTS ix_messages_num;
--   ALTER TABLE messages DROP COLUMN IF EXISTS num;
ALTER TABLE messages ADD COLUMN IF NOT EXISTS num bigserial;
CREATE UNIQUE INDEX IF NOT EXISTS ix_messages_num ON messages (num);
ALTER TABLE messages ADD COLUMN IF NOT EXISTS reply_to_id uuid REFERENCES messages(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS ix_messages_reply_to ON messages (reply_to_id) WHERE reply_to_id IS NOT NULL;
