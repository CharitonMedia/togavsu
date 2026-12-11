-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.8). Expand-only.
-- The one payment each processor initialization (a processor's grant) recorded. A grant
-- records one payment: its own, under the payment id it reserved, or an autopay trust
-- deposit already recorded for the same processor transaction, which it reuses. The
-- recording claims its row here in the same transaction that posts or reuses the payment,
-- so a second payment under the same grant fails on the primary key and records nothing,
-- and a deposit one grant reused can't be claimed by another grant (the unique payment
-- id). The core answers either failure as a conflict. invoice_autopay_charges gets the same
-- rule: a payment is the deposit of at most one autopay charge. The billing record of the
-- initialization holds a JSON body, so the constraint lives in this table instead.
-- 2240-2248 ship together, so no database holds a grant payment or two charges with one
-- payment from before this migration, and nothing here reads a table outside the
-- autopay block. No column holds a card number, bank account number, token or key.
CREATE TABLE invoice_autopay_grant_payments (
  initialization_id TEXT PRIMARY KEY CHECK (initialization_id <> ''),
  payment_id TEXT NOT NULL CHECK (payment_id <> ''),
  created_at TIMESTAMPTZ NOT NULL,
  CONSTRAINT invoice_autopay_grant_payments_payment UNIQUE (payment_id)
);

CREATE UNIQUE INDEX invoice_autopay_charges_payment ON invoice_autopay_charges (payment_id) WHERE payment_id <> '';

-- +goose Down
DROP INDEX invoice_autopay_charges_payment;
DROP TABLE invoice_autopay_grant_payments;
