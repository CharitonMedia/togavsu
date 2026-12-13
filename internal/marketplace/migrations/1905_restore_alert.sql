-- +goose Up
ALTER TABLE module_alerts DROP CONSTRAINT module_alerts_kind_check;
ALTER TABLE module_alerts ADD CONSTRAINT module_alerts_kind_check CHECK (kind IN ('flag', 'pull', 'malware', 'restore'));
-- +goose Down
SELECT 1;
