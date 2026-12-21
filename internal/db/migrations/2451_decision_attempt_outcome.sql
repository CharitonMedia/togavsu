-- +goose Up
-- Earlier calls have no separate failed-response row; keep their existing meaning.
ALTER TABLE ai_call_log ADD COLUMN failed BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
-- Keep audit rows. Older cores do not read the standalone outcome column.
ALTER TABLE ai_call_log DROP COLUMN failed;
