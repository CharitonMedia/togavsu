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
-- occurrence_mismatch. The table starts empty: 2240-2245 ship together, so no database
-- holds an autopay deposit from before this migration, and nothing here reads a table
-- outside the autopay block. No column holds a card number, bank account number, token
-- or key.
CREATE TABLE invoice_autopay_deposits (
  processor TEXT NOT NULL CHECK (processor <> ''),
  transaction_id TEXT NOT NULL CHECK (transaction_id <> ''),
  matter_id TEXT NOT NULL,
  payment_id TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (processor, transaction_id)
);

ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown', 'occurrence_mismatch', 'transaction_conflict'));

-- +goose Down
UPDATE invoice_autopay_charges SET attention = 'set_aside' WHERE attention IN ('occurrence_mismatch', 'transaction_conflict');
ALTER TABLE invoice_autopay_charges DROP CONSTRAINT invoice_autopay_charges_attention_check;
ALTER TABLE invoice_autopay_charges ADD CONSTRAINT invoice_autopay_charges_attention_check
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown'));
DROP TABLE invoice_autopay_deposits;
