-- +goose Up
-- firm-only-files-not-shared range 2580-2589.
-- Before this release a firm-only (attorney_only) file was hidden from its client even
-- when it was also marked shared. From this release sharing alone decides what the
-- client sees, so a file marked both would appear in the portal the moment the update
-- runs. Turn sharing off on every such file, trashed files included, so nothing the firm
-- kept to itself shows up unasked. Someone at the firm can share a file again on purpose.
UPDATE files SET shared_with_client = 0 WHERE attorney_only = 1 AND shared_with_client = 1;

-- +goose Down
-- Nothing to put back: the earlier release hides a firm-only file from its client
-- whether or not it is marked shared, and a rollback must never turn sharing on.
SELECT 1;
