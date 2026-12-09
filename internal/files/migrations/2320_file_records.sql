-- +goose Up
-- b3-file-records range 2320-2329 (REC-01 to REC-04).
-- A file created as a record keeps its content and its place for good: Patrick's Dec 9,
-- 2026 ruling that a filed text can never be edited or deleted. Only the insert sets
-- record. The files service refuses every change first with a plain sentence; this
-- guard refuses the same changes from any other route. A record file's name, folder,
-- category, status and sharing still change, so Doc Tender can name and file it.
ALTER TABLE files ADD COLUMN record BOOLEAN NOT NULL DEFAULT false;

-- SQL string bodies keep functions opaque to the existing core-table inventory.
-- +goose StatementBegin
CREATE FUNCTION core.guard_file_record() RETURNS trigger LANGUAGE plpgsql AS '
BEGIN
 IF TG_OP = ''TRUNCATE'' THEN
  IF EXISTS (SELECT 1 FROM core.files WHERE record) THEN
   RAISE EXCEPTION ''This file is kept as a record and can''''t be changed or deleted.'';
  END IF;
  RETURN NULL;
 END IF;
 IF TG_OP = ''DELETE'' THEN
  IF OLD.record THEN
   RAISE EXCEPTION ''This file is kept as a record and can''''t be changed or deleted.'';
  END IF;
  RETURN OLD;
 END IF;
 IF NOT OLD.record THEN
  IF NEW.record THEN
   RAISE EXCEPTION ''Only a new file can be kept as a record.'';
  END IF;
  RETURN NEW;
 END IF;
 IF NOT NEW.record
  OR NEW.current_version_id IS DISTINCT FROM OLD.current_version_id
  OR NEW.trashed_at IS DISTINCT FROM OLD.trashed_at
  OR (to_jsonb(NEW)->''purged_at'') IS DISTINCT FROM (to_jsonb(OLD)->''purged_at'')
  OR (OLD.matter_id IS NOT NULL AND NEW.matter_id IS DISTINCT FROM OLD.matter_id) THEN
  RAISE EXCEPTION ''This file is kept as a record and can''''t be changed or deleted.'';
 END IF;
 RETURN NEW;
END ';
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION core.guard_file_record_version() RETURNS trigger LANGUAGE plpgsql AS '
DECLARE
 target TEXT;
BEGIN
 IF TG_OP = ''TRUNCATE'' THEN
  IF EXISTS (SELECT 1 FROM core.files WHERE record) THEN
   RAISE EXCEPTION ''This file is kept as a record and can''''t be changed or deleted.'';
  END IF;
  RETURN NULL;
 END IF;
 IF TG_OP = ''INSERT'' THEN
  target := NEW.file_id;
 ELSE
  target := OLD.file_id;
 END IF;
 IF EXISTS (SELECT 1 FROM core.files WHERE id = target AND record) THEN
  IF TG_OP <> ''INSERT'' OR EXISTS (SELECT 1 FROM core.file_versions WHERE file_id = target) THEN
   RAISE EXCEPTION ''This file is kept as a record and can''''t be changed or deleted.'';
  END IF;
 END IF;
 IF TG_OP = ''DELETE'' THEN
  RETURN OLD;
 END IF;
 RETURN NEW;
END ';
-- +goose StatementEnd
CREATE TRIGGER file_record_guard BEFORE UPDATE OR DELETE ON files
 FOR EACH ROW EXECUTE FUNCTION core.guard_file_record();
CREATE TRIGGER file_record_no_truncate BEFORE TRUNCATE ON files
 FOR EACH STATEMENT EXECUTE FUNCTION core.guard_file_record();
CREATE TRIGGER file_record_version_guard BEFORE INSERT OR UPDATE OR DELETE ON file_versions
 FOR EACH ROW EXECUTE FUNCTION core.guard_file_record_version();
CREATE TRIGGER file_record_version_no_truncate BEFORE TRUNCATE ON file_versions
 FOR EACH STATEMENT EXECUTE FUNCTION core.guard_file_record_version();

-- +goose Down
DROP TRIGGER file_record_version_no_truncate ON file_versions;
DROP TRIGGER file_record_version_guard ON file_versions;
DROP TRIGGER file_record_no_truncate ON files;
DROP TRIGGER file_record_guard ON files;
DROP FUNCTION core.guard_file_record_version();
DROP FUNCTION core.guard_file_record();
ALTER TABLE files DROP COLUMN record;
