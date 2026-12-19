-- +goose Up
-- portable-document-write range 2430-2439, proposed for the integration lead.
-- One row per verified source version of a document imported with its history.
-- Rows installed by 2430 stay in portable_document_provenance and are not rewritten.
-- This table does not store bytes, grant access, or change an existing file.
ALTER TABLE portable_document_provenance DROP CONSTRAINT portable_document_provenance_source_version_number_check;

ALTER TABLE portable_document_provenance ADD CONSTRAINT portable_document_provenance_source_version_number_check CHECK (source_version_number >= 1);

CREATE TABLE portable_document_version_provenance (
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
  PRIMARY KEY (installation_id, source_system, dataset_id, source_file_id, source_version_id),
  FOREIGN KEY (installation_id, source_system, dataset_id, source_file_id)
    REFERENCES portable_document_provenance (installation_id, source_system, dataset_id, source_file_id) ON DELETE RESTRICT,
  CHECK (installation_id <> ''),
  CHECK (source_system <> ''),
  CHECK (dataset_id <> ''),
  CHECK (source_file_id <> ''),
  CHECK (source_version_id <> ''),
  CHECK (source_version_number >= 1),
  CHECK (file_id <> ''),
  CHECK (version_id <> ''),
  CHECK (size_bytes >= 0),
  CHECK (sha256 <> ''),
  CHECK (media_type <> '')
);

CREATE UNIQUE INDEX portable_document_version_provenance_number
  ON portable_document_version_provenance (installation_id, source_system, dataset_id, source_file_id, source_version_number);

CREATE UNIQUE INDEX portable_document_version_provenance_version
  ON portable_document_version_provenance (version_id);

-- +goose Down
DROP TABLE portable_document_version_provenance;

ALTER TABLE portable_document_provenance DROP CONSTRAINT portable_document_provenance_source_version_number_check;

ALTER TABLE portable_document_provenance ADD CONSTRAINT portable_document_provenance_source_version_number_check CHECK (source_version_number = 1);
