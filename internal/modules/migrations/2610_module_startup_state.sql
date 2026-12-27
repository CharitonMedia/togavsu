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

-- Through 2600, bringUp stored strings.Join(errs, "; ") in last_error.
-- Only the five registration prefixes below could precede a deploy error.
-- For these ambiguous rows, treat the first deploy marker as the split.
-- PostgreSQL needs the optional group itself to be non-greedy (??) too.
-- From 2610 on, bringUp stores warnings in last_error and deploy failures
-- in startup_error without classifying their text.
WITH legacy AS (
    SELECT id, regexp_match(last_error,
        '^(?:((?:public_pages|help|widgets|sidebar|layout pages): .*?); )??((?:container: |Togavsu couldn''t download this module''s program from ).*)$') AS parts
    FROM modules
    WHERE status = 'installed' AND last_error <> ''
)
UPDATE modules AS m
SET startup_state = 'failed',
    startup_error = legacy.parts[2],
    last_error = coalesce(legacy.parts[1], '')
FROM legacy
WHERE m.id = legacy.id AND legacy.parts IS NOT NULL;

-- +goose Down
UPDATE modules SET last_error = concat_ws('; ', nullif(last_error, ''), startup_error)
WHERE startup_error <> '';
ALTER TABLE modules DROP COLUMN startup_error;
ALTER TABLE modules DROP COLUMN startup_state;
