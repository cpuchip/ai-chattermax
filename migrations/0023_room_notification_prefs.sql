-- Per-room notification preferences and quiet flag on notifications.
-- Additive and reversible (older binaries ignore the new table and column).
-- Reversible:
--   DROP INDEX IF EXISTS ix_notifications_card_id;
--   ALTER TABLE notifications DROP COLUMN IF EXISTS card_id;
--   DROP TABLE IF EXISTS room_notification_prefs;
--   ALTER TABLE notifications DROP COLUMN IF EXISTS quiet;

ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS quiet boolean NOT NULL DEFAULT false;

ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS card_id uuid REFERENCES cards(id) ON DELETE CASCADE;

CREATE INDEX IF NOT EXISTS ix_notifications_card_id
  ON notifications (card_id)
  WHERE card_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS room_notification_prefs (
  user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  mode       text NOT NULL CHECK (mode IN ('called', 'silent')),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, room_id)
);

CREATE INDEX IF NOT EXISTS ix_room_notification_prefs_room
  ON room_notification_prefs (room_id);
