-- +goose Up
-- PRD batch 3 section 7.4 and B3-ALL-04: a statement file waiting on the Import page's
-- CSV mapping or statement pick. The page forms carry only this row's id, never the
-- file. content is the file sealed with a key the running core holds only in memory,
-- so the row holds no readable bank account number and is useless after a restart.
-- The row belongs to the person who uploaded it and to one trust account. It is
-- deleted when the import finishes or the person uploads another file for the account,
-- and rows older than the firm's idle sign-out time are deleted on the next upload.
CREATE TABLE bank_import_uploads (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  file_name TEXT NOT NULL,
  content BYTEA NOT NULL
);
CREATE INDEX bank_import_uploads_owner_idx ON bank_import_uploads (created_by, trust_account_id);
CREATE INDEX bank_import_uploads_created_idx ON bank_import_uploads (created_at);

-- +goose Down
DROP TABLE bank_import_uploads;
