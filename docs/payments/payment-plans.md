# Payment plans

Batch 3 PRD sections 5.1 to 5.6 and 5.8 to 5.10. A payment plan splits a balance into a down payment and equal installments that LawPay charges on its own schedule with a recurring charge. Togavsu stores the plan, the client's authorization and every charge LawPay reports, and never retries a charge. Invoice autopay (5.7) is a separate feature and isn't described here.

## Where the code lives

| Part | Code |
| --- | --- |
| Tables `payment_plans`, `payment_plan_invoices`, `payment_plan_occurrences` | `internal/core/migrations/2220_payment_plans.sql` |
| A plan on a payment module: `payment_plans.attention`, tables `payment_plan_module_calls`, `payment_plan_module_events` | `internal/core/migrations/2221_payment_plan_modules.sql` |
| The core's side of payment.plans.v1: calls, sessions, events, attention | `internal/billing/plans_module.go`; signed calls and event intake in `internal/modules/plans_contract.go` |
| Schedule, create, change, withdraw, read, list | `internal/billing/plans_service.go`, `plans.go` |
| Authorize, new method, take a past due installment, cancel | `internal/billing/plans_charge.go` |
| Poll, webhook nudge, recording installments | `internal/billing/plans_record.go` |
| Offered, setup, failure and missed-charge email | `internal/billing/plans_mail.go` |
| JSON endpoints, plan check, notices, events | `internal/core/plans.go` |
| Staff pages and portal pages | `internal/core/plans_pages.go` |
| Matter Billing tab and closing warning | `internal/practice/matterpage.go`, `matters.go`, `web/templates/practice/matter.html` |
| Settings | `internal/settings/definitions.go`, group Payment plans and autopay on the Payments tab |
| Tests (PLN-01 to PLN-09, PLN-13, PLN-14) | `internal/core/plans_pg_test.go`; module suite fixtures in `pkg/modulekit/coretest/plans.go` |
| Tests for a plan on a payment module | `pkg/modulekit/coretest/plans_module_pg_test.go`, with the fake provider `coretest.PlanProcessor` in `plans_module.go` |

## Settings

| Key | Label | Default |
| --- | --- | --- |
| `payments.plan_allow_operating` | Plans can pay operating | off |
| `payments.plan_allow_staff_enrollment` | Staff can enroll by phone | on |
| `payments.plan_authorization_text` | Plan authorization text | the PRD's text, with `{firm_name}` |
| `payments.plan_poll_minutes` | Plan check interval | 60 minutes |
| `payments.plan_failure_notify` | Who hears about failed installments | lead attorney and admins |

## Offer

1. On a matter's Billing tab, staff with payment write access click **New payment plan** (`/billing/plans/new?matter_id=`). The form takes the payer, total, down payment, number of installments, interval (week, two weeks, month), first installment date, trust or operating, the invoices an operating plan pays and a note.
2. **Show the schedule** posts `step=preview` and saves nothing. The schedule divides what's left after the down payment into equal installments; leftover cents go on the down payment. The installment dates run from the first date by the interval.
3. **Send the plan** saves the plan as `offered` with one `payment_plan_occurrences` row per installment, then emails the payer through system mail with the client portal link (CORE-42) to `/portal/plans/{id}`.
4. While the plan is offered, staff can change it (`/billing/plans/{id}/edit`, which resends the email) or withdraw it. A changed plan replaces its schedule. Once authorized, a plan can't change; cancel it and offer a new one.

Operating shows only when **Plans can pay operating** is on. An operating plan names at least one sent invoice on the matter with a balance due; a trust plan names none.

## Authorize

The client opens `/portal/plans/{id}`. The page shows the schedule and the authorization text with the firm's name filled in. The payer picks card or bank account (ACH); either goes into LawPay Hosted Fields, loaded with the LawPay public key for the plan's own processor even when the firm's **Payment processor** has since changed, which return a one-time token; the page posts only that token, the authorize box and a server-made idempotency key. Then Togavsu:

1. Freezes the authorization text on the plan with the time, user, IP address and kind `client_portal`.
2. Charges the down payment once, when there is one, into trust or operating.
3. Asks LawPay to create the recurring charge for the installments, starting on the first installment date.
4. If LawPay returns a recurring charge id, the plan becomes `active` and the setup email goes to the payer.
5. If LawPay doesn't return one, the plan becomes `setup_failed`, the missed-charge email goes to the firm's missed-charge list, and nothing is retried. A down payment already charged stays recorded.

