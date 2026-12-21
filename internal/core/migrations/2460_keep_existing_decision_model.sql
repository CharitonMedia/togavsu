-- +goose Up
-- The firm name and backup passphrase distinguish a configured installation
-- from a fresh one. Keep its old implicit decision route even if an older core
-- deletes the override while a replacement is being retried.
-- Never write the live address here: the still-serving core may be saving it
-- and about to audit that save in its own transaction.
-- PostgreSQL 17 has no uuidv7(); combine a millisecond timestamp and version
-- nibble with the variant and random fields of a fresh RFC UUID.
WITH stamp AS (
  SELECT now, lpad(to_hex(now / 1000), 12, '0') AS ms
  FROM (SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint AS now) t
), marked AS (
  INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
  SELECT substr(ms, 1, 8) || '-' || substr(ms, 9, 4) || '-7' || substr(gen_random_uuid()::text, 16),
    now, now, '019b76da-a800-7000-8000-000000000001', 'doctender._legacy_laya_default', 'true'
  FROM stamp
  WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'firm.name' AND value <> '')
    AND EXISTS (SELECT 1 FROM settings WHERE key = 'backups.passphrase' AND value <> '')
  ON CONFLICT (key) DO NOTHING
  RETURNING id, created_at, created_by, key, value
)
INSERT INTO audit_log (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
SELECT substr(id, 1, 15) || substr(gen_random_uuid()::text, 16), created_at, created_at, created_by, created_by,
  '', 'system', 'setting', encode(sha256(convert_to('setting:' || key, 'UTF8')), 'hex'),
  key, '', value, 'migration 2460: preserve the existing implicit decision route'
FROM marked;

-- +goose Down
-- Older code already knows its own default. Remove only our internal marker,
-- not the address an administrator may have set or the append-only audit record.
DELETE FROM settings
WHERE key = 'doctender._legacy_laya_default' AND value = 'true'
  AND created_by = '019b76da-a800-7000-8000-000000000001' AND updated_at = created_at;
