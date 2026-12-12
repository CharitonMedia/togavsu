-- +goose Up
-- delete_backup_id is the backup a delete-data uninstall checked before it deleted
-- anything. It is saved before the module's data volume goes, so an uninstall that
-- stops partway (the volume gone, the schema not yet dropped) finishes on a retry
-- against the same backup. Empty when no delete is under way.
ALTER TABLE modules ADD COLUMN delete_backup_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE modules DROP COLUMN delete_backup_id;
