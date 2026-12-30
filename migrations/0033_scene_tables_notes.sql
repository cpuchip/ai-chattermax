-- Room scene tables: referenced items (pictures, questions, tasks) and sticky notes.
-- Strictly additive migration so previous server binaries run cleanly on rollback.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS scene_table_items (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id         UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    table_name      TEXT NOT NULL,
    ref_kind        TEXT NOT NULL CHECK (ref_kind IN ('picture', 'question', 'task')),
    ref_id          UUID NOT NULL,
    added_by_kind   TEXT NOT NULL CHECK (added_by_kind IN ('human', 'persona')),
    added_by_id     UUID NOT NULL,
    added_by_name   TEXT NOT NULL,
    added_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    removed_at      TIMESTAMPTZ,
    removed_by_kind TEXT CHECK (removed_by_kind IS NULL OR removed_by_kind IN ('human', 'persona')),
    removed_by_id   UUID,
    removed_by_name TEXT NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_scene_table_items_active_ref
    ON scene_table_items (room_id, table_name, ref_kind, ref_id)
    WHERE removed_at IS NULL;

CREATE INDEX IF NOT EXISTS ix_scene_table_items_room_table
    ON scene_table_items (room_id, table_name, added_at DESC);

CREATE INDEX IF NOT EXISTS ix_scene_table_items_persona_rate
    ON scene_table_items (room_id, added_by_id, added_at DESC)
    WHERE added_by_kind = 'persona';

CREATE TABLE IF NOT EXISTS scene_sticky_notes (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id                  UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    table_name               TEXT NOT NULL,
    text                     TEXT NOT NULL,
    said_by_kind             TEXT NOT NULL CHECK (said_by_kind IN ('human', 'persona')),
    said_by_id               UUID NOT NULL,
    said_by_name             TEXT NOT NULL,
    written_by_kind          TEXT NOT NULL CHECK (written_by_kind IN ('human', 'persona')),
    written_by_id            UUID NOT NULL,
    written_by_name          TEXT NOT NULL,
    had_source_message       BOOLEAN NOT NULL DEFAULT false,
    source_message_id        UUID REFERENCES messages(id) ON DELETE SET NULL,
    source_message_edited_at TIMESTAMPTZ,
    state                    TEXT NOT NULL CHECK (state IN ('firm', 'faint')),
    version                  INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    tapped_by_user_id        UUID REFERENCES users(id) ON DELETE SET NULL,
    tapped_by_name           TEXT NOT NULL DEFAULT '',
    tapped_at                TIMESTAMPTZ,
    edited_at                TIMESTAMPTZ,
    edited_by_kind           TEXT CHECK (edited_by_kind IS NULL OR edited_by_kind IN ('human', 'persona')),
    edited_by_id             UUID,
    edited_by_name           TEXT NOT NULL DEFAULT '',
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    removed_at               TIMESTAMPTZ,
    removed_by_kind          TEXT CHECK (removed_by_kind IS NULL OR removed_by_kind IN ('human', 'persona')),
    removed_by_id            UUID,
    removed_by_name          TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS ix_scene_sticky_notes_room_table
    ON scene_sticky_notes (room_id, table_name, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_scene_sticky_notes_persona_rate
    ON scene_sticky_notes (room_id, written_by_id, created_at DESC)
    WHERE written_by_kind = 'persona';
