-- +goose Up
-- portable-document-write range 2430-2439, proposed for the integration lead.
-- One row reserves a source file and records the provenance of the new matter
-- document written from its verified original. It does not alter files, grant
-- access, or store the original bytes.
CREATE TABLE portable_document_provenance (
  installation_id TEXT NOT NULL,
  source_system TEXT NOT NULL,
  dataset_id TEXT NOT NULL,
  source_file_id TEXT NOT NULL,
  source_version_id TEXT NOT NULL,
  source_version_number BIGINT NOT NULL,
  file_id TEXT NOT NULL REFERENCES files (id) ON DELETE RESTRICT,
  version_id TEXT NOT NULL REFERENCES file_versions (id) ON DELETE RESTRICT,
  size_bytes BIGINT NOT NULL,
  sha256 TEXT NOT NULL,
  media_type TEXT NOT NULL,
  matter_id TEXT NOT NULL REFERENCES matters (id) ON DELETE RESTRICT,
  folder_id TEXT NOT NULL DEFAULT '',
  display_name TEXT NOT NULL,
  archive_sha256 TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  created_by TEXT NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  PRIMARY KEY (installation_id, source_system, dataset_id, source_file_id),
  CHECK (installation_id <> ''),
  CHECK (source_system <> ''),
  CHECK (dataset_id <> ''),
  CHECK (source_file_id <> ''),
  CHECK (source_version_id <> ''),
  CHECK (source_version_number = 1),
  CHECK (file_id <> ''),
  CHECK (version_id <> ''),
  CHECK (size_bytes >= 0),
  CHECK (sha256 <> ''),
  CHECK (media_type <> ''),
  CHECK (matter_id <> ''),
  CHECK (display_name <> ''),
  CHECK (archive_sha256 <> ''),
  CHECK (created_by <> '')
);

CREATE UNIQUE INDEX portable_document_provenance_file
  ON portable_document_provenance (file_id);

CREATE UNIQUE INDEX portable_document_provenance_version
  ON portable_document_provenance (version_id);

-- +goose Down
DROP TABLE portable_document_provenance;
