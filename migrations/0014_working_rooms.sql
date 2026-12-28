-- Working rooms, server-enforced stop/pause, system room notices, and turn usage tracking.
-- Additive and reversible (old binaries ignore new columns and tables).
-- Reversible:
--   DROP TABLE IF EXISTS room_turn_events;
--   ALTER TABLE notifications DROP COLUMN IF EXISTS body;
--   ALTER TABLE messages DROP COLUMN IF EXISTS suppressed_persona_ids;
--   ALTER TABLE messages DROP COLUMN IF EXISTS suppressed_addressing;
--   ALTER TABLE messages DROP COLUMN IF EXISTS system_notice;
--   ALTER TABLE personas DROP COLUMN IF EXISTS paused;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS working_resting_at;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS working_paused;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS working_until;
--   ALTER TABLE rooms DROP COLUMN IF EXISTS room_kind;

ALTER TABLE rooms
  ADD COLUMN IF NOT EXISTS room_kind text NOT NULL DEFAULT 'people';
DO $$ BEGIN
  ALTER TABLE rooms ADD CONSTRAINT rooms_room_kind_chk
    CHECK (room_kind IN ('people', 'working'));
EXCEPTION WHEN duplicate_object THEN NULL; END $$;

ALTER TABLE rooms ADD COLUMN IF NOT EXISTS working_until timestamptz;
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS working_paused boolean NOT NULL DEFAULT false;
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS working_resting_at timestamptz;

ALTER TABLE personas ADD COLUMN IF NOT EXISTS paused boolean NOT NULL DEFAULT false;

ALTER TABLE messages ADD COLUMN IF NOT EXISTS system_notice boolean NOT NULL DEFAULT false;
ALTER TABLE messages ADD COLUMN IF NOT EXISTS suppressed_addressing boolean NOT NULL DEFAULT false;
ALTER TABLE messages ADD COLUMN IF NOT EXISTS suppressed_persona_ids text[] NOT NULL DEFAULT '{}';

ALTER TABLE notifications ADD COLUMN IF NOT EXISTS body text;

CREATE TABLE IF NOT EXISTS room_turn_events (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  persona_id uuid NOT NULL REFERENCES personas(id) ON DELETE CASCADE,
  source     text NOT NULL CHECK (source IN ('reply', 'delivery', 'reported')),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_room_turn_events_room_time
  ON room_turn_events (room_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_room_turn_events_persona_time
  ON room_turn_events (persona_id, created_at DESC);
