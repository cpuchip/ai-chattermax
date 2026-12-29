-- Per-channel room scene definitions.
-- Additive table only: older server binaries ignore this table cleanly on rollback.

CREATE TABLE IF NOT EXISTS room_scenes (
    room_id     UUID PRIMARY KEY REFERENCES rooms(id) ON DELETE CASCADE,
    scene_json  JSONB NOT NULL,
    updated_by  UUID REFERENCES users(id) ON DELETE SET NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
