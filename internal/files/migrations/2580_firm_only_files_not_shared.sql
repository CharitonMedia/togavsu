-- +goose Up
-- firm-only-files-not-shared range 2580-2589.
-- Before this release a firm-only (attorney_only) file was hidden from its client even
-- when it was also marked shared. From this release sharing alone decides what the
-- client sees, so a file marked both would appear in the portal the moment the update
-- runs. Turn sharing off on every such file, trashed files included, so nothing the firm
-- kept to itself shows up unasked. Someone at the firm can share a file again on purpose.
-- files_unshared_2580 keeps which files were changed, only so a failed update can put
-- the mark back.
CREATE TABLE files_unshared_2580 (
	file_id TEXT PRIMARY KEY
);
INSERT INTO files_unshared_2580 (file_id) SELECT id FROM files WHERE attorney_only = 1 AND shared_with_client = 1;
UPDATE files SET shared_with_client = 0 WHERE attorney_only = 1 AND shared_with_client = 1;

-- +goose Down
-- Put the mark back on the files the update changed that are still firm-only. The
-- earlier release hides a firm-only file from its client whether or not it is marked
-- shared, so this shows the client nothing. A file no longer firm-only keeps its mark off.
UPDATE files SET shared_with_client = 1 WHERE attorney_only = 1 AND id IN (SELECT file_id FROM files_unshared_2580);
DROP TABLE files_unshared_2580;
