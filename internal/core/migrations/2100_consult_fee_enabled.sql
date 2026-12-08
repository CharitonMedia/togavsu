-- +goose Up
-- Settings rows only exist for values the admin saved. Preserve consultation
-- charges for firms with a saved fee, without supplying an amount or changing
-- an explicit choice of the new switch.
INSERT INTO settings (id, created_at, updated_at, created_by, key, value)
SELECT '01a25358-4000-7000-8000-000000002100', created_at, updated_at, created_by,
       'lawpay.consult_fee_enabled', 'true'
FROM settings
WHERE key IN ('lawpay.consult_fee_cents', 'lawpay.emergency_fee_cents')
  AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'lawpay.consult_fee_enabled')
ORDER BY key
LIMIT 1;

-- +goose Down
DELETE FROM settings WHERE id = '01a25358-4000-7000-8000-000000002100'
  AND key = 'lawpay.consult_fee_enabled';
