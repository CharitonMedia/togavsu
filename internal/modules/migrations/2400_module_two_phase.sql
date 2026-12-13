-- +goose Up
-- The decision record for module work committed with two-phase commit (twophase.go).
-- A row here means every prepared part of that work was prepared and the core chose
-- to commit it. At start the core commits the parts of decided work and rolls back the
-- parts of work with no row, then deletes rows with no part left.
CREATE TABLE module_two_phase (
	nonce TEXT PRIMARY KEY,
	module_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	decided_at BIGINT NOT NULL
);
CREATE INDEX module_two_phase_module ON module_two_phase (module_id);

-- +goose Down
DROP TABLE module_two_phase;
