-- +goose Up
-- A05 range 2620-2629. This version sits above origin/main 2600 so Goose can apply
-- it on an existing install; a trust-range 400-499 version would arrive out of order.
-- 2610-2619 stays free for other work that reserved that block.
--
-- New reversals store entry_type reversal. Older reversal rows kept the original
-- type and set reverses_id; those rows stay as they are. The ledger is append-only,
-- so this migration only widens the CHECK.
ALTER TABLE trust_ledger DROP CONSTRAINT IF EXISTS trust_ledger_entry_type_check;
ALTER TABLE trust_ledger ADD CONSTRAINT trust_ledger_entry_type_check
  CHECK (entry_type IN ('deposit', 'withdrawal', 'transfer_to_operating', 'refund', 'adjustment', 'reversal'));

-- +goose Down
ALTER TABLE trust_ledger DROP CONSTRAINT IF EXISTS trust_ledger_entry_type_check;
ALTER TABLE trust_ledger ADD CONSTRAINT trust_ledger_entry_type_check
  CHECK (entry_type IN ('deposit', 'withdrawal', 'transfer_to_operating', 'refund', 'adjustment'));
