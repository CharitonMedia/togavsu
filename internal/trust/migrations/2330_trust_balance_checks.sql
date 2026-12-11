-- +goose Up
-- Carry-over lane, range 2330-2339 (internal/db/ranges.go). It sits above every
-- migration an install may already have applied, so an upgrade does not refuse it as out
-- of order, which a version in the trust range 400-499 would be.
--
-- An owner (account, client, matter) whose cached balance RebuildBalances lowered, still
-- to be checked for below-zero flags. The rebuild writes the row in the transaction that
-- writes the lowered cache row; the check deletes it in the transaction that raises the
-- flags, notifications and email. A check that fails, or never ran because the core
-- stopped, leaves the row, and the next start runs it again.
CREATE TABLE trust_balance_checks (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  client_id TEXT NOT NULL,
  matter_id TEXT NOT NULL
);
CREATE UNIQUE INDEX trust_balance_checks_owner ON trust_balance_checks (trust_account_id, client_id, matter_id);

-- +goose Down
DROP TABLE trust_balance_checks;
