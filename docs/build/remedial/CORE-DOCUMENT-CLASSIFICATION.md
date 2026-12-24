# Proposed core assignment: document type and Doc Tender classification

Planning only. No product code until the exact contract is locked and approved.

## Scope

Make Togavsu's existing document classification operational in the core file model and UI. The 17 Nolan document categories already match the 17 core categories and must not be duplicated. Add a controlled document-type value/catalog for ordinary matter files, and expose Doc Tender's existing structured labels (`status`, `provenance`, `parties`, `doc_type`, `discovery`) through the file API and UI. Do not invent a generic `tags[]` subsystem.

## Acceptance

1. Ordinary matter files can carry a controlled document type independently of the existing category. The type catalog is administrable/configurable; the 69 Nolan source values can be provisioned during firm setup without schema changes.
2. Existing 17 categories and folder behavior remain unchanged; no duplicate category catalog is created.
3. `doc_tender_results.labels` is selected into the file result/API response and displayed in the file detail view with its structured fields intact.
4. AI-generated labels are distinguishable from staff-confirmed document metadata. Staff can review/apply supported classification values without overwriting original file bytes, versions or Markdown renditions.
5. Search/filter can use document type, category and supported Doc Tender classification fields.
6. Tests prove API serialization, list/detail presentation, search/filter behavior and preservation of original/Markdown/version links.

## Non-goals

No generic tag system, no change to the Doc Tender extraction pipeline, no reimplementation of categories, no source-specific migration adapter and no production data.
