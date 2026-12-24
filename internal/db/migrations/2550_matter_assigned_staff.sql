-- +goose Up
-- people-matters range 2550-2559.
-- Everyone assigned to a matter, as a JSON list of user ids. assigned_staff_id stays the first.
ALTER TABLE matters ADD COLUMN assigned_staff_ids TEXT NOT NULL DEFAULT '[]';
UPDATE matters SET assigned_staff_ids = json_build_array(assigned_staff_id)::text WHERE assigned_staff_id IS NOT NULL;

-- +goose Down
ALTER TABLE matters DROP COLUMN assigned_staff_ids;
