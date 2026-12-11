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

The timed read runs every `payments.plan_poll_minutes`, the same setting payment plans use, and also whenever a `/hooks/lawpay` notice names a scheduled autopay charge. It reads only the charges whose date has come.

## Tables

Core migration 2240 adds two tables; 2241 adds the processor columns and the module call and event tables (see Another processor). The call table also holds the LawPay schedule calls (see Flow).

- `invoice_autopay`: id, matter_id, contact_id, client_user_id, source_charge_id, source_payment_id, cap_cents, authorization_text, authorized_at, authorized_ip, status (active, stopped), stopped_at, stopped_by. One active autopay per client and matter.
- `invoice_autopay_charges`: id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status (scheduled, paid, failed, cancelled), lawpay_transaction_id (unique when set), payment_id, failure_reason. At most one scheduled charge per invoice.

Neither table holds a card or bank number, a Hosted Fields token or a LawPay key.

## Flow

1. **Turning it on.** `POST /api/v1/portal/pay/init` returns `autopay` with `offered`, `default_cap_cents` and `authorization_text` when the setting is on and the processor is built-in LawPay or a module with its payment.plans.v1 setup. `POST /api/v1/portal/pay` takes `autopay`, `autopay_cap_cents` and `autopay_authorization_text`. The words must match the current setting, or nothing is charged and the answer is `autopay_terms_changed`. Only the client in their own portal session can tick the box: staff, an API token and a module acting for the client are refused before any charge. After the payment is recorded, its LawPay charge becomes the source. An earlier autopay for the same client and matter stops, and its scheduled charges move to the new source. If the autopay can't be saved, the payment stands and the answer carries `autopay_note`.
2. **Sending an invoice.** After every billing write, each invoice the write touched is checked. Only a send schedules a new charge. At or under the limit, Togavsu calls `ScheduleFromCharge` with the source charge, the balance, a start on the due date (or tomorrow when the due date is today or past) and one occurrence, then emits `payments.autopay_scheduled`. Over the limit, nothing is scheduled and the client and lead attorney get the over-limit email.
   The call is stored in `invoice_autopay_module_calls` (module `lawpay`) as waiting before it is sent, and its idempotency key is made from its `request_id`. When LawPay's answer is unclear (no answer, a timeout, a 5xx, a 408, 409 or 429, or no scheduled charge id), the call stays waiting and is sent again with the same key and input on the next sync of the invoice, on the timed read, and before a stop, so a charge LawPay made from the first try comes back and is recorded once. A LawPay call is never abandoned: it is sent again even after the invoice was paid, voided or credited, or the autopay was turned off or replaced, because LawPay pushes nothing about a charge Togavsu didn't record. The charge it returns is recorded for the call's own autopay and then follows the invoice as in step 3, so it is cancelled before its date when the invoice no longer wants it. Any other 4xx is LawPay's clear refusal: the call is answered `refused:{code}`, `PAY-AUTOPAY-SCHEDULE` is logged, and while the autopay still holds and the invoice is open, the client and lead attorney get the failed-charge email. A call still unclear when its date comes can't be asked again, since LawPay takes no schedule that starts today or earlier; it is answered `outcome_unknown`, logged, and the lead attorney is asked by email to check LawPay.
3. **Changes before the date.** A payment, a void or a write-off cancels the charge with `CancelScheduled`. A changed balance cancels it and schedules the new balance. A charge whose date has come is left to the read, since LawPay may be running it.
4. **Recording.** The timed read and any `/hooks/lawpay` notice that names a scheduled charge read its occurrences from the LawPay API. The webhook body itself writes nothing. A paid occurrence becomes a completed LawPay trust deposit on the matter, keyed by its transaction id, so it is written once. With `payments.autopay_apply_to_invoice` on, the system then applies it to the invoice, and the audit log names the autopay. A failed occurrence marks the charge failed, emits `payments.autopay_failed` and emails the client and lead attorney. The invoice stays open and Togavsu never schedules that invoice again.
5. **Turning it off.** `POST /api/v1/invoice-autopay/{id}/stop` cancels every charge still scheduled and emits `invoice_autopay.stopped`. If the processor can't cancel one, the answer is 502 `autopay_cancel_failed` and the autopay stays on.

## API and MCP

| Operation | Endpoint | MCP tool | Scope |
| --- | --- | --- | --- |
| List | `GET /api/v1/invoice-autopay` | `list_invoice_autopay` | payments:read |
| Get | `GET /api/v1/invoice-autopay/{autopay_id}` | `getInvoiceAutopay` | payments:read |
| Stop | `POST /api/v1/invoice-autopay/{autopay_id}/stop` | `stop_invoice_autopay` | payments:write |
| Mark a charge checked | `POST /api/v1/invoice-autopay/{autopay_id}/charges/{charge_id}/checked` | `markInvoiceAutopayChargeChecked` | payments:write |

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

With a processor module as `payments.processor`, autopay is offered only while that module provides `payment.plans.v1` with its setup (see `docs/modules/contracts/payment.plans.v1.md`). Without that setup there is no box, `pay/init` answers without `autopay`, and `processor-initializations` with `autopay` set is refused with 409 `autopay_unavailable`.

