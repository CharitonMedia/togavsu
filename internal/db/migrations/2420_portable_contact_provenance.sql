-- +goose Up
-- portable-contacts-commit range 2420-2429, proposed for the integration lead.
-- One row reserves a verified source identity and records the provenance of the
-- new contact written from an approved contacts-only commit. It does not alter
-- contacts, grant access, or store the contact projection.
CREATE TABLE portable_contact_provenance (
  installation_id TEXT NOT NULL,
  source_system TEXT NOT NULL,
  dataset_id TEXT NOT NULL,
  entity TEXT NOT NULL,
  source_id TEXT NOT NULL,
  contact_id TEXT NOT NULL DEFAULT '',
  projection_sha256 TEXT NOT NULL,
  revision TEXT NOT NULL,
  job_id TEXT NOT NULL,
  profile_id TEXT NOT NULL,
  namespace TEXT NOT NULL,
  evidence_reference TEXT NOT NULL,
  evidence_revision TEXT NOT NULL,
  archive_digest TEXT NOT NULL,
  binding_audit_id TEXT NOT NULL,
  format_version TEXT NOT NULL,
  schema_sha256 TEXT NOT NULL,
  table_version TEXT NOT NULL,
  source_created_at TEXT NOT NULL DEFAULT '',
  source_updated_at TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  PRIMARY KEY (installation_id, source_system, dataset_id, entity, source_id),
  CHECK (installation_id <> ''),
  CHECK (source_system <> ''),
  CHECK (dataset_id <> ''),
  CHECK (entity = 'contacts'),
  CHECK (source_id <> ''),
  CHECK (projection_sha256 <> ''),
  CHECK (revision <> ''),
  CHECK (binding_audit_id <> ''),
  CHECK (created_by <> '')
);

-- A committed contact is reserved once. The empty contact_id exists only inside
-- the transaction that fills it before commit.
CREATE UNIQUE INDEX portable_contact_provenance_contact
  ON portable_contact_provenance (contact_id)
  WHERE contact_id <> '';

-- +goose Down
DROP TABLE portable_contact_provenance;
