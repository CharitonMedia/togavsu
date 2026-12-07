-- +goose Up
-- Keep one audit marker and count every refusal in the existing daily digest.
ALTER TABLE module_egress_notices ADD COLUMN audited BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE module_egress_notices ADD COLUMN refusals BIGINT NOT NULL DEFAULT 0;
-- Previous releases audited and notified each existing module/host/day.
UPDATE module_egress_notices SET audited=TRUE, refusals=1;

-- +goose Down
ALTER TABLE module_egress_notices DROP COLUMN refusals;
ALTER TABLE module_egress_notices DROP COLUMN audited;
