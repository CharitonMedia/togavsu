# Import: local API transfer and reconciliation rehearsal

Owner direction, December 23, 2026: approved additional release import work ("lets do it"). Planning only until the acceptance registry append merges.

## Scope

Only a minimal local API transfer/reconciliation utility, a synthetic fixture and runbook. Source-specific schema discovery, data adapter and any private reconciliation outputs stay on the owner-controlled local machine; no live database connection during development, automatic mapping engine, new generic migration/export platform, source archive import, production deployment or release publication. Depends on IMPORT-01–06.

## Numbered acceptance

- IMPORT-07: A small local-only API transfer utility accepts an explicitly mapped source bundle, uses the supported native APIs in dependency order, performs a no-write dry run and reports unknown fields, missing required inputs, duplicates and ambiguous mappings; rerunning a completed synthetic bundle does not duplicate authoritative records or payments. The source-specific adapter is separate, kept local and uses no private data in public fixtures or prompts.
- IMPORT-08: One isolated synthetic end-to-end rehearsal verifies readback of supplied dates, identifiers, relationships, note/file metadata, file hashes, record counts and invoice/payment/trust totals in cents by matter/account; unresolved rows and unsupported history are listed in an exception report. Source profiling is read-only and per-source mappings/custom fields are chosen explicitly. Keep unsupported activity, modules and legacy archives available through a separately controlled read-only lookup; no real data transfer or production execution.

Use existing native CI and one focused positive/negative regression set for the assigned behavior. Do not run duplicate unrelated suites. No live source data, credentials, deployment, migration-branch changes, branch-protection change or additional review requirements. Real cutover is separately authorized.
