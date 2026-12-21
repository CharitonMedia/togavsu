-- +goose Up
CREATE TABLE mycase_contact_mapping (
  dataset_id TEXT NOT NULL CHECK (dataset_id <> ''),
  source_id TEXT NOT NULL CHECK (source_id <> ''),
  contact_id TEXT NOT NULL REFERENCES contacts(id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (dataset_id, source_id)
);

-- +goose Down
DROP TABLE mycase_contact_mapping;
