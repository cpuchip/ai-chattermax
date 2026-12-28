-- Per-person working-room stops.
-- Rollback: DROP TABLE IF EXISTS room_stops;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS working_paused_orphan;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS work_rev;
-- rooms.working_paused stays synchronized with room_stops and
-- working_paused_orphan inside every transaction so Release 14 continues
-- enforcing stops on rollback.

CREATE TABLE IF NOT EXISTS room_stops (
    room_id    UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    stopped_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (room_id, user_id)
);

ALTER TABLE rooms ADD COLUMN IF NOT EXISTS working_paused_orphan BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS work_rev BIGINT NOT NULL DEFAULT 0;

-- An existing unnamed stop counts as the server owner's (or room creator's).
INSERT INTO room_stops (room_id, user_id, stopped_at)
SELECT r.id, COALESCE(sv.owner_user_id, r.created_by), now()
FROM rooms r
JOIN servers sv ON sv.id = r.server_id
WHERE r.working_paused = true
  AND COALESCE(sv.owner_user_id, r.created_by) IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM room_stops rs WHERE rs.room_id = r.id)
ON CONFLICT (room_id, user_id) DO NOTHING;

-- If a stop was lifted on an older binary during rollback, drop stale rows and mark.
DELETE FROM room_stops rs
USING rooms r
WHERE rs.room_id = r.id AND r.working_paused = false;

UPDATE rooms SET working_paused_orphan = false WHERE working_paused = false AND working_paused_orphan = true;
