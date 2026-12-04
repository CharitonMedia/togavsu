-- +goose Up
-- PMS payment metadata (fee_type, processed_at, failure_reason, webhook_payload,
-- refunded_at, refund_confirmation_id) stays in the existing payment document.
-- Log equivalents use the existing transactional document store: one UUID per
-- delivery/error, with raw payload and received-at in the body, never deduplicated.
CREATE UNIQUE INDEX billing_lawpay_transaction ON core.billing_records ((body::jsonb->>'reference_number'))
WHERE kind = 'payment' AND body::jsonb->>'source' = 'lawpay' AND body::jsonb->>'reference_number' <> '';
CREATE INDEX billing_lawpay_webhook_transaction ON core.billing_records ((body::jsonb->>'lawpay_transaction_id'))
WHERE kind = 'lawpay_webhook_log';
CREATE INDEX billing_payment_error_matter ON core.billing_records ((body::jsonb->>'matter_id'))
WHERE kind = 'payment_error_log';
-- +goose Down
DROP INDEX core.billing_payment_error_matter;
DROP INDEX core.billing_lawpay_webhook_transaction;
DROP INDEX core.billing_lawpay_transaction;
