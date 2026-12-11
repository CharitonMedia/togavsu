# Texting reads payment plans for its plan notices (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The texting module declares payments:read, so it can send the payment plan notices of batch 3 PRD section 8.8: a text when a plan is offered (the review link) and when an installment fails (the update link). The firm approves the scope when it installs texting, as with every module scope.

The PRD disagreed with itself. Section 8.8 asks texting for those two notices, section 4.2 (CORE-41) sends payments.plan_offered and payments.plan_occurrence_failed only to a module with payments:read, and section 8.13 left payments:read out of texting's scopes. Section 8.13 now lists it.

What texting sees. payments:read makes a module eligible for every payments.* event of CORE-41, but the event bus delivers only the events a module's manifest subscribes to, with events:read approved at install and the wall rules for module event delivery applied. Texting's manifest subscribes to two payment events: payments.plan_offered and payments.plan_occurrence_failed. Patrick approved those two events with their amounts: the plan total on payments.plan_offered and the installment amount on payments.plan_occurrence_failed. They carry ids and amounts, never card or bank details. Subscribing texting to any other payment event would need its own decision.

Reading a plan. Once PR 207 merges, a module that reads a plan with its own token, with no viewer, gets only the plan's id, matter, payer contact and status from GET /api/v1/payment-plans/{plan_id}: no amounts, dates, invoices, authorization record or processor ids. Its own token sits outside every wall, so a plan on a walled matter answers 404. Until then that endpoint needs a viewer. That read belongs to b3-pln-plans (section 5.10).

Reading for a staff member. When texting acts for a signed-in staff member (a delegated viewer), payments:read lets it read every payment record that staff member may read, under the same rule as every module scope. That covers whole payment plans from GET /api/v1/payment-plans and GET /api/v1/payment-plans/{plan_id}: amounts, dates, linked invoices, the plan's free-text note, the LawPay or module recurring id, and, once a plan is authorized, the authorization text the signer agreed to, who signed (the signer's user id and kind), when, and the IP address they signed from; installment history from GET /api/v1/payment-plans/{plan_id}/occurrences, with due dates, amounts, attempts and LawPay transaction ids; payments from GET /api/v1/payments and GET /api/v1/payments/{payment_id}, including the CSV export, with amounts and reference numbers; refunds from GET /api/v1/payments/{payment_id}/refunds, with amounts and reasons; and the Hosted Fields setup from GET /api/v1/payments/hosted-fields, which includes the consultation fee amounts. Walls apply, and texting never sees more than that staff member can see.

What payments:read doesn't open. Matter payability (GET /api/v1/matters/{matter_id}/payability) needs matters:read, and the consultation fee list (GET /api/v1/payments/consult-fees) needs settings:read, so texting reads neither with payments:read alone. An intake operating receipt (GET /api/v1/operating/payments/{payment_id}) answers only the module that started the intake, so texting can't read another module's receipt even for a staff member.

Without a staff member. A module's own token with payments:read can already read the Hosted Fields setup, consultation fee amounts included, with no viewer. That is true today, before and after PR 207, and holds no card, bank or secret key. Patrick approved this access as it stands on Dec 11 (record below). It is the only payment read texting has with no staff member signed in.

The matter timeline. Before PR 216, GET /api/v1/matters/{matter_id}/timeline showed payment, refund, payment plan and installment entries to any module with events:read, with or without a staff member and without payments:read. That was a core gap for every module, not a texting choice. PR 216 closes it: money entries on the timeline now need payments:read, as the activity feed already did, and a module token without payments:read sees none of them.

Consent, opt-out and quiet hours apply to these notices as to every automated text (8.6 and 8.7), and the plan emails go out whether or not texting is installed.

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
