-- Per-user, per-room read watermarks for channel-list unread counts and the
-- "New messages" divider. Holds only the newest mark per person and channel
-- (no read history). Strictly additive; safe for prior binaries.

CREATE TABLE IF NOT EXISTS room_read_marks (
    user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    room_id       uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    last_read_num bigint NOT NULL DEFAULT 0,
    last_read_id  uuid REFERENCES messages(id) ON DELETE SET NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, room_id)
);

-- Supports one per-server LATERAL (LIMIT 100) unread query via Index-Only Scan
-- over active top-level non-system room messages.
CREATE INDEX IF NOT EXISTS ix_messages_room_unread_num
    ON messages (room_id, num)
    INCLUDE (sender_user_id)
    WHERE room_id IS NOT NULL
      AND deleted_at IS NULL
      AND thread_root_id IS NULL
      AND NOT system_notice
      AND NOT sender_system;
