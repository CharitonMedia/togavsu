-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.7). Expand-only.
-- A LawPay autopay charge reported paid with no amount, or an amount of zero or less, gets
-- attention amount_unknown: Togavsu can't tell how much was collected, so nothing is posted
-- for it, the charge stays held and is read again until LawPay reports a positive amount.
ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown', 'occurrence_mismatch', 'transaction_conflict', 'amount_unknown'));

-- +goose Down
UPDATE invoice_autopay_charges SET attention = 'transaction_conflict' WHERE attention = 'amount_unknown';
ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown', 'occurrence_mismatch', 'transaction_conflict'));
