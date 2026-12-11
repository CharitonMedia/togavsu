-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.7 and 5.8).
-- One autopay trust deposit per processor transaction, across every matter. Each deposit an
-- autopay records (a held charge paid, or an occurrence set aside) saves its processor and
-- transaction id here in the same transaction as the payment, so the primary key holds even
-- when two events for the same transaction race. A transaction already deposited on one
-- matter and reported again for another records nothing more: the event is set aside and
-- the charge gets attention transaction_conflict for staff. An occurrence whose amount or
-- due date doesn't match the stored schedule doesn't count as that scheduled payment: its
-- money is recorded once as a set-aside deposit and the charge gets attention
-- occurrence_mismatch. No column holds a card number, bank account number, token or key.
CREATE TABLE invoice_autopay_deposits (
  processor TEXT NOT NULL CHECK (processor <> ''),
  transaction_id TEXT NOT NULL CHECK (transaction_id <> ''),
  matter_id TEXT NOT NULL,
  payment_id TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (processor, transaction_id)
);

-- Deposits recorded before this migration: each completed trust deposit with a transaction
-- id from an autopay processor on a matter that has an autopay (not the autopay's own
-- source payment). A transaction already deposited on more than one matter keeps every
-- deposit it has, since that money is in trust; the row here names the one a charge was
-- paid from, or else the earliest, and a new report of that transaction for any other
-- matter is set aside.
INSERT INTO invoice_autopay_deposits (processor, transaction_id, matter_id, payment_id, created_at)
SELECT DISTINCT ON (d.processor, d.transaction_id) d.processor, d.transaction_id, d.matter_id, d.payment_id, d.created_at
FROM (
  SELECT b.body::jsonb->>'Source' AS processor, b.body::jsonb->>'ReferenceNumber' AS transaction_id, b.body::jsonb->>'MatterID' AS matter_id, b.id AS payment_id,
    COALESCE((b.body::jsonb->>'CreatedAt')::timestamptz, now()) AS created_at,
    EXISTS (SELECT 1 FROM invoice_autopay_charges c WHERE c.payment_id = b.id) AS charged
  FROM core.billing_records b
  WHERE b.kind = 'payment' AND b.body::jsonb->>'fee_type' = 'trust_deposit' AND b.body::jsonb->>'Status' = 'completed'
    AND COALESCE(b.body::jsonb->>'ReferenceNumber', '') <> '' AND COALESCE(b.body::jsonb->>'Source', '') <> ''
    AND b.body::jsonb->>'Source' IN (SELECT processor FROM invoice_autopay)
    AND b.body::jsonb->>'MatterID' IN (SELECT matter_id FROM invoice_autopay)
    AND b.id NOT IN (SELECT source_payment_id FROM invoice_autopay)
) d
ORDER BY d.processor, d.transaction_id, d.charged DESC, d.created_at, d.payment_id;

ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown', 'occurrence_mismatch', 'transaction_conflict'));

-- +goose Down
UPDATE invoice_autopay_charges SET attention = 'set_aside' WHERE attention IN ('occurrence_mismatch', 'transaction_conflict');
ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown'));
DROP TABLE invoice_autopay_deposits;
