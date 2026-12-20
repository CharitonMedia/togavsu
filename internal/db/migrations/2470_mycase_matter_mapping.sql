-- +goose Up
-- The source case has one destination for this dataset in the firm database.
CREATE TABLE mycase_matter_mapping (
  dataset_id TEXT NOT NULL CHECK (dataset_id <> ''),
  case_id TEXT NOT NULL CHECK (case_id <> ''),
  matter_id TEXT NOT NULL REFERENCES matters(id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (dataset_id, case_id),
  UNIQUE (dataset_id, matter_id)
);

-- +goose Down
DROP TABLE mycase_matter_mapping;
