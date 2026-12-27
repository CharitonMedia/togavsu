-- +goose Up
-- updated_at is an instant. A later firm time zone cannot recover the
-- calendar day used to calculate spendable funds from that instant.
-- Core rebuilds legacy rows from the ledger on startup.
ALTER TABLE trust_balance_cache ADD COLUMN balance_day TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE trust_balance_cache DROP COLUMN balance_day;
