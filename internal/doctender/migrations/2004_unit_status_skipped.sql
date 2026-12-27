-- +goose Up
-- A skipped Doc Tender stage is its own unit status. It is never stored as passed.
ALTER TABLE doc_tender_units DROP CONSTRAINT IF EXISTS doc_tender_units_status_check;
ALTER TABLE doc_tender_units ADD CONSTRAINT doc_tender_units_status_check
  CHECK (status IN ('pending', 'passed', 'failed', 'skipped'));

-- +goose Down
UPDATE doc_tender_units SET status = 'failed' WHERE status = 'skipped';
ALTER TABLE doc_tender_units DROP CONSTRAINT IF EXISTS doc_tender_units_status_check;
ALTER TABLE doc_tender_units ADD CONSTRAINT doc_tender_units_status_check
  CHECK (status IN ('pending', 'passed', 'failed'));
