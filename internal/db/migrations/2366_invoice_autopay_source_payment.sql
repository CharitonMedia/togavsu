-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.8). Expand-only.
-- A completed processor payment turns autopay on once. Two core processes can each take a
-- callback for the same payment; the second one's insert of an autopay for that payment
-- fails here, inside the transaction that would turn it on, so it can't replace the
-- first autopay or bring back one that was stopped. Rows with no source payment are left
-- alone. 2360-2366 ship together, so no database holds two autopays for one payment.
CREATE UNIQUE INDEX invoice_autopay_source_payment ON invoice_autopay (source_payment_id) WHERE source_payment_id <> '';

-- +goose Down
DROP INDEX invoice_autopay_source_payment;
