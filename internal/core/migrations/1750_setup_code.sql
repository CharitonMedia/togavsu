-- +goose Up
CREATE TABLE core_setup_code (
    singleton integer PRIMARY KEY CHECK (singleton = 1),
    code_hash bytea CHECK (code_hash IS NULL OR octet_length(code_hash) = 32),
    failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0 AND failures < 5),
    complete integer NOT NULL DEFAULT 0 CHECK (complete IN (0, 1)),
    CHECK (complete = 0 OR code_hash IS NULL)
);
INSERT INTO core_setup_code (singleton) VALUES (1);

-- +goose Down
DROP TABLE core_setup_code;
