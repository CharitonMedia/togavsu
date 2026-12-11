# Texting reads payment plans for its plan notices (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Texting may request `payments:read`, approved by the firm at install, to send the plan-offered and installment-failed notices required by batch 3 PRD 8.8. Both notices may include their respective dollar amounts, but no card or bank details. Consent, opt-out and quiet-hour rules still apply. Plan emails do not depend on installing texting.

## Implementation and existing access

- PRD 8.13 includes `payments:read`. The existing texting manifest already requests that scope and subscribes to `payments.plan_offered` and `payments.plan_occurrence_failed`. Event delivery also requires `events:read`, the corresponding subscription, and the existing wall checks.
- PR 207 adds the module's own-token read of one plan: `GET /api/v1/payment-plans/{plan_id}` returns only `id`, `matter_id`, `payer_contact_id`, and `status`. A service token outside a wall cannot read that plan. Plan and occurrence lists still require a viewer. REST and MCP use the same access rules.
- With a delegated viewer, `payments:read` permits the same payment records that viewer may read, including full plans, installment history, payments, refunds, and exports. Existing role, scope and wall checks apply. This is the ordinary module permission model, not a separate texting permission.
- Existing service-token reads include Hosted Fields public configuration and consultation fee amounts under `payments:read`, and the consultation fee endpoint under `settings:read`. Neither returns card, bank or secret credentials. PR 207 adds the four-field plan read; it does not change these other endpoints.
- The existing matter timeline can return payment-event summaries under `events:read` on accessible matters. PR 216 separately proposes requiring `payments:read` for those entries. This is an existing core access surface, not a new subscription or permission introduced by PR 207. No separate owner approval for broader timeline access is inferred from the recorded answers below. This PR does not change timeline authorization.

This decision and its implementation are consolidated in PR 207 at the product owner's direction. PR 213 is superseded. The payment-plan read is a follow-up to batch 3 PRD 5.10 and Core Update 3, authorized together with the scope correction in 8.13.

## Record

- Dec 11, 2026, 5:38 AM UTC, the question put to Patrick: add a payment-reading permission to texting, which the firm approves at install and through which texting sees only each plan's matter, client and status (option 1), or drop the two plan texts for now (option 2).
- Dec 11, 2026, 5:50 AM UTC, Patrick: "207 - 1"
- Dec 11, 2026, 6:40 AM UTC, the correction put to Patrick (item 4): the question above said texting would see only each plan's matter, client and status, but the two plan notices also carry a dollar amount, the plan total when a plan is offered and the installment amount when one fails, with no card or bank details. (a) Keep the amounts, (b) hide the amounts from texting only, with a small core change, or (c) drop the two plan texts until a later batch.
- Dec 11, 2026, 11:58 AM UTC, Patrick: "4. A"
- Dec 11, 2026, 1:16 PM UTC, the question put to Patrick: the payment permission he approved for texting also lets texting read a client's full payment plans while a staff member uses it, covering amounts, dates, installment history and LawPay transaction numbers, never more than that staff member can already see; the earlier question left this out. (a) Allow it, as every module permission works this way, or (b) build a narrower plan permission just for texting, a bigger change to the core that holds texting up.
- Dec 11, 2026, 1:18 PM UTC, Patrick: "A allow it."
- Dec 11, 2026, 1:50 PM UTC, the question put to Patrick: the same permission, when a staff member uses texting, also lets texting read every payment record that person can see: payments, refunds and the reasons for them, and payment exports, never more than that person. (a) Allow all of it under the same rule, or (b) build a narrower permission just for texting, a bigger core change that holds texting up.
- Dec 11, 2026, 2:12 PM UTC, Patrick: "texting- 1 a"
- Dec 11, 2026, 2:42 PM UTC, the question put to Patrick: texting can already read two things with no staff member signed in, the LawPay payment-form settings and the consultation fee amount, which his earlier yes didn't cover. (a) Approve that access as it stands, as neither one is client data, or (b) record it as how texting works today and leave it unapproved for now.
- Dec 11, 2026, 2:43 PM UTC, Patrick: "1.  a"
