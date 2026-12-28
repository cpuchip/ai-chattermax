-- Custom server emoji (:name:). Numbered 0012 so it stays clear of 0010/0011;
-- migrations are tracked by filename so order is safe either way.

ALTER TABLE servers
  ADD COLUMN IF NOT EXISTS custom_emoji_policy text NOT NULL DEFAULT 'members'
  CHECK (custom_emoji_policy IN ('members', 'owner_admin'));

CREATE TABLE IF NOT EXISTS custom_emoji (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  server_id    uuid NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
  name         text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,30}[a-z0-9]$' AND name ~ '[a-z]'),
  mime         text NOT NULL,
  size_bytes   integer NOT NULL CHECK (size_bytes > 0),
  width        integer NOT NULL CHECK (width > 0),
  height       integer NOT NULL CHECK (height > 0),
  animated     boolean NOT NULL DEFAULT false,
  storage_key  text NOT NULL DEFAULT '',
  still_key    text NOT NULL DEFAULT '',
  created_by   uuid REFERENCES users(id) ON DELETE SET NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  removed_at   timestamptz
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_custom_emoji_active
  ON custom_emoji (server_id, name)
  WHERE removed_at IS NULL;

CREATE INDEX IF NOT EXISTS ix_custom_emoji_server_active
  ON custom_emoji (server_id, name)
  WHERE removed_at IS NULL;

CREATE INDEX IF NOT EXISTS ix_custom_emoji_creator_time
  ON custom_emoji (created_by, created_at);
