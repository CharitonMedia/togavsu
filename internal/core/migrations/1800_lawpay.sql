-- +goose Up
-- LawPay recovery records live in the existing transactional billing store. These
-- indexes enforce transaction ownership even when two core instances receive a hook.
CREATE UNIQUE INDEX billing_lawpay_transaction ON core.billing_records ((body::jsonb->>'transaction_id'))
WHERE kind = 'lawpay_intent' AND body::jsonb->>'transaction_id' <> '';
CREATE INDEX billing_lawpay_state ON core.billing_records (kind, (body::jsonb->>'state'))
WHERE kind IN ('lawpay_intent', 'lawpay_refund', 'lawpay_exception');
-- +goose Down
DROP INDEX core.billing_lawpay_state;
DROP INDEX core.billing_lawpay_transaction;
