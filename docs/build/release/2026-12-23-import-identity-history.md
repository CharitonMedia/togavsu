# Import: preserve dates, matter identifiers and related parties

Owner direction, December 23, 2026: approved additional release import work ("lets do it"). Planning only until the acceptance registry append merges.

## Scope

Only native API/service/import contract paths for payment dates, matter numbers and closed dates, related-party conflict records and unknown-field handling, including generated API outputs and focused regressions. No new matter walls, transaction redesign, source-specific schema or export.

## Numbered acceptance

- IMPORT-01: Authorized API import preserves supplied payment received_on, unique nonblank matter number and valid closed_on for closed matters; omitted values retain normal behavior only when explicitly chosen, duplicates/invalid dates return a row-specific error without a write.
- IMPORT-02: Authorized imports accept related_party conflict records and refuse unknown input fields for contacts, matters and notes instead of silently discarding them. Existing role and scope checks and ordinary create/close behavior remain unchanged.

Use existing native CI and one focused positive/negative regression set for the assigned behavior. Do not run duplicate unrelated suites. No live source data, credentials, deployment, migration-branch changes, branch-protection change or additional review requirements. Real cutover is separately authorized.
