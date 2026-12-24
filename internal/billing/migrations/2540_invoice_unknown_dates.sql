-- +goose Up
-- invoice-history-dates range 2540-2549.
-- An import with no known sent or paid date stores a stand-in time. These columns mirror
-- the invoice record's markers, so a reader of core.invoices can tell a stand-in from a
-- real date.
ALTER TABLE invoices ADD COLUMN sent_at_unknown INTEGER NOT NULL DEFAULT 0 CHECK (sent_at_unknown IN (0, 1));
ALTER TABLE invoices ADD COLUMN paid_at_unknown INTEGER NOT NULL DEFAULT 0 CHECK (paid_at_unknown IN (0, 1));

-- Earlier imports already recorded an unknown sent date on the invoice record. None
-- recorded an unknown paid date, and those are not guessed at here.
UPDATE invoices SET sent_at_unknown = 1
FROM billing_records r
WHERE r.kind = 'invoice' AND r.id = invoices.id AND r.body::jsonb->>'sent_at_unknown' = 'true';

-- +goose Down
ALTER TABLE invoices DROP COLUMN paid_at_unknown;
ALTER TABLE invoices DROP COLUMN sent_at_unknown;
