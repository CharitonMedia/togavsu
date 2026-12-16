-- +goose Up
-- claim_token is the worker's claim. Finish and requeue match it, so an older
-- worker cannot complete a job a newer rendition or a new claim has taken.
-- time_file_id is the file that supplied a clock copied onto another file's proposal.
ALTER TABLE court_calendar_jobs ADD COLUMN claim_token TEXT NOT NULL DEFAULT '';
ALTER TABLE court_calendar_proposals ADD COLUMN time_file_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE court_calendar_proposals DROP COLUMN time_file_id;
ALTER TABLE court_calendar_jobs DROP COLUMN claim_token;
