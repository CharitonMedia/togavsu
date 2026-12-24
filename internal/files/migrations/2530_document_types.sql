-- +goose Up
-- core-document-types range 2530-2539.
-- The firm's own document type list, shaped like doc_categories, and the type staff set
-- on a file. files.document_type (migration 2500) stays as the imported source text.
CREATE TABLE document_types (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  name TEXT NOT NULL UNIQUE,
  description TEXT NOT NULL,
  active INTEGER NOT NULL CHECK (active IN (0, 1))
);
ALTER TABLE files ADD COLUMN document_type_id TEXT REFERENCES document_types (name) ON DELETE RESTRICT;
CREATE INDEX files_document_type_idx ON files (document_type_id) WHERE document_type_id IS NOT NULL;

-- +goose Down
DROP INDEX files_document_type_idx;
ALTER TABLE files DROP COLUMN document_type_id;
DROP TABLE document_types;
