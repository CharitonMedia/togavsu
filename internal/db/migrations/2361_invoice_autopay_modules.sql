-- +goose Up
-- b3-pln-autopay range 2360-2379 (batch 3 PRD 5.8, payment.plans.v1). Expand-only.
-- Invoice autopay through a processor module: the processor recorded on each autopay and
-- each scheduled charge, what a scheduled charge needs staff to check, the core's calls to
-- the module (kept so a retry sends the same request_id) and the autopay events the module
-- pushed (kept to answer a repeat event_id without recording it twice). A call's
-- call_state is what it was made for: the autopay's status and source charge for
-- schedule_invoice, the charge's status and scheduled id for cancel_scheduled. A call that
-- got no answer is sent again with the same request_id only while that state holds; it is
-- marked abandoned once the state changes, so an old answer is never replayed for a new
-- intent. An occurrence event counts toward a charge only while the core holds that
-- charge as scheduled (or failed, for the processor's own retry); any other is set aside:
-- its money is recorded once as a trust deposit, the event row says set_aside and the
-- charge gets attention set_aside for staff. A schedule call whose outcome is unknown (LawPay
-- gave no clear answer before the date, or a module's call was abandoned unanswered) leaves
-- a cancelled charge row with attention schedule_unknown, which holds the invoice from any
-- new schedule until staff mark it checked. Rows made before this migration ran on
-- built-in LawPay. No column holds a card number, bank account number, token or key.
ALTER TABLE invoice_autopay ADD COLUMN processor TEXT NOT NULL DEFAULT 'lawpay' CHECK (processor <> '');
ALTER TABLE invoice_autopay_charges ADD COLUMN processor TEXT NOT NULL DEFAULT 'lawpay' CHECK (processor <> '');
ALTER TABLE invoice_autopay_charges ADD COLUMN attention TEXT NOT NULL DEFAULT ''
  CHECK (attention IN ('', 'cancel_not_found', 'cancel_unknown', 'set_aside', 'schedule_unknown'));
-- A paid charge waiting to be applied to its invoice (payments.autopay_apply_to_invoice):
-- set in the transaction that records the deposit and cleared in the one that applies it,
-- so an application a crash or an error stopped is finished on the next read.
ALTER TABLE invoice_autopay_charges ADD COLUMN apply_pending BOOLEAN NOT NULL DEFAULT false;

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
  set_aside BOOLEAN NOT NULL DEFAULT false,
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
ALTER TABLE invoice_autopay_charges DROP COLUMN apply_pending;
ALTER TABLE invoice_autopay_charges DROP COLUMN attention;
ALTER TABLE invoice_autopay_charges DROP COLUMN processor;
ALTER TABLE invoice_autopay DROP COLUMN processor;
