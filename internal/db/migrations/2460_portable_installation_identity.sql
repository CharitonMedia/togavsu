-- +goose Up
-- Preserve the destination provenance namespace in database backups.
CREATE TABLE portable_installation_identity (
  singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
  installation_id TEXT NOT NULL CHECK (octet_length(installation_id) BETWEEN 1 AND 255)
);

-- +goose Down
DROP TABLE portable_installation_identity;
