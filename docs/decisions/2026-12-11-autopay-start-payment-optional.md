# Autopay's sixth processor step is optional (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The `payment.plans.v1` contract keeps the five required operations Patrick approved for payment plans: create_plan, update_method, cancel_plan, schedule_invoice and cancel_scheduled. The sixth operation, start_autopay_payment, which opens the processor's page for the first payment when a client turns autopay on, is optional. A processor module that provides only the five operations still meets the contract: its plans work, and any autopay already running on it keeps running. A firm whose `payments.processor` is such a module doesn't see the autopay offer on the pay page, and a new autopay through it is refused with 409 `autopay_unavailable` before anything is stored. Processor authors don't have to build the sixth operation to meet the contract.

Reviews of PR 196 should treat start_autopay_payment as optional, not as a new requirement on every processor module. The implementation and its documentation arrive with PR 196: there the pay page offers autopay only for built-in LawPay or for a module whose setup also provides start_autopay_payment (`internal/billing/autopay.go`), and `docs/modules/contracts/payment.plans.v1.md` and `docs/payments/autopay.md` describe the same rule. Until PR 196 merges, main's contract document does not mention the optional operation.

## Record

- Dec 11, 2026, 2:56 PM UTC, the question put to Patrick: "Every payment processor module now has to handle five steps for payment plans, which you approved. Autopay adds a sixth: starting an automatic charge on an invoice. a. Make the sixth step required for every processor module. Autopay then works the same for every firm, and each processor has to build it. b. Make it optional. A processor without it still works for everything else; firms using it just don't see autopay. I suggest b, since it doesn't hold up outside processor authors."
- Dec 11, 2026, 3:13 PM UTC (9:13 AM CT), Patrick: "pr 196: B"
