-- +goose Up
-- Preserve the destination provenance namespace in database backups.
CREATE TABLE portable_installation_identity (
  singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  installation_id TEXT NOT NULL CHECK (octet_length(installation_id) BETWEEN 1 AND 255),
  legacy_candidate TEXT NOT NULL DEFAULT '',
  provisional BOOLEAN NOT NULL DEFAULT FALSE
);

-- Preserve recovered audit rows for history without treating them as staged
-- import authority in the dataset restored from the backup.
CREATE TABLE portable_recovered_audit (
  audit_id TEXT PRIMARY KEY
);

-- Older cores replayed the outgoing audit ledger without recording which
-- entries came from the backup. If one started a restore, this version
-- cannot distinguish those entries. Preserve the history but require fresh
-- staging and approval. The committed contact and document provenance stays.
INSERT INTO portable_recovered_audit (audit_id)
SELECT id FROM audit_log
WHERE (entity LIKE 'portable!_import!_%' ESCAPE '!'
       OR entity IN ('portable_contact_approval', 'portable_document_approval'))
  AND EXISTS (SELECT 1 FROM audit_log WHERE entity = 'restore' AND field = 'started');

-- A carried record or an older core can write under the former destination
-- namespace while a newer core is running. Reserve each source ID across
-- namespaces in this firm database, even before startup reconciles the identity.
CREATE UNIQUE INDEX portable_contact_provenance_dataset_source
  ON portable_contact_provenance (source_system, dataset_id, entity, source_id);
CREATE UNIQUE INDEX portable_document_provenance_dataset_source
  ON portable_document_provenance (source_system, dataset_id, source_file_id);

INSERT INTO portable_installation_identity (installation_id)
SELECT MIN(installation_id) FROM (
  SELECT installation_id FROM portable_contact_provenance
  UNION ALL
  SELECT installation_id FROM portable_document_provenance
) AS existing_provenance
HAVING MIN(installation_id) = MAX(installation_id);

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
DROP INDEX portable_document_provenance_dataset_source;
DROP INDEX portable_contact_provenance_dataset_source;
DROP TABLE portable_recovered_audit;
DROP TABLE portable_installation_identity;
