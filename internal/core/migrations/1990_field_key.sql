-- +goose Up
-- The firm's field key after a restore from another computer, sealed with this
-- installation's key (internal/fieldkey). No row means the installation key is the
-- field key. The supervisor writes the row into the restored copy before the swap;
-- the core only reads it. IF NOT EXISTS: that supervisor step creates the same table
-- when it restores a copy migrated before this version.
CREATE TABLE IF NOT EXISTS core_field_key (
    singleton integer PRIMARY KEY CHECK (singleton = 1),
    wrapped text NOT NULL
);

-- +goose Down
DROP TABLE core_field_key;
