-- 0022_message_spoken.sql: mark messages transcribed from human voice input.
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS spoken BOOLEAN NOT NULL DEFAULT FALSE;
