-- +goose Up
-- A case row that differs from the frozen source facts leaves the mapping
-- unresolved: the case's documents are not filed on this dataset until a
-- later import supplies a row matching the frozen facts. The flag belongs
-- to the exact dataset and case, and carry-over carries it like every
-- other column, so a restore cannot silently unblock a case.
ALTER TABLE mycase_matter_mapping ADD COLUMN case_conflict BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE mycase_matter_mapping DROP COLUMN case_conflict;