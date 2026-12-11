# Texting reads payment plans for its plan notices (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The texting module declares payments:read, so it can send the payment plan notices of batch 3 PRD section 8.8: a text when a plan is offered (the review link) and when an installment fails (the update link). The firm approves the scope when it installs texting, as with every module scope.

The PRD disagreed with itself. Section 8.8 asks texting for those two notices, section 4.1 (CORE-41) sends payments.plan_offered and payments.plan_occurrence_failed only to a module with payments:read, and section 8.13 left payments:read out of texting's scopes. Section 8.13 now lists it.

What texting sees stays narrow. The two events carry ids, never card or bank details (CORE-41). A module that reads a plan with its own token, with no viewer, gets only the plan's id, matter, payer contact and status from GET /api/v1/payment-plans/{plan_id}: no amounts, dates, invoices, authorization record or processor ids. Its own token sits outside every wall, so a plan on a walled matter answers 404. That read belongs to b3-pln-plans (section 5.10).

Consent, opt-out and quiet hours apply to these notices as to every automated text (8.6 and 8.7), and the plan emails go out whether or not texting is installed.

## Record

- Dec 11, 2026, 5:38 AM UTC, the question put to Patrick: add a payment-reading permission to texting, which the firm approves at install and through which texting sees only each plan's matter, client and status (option 1), or drop the two plan texts for now (option 2).
- Dec 11, 2026, 5:50 AM UTC, Patrick: "207 - 1"
