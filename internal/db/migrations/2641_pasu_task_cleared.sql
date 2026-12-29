-- +goose Up
-- pasu-task-progress range 2640-2649.
-- When a finished task was cleared off the boards, or null while it is on them. The
-- task and its history stay as they are, and an older core can ignore this column.
ALTER TABLE pasu_tasks ADD COLUMN cleared_at BIGINT;

-- +goose Down
ALTER TABLE pasu_tasks DROP COLUMN cleared_at;
