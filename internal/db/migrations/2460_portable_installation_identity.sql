-- +goose Up
-- Preserve the destination provenance namespace in database backups.
CREATE TABLE portable_installation_identity (
  singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  installation_id TEXT NOT NULL CHECK (octet_length(installation_id) BETWEEN 1 AND 255)
);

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

-- +goose StatementBegin
CREATE FUNCTION require_portable_installation_identity() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  expected TEXT;
BEGIN
  SELECT installation_id INTO expected FROM core.portable_installation_identity WHERE singleton FOR SHARE;
  IF NOT FOUND THEN
    INSERT INTO core.portable_installation_identity (installation_id) VALUES (NEW.installation_id)
      ON CONFLICT (singleton) DO NOTHING;
    SELECT installation_id INTO expected FROM core.portable_installation_identity WHERE singleton FOR SHARE;
  END IF;
  IF expected IS DISTINCT FROM NEW.installation_id THEN
    RAISE EXCEPTION USING ERRCODE = '23514', MESSAGE = 'portable import provenance belongs to a different installation';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER portable_contact_provenance_installation
  BEFORE INSERT OR UPDATE OF installation_id ON portable_contact_provenance
  FOR EACH ROW EXECUTE FUNCTION require_portable_installation_identity();
CREATE TRIGGER portable_document_provenance_installation
  BEFORE INSERT OR UPDATE OF installation_id ON portable_document_provenance
  FOR EACH ROW EXECUTE FUNCTION require_portable_installation_identity();

-- +goose Down
DROP TRIGGER portable_document_provenance_installation ON portable_document_provenance;
DROP TRIGGER portable_contact_provenance_installation ON portable_contact_provenance;
DROP FUNCTION require_portable_installation_identity();
DROP INDEX portable_document_provenance_dataset_source;
DROP INDEX portable_contact_provenance_dataset_source;
DROP TABLE portable_installation_identity;
