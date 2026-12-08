-- +goose Up
-- PRD 8.21: files already in the system when Doc Tender is installed wait for a person
-- to press Process with Doc Tender; the nightly sweep covers only files that arrive
-- after. The cutoff is the newest file's creation time when this runs (0 on a new
-- install), so the sweep skips every file created at or before it.
INSERT INTO doc_tender_mail (kind, sent_at, sent_on)
SELECT 'installed', COALESCE(MAX(created_at), 0), '' FROM files
ON CONFLICT (kind) DO NOTHING;

-- +goose Down
DELETE FROM doc_tender_mail WHERE kind = 'installed';
