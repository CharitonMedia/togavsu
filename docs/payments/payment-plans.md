# Payment plans

Batch 3 PRD sections 5.1 to 5.6 and 5.8 to 5.10. A payment plan splits a balance into a down payment and equal installments that LawPay charges on its own schedule with a recurring charge. Togavsu stores the plan, the client's authorization and every charge LawPay reports, and never retries a charge. Invoice autopay (5.7) is a separate feature and isn't described here.

## Where the code lives

| Part | Code |
| --- | --- |
| Tables `payment_plans`, `payment_plan_invoices`, `payment_plan_occurrences` | `internal/core/migrations/2220_payment_plans.sql` |
| Schedule, create, change, withdraw, read, list | `internal/billing/plans_service.go`, `plans.go` |
| Authorize, new method, take a past due installment, cancel | `internal/billing/plans_charge.go` |
| Poll, webhook nudge, recording installments | `internal/billing/plans_record.go` |
| Offered, setup, failure and missed-charge email | `internal/billing/plans_mail.go` |
| JSON endpoints, plan check, notices, events | `internal/core/plans.go` |
| Staff pages and portal pages | `internal/core/plans_pages.go` |
| Matter Billing tab and closing warning | `internal/practice/matterpage.go`, `matters.go`, `web/templates/practice/matter.html` |
| Settings | `internal/settings/definitions.go`, group Payment plans and autopay on the Payments tab |
| Tests (PLN-01 to PLN-09, PLN-13, PLN-14) | `internal/core/plans_pg_test.go`; module suite fixtures in `pkg/modulekit/coretest/plans.go` |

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

The client opens `/portal/plans/{id}`. The page shows the schedule and the authorization text with the firm's name filled in. The card or bank account goes into LawPay Hosted Fields, which return a one-time token; the page posts only that token, the authorize box and a server-made idempotency key. Then Togavsu:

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

Each charge is keyed by its LawPay transaction id, so a charge is recorded once however many times it's seen. A trust plan records a trust deposit and its payment. An operating plan records a payment and applies it to the plan's invoices, oldest first; anything left over stays on the payment as unapplied. When every installment is paid, the plan becomes `completed`.

## Failed installments

A failed charge marks the installment `failed` and the plan `past_due`. The people in **Who hears about failed installments** get an in-app notice and an email. The payer gets an email with a link to `/portal/plans/{id}/method`, where they enter a new card or bank account; that changes the recurring charge's method and charges nothing.

If LawPay's answer to a card or bank account change is unclear, the plan stays as it was: same status, same recurring charge, and the method on file is taken to be the old one. The payer is asked to contact the firm before trying again. The plan's history notes the change wasn't confirmed, and the people in **Who hears about failed installments** get a notice and an email saying the change may or may not have gone through and to check the recurring charge in LawPay. Togavsu doesn't try the change again.

Togavsu never retries a charge. Staff can take one failed installment by phone (`/billing/plans/{id}/take?occurrence_id=`), which charges it once. When no installment is still failed, the plan goes back to `active`.

## Cancel and close

Staff cancel a running plan from its page, and the payer can cancel from the portal page. Cancelling deletes LawPay's recurring charge and keeps every payment already made. Closing a matter with an active or past due plan shows a warning naming the plan, because LawPay keeps charging until the plan is cancelled.

## Events

Plans post the CORE-41 events `payments.plan_offered`, `payments.plan_activated`, `payments.plan_occurrence_paid`, `payments.plan_occurrence_failed`, `payments.plan_completed` and `payments.plan_cancelled`. Each carries the plan id and, for an installment, the occurrence id, payment id and amount in cents. Changing, withdrawing and a new card or bank account are recorded in the audit log as `payment_plan.updated`, `payment_plan.withdrawn` and `payment_plan.method_changed`.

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

Walls and roles are checked in the billing service. An agent or module token can offer, change, withdraw and cancel a plan, but authorizing, changing the method and taking an installment are refused for tokens: they happen only on the client's portal page or the staff phone page, with Hosted Fields. Payments recorded by a plan show `payment_plan_id`, `plan_applications` and `unapplied_cents` on `GET /api/v1/payments/{id}`.

## Walls

A plan on a walled matter is seen only by people on the wall, on every page, API call, MCP tool and module call. Its emails and links follow the same rule:

- The payer has to be able to open the plan. On a walled matter that means an active client portal user for the payer's contact who is on the wall. Otherwise offering or changing the plan is refused, so no email or link names the matter.
- If the wall changes later so the payer is outside it, the payer's emails carry no portal link.
- Staff emails and notices about the plan go only to the attorney and admins on the wall. The extra missed-charge addresses are on no wall, so for a walled matter they get the email without the client or matter.
- `GET /api/v1/portal/links?kind=plan` (CORE-42) applies the same checks: the caller must read the plan, walls applied, and the payer must be able to open it.

## Another processor (5.8)

When **Payment processor** names a module, plans show only if that module meets the setup in `docs/modules/contracts/payment.plans.v1.md`: it's enabled, declares `payment_processor`, provides `payment.plans.v1` with `create_plan`, `update_method` and `cancel_plan`, and the admin approved its `contracts:provide` and `payments:write` scopes. Without one, the Billing tab says "Payment plans need LawPay or a payment module that supports plans." The contract covers plans only; `schedule_invoice` and `cancel_scheduled` are reserved names the core never calls.

No processor module is built in this batch, so the core's side of the contract (sending the payer to the provider's page and taking its events) isn't built yet. A plan on a module processor can be offered. Its plan pages load no payment fields, and authorizing it is refused with a message saying to use LawPay.

## What's never stored

No card number, bank account number, Hosted Fields token, LawPay key or webhook token is written to a plan table, a page, a log, an event or a response. `TestPLN13PlanHoldsNoSecrets` checks this across pages, API responses, email, logs and every text column in the core tables.
