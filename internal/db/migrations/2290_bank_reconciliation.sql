-- +goose Up
-- PRD batch 3 sections 7.4 to 7.6 and 7.9: bank statement import, matching and the
-- worksheet. Expand-only: new tables, nothing on trust_ledger or trust_reconciliations
-- changes. Times are timestamptz and dates are dates (PRD batch 3 section 2).

-- One row per imported statement file. The file itself isn't kept; its SHA-256, name
-- and line counts are. statement_end_on and statement_balance_cents come from an OFX
-- file's ledger balance and fill the worksheet; a CSV file has neither.
CREATE TABLE bank_statement_imports (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  file_name TEXT NOT NULL,
  sha256 TEXT NOT NULL CHECK (length(sha256) = 64),
  format TEXT NOT NULL CHECK (format IN ('ofx', 'qfx', 'qbo', 'csv')),
  line_count INTEGER NOT NULL CHECK (line_count >= 0),
  imported_count INTEGER NOT NULL CHECK (imported_count >= 0),
  skipped_count INTEGER NOT NULL CHECK (skipped_count >= 0),
  statement_end_on DATE,
  statement_balance_cents BIGINT
);
CREATE INDEX bank_statement_imports_account_idx ON bank_statement_imports (trust_account_id, created_at);

-- One row per bank transaction. line_id is the FITID of an OFX-family line or the hash
-- of a CSV line (bankstatement.LineID), unique per account, so a line imported twice is
-- skipped. Money in is positive, money out negative. No bank account number is stored.
CREATE TABLE bank_statement_lines (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  line_id TEXT NOT NULL,
  posted_on DATE NOT NULL,
  amount_cents BIGINT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  check_number TEXT NOT NULL DEFAULT '',
  reference TEXT NOT NULL DEFAULT '',
  import_id TEXT NOT NULL REFERENCES bank_statement_imports (id) ON DELETE RESTRICT,
  UNIQUE (trust_account_id, line_id)
);
CREATE INDEX bank_statement_lines_posted_idx ON bank_statement_lines (trust_account_id, posted_on);

-- The CSV column mapping saved for each trust account (bankstatement.Mapping as JSON
-- text), reused by the account's later CSV imports.
CREATE TABLE bank_csv_mappings (
  trust_account_id TEXT PRIMARY KEY REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  mapping TEXT NOT NULL
);

-- Matches, append-only and sealed like the ledger (ledgerseal.Tables). A match group is
-- one 'match' row per member, a ledger entry or a bank line, sharing group_id. Unmatching
-- writes one 'unmatch' row for the group that ends it. Ledger rows are never changed.
CREATE TABLE trust_matches (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  group_id TEXT NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('match', 'unmatch')),
  automatic BOOLEAN NOT NULL DEFAULT FALSE,
  ledger_id TEXT REFERENCES trust_ledger (id) ON DELETE RESTRICT,
  bank_line_id TEXT REFERENCES bank_statement_lines (id) ON DELETE RESTRICT,
  CHECK (
    (action = 'match' AND ((ledger_id IS NULL) <> (bank_line_id IS NULL)))
    OR (action = 'unmatch' AND ledger_id IS NULL AND bank_line_id IS NULL)
  )
);
CREATE INDEX trust_matches_group_idx ON trust_matches (group_id);
CREATE INDEX trust_matches_account_idx ON trust_matches (trust_account_id);
CREATE UNIQUE INDEX trust_matches_one_unmatch ON trust_matches (group_id) WHERE action = 'unmatch';
CREATE UNIQUE INDEX trust_matches_ledger_once ON trust_matches (group_id, ledger_id) WHERE ledger_id IS NOT NULL;
CREATE UNIQUE INDEX trust_matches_line_once ON trust_matches (group_id, bank_line_id) WHERE bank_line_id IS NOT NULL;

-- +goose Down
DROP TABLE trust_matches;
DROP TABLE bank_csv_mappings;
DROP TABLE bank_statement_lines;
DROP TABLE bank_statement_imports;
