# Invoice autopay

Batch 3 PRD section 5.7, with the recording rules of 5.6 and sections 5.8 to 5.10. A client who makes a trust deposit in the portal can tick a box to have each later invoice on that matter charged on its due date from the same card or bank account, up to a limit per invoice. LawPay holds the card or bank token and runs the charge. Togavsu keeps the LawPay charge id, the limit and the words the client agreed to, and records what LawPay charged.

## Settings

All four are in the Payment plans and autopay group on Administrative > Payments.

| Key | Default | What it does |
| --- | --- | --- |
| `payments.autopay_enabled` | on | Shows the box on the pay page. Off stops new schedules; charges already scheduled still run until the autopay is turned off. |
| `payments.autopay_default_cap_cents` | 500000 | The per-invoice limit the box fills in. The client can change it. |
| `payments.autopay_authorization_text` | the PRD wording | What the client agrees to. `{firm_name}` is filled in. Each autopay keeps the words the client saw. |
| `payments.autopay_apply_to_invoice` | off | Applies each paid charge from trust to its invoice as a system action. |

The timed read uses `payments.plan_poll_minutes` from the payment plan work. Until that setting is registered, the read runs on each minute tick. Either way it reads only the charges whose date has come.

## Tables

Core migration 2240 adds two tables.

- `invoice_autopay`: id, matter_id, contact_id, client_user_id, source_charge_id, source_payment_id, cap_cents, authorization_text, authorized_at, authorized_ip, status (active, stopped), stopped_at, stopped_by. One active autopay per client and matter.
- `invoice_autopay_charges`: id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status (scheduled, paid, failed, cancelled), lawpay_transaction_id (unique when set), payment_id, failure_reason. At most one scheduled charge per invoice.

Neither table holds a card or bank number, a Hosted Fields token or a LawPay key.

## Flow

1. **Turning it on.** `POST /api/v1/portal/pay/init` returns `autopay` with `offered`, `default_cap_cents` and `authorization_text` when built-in LawPay is the processor and the setting is on. `POST /api/v1/portal/pay` takes `autopay`, `autopay_cap_cents` and `autopay_authorization_text`. The words must match the current setting, or nothing is charged and the answer is `autopay_terms_changed`. Only the client in their own portal session can tick the box: staff, an API token and a module acting for the client are refused before any charge. After the payment is recorded, its LawPay charge becomes the source. An earlier autopay for the same client and matter stops, and its scheduled charges move to the new source. If the autopay can't be saved, the payment stands and the answer carries `autopay_note`.
2. **Sending an invoice.** After every billing write, each invoice the write touched is checked. Only a send schedules a new charge. At or under the limit, Togavsu calls `ScheduleFromCharge` with the source charge, the balance, a start on the due date (or tomorrow when the due date is today or past) and one occurrence, then emits `payments.autopay_scheduled`. Over the limit, nothing is scheduled and the client and lead attorney get the over-limit email.
3. **Changes before the date.** A payment, a void or a write-off cancels the charge with `CancelScheduled`. A changed balance cancels it and schedules the new balance. A charge whose date has come is left to the read, since LawPay may be running it.
4. **Recording.** The timed read and any `/hooks/lawpay` notice that names a scheduled charge read its occurrences from the LawPay API. The webhook body itself writes nothing. A paid occurrence becomes a completed LawPay trust deposit on the matter, keyed by its transaction id, so it is written once. With `payments.autopay_apply_to_invoice` on, the system then applies it to the invoice, and the audit log names the autopay. A failed occurrence marks the charge failed, emits `payments.autopay_failed` and emails the client and lead attorney. The invoice stays open and Togavsu never schedules that invoice again.
5. **Turning it off.** `POST /api/v1/invoice-autopay/{id}/stop` cancels every charge still scheduled and emits `invoice_autopay.stopped`. If LawPay can't cancel one, the answer is 502 `autopay_cancel_failed` and the autopay stays on.

## API and MCP

| Operation | Endpoint | MCP tool | Scope |
| --- | --- | --- | --- |
| List | `GET /api/v1/invoice-autopay` | `list_invoice_autopay` | payments:read |
| Get | `GET /api/v1/invoice-autopay/{autopay_id}` | `getInvoiceAutopay` | payments:read |
| Stop | `POST /api/v1/invoice-autopay/{autopay_id}/stop` | `stop_invoice_autopay` | payments:write |

A client sees only their own autopay. Staff need payment access to the matter, and a walled matter answers 404 to anyone outside the wall.

The over-limit and failed-charge emails follow the wall too. On a walled matter, someone outside the wall gets no matter name, client name, invoice link or amount. The client gets a short note to contact the firm, and a lead attorney outside the wall gets nothing.

## Screens

- The core pay page (`/portal/pay`) shows the box, the limit and the words for a client.
- Money > Payments links to `/billing/autopay`, the list, and each autopay's page with what the client agreed to, its charges and **Turn off autopay**.
- An invoice with a scheduled charge shows "Autopay on" and the date.
- The client portal module shows the autopay state on its matter page with Turn off autopay, through the endpoints above.

## Events

`payments.autopay_scheduled` and `payments.autopay_failed` go out on the module bus with the autopay id, invoice id, payment id and amount. They carry no card or bank detail and follow the wall rules for module delivery.

## Another processor

Autopay is offered only with built-in LawPay. `payment.plans.v1` covers payment plans only: it reserves `schedule_invoice` and `cancel_scheduled` for a later contract version and has no autopay operations. So while `payments.processor` names a processor module:

- The pay page shows no autopay box, whatever `payments.autopay_enabled` says, and `pay/init` answers `offered: false`.
- `POST /api/v1/portal/pay` with `autopay` set is refused with 409 `autopay_unavailable` before any charge, with a message saying autopay works only with LawPay.
- The core schedules no autopay charge and sends no over-limit email. It never asks a module to schedule or cancel an invoice charge.
- A charge LawPay already holds from before the switch still follows its invoice. It is cancelled at LawPay when the invoice is paid, voided, written off or changes, and the read still records it when LawPay runs it, so a paid charge is never left unrecorded. **Turn off autopay** still cancels it.

## Tests

`internal/core/autopay_pg_test.go` covers PLN-10 to PLN-12, the failure path, the autopay parts of PLN-13 and PLN-14 and the stop form, against the LawPay fake. `pkg/modulekit/coretest` gives module tests `LawPay.ConfigureTrust`, `LawPay.Scheduled`, `LawPay.RunScheduled` and `Core.PollAutopay`.
