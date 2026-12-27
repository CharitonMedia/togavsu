-- +goose Up
-- f09-doc-tender-skipped range 2600-2609. This version is after origin/main 2590 so
-- Goose can apply it on an existing install; 2004 would arrive out of order.
-- A skipped Doc Tender stage is its own unit status. It is never stored as passed.
ALTER TABLE doc_tender_units DROP CONSTRAINT IF EXISTS doc_tender_units_status_check;
ALTER TABLE doc_tender_units ADD CONSTRAINT doc_tender_units_status_check
  CHECK (status IN ('pending', 'passed', 'failed', 'skipped'));

-- +goose Down
UPDATE doc_tender_units SET status = 'failed' WHERE status = 'skipped';
ALTER TABLE doc_tender_units DROP CONSTRAINT IF EXISTS doc_tender_units_status_check;
ALTER TABLE doc_tender_units ADD CONSTRAINT doc_tender_units_status_check
  CHECK (status IN ('pending', 'passed', 'failed'));
