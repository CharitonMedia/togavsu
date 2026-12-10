-- +goose Up
-- b3-cal-core migration range 2260-2279 (batch 3 PRD 6.2 and 6.6). Counts the tries to
-- send a waiting change the outside calendar refused, so one that keeps failing is
-- marked failed after calendar.sync_retry_limit tries and stops holding up the rest.
-- Expand-only.
ALTER TABLE calendar_event_copies ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0);

-- +goose Down
SELECT 1;
