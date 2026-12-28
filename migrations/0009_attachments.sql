-- Reversible migration: DROP TABLE IF EXISTS message_attachments;
-- Shared attachment table for uploaded images, files, and external GIF references.

CREATE TABLE IF NOT EXISTS message_attachments (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id             UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    message_id          UUID REFERENCES messages(id) ON DELETE CASCADE,
    uploader_user_id    UUID REFERENCES users(id) ON DELETE SET NULL,
    uploader_persona_id UUID REFERENCES personas(id) ON DELETE SET NULL,
    kind                TEXT NOT NULL CHECK (kind IN ('image', 'file', 'gif')),
    name                TEXT NOT NULL DEFAULT '',
    mime                TEXT NOT NULL DEFAULT '',
    size_bytes          BIGINT NOT NULL DEFAULT 0,
    storage_key         TEXT NOT NULL DEFAULT '',
    thumb_key           TEXT NOT NULL DEFAULT '',
    thumb_mime          TEXT NOT NULL DEFAULT '',
    sha256              TEXT NOT NULL DEFAULT '',
    width               INT NOT NULL DEFAULT 0,
    height              INT NOT NULL DEFAULT 0,
    provider            TEXT NOT NULL DEFAULT '',
    external_id         TEXT NOT NULL DEFAULT '',
    title               TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    removed_at          TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_message_attachments_message
    ON message_attachments (message_id) WHERE message_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_message_attachments_room_created
    ON message_attachments (room_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_message_attachments_pending
    ON message_attachments (created_at) WHERE message_id IS NULL AND removed_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_message_attachments_user_quota
    ON message_attachments (uploader_user_id, created_at) WHERE uploader_user_id IS NOT NULL AND removed_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_message_attachments_persona_quota
    ON message_attachments (uploader_persona_id, created_at) WHERE uploader_persona_id IS NOT NULL AND removed_at IS NULL;
