-- +goose Up
-- b3-pln-plans range 2220-2239 (batch 3 PRD 5.8, payment.plans.v1).
-- Plans a processor module runs: the core's calls to the module recorded on each plan,
-- the authorization sessions those calls opened and how each ended, the events the
-- module pushed (kept to answer a repeat event_id without recording it twice), and what
-- a plan needs staff to check. A call's plan_state is the plan's status and recurring id
-- when it was made. A call that got no answer is sent again with the same request_id only
-- while the plan is in that state; it is marked abandoned once the state changes, a later
-- create_plan is sent, or a session of its operation finishes, so an old answer is never
-- replayed for a new intent. A create_plan call's session_ended is set once the core
-- ends its session before the plan's terms change or the plan is withdrawn: a finished
-- session the core no longer stands behind never starts the plan, and any down payment
-- it charged is recorded and flagged for staff (earlier_session_finished). A call's outcome
-- is the first finish reported for its own session; an installment starts an offered plan
-- only when one of its create_plan calls that isn't session_ended finished outcome_unknown,
-- whatever the plan's attention says, since Mark as checked clears that. Each event row
-- keeps the recurring_id it reported, and set_aside marks one the core didn't count toward
-- the plan: a finish of an ended or unknown session, a card change from a session the core
-- didn't open for the plan's schedule, or an installment from a schedule that isn't the
-- plan's own. Its money is recorded once, the plan isn't changed, and a set-aside
-- recurring_id never starts an offered plan later. No column holds a card number, bank
-- account number, token, key or the module's authorization page address.
ALTER TABLE payment_plans ADD COLUMN attention TEXT NOT NULL DEFAULT ''
  CHECK (attention IN ('', 'authorization_unknown', 'method_unknown', 'cancel_not_found', 'earlier_session_finished'));

CREATE TABLE payment_plan_module_calls (
  request_id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL REFERENCES payment_plans (id),
  module_id TEXT NOT NULL,
  operation TEXT NOT NULL CHECK (operation IN ('create_plan', 'update_method', 'cancel_plan')),
  status TEXT NOT NULL CHECK (status IN ('waiting', 'answered', 'abandoned')),
  plan_state TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '',
  session_ended BOOLEAN NOT NULL DEFAULT false,
  created_at TIMESTAMPTZ NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX payment_plan_module_calls_waiting ON payment_plan_module_calls (plan_id, operation) WHERE status = 'waiting';
CREATE INDEX payment_plan_module_calls_session ON payment_plan_module_calls (module_id, session_id) WHERE session_id <> '';

CREATE TABLE payment_plan_module_events (
  module_id TEXT NOT NULL,
  event_id TEXT NOT NULL,
  event TEXT NOT NULL,
  plan_id TEXT NOT NULL REFERENCES payment_plans (id),
  recurring_id TEXT NOT NULL DEFAULT '',
  set_aside BOOLEAN NOT NULL DEFAULT false,
  received_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (module_id, event_id)
);
CREATE INDEX payment_plan_module_events_set_aside ON payment_plan_module_events (plan_id, recurring_id) WHERE set_aside;

-- +goose Down
DROP TABLE payment_plan_module_events;
DROP TABLE payment_plan_module_calls;
ALTER TABLE payment_plans DROP COLUMN attention;
