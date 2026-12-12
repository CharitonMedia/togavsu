# Data portability and native MyCase migration — integration plan

This integration branch coordinates portable export (PR #222) and deterministic import. MyCase is the first native migration adapter; reuse the existing MyCase data model, verifying its provenance, actual export coverage and current Togavsu schema before implementation. Do not use live client data as fixtures.

## Architecture
Define one versioned canonical business-data schema shared by import and export, preserving stable source IDs, relationships, original documents and exact monetary amounts. Implement a deterministic staged pipeline: source reader → normalization → mapping → dependency resolution → validation/reconciliation → review → authorized commit. Record source identifiers and import provenance; detect duplicates and make reruns safe. No direct bypass of domain invariants, authorization, ethical walls or accounting controls. Support cancellation, crash recovery, bounded memory and explicit partial coverage. Do not fabricate missing fields or silently discard records. Report unresolved dependencies and exceptions; block commit for integrity failures.

## Work breakdown
1. Shared canonical schema, entity inventory and export contract (coordinate #222).
2. Deterministic import engine, staging, validation, provenance, deduplication, transactional commit and recovery.
3. Native MyCase source adapter and mapping using existing model; verify actual source export fields and limitations. Synthetic fixtures, versioned mappings.
4. Document and attachment migration: original bytes, names, versions where available, metadata, relationships and checksum verification.
5. Financial and trust reconciliation: exact cents, invoices, credits, payments, allocations, client ledgers and opening balances; reconcile independently and require review of exceptions. Preserve source history without inventing missing transactions.
6. Administrator migration wizard and approval: source selection, preview, counts, exceptions, financial reconciliation, progress and audit history; no write before explicit approval.
7. Module import/export SDK: capability and schema negotiation, isolation, validation, cancellation, error reporting, explicit unsupported data.
8. End-to-end acceptance: export a synthetic firm then import into a clean install; verify supported entities, relationships, documents, financial balances, permissions, no secret leakage, idempotency and failure recovery. Test representative synthetic MyCase exports. Verify existing backup, export and domain workflows remain intact; document limitations.

## Integration policy
All implementation PRs target integration/data-migration initially. Keep this branch synchronized with main using normal reviewed merges. Do not merge the tracking PR into main until acceptance criteria and required checks pass. Coordinate with existing module backup work; portable exports are distinct from backups. Keep core migration and standard adapters free. AI-assisted recipe generation and competitor-specific adapters beyond MyCase are later work, not blockers.

## Completion gate
- [ ] Shared canonical schema and portable export implementation (PR #222 specification).
- [ ] Deterministic import engine with preview and recovery.
- [ ] Verified native MyCase adapter.
- [ ] Document migration with integrity checks.
- [ ] Exact financial and trust reconciliation.
- [ ] Administrator approval UI and audit.
- [ ] Module portability contracts and explicit exclusions.
- [ ] Synthetic round-trip and MyCase acceptance tests; regression checks and documentation.
