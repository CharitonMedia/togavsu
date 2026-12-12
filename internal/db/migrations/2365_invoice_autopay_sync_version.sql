-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.7). Expand-only.
-- seq on invoice_autopay_sync restarts at 1 when a row is deleted and saved again, so a
-- sync that read a row could delete a newer row saved after another sync finished the
-- first one. version takes a new value from invoice_autopay_sync_version on every insert
-- and every update of the row, and a value is never handed out twice, so a sync deletes
-- the row only while it is the row the sync read. Rows already saved get their own value
-- from the default.
CREATE SEQUENCE invoice_autopay_sync_version;
ALTER TABLE invoice_autopay_sync ADD COLUMN version BIGINT NOT NULL DEFAULT nextval('invoice_autopay_sync_version');

-- +goose Down
ALTER TABLE invoice_autopay_sync DROP COLUMN version;
DROP SEQUENCE invoice_autopay_sync_version;
