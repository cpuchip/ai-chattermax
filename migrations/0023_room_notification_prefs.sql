-- Per-room notification preferences and quiet flag on notifications.
-- Additive and reversible (older binaries ignore the new table and column).
-- Reversible:
--   DROP TABLE IF EXISTS room_notification_prefs;
--   ALTER TABLE notifications DROP COLUMN IF EXISTS quiet;

ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS quiet boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS room_notification_prefs (
  user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  mode       text NOT NULL CHECK (mode IN ('called', 'silent')),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, room_id)
);

CREATE INDEX IF NOT EXISTS ix_room_notification_prefs_room
  ON room_notification_prefs (room_id);
