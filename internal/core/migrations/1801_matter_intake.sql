-- +goose Up
ALTER TABLE core.matters DROP CONSTRAINT matters_status_check;
ALTER TABLE core.matters ADD CONSTRAINT matters_status_check CHECK (status IN ('prospect','open','on_hold','closed','conflict_no_go'));
ALTER TABLE core.matters ADD COLUMN intake_dob TEXT;
ALTER TABLE core.matters ADD COLUMN opposing_party TEXT;
ALTER TABLE core.matters ADD COLUMN situation_brief TEXT;
ALTER TABLE core.matters ADD COLUMN intake_flags TEXT NOT NULL DEFAULT '[]';
ALTER TABLE core.matters ADD COLUMN intake_conflicts_result TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE core.matters DROP COLUMN intake_dob, DROP COLUMN opposing_party, DROP COLUMN situation_brief,
 DROP COLUMN intake_flags, DROP COLUMN intake_conflicts_result;
ALTER TABLE core.matters DROP CONSTRAINT matters_status_check;
ALTER TABLE core.matters ADD CONSTRAINT matters_status_check CHECK (status IN ('prospect','open','on_hold','closed'));
