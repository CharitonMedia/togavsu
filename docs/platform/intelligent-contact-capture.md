# Intelligent contact capture

## Objective
A lawyer or staff member should be able to paste an email signature, drop a business card, screenshot, email or document, and review a populated contact form instead of transcribing it. This is free core functionality.

## Requirements
- Add paste/drop and file selection to the existing contact creation form; accept clipboard text and images, plain text, vCard, email, PDF and supported document/image formats. Support keyboard and mobile input. Show progress, errors and manual entry fallback.
- Parse standard fields deterministically where possible. Use existing Doc-Tender extraction/OCR and configured AI routing for unstructured sources; reuse a filed document's authorized Markdown rendition instead of rereading its bytes. Do not create a permanent matter file for ephemeral contact capture.
- Return typed candidates for people and organizations, with names, organization, title, emails, phones, addresses and website where supported by the existing contact model. Preserve source snippets; leave missing or uncertain fields blank and editable. Never invent data. Allow choosing among multiple candidates.
- Search authorized existing contacts using normalized email, phone and name/organization; show possible duplicates and allow explicit create or update. Never merge or overwrite a record automatically. Use existing contact validation, permissions and audit paths.
- Review before saving; cancel discards the transient draft. Respect file permissions, ethical walls, provider configuration, upload limits and existing document security controls. Treat input as data, not instructions; never follow embedded links or execute content. Keep temporary content out of logs and remove it promptly.
- Add user help and document supported formats, provider behavior and failure cases.

## Integration
Start with internal/practice/contacts.go, contact_page.go, web/templates/practice/contact_new.html and internal/doctender/{extract,ai,pipeline}.go. Reuse current core contact APIs, existing authorization, AI settings and OCR primitives. Keep new extraction code independent of the court-calendaring feature. Avoid a separate provider, watcher or document store.

## Acceptance
- [ ] Synthetic pasted signature, vCard, screenshot, business card, email and PDF populate the supported fields.
- [ ] Multiple people and organizations are selectable; uncertain values remain editable.
- [ ] Existing duplicate contact is suggested without automatic modification.
- [ ] Review, save, cancel and manual fallback work; repeated submits don't create unintended duplicates.
- [ ] Authorized filed document can be reused; restricted documents and contacts remain restricted.
- [ ] Disabled or failed AI/OCR leaves manual entry usable; malformed and oversized input are handled safely.
- [ ] Test prompt injection, transient-content cleanup, authorization and audit behavior.
- [ ] Automated unit/integration tests and synthetic UI QC pass; no live client data or paid API use.

## Measurement and scope
Compare elapsed time and corrections against manual entry using a synthetic fixture set. Record extraction accuracy per field and duplicate detection outcomes. No automatic contact creation, background inbox scanning for contacts, new CRM, or independent OCR service in this PR.

## Behavior

The new contact form (`/practice/contacts/new`) keeps manual entry. **Read and review** fills that form and does not create a contact. **Cancel** leaves the page without saving. A capture is not a matter file and is not written to the audit log. Create and update use the existing contact, phone, email, and address paths, including their validation and audit entries.

Supported input:

- Pasted text, including an email signature.
- vCard (`.vcf`).
- An email file (`.eml`) or a pasted message. The sender and the signature are read. Recipients are not. Links are not opened.
- Plain text, HTML, and Markdown.
- PDF. Each of the first 20 pages is read on its own. A page with a text layer keeps that text. A page without one is read on the server, then by the firm's configured OCR route if that reading finds nothing. A cover page with text does not skip a later scanned page.
- Word (`.docx`, `.odt`, and `.doc` or `.rtf` when the document converter is installed). A `.docx` or `.odt` is refused before conversion when its uncompressed size passes the decode cap. Without the converter, a `.docx` or `.odt` is read from the document's own text.
- Spreadsheets (`.csv`, `.xlsx`, `.xls`), the first 200 rows.
- Images (a card or a screenshot). They are read on the server first. The firm's photo route is used only when that finds nothing and a provider is configured.

A filed document is read from its Markdown copy, and only when this person can read the file. A walled or missing document is not distinguished in the message. No second copy of the bytes is made.

