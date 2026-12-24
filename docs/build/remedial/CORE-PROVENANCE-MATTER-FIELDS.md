# Proposed core assignment: note/file provenance and matter field integrity

Planning only. No product code until the exact contract is locked and approved.

## Scope

Make the historical provenance already stored by #405 visible in the ordinary Notes and Files interfaces, and correct the identified matter API/UI data-loss cases. No source-specific adapter or migration execution.

## Acceptance

1. Imported note detail shows original note date and original author/source-author separately from the actual importing actor and import timestamp.
2. File detail shows original source date, source category, source document type and source summary separately from current Doc Tender output and current file metadata.
3. `state_case_number` is either persisted and returned consistently by authorized matter create/update/read paths, or explicitly rejected by the contract. It must never be silently accepted and discarded.
4. A preserved `closed_on` date is visible on the matter detail page and in the ordinary close/status workflow; imported dates are not replaced with the import date.
5. Missing source dates/authors remain explicitly unknown; no fabricated provenance.
6. Tests cover create/update/read round trips, note/file display, permissions and ordinary non-imported records.

## Non-goals

No matter lifecycle redesign, no new matter walls, no generic migration platform, no backdating of newly closed matters, no live import and no deployment.
