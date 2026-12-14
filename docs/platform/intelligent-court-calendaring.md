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

These commands were run in the implementation workspace before this revision was pushed. `go test ./internal/courtcal/` passed. `go test ./internal/settings/` passed. `go test ./internal/modules/` passed. `go test ./internal/core/ -run 'TestCourtImportUsesMultipartCSRF|TestSettingTabsMatchTheContract|TestSubscriptionsAndDomains'` passed. `go vet ./...` passed. `PYTHONPATH=api python3 -m contract.build` wrote `api/openapi/v1/openapi.json`, `api/openapi/v1/mcp-tools.json`, and `docs/api/coverage.md`.

`TestExplicitDateRecall` requires each of four synthetic lines (a hearing with a clock, a Scheduled For numeric date, a Trial Setting numeric date, and a due date) to be proposed once, with the date present in the source text and no extra date. It passed. That is the explicit-date check for those lines. It is not a recall figure for a larger corpus. Review time compared with manual entry was not measured.

What the passing tests exercise:

- Publication conflict: `TestPostgresEnqueueConflictKeepsTheTransaction` inserts the same file version twice inside `audit.WithTx` and then writes another row in that transaction. It was not executed here. `TOGAVSU_TEST_DATABASE_URL` was unset, this workspace had no PostgreSQL server, and the test skipped. Product CI sets that URL and the test fails closed when CI is set and the URL is missing.
- Multipart CSRF: `TestCourtImportUsesMultipartCSRF` covers the calendar drop and the matter drop, and rejects the queue page and a matter files path.
- Decision and calendar writes share the proposal transaction context. `DeleteEvent` undoes an external calendar delete when the core transaction returns an error. `TestAcceptUsesCalendarRemindersAndAudit` accepts a deadline and a hearing through `calendar.Service`, checks the audit actor, assigns the approving user as the hearing attendee, and reads a sent reminder from `RunReminders`.
- Attorney-only titles and places stay off the calendar unless the reviewer checks the calendar-text box (`TestAttorneyOnlyCalendarTextStaysGeneric`). Notes do not copy the excerpt.
- Each exposed source is authorized, an unverified matter hides the proposal, a failed version lookup blocks acceptance, and a file that has moved to another matter blocks acceptance (`TestHiddenSourceAndUnverifiedVersion`, `TestStaleVersionAndRevokedAccess`).
- Page marks: `TestPageMarksDoNotPanic` reads a `## Page N` heading and a plain `Page N` line without slicing a failed capture.
- A model date is kept only when one passage contains the date, the time, and the event. A mismatched clock is dropped. A filing sentence is not an approvable hearing (`TestModelDatesMustAppear`).
- A relative deadline is calculated only when one verified anchor is identified. Two hearings and a phrase that names neither stay unresolved (`TestRuleCalculatesOnlyWithAnchor`, `TestTwoHearingsDoNotFeedOneRule`). The firm sets rules in Settings as `courtcal.deadline_rules`. No rule ships installed.
- Same-day settings with different titles stay separate. A notice without a time and an attachment with the same title and a time become one proposal. A new version of the same file updates the reviewable source (`TestSameDaySettingsStaySeparate`, `TestNoticeAndAttachmentShareOneTime`, `TestNewVersionUpdatesTheReviewableSource`).
- Cancellation and rescheduling match the original setting from the text. An uncertain target is not applied (`TestRescheduleAndCancelNeedApproval`, `TestAmbiguousCancel`).
- A nonempty order with no date, and a model error, each leave a visible proposal with its own id (`TestMissingDatesStayVisible`).
- The review page links to the cited rendition or version and shows the supporting passage (`TestReviewPageAcceptsAndDeclines`). The matter page links to the queue and posts an import.
- JSON routes are `GET /api/v1/calendar/court-proposals` and the accept, decline, defer, and bulk posts under that prefix, with `calendar:read` or `calendar:write`, in the OpenAPI document and the MCP tool list. `TestProposalListHonorsLimit` pages that list. `TestSubscriptionsAndDomains` maps the prefix to the calendar domain, so a module that replaces the calendar receives these routes.

Not run, so not claimed:

- A browser session against a signed-in core, including production authentication and the review popup in a real page.
- A scanned order through the Doc Tender worker and OCR.
- Filing a court email and a late attachment through CharitonMedia/togavsu-email. The package tests deduplicate two sources and record an attachment link. They do not call that module.
- The PostgreSQL publication test above.
- A comparison of review time with manual entry.

## Measurement and scope
On synthetic orders and notices record explicit-date recall, false proposals, source verification and duplicate count. Require no unapproved calendar writes and no duplicate accepted event from repeat processing. Compare review time with manual entry. Exclude autonomous approval, automatic jurisdictional deadline rule libraries, new email ingestion and external calendar redesign. The only recall check recorded for this revision is `TestExplicitDateRecall`, described above. Manual-entry timing was not measured.
