# API conventions

Every core call goes to `/api/v1` and speaks JSON. `GET /api/v1/openapi.json` returns the OpenAPI 3.1.0 document, `info.version` 1.0.0; operation shapes, scopes, and error codes are listed there and in `api/openapi/v1/mcp-tools.json`. Where that document and the running core disagree, this page describes the running core and names the difference. Module-specific calls are in [the module API](modules.md). MCP access is in [mcp.md](mcp.md).

| Value | Format |
|---|---|
| Money | integer cents |
| Identifiers | UUIDv7 |
| Timestamps | UTC |
| Calendar dates | `YYYY-MM-DD` |

Screens show times in the firm time zone from settings.

## Auth

Send one of two credentials:

- The `togavsu_session` cookie, from a browser sign-in. It's HTTP-only, Secure, and SameSite=Lax.
- `Authorization: Bearer <token>`, for agents and modules. An admin issues each token and binds it to a user or a module. The owner can read and revoke their own token.

Sending both on one call is refused 400 with code `validation` on field `authorization` and the message "send a session or a bearer token". The OpenAPI document calls this `ambiguous_auth`; the running core sends `validation`. A missing or bad credential is `unauthenticated`.

A session is checked by role. A bearer token must hold every scope the operation lists, and the role check still runs. A token with no scopes is `scope_denied`, and so is a token missing one of the operation's scopes; the error names the scope. A new token can't hold more than the credential that issued it, the bound user's role, or the module's approved permissions. An empty approval list denies; the core never fills it in from a wider token.

On `/api/v1`, cookie writes send `X-CSRF-Token` and cookie reads don't. Every cookie request to `/mcp` is a POST and sends it, `tools/list` and read tools included. A cookie call without it is `csrf_required`. Bearer calls never send it.

These operations are public (`security: []`): the OpenAPI document, `/llms.txt`, health, first-run setup, login, TOTP, recovery, password reset, the secret iCal URL, and the inbound webhooks `POST /hooks/{module_id}/{hook_id}` and `POST /hooks/lawpay`.

`POST /mcp` needs a session or a bearer on every request, `initialize` and `tools/list` included; without one it answers 401 `unauthenticated` before it reads the method. Only `notifications/initialized` (202, no body) skips the check. Run first-run setup, login, and two-factor enrollment over REST. The OpenAPI entry for `postMcp` still lists an anonymous option in its security; the running core refuses it.

A `tools/call` resolves to its HTTP operation and runs that operation's authorization checks before anything happens. It runs with the credentials on the `/mcp` request; tool arguments can't set `Authorization` or `Host`, and a CSRF token copied into `params.arguments` doesn't count.

Two-factor reset returns a single-use enrollment token. The old secret stays active until that token's code is confirmed.

## Roles and matter access

Roles are admin, attorney, staff, accountant, and client. The service layer checks them on every call, HTTP and MCP alike.

Every signed-in admin, attorney, and staff user sees every matter. An accountant has read-only access to financial records. A client sees only what the client portal gives them: shared items on their own matters, within the client access window after a matter closes. A module's own token has no user and reaches what its approved scopes allow. Only admins change firm settings, users, roles, and access. For a caller whose role or client scope doesn't reach a record:

