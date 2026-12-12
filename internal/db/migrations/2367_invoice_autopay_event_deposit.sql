-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.8). Expand-only.
-- The deposit a set-aside occurrence event recorded. A paid occurrence set aside for a
-- charge (one whose amount or date didn't match its schedule, or one the core didn't hold
-- as scheduled) records its money once as a trust deposit on the autopay's matter; its
-- event row saves that deposit's transaction id here, in the same transaction, so the
-- core can tell later whether money for the charge is held as a trust deposit on its
-- matter (invoice_autopay_deposits, by module and transaction). A set-aside event that
-- recorded no deposit, such as a failure or a transaction already recorded on another
-- matter or charge, keeps it empty. 2360-2367 ship together, so no database holds a
-- set-aside event from before this migration. No column holds a card number, bank
-- account number, token or key.
ALTER TABLE invoice_autopay_module_events ADD COLUMN deposit_transaction_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE invoice_autopay_module_events DROP COLUMN deposit_transaction_id;