A declined card leaves the plan `offered` so the client can try another card. The first installment date has to be after today when the plan is authorized. Nothing about the card is stored.

**Staff phone enrollment** (`/billing/plans/{id}/phone`) shows the same text and Hosted Fields to staff while the client listens. It records kind `staff_phone` and the staff user. It needs **Staff can enroll by phone** on.

## Record installments

LawPay charges on its own dates. Togavsu learns about charges two ways:

- The plan check runs every **Plan check interval** and reads each running plan's recurring charge from LawPay.
- A `/hooks/lawpay` notice that names a recurring charge checks that plan right away. The notice only starts a check; Togavsu reads the result from LawPay.

Each charge is keyed by its LawPay transaction id, so a charge is recorded once however many times it's seen. Installment ids and transaction ids are kept per processor (`payment_plan_occurrences.processor`, the plan's own): LawPay and each payment module number their own, so the same id from two processors is two installments on their own plans, and a `payments.plan_occurrence_*` event's `module_id` names the module that reported it (empty for LawPay). A trust plan records a trust deposit and its payment. An operating plan records a payment and applies it to the plan's invoices, oldest first; anything left over stays on the payment as unapplied. When every installment is paid, the plan becomes `completed`.

When a plan payment from a payment module is refunded or reversed, the amount given back comes off its plan applications: first what was left unapplied, then the invoices from the newest application back. LawPay payments are refunded in the LawPay console.

## Failed installments

A failed charge marks the installment `failed` and the plan `past_due`. The people in **Who hears about failed installments** get an in-app notice and an email. The payer gets an email with a link to `/portal/plans/{id}/method`, where they enter a new card or bank account; that changes the recurring charge's method and charges nothing.

If LawPay's answer to a card or bank account change is unclear, the plan stays as it was: same status, same recurring charge, and the method on file is taken to be the old one. The payer is asked to contact the firm before trying again. The plan's history notes the change wasn't confirmed, and the people in **Who hears about failed installments** get a notice and an email saying the change may or may not have gone through and to check the recurring charge in LawPay. Togavsu doesn't try the change again.

Togavsu never retries a charge. Staff can take one failed installment by phone (`/billing/plans/{id}/take?occurrence_id=`), which charges it once. When no installment is still failed, the plan goes back to `active`.

## Cancel and close

Staff cancel a running plan from its page, and the payer can cancel from the portal page. Cancelling deletes LawPay's recurring charge and keeps every payment already made. Before it marks the plan cancelled, Togavsu reads the recurring charge once more and records any installment LawPay charged since the last plan check; if that read fails, the plan keeps showing as running and the cancel answers 502 `cancel_not_recorded`, so staff cancel again a few minutes later. A module plan records installments the module reports after a cancel too. Closing a matter with an active or past due plan shows a warning naming the plan, because LawPay keeps charging until the plan is cancelled.

## Events

Plans post the CORE-41 events `payments.plan_offered`, `payments.plan_activated`, `payments.plan_occurrence_paid`, `payments.plan_occurrence_failed`, `payments.plan_completed` and `payments.plan_cancelled`. Each carries the plan id and, for an installment, the occurrence id, payment id and amount in cents. Changing, withdrawing and a new card or bank account are recorded in the audit log as `payment_plan.updated`, `payment_plan.withdrawn` and `payment_plan.method_changed`.

Plan and installment rows on the matter timeline and the Activities feed name amounts, so they show only to a caller who can read the plan, the same read as `GET /api/v1/payment-plans/{plan_id}`: payment read access on the matter, walls applied, and `payments:read` for a token, which must carry a delegated viewer. A module's own token sees no plan or installment rows there, though a subscribed module with `payments:read` still gets the CORE-41 events. The trust deposit a paid installment posts needs `trust:read` from a token, and a module token with no delegated viewer also needs `books:read` to see it or the installment's payment, as the payment and trust entry reads require. An installment row follows its plan. A module with `events:read` and no `payments:read` sees the rest of the timeline without them.

## API and MCP

