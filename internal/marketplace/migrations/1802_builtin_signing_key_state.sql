-- +goose Up
-- Persist the admin's trust choice on the existing marketplace singleton.
-- This follows the current core head (1801), so upgrades never apply out of order.
ALTER TABLE marketplace_checks ADD COLUMN builtin_key_removed BOOLEAN NOT NULL DEFAULT FALSE;
INSERT INTO marketplace_checks (id, attempted_at, succeeded_at, last_error)
VALUES (1, 0, 0, '') ON CONFLICT (id) DO NOTHING;

-- +goose Down
ALTER TABLE marketplace_checks DROP COLUMN builtin_key_removed;
