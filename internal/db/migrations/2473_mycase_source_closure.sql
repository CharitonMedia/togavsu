-- +goose Up
-- The source case's closure state and date stay frozen beside the mapping at
-- the moment the mapping is created, like the other source facts, so a
-- re-import compares the bundle's lifecycle cells against what the source
-- stated: a row stating the opposite lifecycle differs, and the case's
-- documents stay out until a matching row arrives. source_closed is NULL
-- when the source stated no verified lifecycle (the cell was absent or the
-- reader rejected it) or the mapping predates this migration or a carry-over
-- row does not carry the column: a NULL frozen state is not compared. An
-- explicitly supplied FALSE cell freezes FALSE, so a later TRUE row
-- contradicts it. source_closed_on keeps a verified Closed Date; an empty
-- frozen date is not compared.
ALTER TABLE mycase_matter_mapping ADD COLUMN source_closed BOOLEAN;
ALTER TABLE mycase_matter_mapping ADD COLUMN source_closed_on TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE mycase_matter_mapping DROP COLUMN source_closed;
ALTER TABLE mycase_matter_mapping DROP COLUMN source_closed_on;