# Proposal for comprehensive data export and firm data portability

This proposal defines the scope of a future export feature and links to its draft archive contract and source inventory. It is the design deliverable for PR #222. Implementation and acceptance evidence will come through follow-up PRs under the [data migration integration plan](data-migration-integration-plan.md).

Review this proposal for the required data coverage, archive format, access controls and verification plan. The implementation acceptance criteria below apply to the future feature.

## Objective
Provide administrator-controlled, vendor-independent export of firm business data as free core functionality, distinct from disaster-recovery backups. No paid module, external service, or additional license is required. A firm must be able to leave Togavsu with usable records and documents.

## Scope and UI
Add Administration → Data Export with entire-firm, selected-matter (one or more), and selected-category modes. Include archived records by default for full exports. Show available categories, counts and estimated size where practical, document and format options, confidentiality warning, progress, history, download, cancellation, deletion, and explicit coverage warnings. Add discoverable Contacts and Matters CSV controls. Preserve existing reports, ZIP downloads, and TOGAVBK1 backup/restore behavior.

## Data coverage
Inventory every persisted core business entity against the actual schema. Export contacts (people, organizations, addresses, communications, relationships), clients, matters (including archived, assignments, status, custom fields), notes, tasks and deadlines, calendar, time entries, expenses, invoices and line items, adjustments, credits, write-offs, payments, allocations and refunds, trust accounts/transactions/client ledgers/reconciliations/supporting records, documents and versions/renditions, stored correspondence and attachments, custom field definitions/options/values, nonsecret firm settings and reference data, staff identities and historical attribution, business audit events, and module-provided records/files. Document every excluded entity and why. Never modify source records.

See the [draft archive contract and source inventory](portable-data-export-contract.md) for the conventions shared with the migration importer and the checks needed before publishing v1.

## Format and archive
Use a versioned ZIP format readable without Togavsu. Canonical UTF-8 JSON or streaming JSON Lines must preserve stable IDs, foreign references, nested fields, nulls, ISO 8601 timestamps, and exact monetary values. Provide UTF-8 CSV for applicable tables with descriptive headers, consistent dates/currency, correct quoting, formula-injection protection and no arbitrary row cap. JSON is authoritative for non-tabular data. Optionally provide iCalendar (.ics) for calendar data.

Include original document bytes, names, IDs, matter/folder associations, versions, renditions, MIME types, timestamps and checksums. Use collision-safe archive paths. Suggested layout:
- manifest.json, README.txt, schemas/, checksums.sha256
- data/<entity>.jsonl and applicable .csv
- documents/ (original bytes and versions)
- calendar/events.ics (optional)
- modules/<module-id>/ (module data and files)

Manifest: export ID, format/version, application version, scope, timestamp, categories, record/document counts, module names/versions, schema versions, checksums, exclusions, warnings and completeness status. Document the format and publish schemas.

## Matter exports
Include matter metadata, client/related parties, notes, correspondence, tasks, events/deadlines, time/expenses, invoices, payments/allocations, trust records, documents/versions, custom values, module records, and relevant audit history. Include dependencies needed for interpretation without disclosing unrelated matters. Preserve shared financial allocation semantics and avoid unrelated confidential data.

## Module SDK
Define a standardized export capability for modules, declaring scopes, entities, schemas, formats, files, relationships and limitations. Support firm/matter scopes where applicable, streaming, cancellation, progress and structured errors. Core orchestrates collection into module namespaces. Do not grant modules access to unrelated core or other module data. Explicitly list unsupported or failed applicable modules; never label an export complete when applicable module data is missing. Module portability is an acceptance criterion, not a deferred enhancement.

## Authorization and confidentiality
Use existing role, matter-access and ethical-wall controls. Restrict full firm exports to authorized administrators. Enforce authorization at creation, generation and download. Protect stored archives and exclude passwords/hashes, tokens, sessions, API keys, encryption keys and integration credentials. Authorized business fields encrypted at rest must be independently readable in the export. Preserve quarantine policies. Audit creation, completion, download, cancellation and deletion. Treat archives as confidential records; support optional encryption in a documented interoperable format, without requiring Togavsu for recovery.

## Processing
Use asynchronous jobs (queued, running, completed, completed with warnings, failed, cancelled, expired). Stream records and bytes with bounded memory, handle large collections, define consistency guarantees for core/module records, report progress, support cancellation and cleanup, verify integrity before publication, never publish incomplete archives as successful, provide configurable retention and automatic expiration, permit authorized deletion, and avoid downtime/disruption.

## API
Follow existing authentication, authorization, validation, pagination, error and idempotency conventions. Suggested endpoints:
- GET /api/v1/exports
- GET /api/v1/exports/capabilities
- POST /api/v1/exports
- GET /api/v1/exports/{id}
- GET /api/v1/exports/{id}/download
- POST /api/v1/exports/{id}/cancel
- DELETE /api/v1/exports/{id}

Accept scope, matter IDs, categories, formats, document inclusion and encryption options. Expose corresponding MCP operations where appropriate under equivalent controls. Reuse existing serialization/formula protection, file archive/integrity, background processing, authorization, audit and database infrastructure. Do not redesign backup format or introduce competing backup implementation.

## Documentation
Update administrator/user help, API, module SDK, architecture and public feature docs. Publish format specification and schemas; explain all export scopes, relationships, checksums, independent access, exclusions, module integration and distinction from backups.

## Testing
Synthetic fixtures only. Test all scopes/formats, counts, referential integrity, original files/checksums/versions, archived records, custom fields, monetary precision, allocations, trust records, module coverage and failures. Test unauthorized creation/download, ethical walls, secret exclusion, quarantine and safe archive paths. Exercise large datasets, concurrent requests/source changes, cancellation, insufficient storage, database/storage/module failure, restart, interrupted downloads, retention and cleanup. Regress existing CSV/PDF/ZIP, backup creation/download/restore and module compatibility. Build an independent validator (no Togavsu internals) that opens standard ZIP, parses data, verifies counts/checksums, reconstructs relationships, retrieves documents and identifies incomplete coverage.

## Future implementation acceptance criteria
- [ ] Functional Administration Data Export tab.
- [ ] Entire firm, individual/multiple matters and selected categories.
- [ ] Canonical JSON/JSONL and applicable CSV; original files and supported versions.
- [ ] Stable relationships, exact financial values and allocations.
- [ ] Documented manifest and schemas.
- [ ] Module contributions and explicit missing/failed module disclosures.
- [ ] Accurate completeness status.
- [ ] Authorization, ethical walls, quarantine, and secret exclusions enforced.
- [ ] Progress, cancellation, cleanup and retention.
- [ ] Independent archive validation.
- [ ] Existing exports and backups remain operational.
- [ ] Automated tests pass and synthetic UI verification completed.
- [ ] Documentation updated.

## Out of scope
Portable export import, competitor-specific automated migration, backup format redesign, and paid migration services.

## Product commitment
A firm's data belongs to the firm. Togavsu shall not depend on data lock-in to retain users.