| Endpoint | MCP tool | Scope |
| --- | --- | --- |
| `GET /api/v1/payment-plans` | `listPaymentPlans` | payments:read |
| `POST /api/v1/payment-plans` | `createPaymentPlan` | payments:write |
| `POST /api/v1/payment-plans/preview` | `previewPaymentPlan` | payments:read |
| `GET /api/v1/payment-plans/{id}` | `getPaymentPlan` | payments:read |
| `PATCH /api/v1/payment-plans/{id}` | `updatePaymentPlan` | payments:write |
| `POST /api/v1/payment-plans/{id}/withdraw` | `withdrawPaymentPlan` | payments:write |
| `POST /api/v1/payment-plans/{id}/cancel` | `cancelPaymentPlan` | payments:write |
| `GET /api/v1/payment-plans/{id}/occurrences` | `listPaymentPlanOccurrences` | payments:read |
| `POST /api/v1/payment-plans/{id}/authorize` | `authorizePaymentPlan` | payments:write, client or staff session only |
| `POST /api/v1/payment-plans/{id}/method` | `updatePaymentPlanMethod` | payments:write, the client's session only |
| `POST /api/v1/payment-plans/{id}/take-installment` | `takePaymentPlanInstallment` | payments:write, staff session only |
| `POST /api/v1/payment-plans/{id}/checked` | `markPaymentPlanChecked` | payments:write, staff |

Walls and roles are checked in the billing service. An agent or module token can offer, change, withdraw and cancel a plan, but authorizing, changing the method and taking an installment are refused for tokens: they happen only on the client's portal page or the staff phone page, with Hosted Fields. Payments recorded by a plan show `payment_plan_id`, `plan_applications` and `unapplied_cents` on `GET /api/v1/payments/{id}`.

## Walls

A plan on a walled matter is seen only by people on the wall, on every page, API call, MCP tool and module call. Its emails and links follow the same rule:

- The payer has to be able to open the plan. On a walled matter that means an active client portal user for the payer's contact who is on the wall. Otherwise offering or changing the plan is refused, so no email or link names the matter.
- If the wall changes later so the payer is outside it, the payer's emails carry no portal link.
- Staff emails and notices about the plan go only to the attorney and admins on the wall. The extra missed-charge addresses are on no wall, so for a walled matter they get the email without the client or matter.
- `GET /api/v1/portal/links?kind=plan` (CORE-42) applies the same checks: the caller must read the plan, walls applied, and the payer must be able to open it.

## Another processor (5.8)

When **Payment processor** names a module, plans show only if that module meets the setup in `docs/modules/contracts/payment.plans.v1.md`: it's enabled, declares `payment_processor`, provides `payment.plans.v1` with all five operations (`create_plan`, `update_method`, `cancel_plan`, `schedule_invoice` and `cancel_scheduled`), and the admin approved its `contracts:provide` and `payments:write` scopes. Without one, the Billing tab says "Payment plans need LawPay or a payment module that supports plans." A module plan's destination must be one the module declares, and a trust plan's deposits land in **Togavsu trust account** (`lawpay.core_trust_account`).

The core is the contract's only consumer. It checks roles and walls, or the client's own portal session, then calls the module itself, signed with the module's webhook secret and the core's own sender (`X-Togavsu-Sender: core`, `X-Togavsu-Contract-Consumer: core`) and no context token. Every call is audited as a contract call with consumer `core`.

**Which module serves a plan.** When staff save a new plan, the core records on it (`payment_plans.processor`) the module **Payment processor** names. Every later call and event for that plan goes to that module, whatever the setting says later. Changing the setting moves only new plans. A push from any other module about the plan is refused (403) and records nothing.

**Authorizing.** The client's plan page (or the staff phone page) shows the plan, the authorization text and the authorize box, with no payment fields. On submit the core records the authorization (text, time, user, IP, kind), calls `create_plan` with the plan's terms and a `return_url` (the portal plan page, or the staff plan page for a phone enrollment), and sends the browser straight to the module's `authorization_url`. The JSON answer carries `authorization_url` the same way. The core never stores, logs or audits that address. The plan stays offered until the module pushes `plan.authorization_finished`:

| Outcome | What the core records |
| --- | --- |
| `active` | the down payment, if any; the plan becomes active with the module's `recurring_id` |
| `setup_failed` | the down payment; the plan is setup_failed and staff get the missed-charge email |
| `outcome_unknown` (create_plan) | the down payment, if any; the plan stays offered and is flagged for staff; no new session opens until staff mark it checked |
| `updated` | the new card or bank account, as `payment_plan.method_changed`; if the module reports a new `recurring_id`, the plan follows it |
| `outcome_unknown` (update_method) | the plan keeps its method and is flagged; no new method session until staff mark it checked |
| `declined`, `ended` | nothing changes |

