# Intelligent court calendaring

## Objective
When a scheduling order is dropped into Togavsu or a court notice arrives by email, propose its hearings and deadlines and show the original source for approval. Remove manual rekeying while keeping the attorney in control of the calendar. This is free core functionality; email integration remains optional.

## Requirements
- Use the existing Doc-Tender publication path and exact source version/Markdown rendition. The email module already publishes HTML and attachment files to core; no new email listener or OCR pipeline. Support manual drag/drop from a matter and calendar, with matter selection where needed.
- Adapt the verified date extraction patterns from Nolan-PMS-Unified src/lib/email/court-digest-core.ts and court-digest-prompt.ts. Parse explicit standardized dates before using configured model extraction. Validate each date/time against original text; preserve source page or excerpt, file/version identifiers and matter.
- Extract multiple hearings, appearances, trials and deadlines. Distinguish historical, filing and superseded dates. Never invent a time, venue or deadline. Preserve relative deadline language and anchors for review; calculate only with explicit verified inputs and firm-configured rules, otherwise require manual resolution. No hard-coded jurisdiction rules.
- Persist proposals independently of notification read status. Provide an in-app popup with document preview, proposed dates, matter and editable fields, accept, decline and review later. Allow individual and bulk approval. Unresolved proposals remain in a visible queue. Notify responsible authorized users using core notifications and preferences; do not expose confidential titles or source text to unauthorized recipients.
- Recognize the same event in a notice and linked attachment, repeat deliveries, reprocessing and changed document versions. Propose rescheduling or cancellation against an identified existing record; never silently replace or delete an event. Show conflicts and ambiguous matches for review.
- Create approved events/deadlines via existing calendar service under the approving principal, with configured reminders and audit attribution. Commit the decision and calendar change atomically or use recoverable idempotency; concurrent approval cannot create duplicates. Preserve declined decisions, source provenance and history.
- Handle unmatched matters, closed matters, missing dates, extraction errors and delayed attachments without silently losing an actionable notice. Unfiled email remains in the existing email review path until associated; do not require the email module for manual import.
- Respect source access and ethical walls at extraction, notification, preview and approval. Recheck authorization and source version at approval. Treat source contents as untrusted data; no model-driven calendar writes or embedded instruction execution.

## Integration
Core: internal/doctender/pipeline.go (doc_tender.published), jobs.go, exceptions.go, internal/core/documents.go, internal/calendar/events.go and deadlines.go, internal/dashboard notification surfaces, and existing file rendition/attachment services. The publication event identifies a file rather than a version: bind downstream work to the committed result version, not a later current version. Use a durable, retryable core job or transactional enqueue; avoid duplicate processing and avoid blocking Doc-Tender publication on optional extraction failures.

Email: CharitonMedia/togavsu-email internal/filing/filing.go publishes message and attachment files separately. Handle late attachment linkage and deduplicate across sources. No email module schema or permission changes anticipated; verify with synthetic end-to-end filing tests.

## Acceptance
- [ ] Uploaded text and scanned scheduling orders yield source-linked proposals for all explicit dates.
- [ ] Incoming filed court email and attachments produce proposals automatically; no duplicate hearing when both contain it.
- [ ] Review popup opens original source, permits edits, acceptance, decline and defer; pending records survive restart and notification read.
- [ ] Accepted hearing and deadline use existing calendar records and reminders; declined proposal creates nothing.
- [ ] Rescheduled and cancelled hearings require explicit approval; ambiguous targets are flagged.
- [ ] Missing time, relative deadline, historical date, invalid source claim and unmatched matter handled without guessing.
- [ ] Concurrent approval, repeat publication, attachment race, source edit and worker restart are tested.
- [ ] Ethical walls, attorney-only documents, revoked access, notification confidentiality and audit attribution are tested.
- [ ] Synthetic end-to-end UI QC and unit/integration tests pass; no live client data or paid API use.

The boxes stay open. The evidence section records the tests that passed and the checks that were not run.

## Evidence

Run in this workspace before the revision was pushed:

- `go test ./internal/courtcal/` passed, including `TestPostgresEnqueueConflictKeepsTheTransaction` against PostgreSQL 16 at `127.0.0.1:5432`. That test keeps the publication transaction usable after a repeat enqueue, requeues a running job when its Markdown rendition arrives so `Finish` cannot mark it done, stores the refreshed version and rendition, and rolls a proposal title change back when the surrounding transaction stops.
- `go test ./internal/settings/` passed. `go test ./internal/modules/` passed. `go test ./internal/core/ -run 'TestCourtImportUsesMultipartCSRF|TestSettingTabsMatchTheContract|TestModuleCheckKnowsTheCoreSchema'` passed. `go vet ./...` passed.
- `PYTHONPATH=api python3 -m unittest discover -s api/tests` passed (179 tests, 1 skipped). `python3 -m contract.build` and `python3 -m contract.stage1_check` rewrote the OpenAPI document, the MCP catalog, coverage, and the stage-1 inventory.
- `sh tests/ui/run.sh` passed: `TestUIVisualQC`, `TestRestoreOutageInBrowser`, `TestExtensionsScreens`, and `TestCalendarSyncSaveBrowser`, with 120 shell screenshots. That harness walks the shell, including calendar screens. It does not open the court-date review queue as its own case.

`TestExplicitDateRecall` requires each of four synthetic lines to be proposed once, with the date present in the source and no extra date. It passed. That is not a recall figure for a larger corpus. Review time compared with manual entry was not measured.

The PostgreSQL test uses only the court-calendar migrations. It shows the proposal row and its decision roll back together. It does not create a calendar event in the real calendar tables, so it does not by itself prove a joined calendar write rolls back. `TestAcceptUsesCalendarRemindersAndAudit` writes a hearing and a deadline through `calendar.Service` in memory, assigns the attendee, and reads a sent reminder from `RunReminders`. `DeleteEvent` undoes an external delete when the core transaction returns an error.

Not run, so not claimed:

- A signed-in browser session of the court-date review popup itself. The repository UI QC above passed and does not include that page.
- A scanned order through the Doc Tender worker and OCR.
- Filing a court email and a late attachment through CharitonMedia/togavsu-email. Package tests link two files and merge the proposals. They do not call that module.
- A comparison of review time with manual entry.

## Measurement and scope
On synthetic orders and notices record explicit-date recall, false proposals, source verification and duplicate count. Require no unapproved calendar writes and no duplicate accepted event from repeat processing. Compare review time with manual entry. Exclude autonomous approval, automatic jurisdictional deadline rule libraries, new email ingestion and external calendar redesign. The only recall check recorded for this revision is `TestExplicitDateRecall`, described above. Manual-entry timing was not measured.
