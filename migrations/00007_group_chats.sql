-- +goose Up
ALTER TABLE chats
ADD COLUMN title TEXT;
-- +goose Down
ALTER TABLE chats
DROP COLUMN title;