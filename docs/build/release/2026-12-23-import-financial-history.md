# Import: preserve invoice and trust history

Owner direction, December 23, 2026: approved additional release import work ("lets do it"). Planning only until the acceptance registry append merges.

## Scope

Only historical invoice/payment and trust import fields, existing service actions, contract outputs and directly affected regression tests. Depends on IMPORT-01 and the approved #400 accounting corrections. No new accounting model, processor integration, revision of old ledgers, automated adjustment or export.

## Numbered acceptance

- IMPORT-03: Authorized historical import retains original invoice number, issued/due and known sent/paid dates, line items and time/expense links; replay linked payments exactly once using the actual received dates and preserve the original source status when an explicit supported-status mapping is required. Source invoice totals, paid amounts and balances reconcile to integer cents.
- IMPORT-04: Authorized historical trust import preserves effective dates, valid invoice links and reversal relationships using existing append-only posting/reversal services. Trust payments and linked deposits are imported once, not twice; per-account and per-matter totals reconcile to integer cents. Existing negative-balance warnings/controls remain intact and no unexplained balance is auto-adjusted.

Use existing native CI and one focused positive/negative regression set for the assigned behavior. Do not run duplicate unrelated suites. No live source data, credentials, deployment, migration-branch changes, branch-protection change or additional review requirements. Real cutover is separately authorized.
