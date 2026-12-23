-- +goose Up
-- IMPORT-04: preserve valid invoice links on append-only trust ledger entries.
ALTER TABLE trust_ledger_details ADD COLUMN invoice_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE trust_ledger_details DROP COLUMN invoice_id;
