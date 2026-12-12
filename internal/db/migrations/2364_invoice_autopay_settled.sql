-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.7). Expand-only.
-- A failed LawPay autopay charge is read until LawPay settles it: LawPay may retry it by
-- itself and collect, however long after its date. processor_settled is set once LawPay
-- reads it as finished with no further attempts (its occurrence ignored, or the scheduled
-- charge cancelled), and the read then stops. A charge LawPay collects becomes paid, which
-- stops the read too.
ALTER TABLE invoice_autopay_charges ADD COLUMN processor_settled BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE invoice_autopay_charges DROP COLUMN processor_settled;