- A direct read returns `not_found`, the same body as a missing row.
- Lists, search, widgets, reports, notifications, and sidebar badge counts leave the record out. Badge counts drop it before counting. Module event delivery is under [Events](#events).
- The audit log, activity feed, AI call log, file history, and report exports leave out any row whose record is outside the caller's read scope.
- A write that names the record returns `not_found` before anything happens. That includes an AI call (no provider call, no log row) and a matter-scoped storage move (no bytes copied).

`x-togavsu-access.access_inherits` marks the operations that take their access from another record, and names it:

- `matter` hides a record whose matter the caller can't read.
- `file` hides a record whose file sits on a matter the caller can't read, and also hides an attorney-only file from a caller who can't read it ([Attorney-only data](#attorney-only-data)). Every file read and write uses `file`, including rename, move, status, trash, versions, locks, editor runs, and conversions.
- `underlying_record` is on `getNavContext`: each sidebar badge counts only records the viewer can read.

A bulk write checks every record it names first. One inaccessible matter fails the whole request with `not_found` before any row is written.

### Attorney-only data

An attorney-only field (SSN, EIN, a contact identifier, a conflict reason) stays on the record, and the caller's access decides what it shows. Attorneys, staff and admins read it in the clear, signed in or through an agent or module acting for them. Clients, accountants and a module reading as itself get it redacted:

| Field | Can read it | Can't |
|---|---|---|
| Contact `identifier` (SSN or EIN) | the number as a string: full on `getContact`, masked to its last four digits in lists and write responses | `null` |
| Conflict `reason` | the text, or `null` when none was given | the string `[redacted]` |

Search doesn't match a field the caller would see redacted. Attorney-only audit values and summaries are redacted the same way. History rows and file summaries show withheld text as `{ "redacted": true }`, the OpenAPI `RedactedText` object.

An attorney-only file is different: the whole record is hidden from anyone who can't read it. Attorneys, staff and admins read it. The flag doesn't affect a client: `shared_with_client` alone decides whether the client on the file's matter reads it. That client reads the current version only: older versions, renditions made from them, version notes and the file's history stay with the firm. Accountants, a module reading as itself, and a client it isn't shared with get `not_found` on read, metadata, history, version list, download, archive, and link. Search, activity, widgets, history, and exports leave out its id, title, link, count, and cursor.

The stored file row decides `attorney_only`, `shared_with_client`, and the file's matter. A flag in the request can't change or skip it.

### Accountants and clients

An accountant reads billing, trust, and reports, plus file records that are receipts or invoice PDFs. Accountants can't write billing or trust.

Clients reach shared items on their own matters and get `not_found` for the user guide.

Reading an invoice as a client (`listInvoice`, `getInvoice`, `historyInvoice`, `getInvoicePdf`) needs the invoice's matter in the client's trusted matter list. An omitted, empty, foreign, or malformed list returns `not_found`, even when the request says the invoice is shared. Client invoices in JSON, CSV, and MCP carry only the `InvoiceClient` fields; dispute notes, adjustment reasons, write-offs, and internal notes are left out.

### Trust ledger rows

A deposit, withdrawal, transfer, or refund row carries `entry_type` and `direction`. A reversal row carries `entry_type` `reversal`, `reverses_entry_id` of the original entry, and `direction` of the reversing movement. The JSON has no `is_reversal` or `reversed` flag. Clients read the reversal from `entry_type` and `reverses_entry_id`.

### Trust flags

A trust flag carries a `scope` of `matter`, `client`, or `account`. A client-wide or account-wide flag doesn't need `matter_id`. An unknown scope is `not_found`.

### Person-locked fields

When a person sets a file's name, category, or matter, Doc Tender never changes that field again. A person with `files:write` still can.

## Module tokens and grants

A module token calls a core operation only when the operation has `module_delegation` and the module's approved scopes cover it. On interactive calls the module sends `X-Togavsu-Context-Token` for the viewer. The module then gets the overlap of its approved scopes and the viewer's access: role, client scope, ownership, sharing, attorney-only flag, and field limits. A scope can't open a matter or an attorney-only file the viewer can't see, or make the module an admin.

A module token with no context token runs as the module's service principal. [The module API](modules.md#service-principals) lists what it can reach.

`createModuleContextToken` creates a context token for a module. `matter_id` in the body is optional; when it's set, the caller must be able to see that matter.

A client context token covers the client's own shared matter. It allows the upload sequence (including `getFileUpload` for that client's upload) and every published client read: shared files, their downloads, and the client's own invoices. Another client's records and an unshared file return `not_found`. The module still needs the operation's scopes, and the token grants no firm role.

### Task grants

A task grant lets a module act for work the core issued and delivered, with no viewer present. The core delivers the grant inside a webhook and the module presents it back as `X-Togavsu-Task-Authorization`. On an operation marked `delegated_viewer_or_noninteractive`, that header gets the call past the service-call gate, and the handler then checks the grant. A claim object the module builds itself isn't a grant. Grants are never firm-wide.

The OpenAPI document also describes a scan grant delivered with `file.version_created`, for `getFile`, `listFileVersions`, `downloadFileVersion`, and `quarantineFileVersion` on one version. The running core doesn't issue it.

### Processor payment grant

`initiateProcessorPayment` is a staff call that doesn't create a payment. The core reserves a payment id and sends `processor_authorization` (event `payment.processor_authorized`) to the registered processor named in the request. An unregistered processor gets nothing. The processor's callback then calls `createPayment` and `updatePaymentStatus` with no viewer session.

The grant binds module, initialization, payment, matter, contact, invoice, amount, and destination. An operating destination needs `payments:write` on both the staff caller and the module. A trust destination also needs `trust:write` on both before the grant goes out. The core refuses the callback, with nothing written, when the grant is missing, expired, or revoked, comes from another module, or carries a different amount or destination.

`createPayment` binds the reserved id once. A second create for the same initialization replays the first payment when the body matches and returns `conflict` when it doesn't, whatever the idempotency key.

Those checks are the grant's own and always apply. The standing of a client who started the payment on the pay page is checked apart from them: still an active user, still linked to the bound contact, and the matter still shared with them as its client. When the client loses that standing after the payment started (their account is turned off, or they are taken off the matter), the grant records no new pending or failed payment (`forbidden`, nothing written), and a new pay page submission for them is refused. A completed payment, or a pending one the grant recorded earlier that the module now completes, is money already collected: the core records it once where the module sent it (a trust deposit in the payer's name, even if they are no longer the matter's client), applies it to no invoice or replenishment request, turns on no autopay, marks the initialization `set_aside_at`, and emails and notifies staff on the matter. A grant a staff member started still carries that staff member's current access, and is refused once they are turned off.

### Background file publication

Email, Zoom, drop-folder, and importer modules publish files after the viewer's context token has expired. `issueFilePublicationGrant` gives them a grant: `files:write` for one matter and the upload sequence through `publishFile` or `bulkFile`. The module bearer, `files:write`, and the firm's configured matter list are enough to get the first grant or renew an expired one. An existing grant can't mint another. The core delivers it to the same module as `file.background_authorized`.

The same call can ask for unassigned ingestion instead. The file is created with no matter and owned by the module. The module can't assign a matter or read another module's unassigned files.

A publish with an expired grant, or to another matter, is refused before any file or event exists.

## Errors

Most API failures are `application/problem+json` with `code`, `message`, and, when one field is at fault, `field`. A 500 normally uses `application/problem+json` with `code` `internal`. Billing payment errors keep `application/json` with the same `code` and `message` fields, plus `error`. For these routes, OpenAPI publishes both `application/problem+json` and `application/json` with the `Problem` schema.

```json
{ "code": "validation", "message": "send a session or a bearer token", "field": "authorization", "status": 400 }
```

Routes in the core package itself, such as sign-in, users, tokens, settings, backups, setup, events, and `/mcp`, also repeat the HTTP status as `status`. Billing, trust, files, calendar, practice, help, editor, and module routes don't.

Doc Tender routes (`/api/v1/doc-tender/...` and the `doc-tender-*` file routes) return `application/json` for handler errors, including HTTP 500. A 500 has the body `{"error": {"code": "internal", "message": "..."}}`. OpenAPI describes this wrapper as `DocTenderError`.

A module kit route miss is JSON `code` `unsupported_operation`. A mounted path requested with the wrong method stays HTTP 405 with an `Allow` header, `Content-Type: text/plain; charset=utf-8`, and the body `Method Not Allowed`. The OpenAPI document publishes that 405 as `MethodNotAllowed`. Those two module-kit outcomes are in [the module MCP route contract](mcp-module-routes.md).

Over `/mcp`, a failed call comes back as an HTTP 200 tool result with `isError: true` and the route's body in `structuredContent`. A body without `status` carries no status there. The OpenAPI document says a tool error sets the JSON-RPC error data to the problem; the running core returns a tool result instead.

The `Problem` schema in the OpenAPI document requires `code` and `message`. It also accepts `field`, `status`, `details`, RFC 9457 `type`, `title`, `detail`, and `request_id`, and the extra fields some routes send (`holder`, `since`, `renewed_at`, `items`). Its code list includes `refund_exceeds_payment`, `contract_unlinked`, `ai_unavailable`, `supervisor_error`, `supervisor_unavailable`, `restore_in_progress`, `not_configured`, and `internal`. Operations outside Doc Tender publish a `500` response with that schema. The core doesn't create `X-Request-Id`; a contract call passes on the provider's when it sends one.

Codes any route can send:

| HTTP | Code |
|---|---|
| 400 | `validation` |
| 401 | `unauthenticated` |
| 403 | `forbidden`, `scope_denied`, `field_locked`, `csrf_required`, `password_change_required` |
| 404 | `not_found` |
| 409 | `conflict`, `idempotency_conflict`, `append_only`, `mail_not_configured`, `duplicate_email` |
| 413 | `too_large`, `payload_too_large` |
| 422 | `batch_rejected` |
| 429 | `rate_limited` |
| 500 | `internal` |
| 503 | `restore_in_progress`, on every call while a restore finishes; `unavailable`, from the web server in front of the core while the core can't be reached |

Codes from one area:

| Area | HTTP and code |
|---|---|
| Refunds | 400 `refund_exceeds_payment` |
| First-run setup | 403 `setup_code_invalid`; 409 `already_set_up`, `setup_required` |
| File downloads | 409 `quarantine_confirmation_required` |
| Editor | 409 `edit_lock_held`, with `holder` (`user_id`, `name`), `since`, and `renewed_at`; 422 `command_refused` |
| Help layouts | 409 `layout_limit` |
| Modules | 409 `contract_unlinked`, `marketplace_unconfigured`; 422 `unsigned_module`, `tampered_module`, `migration_refused`, `permission_declined`; 502 `ai_unavailable` |
| Backups | 400 or 422 `validation_failed` when the supervisor turns a backup, destination, upload, or restore request down as invalid; 422 `validation_failed` when the core rejects a restore's source or passphrase, or a destination test fails; 502 `supervisor_unavailable`; 503 `not_configured` with no supervisor; `supervisor_error` with the supervisor's status, or 502 |
| Carry-over | 422 `carryover_not_ready`, with `items` naming the keys that aren't ready to bring back or leave out; 409 `operation_in_progress` while another backup job runs, and `recovery_required` while a restore is still open; 422 `validation_failed` for a request that names no items and doesn't set `all` |

`Retry-After` comes back on a 429 from public module pages, inbound hooks, and the editor (`5`), on the 503 during a restore (`5`), and on the web server's 503 `unavailable` (`10`). That 503 comes as `application/problem+json` with `code` and `message` for paths under `/api/` and `/mcp`, and as an HTML page for everything else.

A trust debit that would take this client's matter balance below zero returns 409 `conflict`. See [Below-zero flag](#below-zero-flag).

## Lists, writes, and bulk

Lists take `cursor` and `limit` and return:

```json
{ "data": [], "page": { "limit": 50, "next_cursor": null } }
```

A null `next_cursor` means the last page. An empty list is `"data": []`, never `null`. With no `limit`, a list returns `api.page_size` rows (50 by default). The cap is `api.max_page_size` (200 by default). Trust, billing, calendar, practice, directory, file, Doc Tender, marketplace, and module lists, including `GET /api/v1/domain-handlers`, refuse a larger `limit` with `validation`. Help lists cut it down to the cap and answer. The OpenAPI document and MCP tools publish 10000 as the maximum, the highest value an admin can give `api.max_page_size`. The Activities Feed defaults to `activity.page_size` (100 by default, settable up to 500). Notes default to `notes.page_size` (25 by default, settable up to 200) and refuse a `limit` above 200. A settings change applies on the next request.

Some operations return the whole collection in one page. They keep `page.limit` at least 1 and `page.next_cursor` null, even when the collection is empty. They do not start cursor paging. OpenAPI and MCP tools omit `cursor` and `limit` for these lists.

- Users, settings, tokens and sessions
- Contacts, contact channels, practice areas, counties, referral sources, custom-field definitions, matter markers and parties, conflict records and checks
- Contact, matter and file histories
- File versions, links, renditions, folders, storage backends and moves, editor commands and court profiles
- Module banners, backups, backup destinations, restores, carry-overs, updates and AI providers
- Calendar accounts, links and deleted events
- Doc Tender categories and document types
- Client appointments and the client's trust ledger

Fee agreement, time entry, expense and invoice histories use cursor paging. Pass the returned `next_cursor` as `cursor` to read the next page.

Court-date proposals keep the collection under `proposals` and put `next_cursor` beside it. Pasu project, conversation, and model lists keep their named collections (`projects`, `conversations`, `models`) and the same `page` object. An unknown notes cursor starts the list over, which is the notes list's existing behavior.

Reports and lists that take `format=csv` return `text/csv` with every matching row. There's no row cap.

`include` takes a comma-separated list of `module-id.view` names, such as `matter-clock.targets`. The core joins those module views to the records, inside the caller's access. A module table that isn't keyed to the core record is refused.

Writes accept `Idempotency-Key` (1 to 200 characters), except `createFileArchive`, which is a download and takes none. `startAiSignIn`, `sendAiSignInCode` and `cancelAiSignIn` accept it but keep no answer: a sign-in lives for minutes and may hold a one-time code. The same key and body replay the stored response for `api.idempotency_retention_hours` (24 by default). The same key with a different body returns `idempotency_conflict`.

Routers match a literal path before a parameter. `/api/v1/settings/appearance` is the appearance object, not a setting named `appearance`. A colon path such as `/api/v1/contacts:bulk` is one literal segment.

### Bulk

`POST /api/v1/{collection}:bulk` takes `{ "items": [ ... ] }`, up to `api.bulk_batch_max` items (500 by default). The core checks every item, then writes them in one transaction. One bad item returns `batch_rejected` for the whole request, with nothing written. Bulk file items point at finished uploads; they never carry bytes or storage keys.

Contact, matter, time entry, and expense creates take `custom_fields` on the record's own body, single or bulk. Required, active, practice-area, type, pick-list, and contact-link checks run before the transaction. An unknown or retired definition is refused. One bad value rejects the request, with no records and no custom values written. A later custom-field `PUT` isn't the create path.

`bulkInvoice` is the importer's invoice write. Each item needs the scope for its status:

- A draft needs the same role and `invoices:write` as drafting.
- Sent and viewed need `sendInvoice`.
- Void and write-off need `invoices:write`, the same as `voidInvoice` and `writeOffInvoice`.
- An amount paid needs `payments:write`, and paid also needs `sendInvoice`.

Accountants and clients can't import invoices, and a token without the scope an item needs can't import that item; one such item rejects the request. Line sum, adjustment, interest, total, payments, write-off, and balance must add up or the request is rejected. A replay with the same key and body returns the original invoices and emits nothing. A committed request emits one `invoice.created` per item, over HTTP and MCP. Opening-balance imports are in [the module API](modules.md#opening-invoice-import).

## Records that never change

Trust ledger entries, audit rows, events, and file versions have no update and no delete. To fix a trust entry, post `POST /api/v1/trust-ledger/{trust_entry_id}/reversals`; a payment takes `POST /api/v1/payments/{payment_id}/reverse`. A file version is restored by copying it forward as a new version.

## Files

Storage keys never appear in the API. Every download checks the SHA-256; a mismatch fails the read and emails the admins.

### Uploads and publishing

`completeFileUpload` stores the bytes and marks the upload `staged`. It creates no file, no version, and no Doc Tender job. When the upload declared a SHA-256 and the bytes hash to something else, the call returns 409 `conflict` and the upload resets to byte 0; send the bytes again. It emits no event.

`publishFile`, `addFileVersion`, `restoreFileVersion`, `convertFile`, `runEditor`, `createPleading`, and `bulkFile` publish versions, each in one transaction. Importers use `bulkFile`. After the commit, each new version emits one `file.version_created`. A failed or rolled-back publish leaves the upload staged and emits nothing.

`createPleading` (`POST /api/v1/matters/{matter_id}/pleadings`, `editor:run`) does what New pleading on a matter does: it takes `type` (motion, notice, answer, or petition) and `title`, and returns the new DOCX file with 201.

`updateFileMetadata` changes `attorney_only`, `shared_with_client`, category, document type, and matter on an existing file without adding a version. Moving a file to another matter sets `shared_with_client` to false, even when the same request sets it to true.

`document_type_id` is a key from the firm's own document type list (`listDocumentType`). Staff set it; an empty string clears it, and a retired or unknown key is refused. The text an importer brought in stays in `import_metadata.document_type`. `doc_tender_labels` on `getFile`, `listFile`, and `updateFileMetadata` is Doc Tender's own output, for firm staff; a token needs `doc_tender:read` as well as `files:read`.

### Downloads and quarantine

Every core response that returns file bytes writes `file.downloaded` to the audit log and the case timeline. That covers version bytes, renditions (Markdown, PDF preview, grouped PDF), zip archives, and the invoice PDF, whatever the path. A client download is highlighted on the timeline. Backup archives and the user guide aren't matter-file downloads.

A quarantined version needs confirmation: `confirm=true` on the query for a version download or rendition, or `confirm_quarantine` in an archive body. Without it the download returns 409, code `quarantine_confirmation_required`. The quarantine flag comes from the stored version row being served; a rendition uses its source version's row, and confirming doesn't open an unshared file or an attorney-only file.

### Backups

`createBackupUpload` takes an encrypted archive, including one from `downloadBackup`, and returns `upload_token`. `createRestore` needs `passphrase` and either `backup_id` or that token.

Both move the archive in parts too. `downloadBackup` reads one byte range when the request has a `Range` header, such as `bytes=0-8388607`, and answers 206 with `Content-Range`. Every range verifies the complete archive checksum before returning bytes. A range that starts past the end is 416, code `range_not_satisfiable`. `createBackupUpload` takes one part per request when it has `Content-Range: bytes start-end/total`. The first part starts at 0 and answers 201 with `upload_token`. Each later part sends that token as the `upload_token` query parameter and starts at `next_offset`; it answers 200. A later part that starts anywhere else is `conflict`, and nothing is written. The answer has `complete: true` and `checksum` after the last byte. Until then `createRestore` refuses the token. Each download, whole or ranged, writes a `downloaded` row to the audit log; each part of an upload that moves the saved offset writes a `received` row, and an upload writes its `uploaded` row when it's complete.

`createRestore` checks the whole body before it schedules anything, so a bad request never waits. Before a countdown is set, the archive must pass the checks the restore itself applies: it decrypts with the installation's passphrase from end to end, and its manifest names the backup and matches the dump and file checksums. A damaged or foreign upload is 400 on `upload_token`; a stored backup whose file is missing or fails is 400 on `backup_id`. With `warning_minutes` above 0, or left out while the setting `backups.restore_warning_minutes` is above 0, it answers 202 with `status` `scheduled`, `starts_at`, `warning_minutes`, and `reason`, and no `id`; the supervisor's id exists only once the restore starts. `warning_minutes` 0 starts the restore at once and answers 201. While one restore waits, another `createRestore` is 409 `conflict`. `getScheduledRestore` reads the waiting restore with `seconds_left`, and `cancelScheduledRestore` calls it off with 204; both are `not_found` when none waits. The schedule lives in the running core, so a core restart drops a waiting restore and never starts one on its own.

A 502 `restore_outcome_unknown` means the supervisor may already have started the restore. Check restore history. For a keyed request, use the original body and the same `Idempotency-Key` (`idempotency_key` in MCP) to reconcile. For scheduled restores the normal replay period starts after the countdown and the supervisor admission timeout. Unresolved requests retain their supervisor request IDs beyond normal response expiry. Never repeat an unkeyed restore while its outcome is unknown. An interrupted cancellation without a saved confirmation returns 409 on replay. Check the schedule and history before acting again.

`getRestoreNotice` is open to every signed-in role. While the supervisor reconciles an unresolved restore, `recovery_pending` allows staff to keep working. Otherwise it reports `state` `none`, `scheduled`, `running`, `called_off` (for 10 minutes), or `finished` (for 24 hours), with the countdown in `seconds_left` counted by the server. Reading it doesn't count as activity, so polling it doesn't keep a session from timing out.

## Money

### Invoice drafts

A draft takes exactly one selector: `matter_id`, `matter_ids`, or `from_date` with `to_date`. A date range covers only the matters the caller may bill. Naming a matter the caller can't see returns `not_found` and drafts nothing. No selector, two selectors, or a reversed range returns `validation`.

`updateInvoiceDraft` changes lines, fee-item selection, line descriptions, line amounts, and the adjustment. The invoice must be `draft`.

### Trust posts

A trust post's bearer scope depends on its entry type (`entry_type_scopes`). `trust:write` posts a deposit. A withdrawal, transfer to operating, refund, or adjustment needs `trust:withdraw`. A deposit-only token is `scope_denied` on those types, inside a bulk request too, and the request writes nothing. Role checks still run.

An adjustment amount is signed cents: positive credits the client, negative debits. Deposit, withdrawal, transfer, and refund amounts are zero or more, and the entry type sets the direction. A 1500 withdrawal against a 1000 balance is refused with 409 `conflict`.

Balances: one matter total per client and matter across all trust accounts, one client total per client id, and one balance per account. A second opening for the same client and matter doesn't reset the matter total.

`applyTrustToInvoice` and `applyFlatFee` name `client_id` and `trust_account_id`. The ledger entry debits that account for that client and leaves other accounts on the matter alone.

### Payments

A payment create or bulk item without a status starts as `pending` and posts nothing to trust. Pending can move to completed or failed. Sending the same status again replays. Completed, failed, and reversed never move back through `updatePaymentStatus`.

A completed trust payment needs `trust:write` as well as `payments:write`, plus a `trust_account_id` for an active, authorized account at this firm. That applies to the first completion through `updatePaymentStatus` and to each such item in `bulkPayment`. A missing, inactive, unauthorized, mismatched, or other-firm account fails before any write, and one failed item rejects the request. Operating payments leave `trust_account_id` out. Each trust payment posts to its own account. Neither a repeated completion callback nor a reused `Idempotency-Key` ever inserts a second payment or trust row; a reused key with a different body returns `idempotency_conflict`.

Correct a settled payment with `reversePayment`; setting status `failed` isn't a correction. A trust-linked reversal needs `trust:withdraw` before the status changes, and the trust handler appends one reversal on the same account. An operating reversal needs only `payments:write`. A reversal that would take this client's matter balance below zero returns 409 `conflict`.

`payment.created` fires when the row is inserted, and never on a replay. `payment.completed` fires only when the status becomes completed, on create, a later status update, or each completed bulk item.

### Below-zero flag

A live trust debit that would take this client's matter balance below zero is refused. A single post, a deposit reversal, a trust transfer, a flat-fee apply, an invoice payment from trust, a refund, and processor compensation return 409 `conflict`. A bulk batch that includes such a debit rolls the whole batch back and returns 422 `batch_rejected`. Exact available funds post. Restored records can still leave a balance below zero; `trust.flag_raised` then fires, and the flag is a warning. Every active admin and the matter's responsible attorney get an email and an in-app notice. Rollback, denial, and replay emit neither the post nor the flag. A module gets `trust.flag_raised` through [Events](#events) and needs `trust:read` for it. The body adds `client_id`, `trust_account_id`, `balance_cents`, `trust_entry_id`, and `balance_scope` (which balance went negative), read from the flag row when the webhook goes out. A flag a trust module raised has no core row and goes out without those fields.

### Replaceable domains

A module can take over time, trust, or calendar; the operations it can take over carry `x-togavsu-replaceable-domain`. The paths don't change. Live reads and writes go to the module that holds the domain.

When a module holds the time domain, invoice and payment operations follow it. A billing post that moves trust still posts exactly one trust row through the trust handler, and the time module doesn't post a second. A trust module still refuses a debit that would take the matter below zero.

## Sending an invoice by email

`POST /api/v1/invoices/{invoice_id}/send` with the body `{"deliver": "email"}` returns HTTP 409, code `mail_not_configured`, when outgoing email isn't set up. The message is "Email isn't set up yet. An administrator can set it up under Settings." The invoice and its history don't change. The staff form sends the user back to the invoice with that message. `{"deliver": "file"}` works without email.

## Settings

`GET /api/v1/settings` is admin-only. It lists every setting with `key`, `label`, `type`, `tab`, `value`, `default`, `configured`, `locked`, and `help`, plus `allowed` for a pick list; `?tab=` narrows it to one tab. A secret setting returns `value: null` and `configured` true once it's set. A module token gets one row instead, `modules.contract_call_max_bytes`, and only when it holds `settings:read` and an approved `contracts:call` or `contracts:provide`.

Only an admin can change a setting, with `PATCH /api/v1/settings/{setting_key}` or `POST /api/v1/settings/{setting_key}/reset`. Each change is audited and applies on the next request.

Two-factor is off for every role by default. `security.totp_required.<role>` turns it on for admin, attorney, staff, accountant, or client.

`x-togavsu-settings` on the OpenAPI document lists keys and starting values, but `GET /api/v1/settings` is the list the running core enforces. Webhook retries run on `api.webhook_attempts` and `api.webhook_window_hours`.

## Search links

- An invoice hit opens `/billing/invoices/{invoice_id}`, for billing readers such as accountants too.
- The Files and All scopes search file names and saved Markdown through the files service, with its role and scope checks, attorney-only checks, and trash exclusion.
- A matter file hit opens `/practice/matters/{matter_id}/files?q=` plus the URL-escaped file name.
- A file with no matter opens its current version at `/api/v1/files/{file_id}/versions/{version_id}/download?disposition=inline`, the same read as the Files page's Open link. If that version is missing or quarantined, the hit is left out.

Search keeps reading matches until the scope's hit limit is full or the matches run out; left-out hits don't count against the limit. Opening a file hit takes no edit lock. The Files scope is for staff roles only; clients and accountants don't get it.

## Events

Each record write lists the events it emits in `x-togavsu-events`. Events go out only after the transaction commits; a refused or rolled-back call emits nothing. Sixteen writes list none, among them `putFileChunk`, `putModuleSecret`, `callModuleContract`, and `postInboundWebhook`.

Modules subscribe in their manifest, by exact name or a `prefix.*` pattern, and the core delivers through the `moduleEvent` webhook. A core event is queued for each enabled, subscribed module that holds approved `events:read` plus the read scope `x-togavsu-event-scopes` lists for that action in the OpenAPI document. `calendar_event.created` also needs `calendar:read`, for example; `events:read` doesn't stand in for it. The core holds an event back in these cases:

- An action whose entry lists no scope (`auth.*`, `mail.sent`) goes to no module. Neither does a core action with no entry, meaning an emitted core action or anything under `core.` or `calendar.`; no other action's or root's scope stands in for it.
- A `custom_field.*` event takes the read scope of the record the value is on: `contacts:read`, `matters:read`, `time:read`, or `expenses:read`. A definition event, or a value on any other record type, goes to no module.
- A contact event (the contact, its address, email, phone, or tag, or any `contact.*` action) goes only to a module whose own `getContact` or child read would return that record.
- A `file.*` event also needs approved `files:read` and the module's service read access to the file where it sits now.
- A `books:read` module doesn't get `contact.updated` for a contact it can't read.
- A grant goes only to the module it names. `file.background_authorized` carries `background_file_authorization`; `payment.processor_authorized` and `payment.refund_authorized` carry `processor_authorization` and `refund_authorization`.
- Module lifecycle events (record type `module`) go to no module.

A timeline action someone appends is never a core action. Under a shared root, such as `payment.future_event` on a fee agreement, or under a module's own root, it needs `events:read` and the subscription, the same as reading it from `listEvents`, plus the money-record checks above.

The core checks scope again when a queued event comes due. If the module can't read it anymore, the core doesn't send it and marks the delivery `failed` with `last_error` `withheld: the module may no longer read this event`.

The body carries `id`, `action`, `record_type`, `record_id`, `matter_id` when there is one, `occurred_at`, and `module`; read the record through the API, where access applies. `trust.flag_raised` adds the balance fields under [Below-zero flag](#below-zero-flag). The OpenAPI document also says an attorney-only conflict record holds a delivery back; the running core makes no such check.

Delivery history, `GET /api/v1/webhook-deliveries`, is admin-only and pages newest first. It leaves out a delivery about a matter that is missing and any core event the module couldn't read now.

Failed deliveries retry on `api.webhook_attempts` over `api.webhook_window_hours` (8 attempts over 24 hours by default).

### Webhook signatures

Every delivery carries:

```text
X-Togavsu-Timestamp: <unix>
X-Togavsu-Signature: t=<unix>,v1=<hex>
```

`v1` is the lowercase hex HMAC-SHA256, keyed with the module's webhook secret, of the decimal timestamp, a dot, and the exact raw body bytes. Both headers carry the same Unix seconds. To verify:

1. Refuse an empty secret.
2. Refuse a timestamp more than five minutes from your clock in either direction.
3. Compare the HMAC in constant time.
4. Store event ids and drop repeats, across retries too. A signed timestamp stops someone from stretching an old signature, but a replay inside the window still verifies.

In `pkg/modulekit`, `VerifyWebhook` checks this form and the older `sha256=<hex>` raw-body HMAC. `VerifyWebhookHeaders` also checks `X-Togavsu-Timestamp` when it's present; with `t=,v1=` it must match the signed timestamp. The `sha256=` form's timestamp isn't signed and gives no replay protection. `SignWebhook` still produces `sha256=`, while `SignTimestampedWebhook` and `SignWebhookHeaders` produce the core's form.

## Module delivery sender binding

Each core-to-module delivery also names its sender in `X-Togavsu-Sender` and signs it in `X-Togavsu-Sender-Signature: t=<unix>,v2=<hex>`, with the same key. The `v1` header above doesn't change. Sender values, the v2 input, and the rules for queued deliveries are in [the module API](modules.md#every-delivery-names-its-sender-in-a-signed-header).

`VerifyWebhookHeaders` doesn't check who sent a delivery. To get an authenticated sender, verify with `modulekit.VerifyWebhookSender`.
