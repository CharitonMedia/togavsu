-- +goose Up
-- PRD batch 3 sections 7.7 to 7.9: sign-off, reopen and the report. Expand-only: one new
-- table, sealed like the ledger (ledgerseal.Tables). trust_reconciliations gains nothing;
-- its row is written by the existing Reconcile service as before.

-- One row per sign-off or reopen. A 'signoff' row signs one trust_reconciliations row
-- (one version of an account's statement date) and holds the frozen snapshot: every
-- figure on the worksheet and every match group in the period, as JSON text, plus the
-- report PDF saved on the core's files. A 'reopen' row ends a sign-off with the admin's
-- reason and names the new, unsigned trust_reconciliations row for the next version.
-- Rows are never changed: a reopen is a new row, and the signed version and its report
-- stay. signoff_id has no foreign key, because a key check on this table would need an
-- UPDATE grant the sealed table doesn't give; the service checks it.
CREATE TABLE trust_reconciliation_signoffs (
  id TEXT PRIMARY KEY,
  created_at TIMESTAMPTZ NOT NULL,
  created_by TEXT NOT NULL,
  trust_account_id TEXT NOT NULL REFERENCES trust_accounts (id) ON DELETE RESTRICT,
  reconciliation_id TEXT NOT NULL REFERENCES trust_reconciliations (id) ON DELETE RESTRICT,
  statement_on DATE NOT NULL,
  action TEXT NOT NULL CHECK (action IN ('signoff', 'reopen')),
  version INTEGER NOT NULL CHECK (version >= 1),
  person_name TEXT NOT NULL DEFAULT '',
  balanced BOOLEAN NOT NULL DEFAULT FALSE,
  explanation TEXT NOT NULL DEFAULT '',
  snapshot TEXT NOT NULL DEFAULT '',
  report_file_id TEXT,
  report_version_id TEXT,
  signoff_id TEXT,
  next_reconciliation_id TEXT REFERENCES trust_reconciliations (id) ON DELETE RESTRICT,
  CHECK (
    (action = 'signoff' AND snapshot <> '' AND report_file_id IS NOT NULL AND report_version_id IS NOT NULL
      AND signoff_id IS NULL AND next_reconciliation_id IS NULL)
    OR (action = 'reopen' AND snapshot = '' AND report_file_id IS NULL AND report_version_id IS NULL
      AND signoff_id IS NOT NULL AND next_reconciliation_id IS NOT NULL AND explanation <> '')
  )
);
CREATE INDEX trust_reconciliation_signoffs_account_idx ON trust_reconciliation_signoffs (trust_account_id, statement_on);
CREATE UNIQUE INDEX trust_reconciliation_signoffs_once ON trust_reconciliation_signoffs (reconciliation_id) WHERE action = 'signoff';
CREATE UNIQUE INDEX trust_reconciliation_signoffs_version ON trust_reconciliation_signoffs (trust_account_id, statement_on, version) WHERE action = 'signoff';
CREATE UNIQUE INDEX trust_reconciliation_reopen_once ON trust_reconciliation_signoffs (signoff_id) WHERE action = 'reopen';

-- +goose Down
DROP TABLE trust_reconciliation_signoffs;
