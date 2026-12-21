-- +goose Up
-- Preserve the destination provenance namespace in database backups.
CREATE TABLE portable_installation_identity (
  singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  installation_id TEXT NOT NULL CHECK (octet_length(installation_id) BETWEEN 1 AND 255),
  legacy_candidate TEXT NOT NULL DEFAULT '',
  provisional BOOLEAN NOT NULL DEFAULT FALSE,
  registration_recovery BOOLEAN NOT NULL DEFAULT FALSE
);

-- Every accepted overlapping namespace remains part of this database's
-- evidence history after another restore, even on a new staging volume.
CREATE TABLE portable_installation_alias (
  installation_id TEXT PRIMARY KEY CHECK (octet_length(installation_id) BETWEEN 1 AND 255)
);

-- Preserve recovered audit rows for history without treating them as staged
-- import authority in the dataset restored from the backup.
CREATE TABLE portable_recovered_audit (
  audit_id TEXT PRIMARY KEY
);

-- A carried record or an older core can write under the former destination
-- namespace while a newer core is running. Reserve each source ID across
-- namespaces when the legacy data permits it. Core keeps imports unavailable
-- if either index is absent; conflicting prior imports remain in the ledger.
-- +goose StatementBegin
DO '
BEGIN
  BEGIN
    CREATE UNIQUE INDEX portable_contact_provenance_dataset_source
      ON portable_contact_provenance (source_system, dataset_id, entity, source_id);
  EXCEPTION WHEN unique_violation THEN
    NULL;
  END;
  BEGIN
    CREATE UNIQUE INDEX portable_document_provenance_dataset_source
      ON portable_document_provenance (source_system, dataset_id, source_file_id);
  EXCEPTION WHEN unique_violation THEN
    NULL;
  END;
END;
';
-- +goose StatementEnd

-- Core reconciles committed provenance and confirmed associations together
-- before creating the singleton on an upgraded database.

-- Explicit duplicate imports have their own upload-specific receipt. The
-- original source reservation remains authoritative for ordinary replay.
CREATE UNIQUE INDEX portable_contact_provenance_original
  ON portable_contact_provenance (source_system, dataset_id, entity, source_id, contact_id);

CREATE TABLE portable_contact_duplicate (
  job_id TEXT NOT NULL,
  source_system TEXT NOT NULL,
  dataset_id TEXT NOT NULL,
  source_id TEXT NOT NULL,
  entity TEXT NOT NULL DEFAULT 'contacts' CHECK (entity = 'contacts'),
  -- Contact projection is flushed at the end of the same transaction.
  contact_id TEXT NOT NULL UNIQUE REFERENCES contacts(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
  original_contact_id TEXT NOT NULL,
  projection_sha256 TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  PRIMARY KEY (job_id, source_system, dataset_id, source_id),
  -- A receipt cannot be carried back without its source reservation.
  FOREIGN KEY (source_system, dataset_id, entity, source_id, original_contact_id)
    REFERENCES portable_contact_provenance(source_system, dataset_id, entity, source_id, contact_id)
    DEFERRABLE INITIALLY DEFERRED
);

-- +goose Down
DROP TABLE portable_contact_duplicate;
DROP INDEX portable_contact_provenance_original;
DROP INDEX IF EXISTS portable_document_provenance_dataset_source;
DROP INDEX IF EXISTS portable_contact_provenance_dataset_source;
DROP TABLE portable_recovered_audit;
DROP TABLE portable_installation_alias;
DROP TABLE portable_installation_identity;
