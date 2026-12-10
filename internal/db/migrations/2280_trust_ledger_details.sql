-- +goose Up
-- PRD batch 3 section 7.3: check numbers and bank dates for trust entries.
-- trust_ledger stays as it is. Each new ledger row gets one row here, written in the
-- same transaction, and ledgerseal.Tables seals this table like the ledger: the
-- application role can only SELECT and INSERT. Entries made before this migration have
-- no row here and are read with a LEFT JOIN.
-- effective_on is the date on the deposit slip or check (YYYY-MM-DD in the firm's time
-- zone). check_number is blank when the entry has none.
CREATE TABLE trust_ledger_details (
  id TEXT PRIMARY KEY,
  created_at BIGINT NOT NULL,
  created_by TEXT NOT NULL,
  ledger_id TEXT NOT NULL UNIQUE REFERENCES trust_ledger (id) ON DELETE RESTRICT,
  check_number TEXT NOT NULL DEFAULT '',
  effective_on TEXT NOT NULL CHECK (length(effective_on) = 10)
);

-- +goose Down
DROP TABLE trust_ledger_details;
