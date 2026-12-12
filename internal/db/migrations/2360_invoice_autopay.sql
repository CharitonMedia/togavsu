-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.7 and 5.9). Expand-only.
-- Invoice autopay: the client's authorization, kept with the id of the LawPay charge
-- it was given on, and each scheduled charge made from it. LawPay keeps the card or
-- bank token. No column holds a card number, bank account number, token or LawPay key.
CREATE TABLE invoice_autopay (
  id TEXT PRIMARY KEY,
  matter_id TEXT NOT NULL,
  contact_id TEXT NOT NULL,
  client_user_id TEXT NOT NULL,
  source_charge_id TEXT NOT NULL CHECK (source_charge_id <> ''),
  source_payment_id TEXT NOT NULL DEFAULT '',
  cap_cents BIGINT NOT NULL CHECK (cap_cents > 0),
  authorization_text TEXT NOT NULL CHECK (authorization_text <> ''),
  authorized_at TIMESTAMPTZ NOT NULL,
  authorized_ip TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK (status IN ('active', 'stopped')),
  stopped_at TIMESTAMPTZ,
  stopped_by TEXT NOT NULL DEFAULT '',
  explicitly_stopped BOOLEAN NOT NULL DEFAULT false,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
-- One active autopay per matter and client: a new authorization replaces the old one.
CREATE UNIQUE INDEX invoice_autopay_active ON invoice_autopay (matter_id, contact_id) WHERE status = 'active';

CREATE TABLE invoice_autopay_charges (
  id TEXT PRIMARY KEY,
  autopay_id TEXT NOT NULL REFERENCES invoice_autopay (id),
  invoice_id TEXT NOT NULL,
  matter_id TEXT NOT NULL,
  scheduled_id TEXT NOT NULL CHECK (scheduled_id <> ''),
  amount_cents BIGINT NOT NULL CHECK (amount_cents > 0),
  scheduled_for DATE NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('scheduled', 'paid', 'failed', 'cancelled')),
  lawpay_transaction_id TEXT NOT NULL DEFAULT '',
  payment_id TEXT NOT NULL DEFAULT '',
  failure_reason TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX invoice_autopay_charges_transaction ON invoice_autopay_charges (lawpay_transaction_id) WHERE lawpay_transaction_id <> '';
CREATE UNIQUE INDEX invoice_autopay_charges_scheduled ON invoice_autopay_charges (scheduled_id);
-- At most one scheduled charge per invoice at a time.
CREATE UNIQUE INDEX invoice_autopay_charges_open ON invoice_autopay_charges (invoice_id) WHERE status = 'scheduled';
CREATE INDEX invoice_autopay_charges_autopay ON invoice_autopay_charges (autopay_id, status);

-- +goose Down
DROP TABLE invoice_autopay_charges;
DROP TABLE invoice_autopay;
