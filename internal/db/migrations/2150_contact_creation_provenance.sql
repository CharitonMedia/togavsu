-- Existing contacts have no verified public creation provenance.
ALTER TABLE contacts ADD COLUMN created_module_id TEXT NOT NULL DEFAULT '';
ALTER TABLE contacts ADD COLUMN created_workflow_id TEXT NOT NULL DEFAULT '';
