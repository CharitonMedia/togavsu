-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.8). Expand-only.
-- The one payment each processor transaction became. A processor (a payment module, or
-- built-in LawPay) can report one transaction more than once: under two processor grants,
-- as an autopay occurrence, or as a payment plan's installment. Every path that records a
-- payment for a transaction claims its row here in the same transaction that posts the
-- payment, so the primary key holds across grants, matters and core processes: a second
-- payment for the same transaction finds the row already held by the first and records
-- nothing, and the core answers it as a conflict (or flags the autopay charge
-- transaction_conflict). A path that reuses the payment already recorded for the
-- transaction claims the same payment id and goes on. invoice_autopay_deposits still says
-- which matter an autopay deposit went to; this table holds every kind of payment.
-- The table starts empty and nothing here reads a table outside the autopay block. A
-- payment recorded before it (a plan's earlier installment, a portal payment) holds no row;
-- the autopay deposit path still finds such a payment by its reference. No column holds a
-- card number, bank account number, token or key.
CREATE TABLE invoice_autopay_transaction_payments (
  processor TEXT NOT NULL CHECK (processor <> ''),
  transaction_id TEXT NOT NULL CHECK (transaction_id <> ''),
  payment_id TEXT NOT NULL CHECK (payment_id <> ''),
  created_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (processor, transaction_id)
);

-- +goose Down
DROP TABLE invoice_autopay_transaction_payments;