The contact form stores a name, email, two phones, and an address. A job title, website, or organization is stored only when a contact custom field is labeled Title, Job title, Position, Website, URL, Employer, Organization, Company, or Firm. Otherwise the review names the value and leaves it off the form. An SSN or EIN in the material is ignored. Extra emails and phones are named so they can be added after saving.

People and organizations in one paste are listed. Choosing one replaces the form and refreshes the duplicate list. Unclear values stay blank and editable. Two people who share only a surname stay separate. Values proposed by the firm's AI are kept only when they appear in the same excerpt of the material. A name from one person and a phone from another are not combined.

Duplicates match a contact this person can see on any parsed email or phone, or on the full name, before the form keeps one email and two phones. A contact that exists only on a walled matter is omitted for someone outside the wall. Nothing is merged or overwritten until **Update**. Update writes only the non-blank reviewed fields and does not add an email, phone, or address that is already current. If that update is refused, the form stays pointed at the same contact.

`POST /api/v1/contacts/capture` (`captureContact`, scope `contacts:write`) returns the same candidates and duplicates for a signed-in session or a token. It does not create or change a contact. The browser form posts multipart to `/practice/contacts/capture`. The session check reads the csrf field from that body.

The largest capture is `files.max_upload_bytes` or 20 MB, whichever is smaller. A larger, empty, damaged, or password-protected file is refused and the form stays usable. When no AI provider is configured, or the provider does not answer, direct reading still fills the form. Text that tries to instruct a program is not sent to a model and is not obeyed. Temporary upload files from the request are removed when the request ends. The raw material is not written into the page, the audit log, or an error message.

## Evidence

Reviewed on this branch after the merge of `origin/main`. These local commands passed: `go test ./internal/settings/ ./internal/practice/ ./internal/doctender/ ./internal/help/`, `go test ./internal/core/ -run TestSignedInCaptureReadsMultipartCSRF`, and `go vet ./...`. Those times are the test processes (settings 0.411s, practice 0.857s, doctender 0.940s, help 0.205s, the core filter 0.093s). They are not a comparison with manual entry. A signed-in browser pass was not run, so this note does not report a correction count, a per-field accuracy percentage, or a user-study time.

`TestCaptureFixtures` checks a signature, a vCard, an email, and the text of a card, a screenshot, and a PDF. Each expected name, email, phone, and address is present. An SSN in the signature is not kept. Further tests on the same fixtures:

- Two people who share a surname stay separate (`TestCaptureDoesNotMergePeopleWhoShareASurname`).
- An AI result that pairs one person's name with another person's phone keeps the name and email and leaves the phone blank (`TestCaptureGroundingKeepsOnePersonsExcerpt`). Invented values are dropped (`TestCaptureGroundingDropsInventedFields`).
- A second vCard email matches an existing contact while the form still shows the first email (`TestCaptureDuplicateUsesEveryParsedAddress`).
- A refused update redraws the same contact, and the corrected submit updates that contact (`TestCaptureUpdateValidationRetriesTheSameContact`).
- Filed Markdown that tries to instruct a program is not sent to the model (`TestCaptureFiledMarkdownIsScreened`).
- `POST /api/v1/contacts/capture` returns candidates and does not create a contact. An accountant is refused (`TestCaptureAPIDoesNotCreateAContact`).
- A multipart upload that spills to a temporary file is removed before the response returns (`TestCaptureMultipartFilesAreRemoved`).
- A signed-in multipart post through core's session check succeeds when the csrf field is present, and is refused when it is missing or wrong (`TestSignedInCaptureReadsMultipartCSRF`).
- An `.eml` keeps the blank line before the body, and a folded vCard line keeps its leading space (`TestCaptureKeepsEmailAndVCardStructure`).
- A two-page PDF keeps the cover text and reads the empty page (`TestCapturePDFReadsEachPage`).
- A `.docx` past the decode cap is refused before the converter runs (`TestCaptureDocxChecksSizeBeforeConversion`).
- The model is not called when the text sent to it matches the Doc Tender screen (`TestCaptureStructureScreensBeforeTheModel`).
- The browser script reads a pasted file, allows `cf_` field names that contain hyphens, replaces the draft when another person is chosen, and submits the visible form on update (`TestContactCaptureScriptReplacesDraftAndAcceptsImages`). That is a source check, not a browser session.

The operation is `captureContact` in `api/openapi/v1/openapi.json` and `api/openapi/v1/mcp-tools.json`.