Only a session opened by a `create_plan` call for the plan's current offer can move it. When staff change or withdraw an offered plan, the core calls `cancel_plan` to end its sessions and marks each `create_plan` call's `session_ended`. An `active`, `setup_failed` or `outcome_unknown` outcome for an ended session, or for a session no answered call opened, leaves the plan's status, schedule id and down payment as they are: its terms aren't the plan's and may have no authorization record. The core records the down payment it charged once (as money the module took for this plan, not the plan's own down payment), flags the plan `earlier_session_finished` and emails staff. That flag stays through a change of terms, a withdraw and a cancel until staff mark the plan checked; it doesn't stop the client from authorizing the current offer.

The same goes for the other ways a session or schedule the core doesn't stand behind can show up. An `active`, `setup_failed` or `outcome_unknown` outcome for a session of the current offer that arrives after the plan already moved (a second session) is handled like an ended one, unless it repeats the finish that moved the plan. An `updated` or `outcome_unknown` card change counts only for a session an `update_method` call opened for the plan's current `recurring_id`. Each event row in `payment_plan_module_events` keeps the `recurring_id` it reported, and `set_aside` marks one the core didn't count toward the plan. A `recurring_id` set aside this way never starts the plan later. A `cancel_plan` answer for another `plan_id`, or for a `recurring_id` other than the plan's own, isn't taken as the plan's cancel (502 `cancel_not_confirmed`).

**Installments.** `plan.occurrence_paid` and `plan.occurrence_failed` with `kind` `plan` are recorded the same way as LawPay's: one payment per transaction id (method other, source the module id), past due on a failure, completed when every installment is paid. Only installments of the plan's own schedule count: once the plan has a `recurring_id`, an occurrence must carry that one. An offered plan has none, so an occurrence starts it only when a `create_plan` session for its current offer finished `outcome_unknown` and the core hasn't ended that session for a change of terms or a withdraw (`session_ended`), and only on a `recurring_id` the core hasn't set aside. The session's recorded outcome decides, not the plan's flag: once staff check with the module and click **Mark as checked**, the module may well hold that schedule (a new `create_plan` then answers `already_active`), so its occurrences still start the plan and count. A call keeps the first outcome reported for its own session, and only a finish for that plan and operation sets it. Any other occurrence, paid or failed, is set aside: the core records the money it charged once (by transaction id), never as one of the plan's installments, and leaves the plan's status, schedule id, installment count, past due and completion as they are. It flags the plan `earlier_session_finished` (unless an unclear setup or card change flag is already there) and emails staff. The core never asks the module to charge again. An occurrence of `kind` `autopay` goes to `billing.Service.RecordModuleAutopayOccurrence`, which the autopay lane (5.7) fills in; until then it refuses the event (409) and records nothing, so the module retries it later.

**Events.** The module pushes each event in the broadcast envelope to `POST /api/v1/modules/contracts/payment.plans.v1/events` with its own token, holding `contracts:provide` and `payments:write`. The core records it in the same request and answers 204. A repeat `event_id` answers 204 and records nothing. An unknown `plan_id` answers 404.

**Unclear answers.** When `create_plan`, `update_method` or `cancel_plan` gets no answer, the core says so and calls again with the same `request_id` the next time, as long as the call still means the same thing. Once the plan's status or schedule id changes, a new `create_plan` is sent, or a session of that operation finishes, the waiting call is marked abandoned and the next try gets a new `request_id`. So a cancel sent while a plan was offered is never replayed to cancel the schedule the module set up later. A cancel the module doesn't know (`not_found`) keeps the plan's status and flags it. A flagged plan shows the reason on the plan page and on the Billing tab's plan row, and staff clear it with **Mark as checked** (`POST /api/v1/payment-plans/{id}/checked`) once they've checked with the module.

**When the module loses its setup.** If the plan's module is disabled, uninstalled, stops providing the contract or loses an approved scope, the plan page and the Billing tab say "This plan's payment module, {name}, can't be reached." Changes, a new card and cancel are refused with that message (409 `module_unreachable`), and the plan keeps its status: it's never treated as cancelled, because the module may still charge on its own dates. The module's pushes are refused until it has its setup again; a retried push is then recorded once.

## What's never stored

No card number, bank account number, Hosted Fields token, LawPay key or webhook token is written to a plan table, a page, a log, an event or a response. `TestPLN13PlanHoldsNoSecrets` checks this across pages, API responses, email, logs and every text column in the core tables.
