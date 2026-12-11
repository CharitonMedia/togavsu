-- +goose Up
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
-- The rows filled here are kept: they are the same claims the running core makes, and
-- 2371's Down drops the whole table.
SELECT 1;
