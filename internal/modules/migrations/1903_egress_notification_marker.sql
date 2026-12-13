-- +goose Up
-- Count and audit refusals independently of notification delivery. A successful
-- notification transaction marks each host once, across restarts and replicas.
ALTER TABLE module_egress_notices ADD COLUMN notified BOOLEAN NOT NULL DEFAULT FALSE;
-- Earlier versions committed refusal counts with their notification writes.
UPDATE module_egress_notices SET notified=TRUE WHERE refusals>0;

-- +goose Down
ALTER TABLE module_egress_notices DROP COLUMN notified;
