-- +goose Up
ALTER TABLE core_setup_code ADD COLUMN code_sealed bytea;
ALTER TABLE core_setup_code ADD CONSTRAINT setup_code_sealed_complete CHECK (complete = 0 OR code_sealed IS NULL);

-- +goose Down
ALTER TABLE core_setup_code DROP COLUMN code_sealed;
