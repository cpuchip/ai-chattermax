-- T647 Slice 1: spot-pin notes on any channel picture (JPEG/PNG/GIF, no SVG).
-- Strictly additive: zero changes to messages or message_attachments so Release 11
-- and older binaries open channels containing 0016 rows untouched.

CREATE TABLE IF NOT EXISTS picture_notes (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  room_id       uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
  attachment_id uuid NOT NULL REFERENCES message_attachments(id) ON DELETE CASCADE,
  message_id    uuid NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  author_id     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  author_name   text NOT NULL,
  spot_num      integer NOT NULL CHECK (spot_num >= 1),
  x_pct         double precision NOT NULL CHECK (x_pct >= 0 AND x_pct <= 100),
  y_pct         double precision NOT NULL CHECK (y_pct >= 0 AND y_pct <= 100),
  body          text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (attachment_id, spot_num)
);

CREATE INDEX IF NOT EXISTS ix_picture_notes_attachment_spot
  ON picture_notes (attachment_id, spot_num ASC);

CREATE INDEX IF NOT EXISTS ix_picture_notes_room_created
  ON picture_notes (room_id, created_at DESC);
