-- +goose Up
-- smtp-security-upgrade migration range 2350-2359
-- mail.smtp_security is new. Its default, auto, uses implicit TLS on port 465. Before
-- this upgrade Togavsu always used STARTTLS, on port 465 too. An install that sends
-- system mail on port 465 gets starttls saved, so its mail keeps going out the way it
-- did. The port check matches what auto reads as 465. A fresh install has no port saved
-- when this runs, and an install on any other port keeps auto.
INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
SELECT 'mail.smtp_security.2350', t.now, t.now, '019b76da-a800-7000-8000-000000000001', 'mail.smtp_security', 'starttls'
FROM (SELECT (extract(epoch FROM clock_timestamp()) * 1000000)::bigint AS now) t
WHERE EXISTS (SELECT 1 FROM settings WHERE key = 'mail.smtp_port' AND value ~ '^\+?0*465$')
  AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'mail.smtp_security');

-- The audit log records the change, with the system user as actor.
INSERT INTO audit_log (id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
SELECT gen_random_uuid()::text, s.created_at, s.created_at, '019b76da-a800-7000-8000-000000000001', '019b76da-a800-7000-8000-000000000001',
  '', 'system', 'setting', 'mail.smtp_security', 'value', 'auto', s.value, 'migration 2350: port 465 keeps STARTTLS as before the upgrade'
FROM settings s
WHERE s.id = 'mail.smtp_security.2350'
  AND NOT EXISTS (SELECT 1 FROM audit_log a WHERE a.entity = 'setting' AND a.entity_id = 'mail.smtp_security'
    AND a.reason = 'migration 2350: port 465 keeps STARTTLS as before the upgrade');

-- +goose Down
-- The audit rows stay; the audit log is append-only.
DELETE FROM settings WHERE id = 'mail.smtp_security.2350';
