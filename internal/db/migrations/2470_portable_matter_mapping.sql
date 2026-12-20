-- +goose Up
-- portable-matter-mapping range 2470-2479.
-- One row is the stable mapping from one migrated source matter to the
-- Togavsu matter that received it. A migration file import places a source
-- document only in the matter its source matter id maps to here. A row is
-- never matched by matter name or title, and a stored row is not reassigned.
-- Reserve the source ID across retained installation namespaces in this
-- database. installation_id records which verified upload first linked it.
-- It does not alter matters, grant access, or change a file.
CREATE TABLE portable_matter_mapping (
  installation_id TEXT NOT NULL,
  source_system TEXT NOT NULL,
  dataset_id TEXT NOT NULL,
  source_matter_id TEXT NOT NULL,
  matter_id TEXT NOT NULL REFERENCES matters (id) ON DELETE RESTRICT,
  created_at BIGINT NOT NULL,
  created_by TEXT NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
  PRIMARY KEY (source_system, dataset_id, source_matter_id),
  CHECK (installation_id <> ''),
  CHECK (source_system <> ''),
  CHECK (dataset_id <> ''),
  CHECK (source_matter_id <> ''),
  CHECK (matter_id <> ''),
  CHECK (created_by <> '')
);

-- One Togavsu matter receives at most one source matter from a dataset.
CREATE UNIQUE INDEX portable_matter_mapping_matter
  ON portable_matter_mapping (source_system, dataset_id, matter_id);

-- +goose Down
DROP TABLE portable_matter_mapping;
