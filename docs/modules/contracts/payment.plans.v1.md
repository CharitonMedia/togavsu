# payment.plans.v1

Run payment plans and invoice autopay through a processor module that the firm uses in place of built-in LawPay
(togavsu-features-batch3-prd.md section 5.8). Provided by such a processor module; consumed by the core's payment
plans and autopay. None is built in this batch. One provider per firm. Without a provider, plans and autopay
don't show and the Billing tab says "Payment plans need LawPay or a payment module that supports plans."

The processor holds the schedule and charges on its own dates, as LawPay does (section 5.3). The core records what
the processor reports. The plan's authorization text, time, user, IP address and kind stay in the core and aren't
sent. All amounts are integer cents. Dates are `YYYY-MM-DD` in the firm's time zone.

## Setup

The provider is the module named in the core's `payments.processor` setting (Payment processor) when that isn't
`lawpay`. It must be enabled and declare `payment_processor` with the destinations it charges and
`provides: payment.plans.v1` with all five operations below, and the admin must approve its `contracts:provide`
and `payments:write` scopes. Its current bearer token must hold both scopes on every event push. Plans and
autopay show only while all of that holds. The consumer is the core itself, so no module consumes this contract
and there's no consumer-provider link: the admin's choice in `payments.processor` takes the link's place.

## How the core calls the provider

The core posts each operation's request envelope to the provider's declared path for that operation, signed the
way the broker signs a forwarded call (see [the README](README.md)), with the provider's webhook secret:

- `X-Togavsu-Timestamp` and `X-Togavsu-Signature: t=<unix>,v1=<hex>`.
- `X-Togavsu-Sender: core` and `X-Togavsu-Sender-Signature: t=<unix>,v2=<hex>`, from the core's own signer
  (`SignCoreWebhookHeaders`), never a module-supplied identity.
- `X-Togavsu-Contract: payment.plans.v1`, `X-Togavsu-Contract-Operation` set to the operation name, and
  `X-Togavsu-Contract-Consumer: core`.
- No `X-Togavsu-Context-Token`. Before it calls, the core checks the staff user's role and matter walls, or the
  client's own portal session, so the provider gets no viewer.

`modules.contract_call_max_bytes` limits the request and the answer, and each call is audited as a contract call
with consumer `core`, as the broker audits a forwarded one.

The provider verifies both signatures with `modulekit.VerifyWebhookSender`, requires `X-Togavsu-Sender` and
`X-Togavsu-Contract-Consumer` both to be exactly `core`, and requires the contract and operation headers to match
the path it serves. Any other sender, including a module, gets HTTP 401 and no effect. It answers with the shared
response envelope and HTTP 200, and replays the same result for the same `request_id`. When no answer reaches the
core, the core calls again only with the same `request_id`.

## Operations the provider serves

- **create_plan** `{ "plan_id": "<core payment plan id>", "matter_id": "...", "payer_contact_id": "...",
  "total_cents": integer, "down_payment_cents": integer, "installment_cents": integer,
  "installment_count": integer, "interval": "week" | "two_weeks" | "month", "first_on": "<date>",
  "destination": "trust" | "operating", "method_token": "..." }` returns `{ "recurring_id": "...",
  "status": "active" | "setup_failed", "down_payment": { "transaction_id": "...", "amount_cents": integer,
  "paid_at": "..." } | null }`. `first_on` is tomorrow or later. With a down payment over zero, the provider
  charges it and sets up the installments on the same payment method in one step; with none, it only sets up the
  installments. The schedule runs `installment_count` times for `installment_cents` each and never collects more
  than `total_cents` less `down_payment_cents`. `setup_failed` means the down payment was charged but no
  schedule exists; `recurring_id` is then null and the provider doesn't charge again. Errors add:
  - `declined`: the processor declined the method or the down payment. Nothing was charged.
  - `outcome_unknown`: the processor's answer was unclear. The consumer treats it as payment_outcome_unknown under
    the pay page's rules and doesn't retry with a new `request_id`.
- **update_method** `{ "recurring_id": "...", "method_token": "..." }` returns `{ "recurring_id": "...",
  "status": "updated" }`. Past due installments aren't charged again by this call. Errors add `declined` and
  `plan_ended` (the schedule is cancelled or complete).
- **cancel_plan** `{ "recurring_id": "..." }` returns `{ "recurring_id": "...", "status": "cancelled" }`, once
  the processor confirms no further installment will be charged. Errors add `plan_ended`.
- **schedule_invoice** `{ "autopay_id": "<core invoice autopay id>", "invoice_id": "...", "matter_id": "...",
  "source_charge_id": "<processor transaction id of the client's autopay charge>", "amount_cents": integer,
  "scheduled_for": "<date>" }` returns `{ "scheduled_id": "...", "status": "scheduled" }`. The provider charges
  the source charge's payment method once on `scheduled_for`, which is tomorrow or later. To reschedule, the
  consumer cancels and schedules again. Errors add `source_unusable` (the source charge's payment method can't be
  charged again; the client must pay with the autopay box ticked again).
- **cancel_scheduled** `{ "scheduled_id": "..." }` returns `{ "scheduled_id": "...", "status": "cancelled" }`.
  Errors add `already_charged`.

## Events (provider to consumer)

The provider pushes each event with `POST /api/v1/modules/contracts/payment.plans.v1/events` and its own bearer, in
the broadcast envelope from [the README](README.md), with the event name in `event` and the fields below in
`data`. The core accepts a push only from the module `payments.processor` names while the setup above holds,
records it itself in the same request and forwards it to no module. It answers 204 once the event is recorded. A
repeat `event_id` answers 204 and records nothing, so the provider retries any push that didn't get 204 with the
same `event_id`.

Both events carry the same fields. `kind` is `plan` for a plan installment, with `plan_id` and `recurring_id`
set and the autopay fields null, or `autopay` for a scheduled invoice charge, with `autopay_id`, `invoice_id` and
`scheduled_id` set and the plan fields null.

- **plan.occurrence_paid:** `{ "kind": "plan" | "autopay", "plan_id": string|null, "recurring_id":
  string|null, "autopay_id": string|null, "invoice_id": string|null, "scheduled_id": string|null,
  "provider_occurrence_id": "...", "due_on": "<date>", "amount_cents": integer, "attempts": integer,
  "transaction_id": "...", "paid_at": "..." }`.
- **plan.occurrence_failed:** the same fields, with `transaction_id` null when no transaction exists,
  `"failed_at": "..."` in place of `paid_at`, and `"reason": "<plain words for staff>"`. The consumer never asks
  the provider to retry; a retry the processor makes on its own arrives as a later event for the same
  `provider_occurrence_id`.

The consumer records money only once per `transaction_id`. When every installment of a plan is paid, the
consumer marks the plan completed; the provider sends no separate event.

## Payment methods

No card number, bank account number, expiry, security code or reusable payment method crosses this contract. A
payment method is `method_token`, a one-time token from the processor's hosted fields that the client or staff
filled in on the core's page. It is the only token this contract carries in a body, as an exception to the shared
"No secrets in bodies" rule. The processor spends it on the call that receives it, and a replay of the same
`request_id` returns the saved result without spending it again. Neither side stores, logs or returns it, and no
event carries it.
