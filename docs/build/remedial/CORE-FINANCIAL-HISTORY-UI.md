# Proposed core assignment: invoice chronology and trust-to-invoice links

Planning only. No product code until the exact contract is locked and approved.

## Scope

Expose the historical financial data already preserved by #404 in the ordinary Billing and Trust screens. Do not change accounting calculations, posting services, processor behavior, the append-only ledger or reconciliation rules.

## Acceptance

1. Invoice detail/list surfaces display known historical issued, due, sent and paid dates and the supported original source status.
2. Unknown historical sent/paid dates are displayed as unknown, not as the import timestamp or a fabricated date.
3. A trust ledger entry with a valid invoice association displays a clickable link to that invoice for authorized staff.
4. Missing or invalid invoice associations are shown as unavailable/exception states, never linked to another invoice.
5. Existing invoice balances, payment application, trust balances, reversal behavior and append-only guarantees remain unchanged.
6. Synthetic tests cover known dates, unknown dates, linked/unlinked trust entries, permission checks and exact-cent financial invariants.

## Non-goals

No new accounting model, no automated balance adjustment, no source database connection, no migration execution and no deployment.
