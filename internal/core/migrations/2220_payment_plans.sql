-- +goose Up
-- b3-pln-plans range 2220-2239 (batch 3 PRD 5.9).
-- Payment plans: LawPay holds the schedule and the card or bank token; these tables
-- hold the plan, the invoices it pays and what LawPay reports for each installment.
-- No column holds a card number, bank account number, token or LawPay key.
CREATE TABLE payment_plans (
  id TEXT PRIMARY KEY,
  matter_id TEXT NOT NULL,
  payer_contact_id TEXT NOT NULL,
  created_by TEXT NOT NULL,
  total_cents BIGINT NOT NULL CHECK (total_cents > 0),
  down_payment_cents BIGINT NOT NULL DEFAULT 0 CHECK (down_payment_cents >= 0),
  installment_cents BIGINT NOT NULL CHECK (installment_cents > 0),
  installment_count INTEGER NOT NULL CHECK (installment_count > 0),
  interval TEXT NOT NULL CHECK (interval IN ('week', 'two_weeks', 'month')),
  first_on DATE NOT NULL,
  destination TEXT NOT NULL CHECK (destination IN ('trust', 'operating')),
  note TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL CHECK (status IN ('offered', 'active', 'past_due', 'completed', 'cancelled', 'setup_failed', 'withdrawn')),
  processor TEXT NOT NULL DEFAULT 'lawpay',
  recurring_id TEXT NOT NULL DEFAULT '',
  down_payment_id TEXT NOT NULL DEFAULT '',
  authorization_text TEXT NOT NULL DEFAULT '',
  authorized_at TIMESTAMPTZ,
  authorized_by_user_id TEXT NOT NULL DEFAULT '',
  authorized_kind TEXT NOT NULL DEFAULT '' CHECK (authorized_kind IN ('', 'client_portal', 'staff_phone')),
  authorized_ip TEXT NOT NULL DEFAULT '',
  recorded_by TEXT NOT NULL DEFAULT '',
  cancelled_at TIMESTAMPTZ,
  cancelled_by TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL,
  CHECK (down_payment_cents + installment_cents * installment_count = total_cents)
);
CREATE INDEX payment_plans_matter ON payment_plans (matter_id, status);
CREATE UNIQUE INDEX payment_plans_recurring ON payment_plans (processor, recurring_id) WHERE recurring_id <> '';
-- Lets an occurrence row carry its plan's processor (the foreign key below).
CREATE UNIQUE INDEX payment_plans_processor ON payment_plans (id, processor);

CREATE TABLE payment_plan_invoices (
  plan_id TEXT NOT NULL REFERENCES payment_plans (id),
  invoice_id TEXT NOT NULL,
  position INTEGER NOT NULL CHECK (position >= 0),
  PRIMARY KEY (plan_id, invoice_id),
  UNIQUE (plan_id, position)
);

-- LawPay and payment modules each number their own installments and transactions, and
-- plans on several processors run side by side, so an installment id and a transaction
-- id are unique only within the processor that reported them. processor is always the
-- plan's own recorded processor.
CREATE TABLE payment_plan_occurrences (
  plan_id TEXT NOT NULL,
  processor TEXT NOT NULL,
  provider_occurrence_id TEXT NOT NULL,
  due_on DATE NOT NULL,
  amount_cents BIGINT NOT NULL CHECK (amount_cents >= 0),
  status TEXT NOT NULL CHECK (status IN ('pending', 'paid', 'failed', 'taken')),
  attempts INTEGER NOT NULL DEFAULT 0,
  lawpay_transaction_id TEXT NOT NULL DEFAULT '',
  payment_id TEXT NOT NULL DEFAULT '',
  last_read_at TIMESTAMPTZ NOT NULL,
  FOREIGN KEY (plan_id, processor) REFERENCES payment_plans (id, processor),
  UNIQUE (processor, provider_occurrence_id)
);
CREATE INDEX payment_plan_occurrences_plan ON payment_plan_occurrences (plan_id, due_on);
CREATE UNIQUE INDEX payment_plan_occurrences_transaction ON payment_plan_occurrences (processor, lawpay_transaction_id) WHERE lawpay_transaction_id <> '';

-- +goose Down
DROP TABLE payment_plan_occurrences;
DROP TABLE payment_plan_invoices;
DROP TABLE payment_plans;
