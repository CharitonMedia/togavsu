-- +goose Up
-- The source case facts stay frozen beside the mapping at the moment the
-- mapping is created, so a re-import compares the bundle's case row against
-- the facts the source stated, not against the matter's mutable attributes:
-- a matter renamed in Togavsu still matches the case that created it.
-- A mapping created before this migration, or a carry-over row that does not
-- carry these columns, keeps the empty default: an empty frozen fact is not
-- compared, so the old row reuses its matter instead of falsely conflicting.
ALTER TABLE mycase_matter_mapping ADD COLUMN source_title TEXT NOT NULL DEFAULT '';
ALTER TABLE mycase_matter_mapping ADD COLUMN source_practice_area TEXT NOT NULL DEFAULT '';
ALTER TABLE mycase_matter_mapping ADD COLUMN source_opened_on TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE mycase_matter_mapping DROP COLUMN source_title;
ALTER TABLE mycase_matter_mapping DROP COLUMN source_practice_area;
ALTER TABLE mycase_matter_mapping DROP COLUMN source_opened_on;