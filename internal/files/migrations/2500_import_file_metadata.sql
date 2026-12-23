-- +goose Up
-- import-record-provenance range 2500-2509 (IMPORT-06).
-- Preserves historical import metadata alongside the native immutable file and
-- file_versions rows without altering version immutability or Doc Tender tables.
ALTER TABLE files ADD COLUMN imported BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE files ADD COLUMN source_date TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN source_category TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN document_type TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN import_summary TEXT NOT NULL DEFAULT '';
ALTER TABLE files ADD COLUMN source_status TEXT NOT NULL DEFAULT ''
  CHECK (source_status IN ('', 'available', 'unavailable'));
ALTER TABLE files ADD COLUMN source_unavailable_reason TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE files DROP COLUMN source_unavailable_reason;
ALTER TABLE files DROP COLUMN source_status;
ALTER TABLE files DROP COLUMN import_summary;
ALTER TABLE files DROP COLUMN document_type;
ALTER TABLE files DROP COLUMN source_category;
ALTER TABLE files DROP COLUMN source_date;
ALTER TABLE files DROP COLUMN imported;
