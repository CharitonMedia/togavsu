-- +goose Up
-- audit-log-paging range 2570-2579.
-- The audit log reads a page at a time, newest first, for everyone or for one actor.
CREATE INDEX audit_log_created_idx ON audit_log (created_at, id);
CREATE INDEX audit_log_actor_idx ON audit_log (actor_id, created_at);

-- +goose Down
DROP INDEX audit_log_actor_idx;
DROP INDEX audit_log_created_idx;
