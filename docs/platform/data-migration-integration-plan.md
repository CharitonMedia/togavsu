# Data portability and native MyCase migration — integration plan

PR #223 coordinates implementation of [portable export](portable-data-export-contract.md) and deterministic import. MyCase is the first planned native migration adapter. Before implementation, verify the existing MyCase data model's provenance and export coverage against the current Togavsu schema. Use synthetic fixtures.

## Architecture
Define one versioned canonical business-data schema shared by import and export, preserving stable source IDs, relationships, original documents and exact monetary amounts. Implement a deterministic staged pipeline: source reader → normalization → mapping → dependency resolution → validation/reconciliation → review → authorized commit. Record source identifiers and import provenance; detect duplicates and make reruns safe. No direct bypass of domain invariants, authorization, ethical walls or accounting controls. Support cancellation, crash recovery, bounded memory and explicit partial coverage. Do not fabricate missing fields or silently discard records. Report unresolved dependencies and exceptions; block commit for integrity failures.

## Shared payments across overlapping imports

Use the destination firm, verified source system and dataset identity, record type and original source ID as the import identity. Archive IDs identify attempts and provenance. A repeat export of the same source payment keeps its import identity even if it covers a different scope. A matching ID from an unrelated or unverifiable dataset requires review before linking records.

Stage a shared payment marked partial with its available allocations and source provenance. Keep the payment and every dependent financial write pending. A partial archive cannot supply the undisclosed payment total or reconcile the payment by itself. It posts no payment, invoice allocation, credit, refund or trust entry. Repeating the partial import records no duplicate staged allocation or posting. Other independent rows may proceed under the ordinary validation and approval rules.

When a later archive supplies the same payment as complete, match its original identity and verify that every previously staged allocation agrees on identity, invoice, signed amount, currency and any reversal references. Check completeness for the payment and its dependencies specifically. An archive-wide flag or a matching total alone does not prove completeness. Validate that all required allocations, refunds and reversals are present where applicable, resolve every dependency, and reconcile amounts exactly in minor units using the existing billing and trust rules. Conflicting fields or amounts, unresolved references, or unexplained differences remain blocked and require review. Never infer missing transactions.

Show the newly available allocations, conflicts and reconciliation in a fresh preview. Once an authorized administrator approves that version, use the normal financial services to commit the reconciled payment and the corresponding import-provenance record atomically. Lock or reserve the import identity so concurrent approvals and recovery cannot post it twice. A same-facts replay after posting returns the prior outcome. A later change to a posted payment requires explicit review and the appropriate authorized correction or reversal. The importer never overwrites posted allocations or append-only ledger entries.

**Synthetic acceptance case.** Export a 10,000-cent payment with 6,000 cents allocated to an invoice for Matter A and 4,000 cents to one for Matter B. Import the Matter A archive first and repeat it. It stages one payment identity and the 6,000-cent allocation with no postings, and the archive does not reveal Matter B or the full payment amount. Import the full archive, verify that the preview adds the second allocation and reconciles exactly, approve, and assert that one payment and its two allocations post. Replay both archives and simulate an interrupted commit and concurrent approval to verify that no balances or postings duplicate. Repeat with a changed amount or invoice for the already-staged allocation and verify that the payment stays blocked without changing invoice balances or ledger entries.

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
Implementation PRs target `integration/data-migration` initially. Keep that branch synchronized with `main` through normal reviewed merges. PR #223 remains open until implementation acceptance and required checks pass. Coordinate with existing module backup work; portable exports are distinct from backups. Keep core migration and standard adapters free. AI-assisted recipe generation and competitor-specific adapters beyond MyCase are follow-up work.

## Completion gate
- [ ] Shared canonical schema and portable export implementation (PR #222 specification).
- [ ] Deterministic import engine with preview and recovery.
- [ ] Verified native MyCase adapter.
- [ ] Document migration with integrity checks.
- [ ] Exact financial and trust reconciliation.
- [ ] Administrator approval UI and audit.
- [ ] Module portability contracts and explicit exclusions.
- [ ] Synthetic round-trip and MyCase acceptance tests; regression checks and documentation.
