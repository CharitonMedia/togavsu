-- +goose Up
-- admin-settings migration range 2100-2149
-- files.default_backend now decides where new files go. An install that marked a storage
-- other than local disk as default, and never saved the setting, gets the setting saved
-- as that storage's kind, so new files keep going where they went before the upgrade.
-- "Never saved" is no row, or the row the reference seed wrote at install (the system
-- user's, never updated). That row keeps its timestamps so Down can find it.
UPDATE settings SET value = (
    SELECT kind FROM storage_backends
    WHERE is_default = 1 AND drop_folder = 0 AND kind <> 'local_disk'
    ORDER BY created_at, id
    LIMIT 1)
WHERE key = 'files.default_backend' AND value = 'local_disk'
  AND created_by = '019b76da-a800-7000-8000-000000000001' AND created_at = updated_at
  AND EXISTS (SELECT 1 FROM storage_backends WHERE is_default = 1 AND drop_folder = 0 AND kind <> 'local_disk');

INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
SELECT 'files.default_backend.2100', 0, 0, 'migration', 'files.default_backend', kind
FROM storage_backends
WHERE is_default = 1 AND drop_folder = 0 AND kind <> 'local_disk'
  AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'files.default_backend')
ORDER BY created_at, id
LIMIT 1;

-- +goose Down
DELETE FROM settings WHERE id = 'files.default_backend.2100';
UPDATE settings SET value = 'local_disk'
WHERE key = 'files.default_backend' AND value <> 'local_disk'
  AND created_by = '019b76da-a800-7000-8000-000000000001' AND created_at = updated_at;