- **Turning it on.** With a module, `pay/init` returns the module id, `contact_id`, `trust_account_id` and `autopay`. When `autopay.offered` is true, the pay page keeps the amount and the box, hides the card fields and posts `POST /api/v1/payments/processor-initializations` for a trust deposit with `autopay`, `autopay_cap_cents` and `autopay_authorization_text`, checked as on the LawPay pay call. With any other module, the page says the module handles the payment, as before. The initialization keeps the box, the limit, the words and the address. When the module records that payment completed with its own charge id as `reference_number` (createPayment or updatePaymentStatus under its grant), that charge becomes the source and the module becomes the autopay's processor. That happens once per payment.
- **Which module.** Migration 2241 records `processor` on `invoice_autopay` and on `invoice_autopay_charges` (`lawpay` for every row made before). schedule_invoice goes to the autopay's module; cancel_scheduled goes to the charge's module. Changing `payments.processor` moves nothing that is live: an autopay recorded with built-in LawPay keeps scheduling new invoices with LawPay.
- **Calls.** Each call is stored in `invoice_autopay_module_calls` with its `request_id`, amount and date before it is sent, through the plans call path (`modules.Service.CallPlanProvider`, audited with consumer `core`). A call that gets no answer, or answers `unavailable`, stays waiting and is sent again with the same `request_id` and input: on the next sync of its invoice, on the minute tick, before a stop, and when an event names a charge Togavsu hasn't recorded yet. The charge is recorded in the same transaction that marks the call answered. Each call also stores the state it was made for in `call_state`: the autopay's status and source charge for schedule_invoice, the charge's status and scheduled id for cancel_scheduled. A waiting call is sent again only while that state holds. Once the autopay is replaced by a new one, or the charge has run, the call is marked `abandoned` and never sent again, and the invoice is scheduled for the new autopay with a new `request_id`. If the module had scheduled a charge from an abandoned call, its new schedule answers `already_scheduled`, and when the module runs that charge, its occurrence event is set aside on the autopay the call was made for (see Events).
- **Answers.** schedule_invoice `not_found`, `source_unusable` and `already_scheduled` schedule nothing and are logged as `PAY-AUTOPAY-SCHEDULE` in plain words. cancel_scheduled `already_charged` leaves the charge for its occurrence event. `not_found` and `outcome_unknown` keep the charge scheduled with `attention_code` `cancel_not_found` or `cancel_unknown`; nothing more is scheduled for that invoice until staff use **Mark as checked** (`POST /api/v1/invoice-autopay/{autopay_id}/charges/{charge_id}/checked`, event `invoice_autopay.charge_checked`). A charge the module didn't know is then marked cancelled; one whose fate it couldn't tell is compared with its invoice again.
- **Events.** `plan.occurrence_paid` and `plan.occurrence_failed` with `kind` `autopay` are recorded once per `event_id` (`invoice_autopay_module_events`) and only from the module recorded on the scheduled charge; another module gets 403 and nothing is recorded. An event counts toward its charge only while Togavsu holds that charge as scheduled for the autopay the event names, or holds it failed and the processor's own retry is paid. A paid charge is a completed trust deposit on the matter with the module as its source and the transaction id as its reference, applied to the invoice when `payments.autopay_apply_to_invoice` is on. A failed charge stays failed, emits `payments.autopay_failed` and sends the same emails as with LawPay, within the wall.
- **Set aside.** Any other occurrence event is set aside: a charge Togavsu cancelled (the invoice changed, was paid or voided, or autopay was turned off), a charge an abandoned schedule_invoice call made for an autopay that was turned off or replaced, a second transaction on a paid charge, and a scheduled id Togavsu never recorded for that autopay. Its money is recorded once by transaction id as a completed trust deposit on the autopay's matter and never applied to the invoice, whatever `payments.autopay_apply_to_invoice` says. The charge keeps its status, transaction and payment; a charge Togavsu never held is saved as cancelled. The charge gets `attention_code` `set_aside`, the event row is marked `set_aside`, the firm log gets `PAY-AUTOPAY-ASIDE`, and once the recording commits the responsible attorney and admins on the wall get an email and an `invoice_autopay_attention` notice. No `payments.autopay_*` event is emitted and the client gets no email. **Mark as checked** clears the flag and changes nothing else, and the flag doesn't stop the invoice being scheduled. An unknown `autopay_id` answers 404, an autopay recorded with another module 403, and an `invoice_id` that isn't on the autopay's matter 400; none records anything.
- **When the module loses its setup.** The autopay and each scheduled charge say in `attention` that the module can't be reached. Nothing new is scheduled, no call is sent, a stop that would cancel a charge the module holds is refused with 409 `module_unreachable` and autopay stays on, and a new autopay that would replace it is refused before any charge. Nothing is treated as cancelled.
- A charge LawPay already holds still follows its invoice at LawPay and is recorded by the read, whatever `payments.processor` says now.

## Tests

`internal/core/autopay_pg_test.go` covers PLN-10 to PLN-12, the failure path, a LawPay schedule whose answer was lost or failed and is sent again, a refused one, and an invoice paid while one waits, the autopay parts of PLN-13 and PLN-14 and the stop form, against the LawPay fake. `pkg/modulekit/coretest/autopay_module_pg_test.go` covers autopay through a payment module against the fake `PlanProcessor`. `pkg/modulekit/coretest` gives module tests `LawPay.ConfigureTrust`, `LawPay.Scheduled`, `LawPay.RunScheduled` and `Core.PollAutopay`.
