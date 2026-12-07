-- +goose Up
-- Contact details the new contact form and contact page keep: a person's gender, marital
-- status, US citizenship and employment, and the county of an address. Practice writes the
-- contacts columns through its projection; contact addresses stay in practice_records, and
-- county_id here keeps the relational copy's shape in step.
ALTER TABLE core.contacts ADD COLUMN gender TEXT NOT NULL DEFAULT '';
ALTER TABLE core.contacts ADD COLUMN marital_status TEXT NOT NULL DEFAULT '';
ALTER TABLE core.contacts ADD COLUMN us_citizen TEXT NOT NULL DEFAULT '';
ALTER TABLE core.contacts ADD COLUMN employer TEXT NOT NULL DEFAULT '';
ALTER TABLE core.contacts ADD COLUMN employer_title TEXT NOT NULL DEFAULT '';
ALTER TABLE core.contact_addresses ADD COLUMN county_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE core.contacts DROP COLUMN gender, DROP COLUMN marital_status, DROP COLUMN us_citizen,
 DROP COLUMN employer, DROP COLUMN employer_title;
ALTER TABLE core.contact_addresses DROP COLUMN county_id;
