-- +goose Up
-- pasu-task-progress range 2640-2649.
-- An open task someone has started. The state stays 'open', so everything that
-- asks for unfinished work still finds it, and an older core can ignore this column.
-- It only counts while the task is open: readers use (state = 'open' AND in_progress).
ALTER TABLE pasu_tasks ADD COLUMN in_progress BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE pasu_tasks DROP COLUMN in_progress;
