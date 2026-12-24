-- +goose Up
-- matter-fields range 2520-2529.
-- The state court's own number for a matter, kept beside case_number.
ALTER TABLE matters ADD COLUMN state_case_number TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE matters DROP COLUMN state_case_number;
