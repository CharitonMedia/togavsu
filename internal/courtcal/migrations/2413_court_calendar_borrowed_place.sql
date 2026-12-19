-- +goose Up
-- location_file_id is the file that supplied a courtroom copied onto another file's
-- proposal, so a caller who can't read that file doesn't get the place.
-- supersedes_id is the accepted proposal whose calendar entry a newer version of
-- an attachment changed; the new proposal waits for review beside the old entry.
ALTER TABLE court_calendar_proposals ADD COLUMN location_file_id TEXT NOT NULL DEFAULT '';
ALTER TABLE court_calendar_proposals ADD COLUMN supersedes_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE court_calendar_proposals DROP COLUMN supersedes_id;
ALTER TABLE court_calendar_proposals DROP COLUMN location_file_id;
