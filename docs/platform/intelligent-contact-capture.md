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
