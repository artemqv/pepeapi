-- +goose Up
ALTER TABLE chat_members
ADD COLUMN last_read_message_id BIGINT NOT NULL DEFAULT 0
CHECK (last_read_message_id >= 0);

UPDATE chat_members AS cm
SET last_read_message_id = (
    SELECT COALESCE(MAX(m.id), 0)
    FROM messages AS m
    WHERE m.chat_id = cm.chat_id
);

-- +goose Down
ALTER TABLE chat_members
DROP COLUMN last_read_message_id;