# Import: retain note and file metadata

Owner direction, December 23, 2026: approved additional release import work ("lets do it"). Planning only until the acceptance registry append merges.

## Scope

Only historical note and file metadata, existing upload/publish path, configurable upload size, API contract and directly affected tests. Reuse existing metadata and custom fields where applicable; preserve actor, audit and immutable records. No new Doc Tender pipeline, document indexing, external storage, client-facing permissions or export.

## Numbered acceptance

- IMPORT-05: An authorized import preserves original note date and original author identity or source author text, keeping the real importing actor and import timestamp in the audit record. Missing original values are reported rather than fabricated. Normal notes and permissions remain unchanged.
- IMPORT-06: Authorized staged file imports retain original source date, category, document type and summary alongside the native immutable file/version and audit provenance; missing values and unavailable sources are explicit. Verify that the existing configured upload limit supports the required file size without weakening access control, with one focused synthetic metadata/upload case.

Use existing native CI and one focused positive/negative regression set for the assigned behavior. Do not run duplicate unrelated suites. No live source data, credentials, deployment, migration-branch changes, branch-protection change or additional review requirements. Real cutover is separately authorized.
