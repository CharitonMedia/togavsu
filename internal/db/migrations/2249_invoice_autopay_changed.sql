-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.7, 5.8). Expand-only.
-- autopay_changed marks a scheduled charge recorded after its autopay was turned off or
-- replaced: the processor's answer to a schedule call came late, after the call was made
-- for an autopay that no longer holds. The charge is recorded so the next invoice sync
-- cancels it with its processor, but it never counts as a current autopay payment. Money
-- the processor reports for it is recorded once as a trust deposit on the matter, set
-- aside for staff and applied to no invoice. Existing charges keep false. No column holds
-- a card number, bank account number, token or key.
ALTER TABLE invoice_autopay_charges ADD COLUMN autopay_changed BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE invoice_autopay_charges DROP COLUMN autopay_changed;
