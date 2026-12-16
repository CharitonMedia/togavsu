-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.8). Expand-only.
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
-- Backfill existing transaction claims in the same migration as table creation, so
-- rollback removes the derived table without altering any original payments. No column holds a
-- card number, bank account number, token or key.
CREATE TABLE invoice_autopay_transaction_payments (
  processor TEXT NOT NULL CHECK (processor <> ''),
  transaction_id TEXT NOT NULL CHECK (transaction_id <> ''),
  payment_id TEXT NOT NULL CHECK (payment_id <> ''),
  created_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (processor, transaction_id)
);

-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.8). Expand-only.
-- Fills invoice_autopay_transaction_payments (2371) for the processor transactions a
-- database already recorded before that table existed, so a transaction recorded then
-- (a plan's installment, a payment under a processor grant, an autopay deposit, a portal
-- payment) is still one payment after the upgrade: a later report of it finds its row and
-- records nothing more. Each source fills only transactions that have no row yet, and a
-- row already there is kept (ON CONFLICT DO NOTHING), so the order below is the order of
-- trust:
-- 1. an autopay trust deposit (invoice_autopay_deposits) names its processor, transaction
--    and payment;
-- 2. a paid autopay charge (invoice_autopay_charges) names its processor, transaction and
--    the payment it was marked paid with;
-- 3. any other payment (core payments, kept in step with every billing payment) names its
--    processor as its source and its transaction as its reference number. Two payments
--    with the same source and reference give the completed one, then the oldest id.
-- A payment with no source or no reference holds no transaction and gets no row. Nothing
-- here changes a payment, a deposit or a charge.
INSERT INTO invoice_autopay_transaction_payments (processor, transaction_id, payment_id, created_at)
SELECT processor, transaction_id, payment_id, created_at FROM invoice_autopay_deposits
WHERE processor <> '' AND transaction_id <> '' AND payment_id <> ''
ON CONFLICT (processor, transaction_id) DO NOTHING;

INSERT INTO invoice_autopay_transaction_payments (processor, transaction_id, payment_id, created_at)
SELECT DISTINCT ON (processor, lawpay_transaction_id) processor, lawpay_transaction_id, payment_id, updated_at FROM invoice_autopay_charges
WHERE processor <> '' AND lawpay_transaction_id <> '' AND payment_id <> ''
ORDER BY processor, lawpay_transaction_id, id
ON CONFLICT (processor, transaction_id) DO NOTHING;

INSERT INTO invoice_autopay_transaction_payments (processor, transaction_id, payment_id, created_at)
SELECT DISTINCT ON (source, reference_number) source, reference_number, id, CURRENT_TIMESTAMP FROM payments
WHERE source <> '' AND reference_number <> ''
ORDER BY source, reference_number, CASE WHEN status = 'completed' THEN 0 ELSE 1 END, id
ON CONFLICT (processor, transaction_id) DO NOTHING;


-- +goose Down
DROP TABLE invoice_autopay_transaction_payments;
