-- +goose Up
-- b3-pln-autopay range 2240-2259 (batch 3 PRD 5.8, payment.plans.v1). Expand-only.
-- Invoice autopay through a processor module: the processor recorded on each autopay and
-- each scheduled charge, what a scheduled charge needs staff to check, the core's calls to
-- the module (kept so a retry sends the same request_id) and the autopay events the module
-- pushed (kept to answer a repeat event_id without recording it twice). A call's
-- call_state is what it was made for: the autopay's status and source charge for
-- schedule_invoice, the charge's status and scheduled id for cancel_scheduled. A call that
-- got no answer is sent again with the same request_id only while that state holds; it is
-- marked abandoned once the state changes, so an old answer is never replayed for a new
-- intent. Rows made before this migration ran on built-in LawPay. No column holds a card
-- number, bank account number, token or key.
ALTER TABLE invoice_autopay ADD COLUMN processor TEXT NOT NULL DEFAULT 'lawpay' CHECK (processor <> '');
ALTER TABLE invoice_autopay_charges ADD COLUMN processor TEXT NOT NULL DEFAULT 'lawpay' CHECK (processor <> '');
ALTER TABLE invoice_autopay_charges ADD COLUMN attention TEXT NOT NULL DEFAULT ''
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown'));

-- A scheduled charge id and a transaction id are each the processor's own, so they are
-- unique for each processor.
CREATE UNIQUE INDEX invoice_autopay_charges_processor_scheduled ON invoice_autopay_charges (processor, scheduled_id);
CREATE UNIQUE INDEX invoice_autopay_charges_processor_transaction ON invoice_autopay_charges (processor, lawpay_transaction_id) WHERE lawpay_transaction_id <> '';
DROP INDEX invoice_autopay_charges_scheduled;
DROP INDEX invoice_autopay_charges_transaction;

CREATE TABLE invoice_autopay_module_calls (
  request_id TEXT PRIMARY KEY,
  module_id TEXT NOT NULL,
  operation TEXT NOT NULL CHECK (operation IN ('schedule_invoice', 'cancel_scheduled')),
  autopay_id TEXT NOT NULL REFERENCES invoice_autopay (id),
  invoice_id TEXT NOT NULL,
  charge_id TEXT NOT NULL DEFAULT '',
  amount_cents BIGINT NOT NULL DEFAULT 0,
  scheduled_for DATE,
  status TEXT NOT NULL CHECK (status IN ('waiting', 'answered', 'abandoned')),
  call_state TEXT NOT NULL,
  outcome TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
-- At most one unanswered schedule call per invoice and one unanswered cancel per charge.
CREATE UNIQUE INDEX invoice_autopay_module_calls_schedule ON invoice_autopay_module_calls (invoice_id) WHERE status = 'waiting' AND operation = 'schedule_invoice';
CREATE UNIQUE INDEX invoice_autopay_module_calls_cancel ON invoice_autopay_module_calls (charge_id) WHERE status = 'waiting' AND operation = 'cancel_scheduled';

CREATE TABLE invoice_autopay_module_events (
  module_id TEXT NOT NULL,
  event_id TEXT NOT NULL,
  event TEXT NOT NULL,
  charge_id TEXT NOT NULL REFERENCES invoice_autopay_charges (id),
  received_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (module_id, event_id)
);

-- +goose Down
DROP TABLE invoice_autopay_module_events;
DROP TABLE invoice_autopay_module_calls;
CREATE UNIQUE INDEX invoice_autopay_charges_transaction ON invoice_autopay_charges (lawpay_transaction_id) WHERE lawpay_transaction_id <> '';
CREATE UNIQUE INDEX invoice_autopay_charges_scheduled ON invoice_autopay_charges (scheduled_id);
DROP INDEX invoice_autopay_charges_processor_transaction;
DROP INDEX invoice_autopay_charges_processor_scheduled;
ALTER TABLE invoice_autopay_charges DROP COLUMN attention;
ALTER TABLE invoice_autopay_charges DROP COLUMN processor;
ALTER TABLE invoice_autopay DROP COLUMN processor;
