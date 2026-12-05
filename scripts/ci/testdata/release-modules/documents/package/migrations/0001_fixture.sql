-- +goose Up
CREATE TABLE fixture (id TEXT PRIMARY KEY);

-- +goose Down
DROP TABLE fixture;
