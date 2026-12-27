-- +goose Up
-- startup_state is the module's actual bring-up: pending_approval, installed,
-- starting, running, or failed. status stays the contract lifecycle
-- (awaiting_approval, installed, disabled, uninstalling). Empty means a row
-- from before this column; the runtime fills it on the next read or start.
ALTER TABLE modules ADD COLUMN startup_state TEXT NOT NULL DEFAULT '';
-- startup_error is the container or deploy failure. Help, widget, migration and
-- update alerts stay in last_error, so a healthy reconcile can clear only the
-- startup failure.
ALTER TABLE modules ADD COLUMN startup_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE modules DROP COLUMN startup_error;
ALTER TABLE modules DROP COLUMN startup_state;
