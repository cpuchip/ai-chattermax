-- 0029_message_about_card.sql: optional link from a chat message to the decision card it discusses.
ALTER TABLE messages
    ADD COLUMN IF NOT EXISTS about_card_id UUID REFERENCES cards(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS messages_about_card_idx
    ON messages (about_card_id)
    WHERE about_card_id IS NOT NULL;
