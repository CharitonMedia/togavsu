-- +goose Up
-- Finished installs without an override used http://laya:8000. Keep that route
-- when its default changes. Reference settings and the setup form run after
-- migration on a fresh install. The firm name and backup passphrase (the last
-- first-run setting written) distinguish a configured install from a fresh one.
-- Postgres 17 has no uuidv7(): use the current millisecond prefix and version
-- nibble, retaining the variant and 74 random bits of a fresh RFC UUID.
WITH stamp AS (
  SELECT now, lpad(to_hex(now / 1000), 12, '0') AS ms
  FROM (SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint AS now) t
), legacy AS (
  SELECT now, substr(ms, 1, 8) || '-' || substr(ms, 9, 4) || '-7' AS prefix
  FROM stamp
  WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'firm.name' AND value <> '')
    AND EXISTS (SELECT 1 FROM settings WHERE key = 'backups.passphrase' AND value <> '')
), mark_legacy AS (
  -- An older core can still delete the address while an already-migrated
  -- upgrade is retried. Keep the legacy default independently of that row.
  INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
  SELECT prefix || substr(gen_random_uuid()::text, 16), now, now,
    '019b76da-a800-7000-8000-000000000001', 'doctender._legacy_laya_default', 'true'
  FROM legacy
  ON CONFLICT (key) DO NOTHING
), kept AS (
  INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
  SELECT prefix || substr(gen_random_uuid()::text, 16), now, now,
    '019b76da-a800-7000-8000-000000000001', 'doctender.laya_url', 'http://laya:8000'
  FROM legacy
  WHERE NOT EXISTS (SELECT 1 FROM settings WHERE key = 'doctender.laya_url')
  RETURNING id, created_at, created_by, key, value
)
INSERT INTO audit_log (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
SELECT substr(id, 1, 15) || substr(gen_random_uuid()::text, 16), created_at, created_at, created_by, created_by,
  '', 'system', 'setting', encode(sha256(convert_to('setting:' || key, 'UTF8')), 'hex'),
  key, value, value, 'migration 2450: keep the existing Doc Tender decision route'
FROM kept;

-- +goose Down
DELETE FROM settings
WHERE key = 'doctender._legacy_laya_default' AND value = 'true'
  AND created_by = '019b76da-a800-7000-8000-000000000001' AND updated_at = created_at;

-- Older code supplies this same default when there is no stored row. Only remove
-- the migration's unchanged row; keep admin writes and the append-only audit log.
DELETE FROM settings s
WHERE s.key = 'doctender.laya_url' AND s.value = 'http://laya:8000'
  AND s.created_by = '019b76da-a800-7000-8000-000000000001'
  AND s.updated_at = s.created_at
  AND EXISTS (
    SELECT 1 FROM audit_log a
    WHERE a.source = 'system' AND a.actor_id = s.created_by AND a.created_at = s.created_at
      AND a.entity = 'setting' AND a.field = s.key
      AND a.entity_id = encode(sha256(convert_to('setting:' || s.key, 'UTF8')), 'hex')
      AND a.old_value = s.value AND a.new_value = s.value
      AND a.reason = 'migration 2450: keep the existing Doc Tender decision route'
  );
