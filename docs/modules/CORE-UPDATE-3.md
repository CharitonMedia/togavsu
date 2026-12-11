# Core update 3: what modules get

Core update 3 is PRD batch 3 section 4.2 (CORE-41 to CORE-44) for module authors. Every
change is additive: old modules keep working, and no existing event, endpoint or scope
changes meaning. Walls, roles and attorney-only rules are decided in the core's service
layer for every page, API call, MCP tool and module call. The contract files for
sms.provider.v1, sms.send.v1 and payment.plans.v1 (CORE-40) and the calendar busy change
(CORE-45) come from their own work. See [MODULE-KIT.md](MODULE-KIT.md#core-update-3-events-portal-links-phone-lookup-and-file-share-links)
for how to use each piece from the kit.

| Item | Core behavior | Kit | Regression evidence |
| --- | --- | --- | --- |
| CORE-41 events | `invoices.sent`, `invoices.due_soon`, `calendar.event_created`, `calendar.event_updated`, `calendar.event_deleted` and the eight `payments.*` plan and autopay events go out on the module event bus with the read scope of the record they name and the usual wall rules | `modulekit.Event`, `ParseEvent`, the `Event*` names, `PaymentsEvents()`; coretest `PublishInvoicesDueSoon`, `EmitPaymentsEvent` | `TestCU302ModuleEvents`, `TestCU302KitEvents`, `TestCU302EventNames` |
| CORE-42 portal links | `GET /api/v1/portal/links?kind=invoice\|plan\|payment_method&id=` returns the client portal address; the invoice email carries the same invoice address; a signed-out browser on a portal page goes to the sign-in page | `modulekit.PortalLink`, `PortalLinkPath`; coretest `PortalLink` | `TestCU303PortalLink`, `TestCU303PortalLinkPath` |
| CORE-43 phone lookup | `GET /api/v1/contacts/lookup-phone?e164=` (`lookupContactPhone`, `contacts:read`) returns each contact holding that number with its open and on-hold matters, walls applied | `modulekit.PhoneLookupPath`, `PhoneLookupContact`, `PhoneLookupMatter`; coretest `LookupPhone` | `TestCU304PhoneLookup`, `TestCU304PhoneLookupFromModule`, `TestNormalizePhoneCU304`, `TestPhoneLookupPathAndShapeCU304` |
| CORE-44 file share links | New scope `files:share`; `GET /api/v1/files/{file_id}/share-link` returns a one-use address that serves the file's current version for `files.share_link_minutes` (default 60) | `modulekit.GetFileShareLink`, `FileShareLink`, `FileShareScope` | `TestCU305FileShareLink`, `pkg/modulekit/fileshare_test.go` |

## CORE-41: events for modules

| Event | Scope | Sent when | Extra fields |
| --- | --- | --- | --- |
| `invoices.sent` | `invoices:read` | The core sends an invoice (email or marked sent). Goes out beside `invoice.sent` | `invoice_id`, `amount_cents` (balance due) |
| `invoices.due_soon` | `invoices:read` | Once a day, for each open invoice (sent or viewed, balance over zero) due today or in the next 14 days, firm time | `invoice_id`, `amount_cents` |
| `calendar.event_created`, `calendar.event_updated`, `calendar.event_deleted` | `calendar:read` | The calendar service writes an event. Goes out beside `calendar_event.*` | none |
| `payments.plan_offered`, `payments.plan_activated`, `payments.plan_occurrence_paid`, `payments.plan_occurrence_failed`, `payments.plan_completed`, `payments.plan_cancelled`, `payments.autopay_scheduled`, `payments.autopay_failed` | `payments:read` | The payment plan work writes them; this update declares the names, scopes and payload fields | `plan_id`, `occurrence_id`, `autopay_id`, `invoice_id`, `payment_id`, `amount_cents` where they apply |

Every event also needs `events:read` and a matching subscription. An event about a walled
matter is never queued for a module, because a module's service principal sits outside
every wall; the books-reader rule for walled money events covers `invoices.*` and
`payments.*` too. Bodies carry ids and amounts only, never card or bank details.

How it works:

- `invoices.sent` and `calendar.event_*` are second names for rows the core already
  writes. The core keeps one timeline row; the event pump queues the row under its own
  action and under the new name, each to the modules subscribed to that name. The new
  delivery has its own stable id, so a module that subscribes to both names gets both and
  a repeat pump queues nothing new.
- `invoices.due_soon` comes from a daily pass on the core's existing one-minute reminder
  tick. The pass runs once per firm-local day, and each invoice's event id is fixed for
  that day, so a rerun or a restart never queues it twice. Its window is 14 days, the
  PRD's number, kept in `internal/domain/defaults.go` as part of the event contract:
  modules pick their own reminder days inside it.
- The payment plan work emits `payments.*` as ordinary core events. It fills
  `plan_id`, `occurrence_id`, `autopay_id`, `payment_id` and `amount_cents` through the
  module runtime's `EventDetail` hook, which the core already uses for the invoice
  balance.

## CORE-42: portal links

`GET /api/v1/portal/links` (`getPortalLink`) needs `invoices:read` and the admin, attorney
or staff role, or a module token. It answers `{kind, id, url}`:

| kind | url |
| --- | --- |
| `invoice` | `https://{firm host}/portal/client-portal/invoices?invoice_id={id}`, the address the invoice email carries. Needs the client portal module turned on |
| `plan` | `https://{firm host}/portal/plans/{id}` |
| `payment_method` | `https://{firm host}/portal/plans/{id}/method` |

The caller must be able to read the record, so a walled invoice returns not found to a
module or user outside the wall. 409 when the firm host isn't set, or for an invoice when
the client portal module is off. `invoices:read` covers every kind because the address
carries no record data, and the texting module's scope list holds it. Every address
needs the client to sign in; nothing signs anyone in. The core's `/portal` pages now send
a signed-out browser to `/login` instead of answering 401.

A plan or payment method link is checked against a plan record only once the payment
plan work registers its check with `SetPortalPlanCheck`. Until then the core makes one for
any well-formed id; it carries no plan data and needs the client to sign in. An id that
isn't well formed, or an unknown kind, is a `validation` error. The
client portal module's `invoices` tab should list `invoice_id` in its `params` so the core
passes it through to the frame.

## CORE-43: phone lookup

`GET /api/v1/contacts/lookup-phone?e164=` (`lookupContactPhone`) needs `contacts:read` and
works for staff, for a module acting for a viewer, and for a module's own token. The
query must be E.164 (`^\+[1-9][0-9]{6,14}$`); anything else is a `validation` error on
`e164`. Stored numbers are compared after dropping spaces, dashes, dots and brackets; ten
digits get +1 and eleven digits starting with 1 get a plus. Only current phone rows
count. Each match is `{contact_id, name, phone_id, matters}`, and `matters` lists the
contact's open and on-hold matters (`id`, `number`, `name`, `status`).

Walls are applied in the practice service. A walled matter is left out for a caller
outside the wall, and the contact still comes back, with no matter, when every one of its
matters is walled. That is a deliberate exception to getContact, which hides such a
contact: the PRD's CU3-04 asks for Avery Sample with no matter, so a texting module can
show a known sender without learning anything about the walled matter.

Each match also carries `has_hidden_matters`. For a module's own token it is true when the
contact is a party on at least one matter, of any status, that the module can't read
because of a wall or access, and false otherwise. For a person, or a module calling with a
viewer, it is always false, so a staff user outside a wall learns nothing about the
walled matter. It gives nothing else about that matter: no id, count, name
or status. A texting module that links an inbound text to a contact's only visible open
matter checks it first; when it is true, the text goes to a person instead of being
filed, because it may be about the hidden work. Regression evidence:
`TestCU304PhoneLookup`, `TestCU304PhoneLookupFromModule`,
`TestPhoneLookupPathAndShapeCU304`.

## Payment plan reads for a module's own token

`GET /api/v1/payment-plans/{plan_id}` (`getPaymentPlan`) takes a module's own token
with `payments:read`, the same way `getInvoice` and `getContact` do. A texting module
uses it on `payments.plan_offered` and `payments.plan_occurrence_failed` to find the
plan's payer (`payer_contact_id`, any contact on the matter) and to check that the plan
is still `offered`, `active` or `past_due` before it sends a notice. The answer is the
one staff get, with no card or bank details. The module's own token sits outside every
wall, so a plan on a walled matter answers `not_found`; an event about a walled matter
never reaches the module anyway. A module without `payments:read` gets 403. Listing
plans and a plan's occurrences still need a viewer (`scope_denied` otherwise). In
coretest, `c.ModulePaymentPlan(module, id)` makes the call. Regression evidence:
`TestPLNModuleReadsPlanAsItself`.

## CORE-44: file share links

| Piece | Detail |
| --- | --- |
| Scope | `files:share`, next to `files:read`. Staff can hold it; a module asks for it in its manifest |
| Setting | `files.share_link_minutes`, "File share link life", Files and storage tab, default 60, 1 to 1440 |
| Make | `GET /api/v1/files/{file_id}/share-link` (`getFileShareLink`), admin, attorney, staff or a module. The files service checks walls and attorney-only rules: a hidden file is 404, a trashed or quarantined file 409. Answers `{url, expires_at}` |
| Open | `GET /share/f/{secret}` (`downloadFileShareLink`), no sign-in. Serves the file's current version at that moment, once. A used or expired link, or a file trashed, quarantined or walled away from its maker since, answers 410; a secret never issued answers 404. The maker's role or module scopes are checked again. A HEAD request gets the same headers with no body and doesn't use the link |
| Protection | The same as the signed-in download: a plain preview type (PDF, raster image, audio, video, plain text) opens inline; anything else, HTML and SVG included, is an attachment with `Content-Security-Policy: sandbox; default-src 'none'`. Always `nosniff`. The bytes are checked against the version's SHA-256 as they stream, and a failed check breaks the transfer |
| Storage | Migration 2201 in `internal/db/migrations`, `core.core_file_share_links`, holds only the SHA-256 of the secret. Creation is audited with the file and expiry, never the secret |
| Logs | The core keeps no access log. The Caddy error log already dropped query strings and now drops a `/share/f/` path too |

"Serves the file once" in CU3-05 is read as one use: the provider fetches the file a
single time. A module that needs the file again asks for a new link.

## Files kept as records

| Piece | Detail |
| --- | --- |
| Field | `record`, a boolean on the `publishFile` and `files:bulk` item body (`FileBulkItem`) and on every `File` answer. Set only at publish; nothing clears it |
| Kit | `modulekit.PublishFile` with `PublishFileRequest.Record`; the field name is `modulekit.FileRecordField` |
| Refused | A new version from any route, a restored version, trash, purge and a move to another matter, for every caller, admins included: `conflict`, "This file is kept as a record and can't be changed or deleted." |
| Allowed | Rename, folder move, status, category and sharing. Closing and reopening the matter. Walls still apply to reading |
| Database | Migration 2320 in `internal/files/migrations` adds `files.record` and triggers on `files` and `file_versions` that refuse the same changes, any delete and `TRUNCATE` |
| Screens | "Kept as record" on the Files tab row and the file page; no Move to trash, Edit or new version controls. The upload panel has a "Keep as a record" box |

The reason, from the firm (2026-12-09): a texting module files every received text in
full, with its transmission details, and a text the sender later unsends must stay in the
matter's documents. See `docs/decisions/2026-12-09-filed-text-records.md`.

## Migrations

Core update 3 uses versions 2200 to 2219; `internal/db/ranges.go` names the range. This
work uses 2201 only, in `internal/db/migrations` with its `TestRangesAndEmbedded` entry.
