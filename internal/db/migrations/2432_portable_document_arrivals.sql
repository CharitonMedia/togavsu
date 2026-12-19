-- +goose Up
-- portable-document-write range 2430-2439, proposed for the integration lead.
-- One row per approved portable original that owes the after-commit arrival
-- notice (file.version_created to Doc Tender). The import transaction inserts
-- it with the file, so it exists exactly when that commit landed, even when the
-- commit reply was lost. A delivery claims it for a lease and then marks it
-- delivered, so a later replay finds an undelivered notice and sends it, and a
-- delivered one is not sent again. It does not store bytes or grant access.
CREATE TABLE portable_document_arrivals (
  version_id TEXT PRIMARY KEY REFERENCES file_versions (id) ON DELETE RESTRICT,
  file_id TEXT NOT NULL REFERENCES files (id) ON DELETE RESTRICT,
  created_at BIGINT NOT NULL,
  claimed_until BIGINT NOT NULL DEFAULT 0,
  delivered_at BIGINT NOT NULL DEFAULT 0,
  CHECK (version_id <> ''),
  CHECK (file_id <> ''),
  CHECK (claimed_until >= 0),
  CHECK (delivered_at >= 0)
);

CREATE UNIQUE INDEX portable_document_arrivals_file
  ON portable_document_arrivals (file_id);

-- +goose Down
DROP TABLE portable_document_arrivals;
