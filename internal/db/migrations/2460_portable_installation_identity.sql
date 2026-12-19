-- +goose Up
-- Preserve the destination provenance namespace in database backups.
CREATE TABLE portable_installation_identity (
  singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  installation_id TEXT NOT NULL CHECK (installation_id ~ '^[0-9a-fA-F]{32}$')
);

-- +goose Down
DROP TABLE portable_installation_identity;
