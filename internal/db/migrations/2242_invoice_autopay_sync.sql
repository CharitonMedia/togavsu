-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.7). Expand-only.
-- The autopay work a billing write leaves: each invoice it changed that has a scheduled
-- charge, a call that got no answer, or (on a send) an active autopay on its matter. The
-- row is saved in the same transaction as the invoice change and deleted once the
-- invoice's scheduled charge has been made, kept, moved or cancelled, so a crash between
-- the commit and the call to the processor loses no cancel or schedule: the minute tick
-- finishes any row left. sent is true when the invoice was sent or already had a
-- scheduled charge, so a charge cancelled for a change is still replaced. seq goes up with
-- each write, so a sync deletes only the row it read.
CREATE TABLE invoice_autopay_sync (
  invoice_id TEXT PRIMARY KEY,
  sent BOOLEAN NOT NULL DEFAULT false,
  seq BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE invoice_autopay_sync;
