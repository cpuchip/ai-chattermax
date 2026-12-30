-- Persistent table item for the shared ship (one row per server, newest only,
-- no history). Live positions and orientations are NEVER stored in Postgres.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS ship_table (
    server_id uuid PRIMARY KEY REFERENCES servers(id) ON DELETE CASCADE,
    what      text NOT NULL,
    by_user   uuid REFERENCES users(id) ON DELETE SET NULL,
    by_name   text NOT NULL DEFAULT '',
    at        timestamptz NOT NULL DEFAULT now()
);
