# Module API

A module calls the core with its install token. It adds `X-Togavsu-Context-Token` to act for the person on its screen and leaves it off to act as itself.

Operation shapes, scopes, and `module_delegation` values are in `api/openapi/v1/openapi.json` and `api/openapi/v1/mcp-tools.json`. MCP access is in [mcp.md](mcp.md). Walls, grants, errors, paging, and webhook signatures are in [API conventions](conventions.md). How to build and test a module package is in the [module kit guide](../modules/MODULE-KIT.md).

## Module ids

A manifest id matches `^[a-z][a-z0-9-]{0,40}[a-z0-9]$`: 2 to 42 lower-case letters, digits, and hyphens, starting with a letter and ending with a letter or digit. Install refuses anything else, such as `9lives` or a 50-character id. Help namespaces, dashboard widget module ids, sender headers, and processor ids check the looser `^[a-z0-9][a-z0-9-]{0,63}$`, which every installable id also passes. A slash, backslash, dot segment, percent-encoding, query, hash, control character, or any other character is refused. The core never rewrites an id into another module's path.

These ids belong to the core and are refused: `core`, `upload`, `client_upload`, `editor`, `billing`, `drop_folder`, `ui`, `api_token`, `module`, `service`, `system`, `api`, `manual`, `timer`, `import`. Manifest and kit validation, local and marketplace installs, catalog publishing, contract links, and module sender signing all refuse them, and the error names the reservation. Only the core's own signer signs as `core`.

`email`, `zoom`, and `importer` are valid module ids even though a file's `source` can carry the same word. Ownership of a file comes from `owner_module_id`, never `source`.

## Manifest and install

### Permissions

After the signature checks out, manifest permissions are `{scope, required}`. A plain string is shorthand for `required: true`.

| The admin declines | Result |
|---|---|
| A required scope | The install is canceled. |
| An optional scope | The module installs with a token holding only the approved scopes. |

A view scope `views:{module}.{view}:read` is accepted only for a registered provider view, with no wildcard.

On an update, the running version keeps its approved scopes until the new version is activated. A proposed manifest that drops one scope and adds another doesn't change the running token while approval is pending. An explicit decline removes that scope from the running token right away. After activation, scopes the new manifest no longer asks for are gone, and a new scope isn't approved until the admin decides. A `required` flag sent with the approval is ignored. `include` checks the current approved scopes on every call.

`GET /api/v1/modules/{module_id}` lists each decision in `permissions`. Approve or decline one with `POST /api/v1/modules/{module_id}/permissions`. Network decisions use the same rows; see [Network approval](#network-approval).

### Data

Optional `data` names extension tables keyed by the core record id (`extends`), published views (`views`), and custom fields owned by the module (`custom_fields`). A module that stores nothing leaves `data` out. Install runs the package's `migrations/NNNN_name.sql` files in the module's own schema; a failed migration rolls back and cancels the install. Install doesn't register manifest custom fields. Migrations run in a database session signed in as the module's login, not as the core with `SET ROLE`, and each one commits together with the core's record of it through two-phase commit, so a migration either applies and is recorded or leaves nothing behind. When the database runs with `max_prepared_transactions` at 0, install and update are refused with "The database needs a restart to finish a setting Togavsu uses to keep modules apart. Restart Togavsu, then install the module again." Module code must not prepare transactions of its own: the core rolls back, at start and on its background schedule, every prepared transaction a module's login left in the core database under a name Togavsu doesn't give, since nothing would commit it and it keeps its locks, and each admin gets one notice naming the module. When a core merge moves a module's rows to the surviving record and the module's part can't be committed right after the merge commits, the merge still answers done, with `finishing: true` on that module in `modules_relinked`, and the core commits that part in the background shortly after, during normal operation.

An extension table with no published view can be joined through `include` by its owning module, or by a viewer who can already read the core record. Another module can't include it.

Rows keyed to a file follow that file's own access in every published view read and `include` join, as the core file read does. A row on an attorney-only file reaches only attorneys and admins with access to its matter; a module reading as itself gets none. A client gets no row on a file that isn't shared with them, and loses it when sharing is turned off. A row whose file is gone from `core.files` is left out.

### Pages, tabs, and widgets

Sidebar entries, `matter_items` panels and actions, quick-create items, and search scopes each have an `id`, a `title`, and a `path` inside the module, such as `/tab`. The core refuses a path that leaves the module, or a caller without the entry's role or scope.

Sidebar entries take section, subgroup, icon, order, and badge fields. `GET /api/v1/nav/context` fills the badges as the viewer.

A widget's `target` names one of the module's tabs (`tab`) or a core page (`page`), plus optional `params`. Opening the core page checks that page's role, scope, and matter wall, not only whether the widget shows. External, `javascript:`, `data:`, network, traversal, and other-module targets are refused.

### Help pages

`help` has an optional `heading` and `pages`. Each page has an `id`, a `title`, a Markdown `body`, `keywords`, and `covers`, the ids of the widgets and tabs it covers. A tab's `placement` is `home`, `matter`, or `client`, and its `path` is inside the module. The namespace is the module id. The core sanitizes the Markdown when it renders it. Clients get `not_found` for guides.

Install publishes the manifest's pages and an update replaces them. They're hidden while the module is disabled and deleted when it's uninstalled. A module can also write its own pages under its heading with its own `help:write` token: `POST` and `PUT /api/v1/help/modules/{module_id}/pages`, and `DELETE /api/v1/help/modules/{module_id}/pages/{page_id}`. That token isn't an admin, and a human session is forbidden on those three writes.

### Matter markers

A module defines markers with `markers:write`, only in its own namespace. The owner is the signed module id, and the module id in the path must match. The token can't edit a firm marker or another module's marker; `settings:write` doesn't stand in for `markers:write` or make the module an admin.

A marker has a plain-text label and a six-digit hex color. It may also name a display target, which must be a page inside the module. A duplicate active label in the namespace is a conflict. Revoking a definition hides it and leaves existing matter pins in place. Firm marker definitions take an admin with `settings:write`.

### Price

`price` takes a plain string or `{amount_cents, currency, interval, note}`, where `interval` is `month` or `year`. `Module` returns it as `price` and `price_display`, and the install screen shows `price_display`. The price is for display; the core never charges it. Marketplace listings take the same field at upload.

## Service principals

A module bearer token with no `X-Togavsu-Context-Token` is the module's service principal. It runs only operations whose `module_delegation` is `service_principal`, `delegated_viewer_or_service_principal`, or `delegated_viewer_or_noninteractive`; every other operation answers `scope_denied`. A junk `X-Togavsu-Task-Authorization` header doesn't open an unmarked write. Only `delegated_viewer_or_noninteractive` skips the service-call gate, and its handler then checks the grant.

The service set reads contacts, matters, conflicts, calendar events, deadlines, notes, the timeline, Markdown renditions, file lists, matter parties filtered by contact, addresses, roles and field definitions, the firm time zone, the firm profile (`firm:read`), and the user directory (`users:directory`). It also writes: contacts with their emails and phones, matters, matter parties, notes, conflict records, calendar events, deadlines, file status, notifications, timeline events, and mail. Each operation needs its own read or write scope. County, practice area, party role, and custom field definition reads also take a module viewer call. `listContact` filters on exact `email` and `phone`. `getConflictCheck` runs as a service principal. `getPaymentPlan` (`payments:read`) runs as a service principal too, so a module can find a plan's payer and check its status before sending a plan notice; it returns only the plan's `id`, `matter_id`, `payer_contact_id` and `status`, and a plan on a walled matter answers `not_found`. Listing plans and a plan's occurrences still need a viewer.

Forty-nine of these operations carry a per-module limit, `modules.service_call_limit.<operationId>` (120 calls a minute by default). A call over it gets 429 `rate_limited`. Operations without one of these settings are held only by the per-token `security.api_rate_per_minute` (600 by default).

Walled records stay hidden from a service principal. Lists leave them out and gets return `not_found`, after event delivery too; reading one needs a context token for a viewer inside the wall. Events give no extra read access, and no response reveals wall membership. `GET /api/v1/matter-parties?contact_id=` leaves out walled matters with no sign that anything is missing. Lifting a wall returns the records on the next read, with no catch-up events. A delegated read uses the viewer's access at the time of the call.

`GET /api/v1/user-directory?matter_id=` checks access for both the caller and each candidate. Rows for anyone but clients include `work_email`.

### Audit

Every module call is audited under the module id:

| Call | `actor_id` | Timeline and Activities Feed show |
|---|---|---|
| Delegated (context token) | the person, with the module in `module_id` | the person, via the module |
| Background (no context token) | the module, audit source `service` | the module |

Module events are named on the matter timeline and the Activities Feed.

`GET /api/v1/me` accepts a context token and answers as the viewer.

## Books reader

`books:read` is for module tokens only. It gives marked money and books reads the accountant field set, firm-wide except walled matters. A walled matter is `not_found` on a get. Lists and trust balances leave it out, and its invoice, payment, expense, and trust events don't reach a books reader. Routes include `GET /api/v1/books/profile`, `/api/v1/books/matters/{matter_id}`, and `/api/v1/books/contacts/{contact_id}`.

## Notifications

`POST /api/v1/notifications` creates one row per resolved recipient. Manifest `notifications` kinds are `{module_id}.{kind}`. Name exactly one recipient form:

- `user_id`
- `audience` with a `matter_id`: `responsible_attorney`, `matter_team`, or `admins_and_responsible_attorney`; or `admins`, which needs no matter
- `recipient_roles` (`admin`, `accountant`), on a service call only

A service call that names a walled `matter_id` gets `not_found`, with no count that would reveal wall membership.

## Mail

`POST /api/v1/mail/messages` (`mail:send`) resolves addresses inside the core and never returns them. The timeline's `mail.sent` row carries only the subject. A service send may go to contact parties on a named matter with no wall.

System mail can route through a module that declares `container.system_mail` and holds `mail:system`, once an admin turns on `mail.route_through_email_module` (off by default). The core sends through SMTP instead when that setting is off, no enabled module declares the route, the module answers 503 `not_configured`, or the call fails with a network error that isn't a timeout, such as a refused connection or an unknown host. Alerts about the routing module itself go through SMTP. A 422 from the module fails that message for good. Any other error keeps a queued message and tries the module again with the same `Idempotency-Key`, spread over `api.webhook_window_hours`; after `api.webhook_attempts` tries it goes by SMTP. A message the module may already have sent (a timeout or a dropped connection after the request went out, or a 409 `in_progress` or `idempotency_conflict`) never falls back to SMTP. It's held and keeps going to the module under the same key until the module answers, and the admins get one notice, naming only the mail id, once its tries are used up.

`POST /api/v1/mail/matches` and `POST /api/v1/mail/filing-grants` leave out walled matters on service calls.

## Secrets

`PUT`, `GET`, and `DELETE /api/v1/modules/{module_id}/secrets/{name}` need `module_secrets:write`. The core seals each value with its own key.

`PUT` with `If-None-Match: *` creates the secret only if the name is free and returns 409 `conflict` if it exists. `forms.HTTPSecretStore` and `EnsureKey` use it to avoid overwriting a sealed AES key when two writers race.

## Settings

A module writes its own setup values with `PUT /api/v1/modules/{module_id}/own-settings` (`putOwnModuleSettings`, `module_settings:write`, admin viewer). `modules:write` stays forbidden to modules. Own reads stay at `GET /api/v1/modules/{module_id}/settings`. With `settings:read` and an approved `contracts:call` or `contracts:provide`, `GET /api/v1/settings` returns the one contract runtime setting a module can read, `modules.contract_call_max_bytes`.

## Inbound webhooks

Public inbound webhooks land only at `POST /hooks/{module_id}/{hook_id}`. The core removes the caller's credentials before it forwards the request. On the way back it drops `Set-Cookie` and adds the CSP sandbox `/m/` uses, which keeps module HTML out of the core origin. A hook forwards `Authorization` only when its `forward_authorization` flag is set and `webhooks:authorization` is approved. A provider's `Authorization` header is never core auth.

## Frames

Staff and client frames listen for `togavsu:editor.open`, `togavsu:navigate`, `togavsu:context.refresh`, and `togavsu:restore.preflight`. Neither kind of module iframe gets `allow-same-origin`.

Context refresh calls `…/context-token` on the frame's path and keeps the query string, including `matter_id`:

- Staff: `GET /modules/{module_id}/tabs/{tab}/context-token`, `/widgets/{widget}/context-token`, and `/matter-items/{item}/context-token`
- Client: `GET /portal/{module_id}/{tab_id}/context-token`

`/m/` forwards `X-Togavsu-Context-Token`. A device grant exchanges for a short-lived context token through `POST /api/v1/modules/{module_id}/device-context-tokens`.

Navigate allows a tab, widget, or matter item of the same module, a core page, or a staff tab of another enabled module linked by an admin-approved contract.

### Linked navigation

A staff frame hands off to another module by posting:

```javascript
parent.postMessage({type: "togavsu:navigate", page: "/modules/intake/tabs/start", params: {phone: "+15555550123"}}, "*");
```

The target must be a declared staff tab (`home` or `matter`) of an enabled module, with an admin-approved contract link between source and target in either direction. Both frame bridges resolve it through `GET /modules/{source}/navigate?page=…&params=<JSON string map>`, which returns `{"url":"…"}`. The source must be enabled and the viewer must be staff, attorney, or admin.

- Refused: a missing, unlinked, or disabled module, a client tab, another module's widget or panel, and a malformed or external path. Unlinking or disabling takes effect on the next navigation.
- Params from the `page` query and from `params` pass through only if the target tab names them in `tabs[].params`; `params` wins on a matching key.
- A `matter` tab also gets `matter_id` without declaring it, after the core checks the viewer can read that matter. Missing, malformed, or unreadable matter context is refused.

Navigation grants no record access; context tokens and matter walls still apply on the target. Same-module and core-page navigation keep their allowlist.

### Restore notice

Before a restore, the page around a module frame or a staff banner posts `{type: "togavsu:restore.notice", state, starts_at, seconds_left}` into the frame each time it reads the notice. `state` is `none`, `scheduled`, `running`, `called_off`, `finished`, `recovery_pending`, or `unavailable` (Togavsu stopped answering). `seconds_left` is set only while `scheduled`. The admin's reason never reaches a module.

Ask before a save and submit only on `ok: true`. If maintenance begins after the check, Core and Caddy answer native iframe POSTs under `/m/` with 204 and `Togavsu-Unavailable`. The browser keeps the populated frame in place. This navigation response does not confirm a save. Check the result after recovery before submitting again. For protection even when the browser loses the entire connection, target a separate sandboxed result frame, keeping the original form mounted until the module confirms the outcome.

```javascript
parent.postMessage({type: "togavsu:restore.preflight", request_id: "save-1"}, "*");
// answer: {type: "togavsu:restore.ready", request_id: "save-1", ok: true}
```

On `ok: false` keep the form as it is; the page around the frame shows the restore box and lifts it when Togavsu is back. `request_id` is echoed when it is a string of up to 100 characters.

### Frame form CSRF

On an authenticated `GET /m/{module_id}/…`, the module receives `X-Togavsu-Session-CSRF` (`modulekit.FrameSessionCSRFHeader`). It's an HMAC token for this browser session and this module, not the core API CSRF token. Put it in the form as `<input type="hidden" name="csrf" value="…">`, HTML-escaped, or pass it as `forms.RenderOptions.CSRFToken`. A normal form POST with the session cookie then passes the frame CSRF check. `X-CSRF-Token` also works on POST.

- A missing token, or one from another session or module, fails before the request reaches the module.
- Core `/api/v1` writes refuse frame tokens.
- The core strips caller-supplied CSRF headers, cookies, and `Authorization` before forwarding. A bearer-only or signed-out request gets no session CSRF header.
- Frame responses are `Cache-Control: no-store`.

Never put this token in a URL or in shared storage. It doesn't replace context-token checks or the public-page CSRF on `/p/`.

## Staff banner

Manifest `staff_banner` reserves a fixed-height sandboxed frame above every staff page. It needs `banner:show`. The admin sets the order in `modules.staff_banner_order`, through `PUT /api/v1/modules/banner-order` or the Modules tab; `GET /api/v1/modules/banners` lists them. Height comes from the iframe `height` attribute and the stepped `.staff-banner-h-24` through `.staff-banner-h-400` classes in `web/static/app.css`, since the staff CSP is `style-src 'self'` and allows no inline `style`. The frame bridge accepts `togavsu:banner.show` and `togavsu:banner.hide` only from that module's banner iframe on the same origin.

## Client portal

Client tabs use `placement: client` and live at `/portal` and `/portal/{module_id}/{tab_id}`. Client matter reads, trust reads (`/api/v1/me/trust`, `/api/v1/me/trust-ledger`), contact self-edit (`/api/v1/me/contact`), client access management (`client_access:*` scopes), and appointments (`/api/v1/me/appointments`) apply the same walls and the `client_access.days_after_close` window.

On `PATCH /api/v1/me/contact`:

- `{"phone":""}` removes the client's current primary phone; whitespace is trimmed first. The response returns `"phone": null`. The old row isn't deleted:
  - it's end-dated and no longer primary
  - its history stays
  - the removal is audited as the client and emits a client-visible `contact.updated`
- Clearing when there's no primary phone succeeds with no change and no event.
- An omitted or null `phone` leaves it alone. A non-empty value must be E.164.
- All supplied fields commit or roll back together.

### Portal links

`GET /api/v1/portal/links?kind=invoice|plan|payment_method|signature&id=` (`getPortalLink`, `invoices:read`, staff or a module) returns `{kind, id, url}`, the absolute client portal address for that record. An invoice's address is the one the core's invoice email carries, `/portal/client-portal/invoices?invoice_id={id}` on the firm's host, and needs the client portal module turned on. A plan gives `/portal/plans/{id}` and a payment method `/portal/plans/{id}/method`. A signature request (its `signature_request_id`) gives `/portal/signatures/{id}`, a core page that checks the signed-in client is a signer on that request and only then opens lawpay-docuseal's `sign` tab, which opens DocuSeal for that signer; anyone else, and a request that is finished, declined, voided or expired, gets a plain page saying so. It needs lawpay-docuseal turned on. The caller must be able to read the record, so walls apply. A module that texts or emails a client a link sends this address and never builds one. Every address needs the client to sign in, and a signed-out browser on a portal page goes to the sign-in page. 409 when the firm's host isn't set or, for an invoice, the client portal module is off, or, for a signature request, lawpay-docuseal is off.

## Contact phone actions

Manifest `contact_phone_items` adds actions to a contact's phone rows and needs `contacts:read`. `GET /api/v1/modules/contact-phone-items?phone_id=` (`listContactPhoneItems`) returns the viewer's actions, paged. Contact screens and the sandboxed action frames run the same access check.

## Phone lookup

`GET /api/v1/contacts/lookup-phone?e164=` (`lookupContactPhone`, CORE-43) needs `contacts:read` and works with a viewer or the module's own token. It returns every contact whose current phone number is that E.164 number, with the contact's name, the phone's id, and the contact's open and on-hold matters by number and name. Stored numbers typed with spaces, dashes or brackets match too. Encode the plus as `%2B`. Walls apply: a walled matter the caller is outside of is left out, so a module's own token can get a contact with no matter. The kit has `modulekit.PhoneLookupPath`, `modulekit.PhoneLookupContact` and `coretest.Core.LookupPhone`.

## Files

A module that publishes a file may set its `origin`.

When a module asks for a zip archive, the core checks each of its `entries` as the viewer before the first byte goes out.

### File share links

`GET /api/v1/files/{file_id}/share-link` (`getFileShareLink`, CORE-44) needs `files:read` and `files:share`, and the caller must be able to read the file, so walls and attorney-only rules apply. It returns `{url, expires_at}`. The address, `https://{firm host}/share/f/{secret}`, needs no sign-in and serves the file's current version once; a second open, or an open after `files.share_link_minutes` (60 by default), answers 410. A file trashed, quarantined or walled away from the maker since answers 410 too. The core keeps only a hash of the secret and audits the link without it. The address appears only in the response that made it: hand it to the provider and never store, log or show it. The kit has `modulekit.GetFileShareLink` and `modulekit.FileShareScope`.

### Publishing as a person

Publication can name an author with `on_behalf_of_user_id`. The core checks the caller's access to the placement before it looks up the author. A hidden matter, contact, or file returns the same `not_found` with or without an author. Once the caller may write there, every author failure returns `validation` on `on_behalf_of_user_id`. The author must be an active staff, attorney, or admin user who can also write the actual matter or contact and the attorney-only placement, contact-only and library files included (a library file has no matter and no contact).

### File status

A module service status write covers only files the module published, plus the signed-copy callback. Ownership comes from `owner_module_id` on the first version's upload, set at publication. `source` only records where a file came from, and uploading a later version gives no ownership. An ownership refusal is `scope_denied` whether the id exists or not.

### File events

Every non-targeted `file.*` event that names a file, including `file.updated`, `file.downloaded`, `file.trashed`, and `file.purged`, needs approved `events:read`, a matching subscription, approved `files:read`, and the module's service read access to the file where it sits now. That check runs before the event is queued:

- A module without `files:read` doesn't get `file.updated` or `file.downloaded`.
- Walled, attorney-only, and non-matter (contact-only or library) files the module's service principal can't read produce no delivery. A delegated viewer's access doesn't count for background delivery.
- Purging doesn't hold back `file.purged` or older pending events; the check ignores only the purge marker. File reads and byte downloads still return `not_found` after a purge.
- A missing file service or file row fails closed. Other visibility errors stop the event from being queued.

Targeted publication grants and books-reader filtering keep their own rules. Of the five first-party modules, only Documents subscribes to ordinary file events (`file.updated` and `file.trashed`), so this check withholds them for files its service principal can't read. LawPay and DocuSeal's `file.background_authorized` is a targeted grant and skips it. Purging a file that a module still links to returns `conflict` naming those modules. A disabled module blocks the purge only when its table has a row pointing at the file: the core checks that without running the module's code, and when the table can't be read that way (row level security, a view, an index or statistics expression, a column type the module defined) the module counts as linking to it. A purge never removes version or audit metadata.

### Core update 3 events

`invoices.sent` (beside `invoice.sent`), `invoices.due_soon` (once a day for each open invoice due today or in the next 14 days), `calendar.event_created`, `calendar.event_updated` and `calendar.event_deleted` (beside `calendar_event.*`), and the `payments.*` plan and autopay events go out on the same bus with the read scope of the record they name (`invoices:read`, `calendar:read`, `payments:read`) and the same wall rules. `invoices.*` and `payments.*` add `invoice_id`, `plan_id`, `occurrence_id`, `autopay_id`, `payment_id` and `amount_cents` where they apply; an invoice's `amount_cents` is its balance due. None carries card or bank details. An event sent under a second name has its own id.

## Payments and records

A module's `data` section can extend `fee_agreement`, `payment_refund`, and `trust_account` records as well as payments and invoices, and its migrations can reference their tables. `modulekit.Accepts()` lists every record in `core_records`.

A payment processor registers through `payment_processor` and uses the delivered `processor_authorization` grant on `createPayment` and `updatePaymentStatus` ([processor payment grant](conventions.md#processor-payment-grant)).

Refunds live in `payment_refunds`. A pending refund sends a `refund_authorization` grant to the module the payment came from. That module presents the grant in `X-Togavsu-Task-Authorization` on `updatePaymentRefundStatus`, in place of a viewer. Completing a trust refund posts a trust entry under the [below-zero rule](conventions.md#below-zero-flag).

The signature module recorded on a fee agreement may move it from `sent` to `signed`. A service call on a walled matter is `not_found`.

Contact-only payment extensions returned through `include` and published module views use billing's contact-party wall check, the same as `GET /api/v1/payments/{payment_id}`. If the contact is later placed only on a matter the viewer can't read, the payment's module rows disappear for that viewer; a viewer with access keeps them, and removing the wall brings them back on the next read. Payments tied to a matter follow that matter's rules.

### Conflict check names

Extra conflict `names` are limited by `practice.conflict_additional_names_max` (20 by default) and `practice.conflict_name_max_chars` (200 Unicode characters per name by default). Over-limit input returns `validation` on `names` before the check is stored or scored. Whitespace doesn't get around the length limit. REST, MCP, and direct service calls run the same checks. A stored decision emits `conflict_check.decided`.

## Opening invoice import

The admin **Migration import** tab writes opening balances through `bulkInvoice` (`POST /api/v1/invoices:bulk`, also on `/mcp`). Each `InvoiceWrite` item may carry `source` (`form`, `csv`, or `api`), `external_ref`, `document_of_record_file_id`, and an optional `due_on`. Don't send the response-only fields `imported` and `import_source`.

`external_ref` is unique per firm. A re-run skips rows an earlier run imported; a duplicate inside one file is a row error.

Send `"preview": true` in the body to check a file. Preview runs the real commit transaction, including file sharing, audit, and events, then rolls it back, and returns HTTP 200 with a result for each row. A commit returns 201 with `data` and the same `results`. Each result has a zero-based `index`, a one-based `row`, `ok`, and an `error` or skip reason. A rejected commit returns every row's result and writes nothing.

An opening import lands as `sent`, with one adjustment line `Balance forward as of [date]` and `imported: true`. An amount paid becomes one `other` payment with `Payment.imported` true; no money moves. It emits `invoice.imported` and `invoice.created`.

Each refusal names its reason and writes nothing:

- an invoice number at or above `billing.invoice_number_start`
- a duplicate number
- an amount of zero or less
- a missing matter

When `billing.invoice_number_start` is 0, the floor is the lowest regular invoice number already in the practice. When the practice has no regular invoices, opening import is refused until the admin sets the starting number. Imported numbers never move the normal sequence, and the next draft skips any number already taken.

An imported invoice pins `document_of_record_version_id` at import. Later uploads or restores never change its PDF. Staff and client invoice reads return the file and version ids. `getInvoicePdf` answers 303 with a `Location` for that version, or the PDF bytes with HTTP 200 when the request sends `Accept: application/pdf` (MCP always does). Both check the viewer's invoice and file access. The client portal, statements, and the matter's billing tab show the document of record.

## Public module pages

Manifest `public_pages` are served at `/p/{module_id}/…` with no sign-in. They need `public_pages:serve` at install; the admin Modules tab lists each module's public pages and operations.

`modules.public_page_rate_per_minute` (60 by default) limits requests from one internet address per installed module. Requests for unknown module IDs share one limit across all addresses and IDs. Installed modules keep their per-address limit when their manifests reload. Each request consumes one slot, including preparation, saving, receipt checks and failed manifest lookups. A setting change applies to the current window. `modules.public_page_max_bytes` (10 MiB by default) limits one request's size. The rate limit runs before the body is read. A request over the limit gets 429 with `Retry-After`.

Every proxied response, including HTML, SVG, XML, and an empty Content-Type, carries a CSP sandbox without `allow-same-origin`. The `/p/` and core-served `/m/` frame proxies accept `If-Match`, `If-None-Match`, `If-Modified-Since`, `If-Unmodified-Since`, `X-Togavsu-Autosave-Draft`, `X-Togavsu-Autosave-Form`, `X-Togavsu-Autosave-Check`, `X-Togavsu-Autosave-Prepare`, and `X-Togavsu-Autosave-Revision` on `Origin: null` preflights. They expose `Retry-After`, `X-Togavsu-Autosave`, `X-Togavsu-Autosave-Revision`, `HX-Redirect`, `HX-Refresh`, `HX-Location`, `HX-Trigger`, `HX-Trigger-After-Swap`, and `HX-Trigger-After-Settle` on responses. Only opaque-origin preflights that specify a requested method and requested headers skip the public page rate limit. The core answers those before looking up the route. A save to a removed `/p/` route or a disabled or removed core-served `/m/` frame gets a CORS-enabled 404, which lets replay hold the draft. The core also sets the CORS headers on rejections for expired CSRF tokens and oversized bodies and on proxy-generated 502 responses. Domain-replacement routes keep viewer context private from sandboxed frames.

### CSRF on public pages

The core sets an HttpOnly CSRF cookie and passes a matching HMAC-signed token to the module as `X-Togavsu-Public-CSRF` on every proxied request. Put it in forms, HTMX (`X-CSRF-Token` or `csrf`), and offline autosave replays. The core checks a POST by verifying the signed token. The cookie is optional; when it's sent, it must match.

### Server calls from a public page

Each public-page request gets a core-signed credential, `X-Togavsu-Public-Step`. A call back to the core from that request presents it as `Authorization: Bearer` (preferred), or as `X-Togavsu-Public-Step` next to the module's install token. The core then allows only the module's `public_operations`, on every route, including runtime secrets and settings, contract calls, and viewer-delegated calls. Each operation's scopes still have to be in the module's approved install scopes. A step token forged with the webhook secret is refused.

Kit helpers: `IssueStepToken`, `VerifyStepToken`, `IssueSignedPublicCSRF`, and `CheckSignedPublicCSRF`.

## Forms kit

`pkg/modulekit/forms` holds the form definition, validation, the HTMX renderer, autosave with an offline queue, "I don't know" answers, and masked-field encryption through the module secret store. Answers stay in the calling module's schema.

### Autosave

The HTMX renderer, `OfflineQueueJS`, `AutosaveHandler`, and `AutosaveHandlerForm` share one wire shape. The autosave form carries `data-autosave="1"` and one `hx-post` with `hx-include="this"` (debounced on change and input) plus CSRF (`csrf` or `X-CSRF-Token`). A custom URL-encoded HTMX post form can use `hx-include="this"`, `data-autosave="1"`, or `data-autosave-id`. Only POST requests to the form's `hx-post` URL use the queue. A custom `htmx:confirm` handler can resume an edit once with `issueRequest(true)`.

To use draft receipts, set `RenderOptions.AutosaveResponseID` or `data-autosave-response` to the stable response ID. Use the same ID across screens and route aliases for that response. Direct calls to `enqueue` can pass the response ID as the sixth argument. The save route must support preparation and receipt checks as well as POST. Ordinary autosave forms and direct enqueues that omit the response ID keep the untagged POST queue. A 2xx with `X-Togavsu-Autosave: saved` or a bare 204 confirms an ordinary save; another unacknowledged 2xx leaves the draft held for reconciliation.

Every replay sets `X-Togavsu-Forms-Offline: 1` after merging stored and fresh headers. Replay keeps preconditions such as `If-Match` set in `htmx:beforeRequest`. The queue strips `X-CSRF-Token`, `Authorization`, `Cookie`, `Proxy-Authorization`, and Togavsu credential headers such as `X-Togavsu-Public-Step` and `X-Togavsu-Context-Token` from the stored copy and blanks the `csrf` field in URL-encoded bodies. Set `window.TOGAVSU_FORMS_CREDENTIALS(url, formId, form)` to return fresh headers for preparation, receipt checks, and replay. The function receives the save URL, the form hint, and the matching form element when available. It should return credentials only for destinations and forms it serves. Returned headers stay in memory. Mark additional credential headers with `data-autosave-credential-headers` on the form or a parent using comma- or space-separated names, or pass an array of names as the fifth argument to `enqueue`. Header names are case-insensitive. Replay uses `same-origin` credentials when the original XHR had `withCredentials` off and `include` when it was on. Drafts queued directly with `enqueue` use `include`. The browser supplies headers such as `Cookie` and `Origin`, and the destination's CORS policy applies. `AutosaveHandler` answers CORS for `Origin: null`.

Each storage key has one ordered queue. Live and queued saves go out one at a time, oldest first. The page captures each debounced form body even while a request is pending. An online edit that waits for its turn sends through fetch. Its original credential headers can stay in memory for that first queued send while its page stays open. The queue keeps each draft, including JSON patches, through success or permanent rejection. Before a live POST, the queue stores the sanitized draft and marks the POST as pending. A draft containing a masked answer stays in memory through retries and rejection. Keep its tab open until the save is confirmed. In a sandboxed frame without persistent storage, a successful online save is not reported as a storage failure; an unsaved memory-only draft still warns the user. Mark masked controls in custom forms with `data-autosave-masked="1"`. For direct `enqueue` calls that contain masked answers, pass `true` as the seventh argument. Masked clear instructions can use storage. The queue removes a successful draft after confirmation. On load, the queue drops drafts stored in the old format and logs the number dropped.

A queued HTMX request, including a retryable fetch timeout, emits `togavsu:autosaveQueued` with `event.detail.queued` set to `true` and resolves its `htmx.ajax()` promise. The event tells callers the draft is waiting to be saved. An explicit HTMX abort of a live or queued autosave fetch emits `htmx:sendAbort`. The queue retires the draft if it was tagged or its POST had yet to start. An untagged POST interrupted after it starts is held for recovery.

Every live and queued autosave send uses fetch with manual redirect handling so its body and headers stay at the original URL. For forms using draft receipts, live saves and replays count as saved when the save URL returns a 2xx with `X-Togavsu-Autosave: saved` or the status check confirms the save. A 2xx without that acknowledgment starts the check right away. The queue also checks the original save URL when the browser hides a redirect response. Replay cancels unused response bodies. HTMX handles `HX-Trigger` on an acknowledged live save. If the response body fails after the acknowledgment, HTMX completes the request successfully and skips processing the response. The queue defers `HX-Redirect`, `HX-Refresh`, and `HX-Location` until all pending drafts are saved or durably stored. Those headers apply only in the page that queued the save and only while its request context is still current.

Every tagged send uses the same draft ID. Before the first POST, the queue sends a GET to the save URL with `X-Togavsu-Autosave-Prepare` set to that ID. The server resolves and authorizes the form, then returns its reservation in `X-Togavsu-Autosave-Revision`. Repeat preparations keep an existing revision. A 204 with `X-Togavsu-Autosave: not-saved` and a valid revision lets the POST proceed with the same ID in `X-Togavsu-Autosave-Draft` and that exact revision. A 204 with `X-Togavsu-Autosave: saved` completes the draft without a POST. Receipt checks and retries use the original revision, including after reload.

After 60 seconds without a save response, ordinary autosave holds the draft for recovery and shows a save failure. A lost connection, interrupted POST found on reload, or redirect can also leave an ordinary save unconfirmed. The queue holds later edits to that form and continues with other forms. After reconciling the held draft with the server, call `await TogavsuFormsOffline.recoverDraft(draft.id)` to remove the held draft and let later edits resume. The held POST is never sent again by the queue. For tagged saves, the queue checks the receipt after the same wait, after an unacknowledged success, or before resending a POST that lost its connection before the response arrived. It sends a GET to the original save URL with `X-Togavsu-Autosave-Check` set to the draft ID. Preparations, saves, and checks send the response ID as a URL-encoded JSON string in `X-Togavsu-Autosave-Form`. An acknowledgment from the original POST can still complete the draft while the check is pending.

A receipt check returns a 204 with `X-Togavsu-Autosave: saved` or `X-Togavsu-Autosave: not-saved`. A saved reply completes the draft. A permanent rejection such as 403 or 404 reports the HTTP status and moves the draft to the held list. Retryable errors, invalid replies, an unconfirmed save, and 60 seconds without a check response use the usual retry backoff. The queue cancels requests it stops waiting for. It checks again before resending an uncertain POST and proceeds only when the receipt says `not-saved`. Other identified responses can save during receipt-check backoff. Later edits to the same response wait across screens and route aliases. The screen and response IDs are both used to match the form for credential refresh. Every public request, including each autosave stage, consumes a separate rate slot.

`AutosaveHandlerWithAuthorization`, `AutosaveHandlerFormWithAuthorization`, and `PostgresAutosaveHandlerForm` take an `AutosaveAuthorize` callback that resolves a stable server key for the answers and checks edit access before a preparation, receipt lookup, or write. A form header can help the callback find the record. Preparation returns 403 for both a missing record and a record the caller cannot edit. Receipt checks return the same 204 and `not-saved` for either case as for an unknown receipt. Successful authorized POST, PUT, and PATCH requests advance the record's committed revision. The handler keeps up to 32 pending reservations per record, replacing the oldest unused reservation when full. A successful write prunes receipts for earlier revisions. The latest committed draft receipt answers `saved`. A tagged write with a missing or mismatched revision gets 409 and goes to the held list. The two constructors ending in `WithAuthorization` keep the revision and receipts in memory. `PostgresAutosaveHandlerForm` commits the answers and receipt together, so a replacement process can check the receipt and retry against the same revision. A confirmed commit rollback returns a retryable 503. An unknown commit outcome returns 504, which triggers receipt recovery for a tagged draft and a hold for an ordinary draft. Update the page script and the save route together. The module kit guide shows the callback and table setup.

When exactly one form in the current document matches the save URL, response and screen, replay uses the first available CSRF token from the form's `hx-headers`, its hidden `csrf` field, `TOGAVSU_PUBLIC_CSRF`, or the fresh credential callback. The originating tab can also use the request token held in its memory. A reloaded draft that requires CSRF and has no fresh matching credential is held with status 403 rather than transmitted. This works with either script order, including deferred HTMX and an inline queue. Use `RenderOptions.AutosaveID` or `data-autosave-id` to identify the response and screen together. Custom forms can also use `data-response-id` or a posted `response_id` for the response and `data-form-id` or the DOM `id` for the screen. To look up the response ID during refresh, the queue reads the form's current HTMX values, including form controls, `hx-include`, and inherited `hx-vals`.

When the browser goes offline, the active save stays in flight and later saves wait. A 502 or 504 can mean a gateway lost the save response. The queue holds ordinary drafts in that case and checks the receipt before resending tagged drafts. Tagged saves that lose the connection also check the receipt before resending. Other 5xx responses and HTTP 408, 425, and 429 trigger a retry. The queue retries automatically when online, starting at one second and doubling up to 60 seconds. A longer `Retry-After` delay takes precedence. If storage still refuses the retry record when the delay ends, the same tab keeps the send turn and retries the draft from memory. Other 4xx responses and final 3xx responses move the draft to the held-drafts list and fire `htmx:responseError` on the matching form when present. The queue reports live HTTP errors if HTMX has yet to report them. `await TogavsuFormsOffline.heldDrafts()` returns those drafts with their original data and `heldStatus`. The Go autosave handlers return 413 for a body over 1 MiB before calling the save callback. They return 400 for an invalid body or a plain save callback error. Bodies with `application/json` or a media type ending in `+json`, in any letter case, must contain one object followed only by whitespace. A callback can return or wrap `forms.ErrAutosaveTransient` for a retryable 503 or `forms.ErrAutosaveRejected` for a permanent 422.

Each save can reserve a shared queue position even when existing storage values are unreadable. If the body cannot be stored, it stays in memory. A small placeholder keeps its place across tabs when Web Locks or IndexedDB are available. Other tabs can clear the placeholder when its tab closes. A draft with neither a stored body nor a shared placeholder shows a save failure and fires `htmx:responseError` with status 507, including on opaque-origin pages. The tab holds later edits before publishing them until the earlier draft can be shared or sent.

The queue keeps the send turn until a successful draft is removed or marked complete in shared storage. Other tabs skip marked drafts. If storage blocks both operations, the tab keeps the turn and retries cleanup. Web Locks coordinate sending, with IndexedDB as a fallback. If both are unavailable, each tab still sends one at a time and different tabs can overlap.

Set `window.TOGAVSU_FORMS_QUEUE_KEY` before loading `OfflineQueueJS` to scope storage by module or response. Use a stable key such as `intake:response:<response-id>` on every page that queues or replays saves for that response. The default key is `togavsu-forms-offline-queue`.

`ParseFormAnswers(form, values)` parses both autosave and full submit from the schema:

| Field | Parsed as |
|---|---|
| Number | `float64` |
| Boolean | `bool`, with a hidden `false` |
| Multi-select | `[]string` |
| Date, date-time | parsed time |
| Repeating group | ordered array of rows |

Repeating-row indexes above `MaxRepeatingIndex` (`domain.FormsMaxRepeatingIndex`, 99) are ignored.

### Masked fields

An untouched masked control is stripped from the post and never overwrites stored ciphertext. Post `ClearMaskedValue` to clear one, and use `AutosaveHandlerForm` with the form definition. `MergeFormSubmit` keeps a stored masked value when the posted field is empty, and still applies `Unknown=false`; unchecking "I don't know" on a masked field clears the flag without wiping the ciphertext.

"I don't know" renders a hidden `name.__unknown` set to `0` plus a checkbox set to `1`, which makes unchecking post an explicit clear. `ParseFormAnswers` turns Unknown off on `0` or `false`, and `UnknownToggleJS` re-enables disabled controls.

`SealAnswers` skips a value already sealed under the field key. A typed value that starts with `enc:v1:` but doesn't decrypt is encrypted as plain text. `EnsureKey` creates a key only on `ErrSecretNotFound`, through `CreateSecretIfAbsent` when the store has it (`HTTPSecretStore` sends `If-None-Match: *`), and otherwise puts and then reads back. `EncryptMasked` checks that the value decrypts under the stored key and retries if another writer replaced the key.

## Module service contracts

Manifest `provides` and `consumes` name versioned contracts, such as `phone.provider.v1`. Each module needs its contract scope approved first: `contracts:call` for the consumer, `contracts:provide` for the provider. Then the admin approves each consumer-provider link:

- `POST /api/v1/modules/contract-links`
- `DELETE /api/v1/modules/contract-links/{link_id}`
- `GET /api/v1/modules/contract-links`

Disabling a module keeps its approved links. Removing it deletes them.

The consumer calls `POST /api/v1/modules/contracts/{contract}/{operation}` (`callModuleContract`) with `contracts:call`. The core forwards the call to the linked provider's declared path, signed like an event, with `X-Togavsu-Context-Token` when the consumer sent one. The operation names `events` and `providers` are taken by core routes and refused at manifest validation.

- An unlinked call answers `contract_unlinked`.
- `modules.contract_call_max_bytes` (25 MiB by default) limits requests and responses. An oversized provider response returns 413 `too_large`.
- Every forwarded call and pushed event writes an audit record (consumer, provider, contract, operation or action, result) with no address in it.

A contract has one provider per firm unless every linked provider declares `many: true`. A `many: false` provider already linked blocks a second one, even if the new one sets `many: true`. On a many-provider contract, the consumer lists linked provider ids with `GET /api/v1/modules/contracts/{contract}/providers` and picks one with `X-Togavsu-Contract-Provider` (a module id, never an address). Without that header, the earliest link by `created_at`, then `id`, is used.

When the consumer sent a viewer context, the provider gets a fresh context signed for it. The provider verifies or delegates it with its own bearer, and live links, roles, matter walls, and both modules' scopes still apply. Unlinking voids the forwarded context.

## Core-brokered contract events

A provider pushes events with `POST /api/v1/modules/contracts/{contract}/events` (`contracts:provide`). The core accepts two envelopes. Full schemas and examples are in [the contract definitions](../contracts/README.md).

The broadcast envelope carries `contract`, `event`, `event_id` (UUID), `occurred_at` (RFC 3339), and `data` (a JSON object). `contract` must match the route, and `event` can't use a core event namespace. Every enabled consumer that declares the contract, holds approved `contracts:call`, and has an admin-approved link gets the original fields and values through the signed retry queue. Store `event_id` per recipient and drop repeats for good.

The targeted envelope carries `id`, `contract`, `consumer_id`, `occurred_at`, `action`, and `payload`, and goes to the one linked consumer it names. Its action-prefix rules apply, and the action can't use a core event namespace either; picking a contract name with a core root doesn't get around that. `document.generated` is accepted only on `documents.generate.v1`, in this envelope.

Both kinds bind `X-Togavsu-Sender` to the provider that pushed them, through unlinking and retries ([sender binding](#every-delivery-names-its-sender-in-a-signed-header)). Neither the sender header nor payload data grants read access to core records.

## Payment plans contract

`payment.plans.v1` has no consumer module: the core is the consumer. A processor module that has the contract's setup (enabled, `payment_processor` declared, all five operations provided, `contracts:provide` and `payments:write` approved) runs the payment plans saved with it. The core calls the module's declared paths itself, signed with the module's webhook secret and the core's own sender (`X-Togavsu-Sender: core`, `X-Togavsu-Contract-Consumer: core`), with no context token, after it checks roles and walls. There's no contract link to make, and `callModuleContract` doesn't carry this contract.

The module pushes `plan.authorization_finished`, `plan.occurrence_paid` and `plan.occurrence_failed` in the broadcast envelope to `POST /api/v1/modules/contracts/payment.plans.v1/events`, with `contracts:provide` and `payments:write` on its bearer. The targeted envelope is refused. The core records the event in the same request and forwards it to no module: 204 once recorded or for a repeat `event_id`, 404 for an unknown `plan_id`, 403 when the plan is recorded with another module or the pushing module lacks its setup. See [Payment plans](../payments/payment-plans.md) for what each event records.

## Processor payment contract

`processor.payment.v1` lets a consumer start an operating payment before a matter exists. The [contract definitions](../contracts/README.md) cover the authorize and recover protocol.

Authorize and recover go through `callModuleContract` on REST or MCP. They need `payments:write` on the consumer's bearer, approval for both modules, and an admin-linked provider that declares operating payment processing. Receipts bind consumer, provider, amount, destination, and the digest of the original request. A pending or uncertain attempt can only recover; a final result replays with no time limit.

`intent_id` is the idempotency key for this contract. `Idempotency-Key` keeps its length limit but doesn't replay the HTTP response here: every repeat checks current scopes and links and reads the current result.

The core stores no hosted payment token and writes no matter, contact, or payment during authorize and recover. The consumer continues only after approval, with stable `Idempotency-Key` values on its core writes. The external processor must drop duplicate charges and recover results after a lost response.

Receipt audit rows use the entity id `module-processor/{consumer_module_id}/{intent_id}`. They add no card token, card data, or amount.

### Recording the receipt

The consumer can record an approved intent once, with no viewer, through [the record operation](../contracts/README.md#record-the-approved-receipt). `record` takes `ProcessorPaymentRecord` and returns `Payment` (200). It checks current `contracts:call`, `payments:write`, approvals, and the link, binds the new target, and stores the money fields atomically. It never calls the processor.

A replay returns the same payment. These are refused: a changed target, an unknown intent or another module's intent, a pending, declined, or trust receipt, and money fields in the request. The contract's operations are `authorize`, `recover`, and `record`; the [contract definitions](../contracts/README.md#processorpaymentv1) give each request and response.

<a id="core-update-2e-authenticated-delivery-sender"></a>
## Every delivery names its sender in a signed header

Every core-to-module event, contract call, and routed system mail carries `X-Togavsu-Sender`:

| Delivery | Sender |
|---|---|
| Contract event | the provider's module id |
| Contract call | the consumer's module id |
| Core event (grants included), system mail | `core` |

The header is separate from the payload. `module` in a core event still names the recipient, and payload `sender` or `provider_id` values are unverified claims.

A queued delivery's sender is read from `core.module_deliveries.created_by`, recorded when the push was accepted; an empty value means `core`. Retries keep that sender and body even after links change. Unlinking blocks new pushes and calls but never moves a queued delivery to another provider.

The v1 headers, `X-Togavsu-Timestamp` and `X-Togavsu-Signature`, are unchanged; [webhook signatures](conventions.md#webhook-signatures) covers them. The sender adds two more:

```text
X-Togavsu-Sender: <sender>
X-Togavsu-Sender-Signature: t=<unix>,v2=<hex>
```

`v2` is lowercase hex HMAC-SHA256, keyed with the recipient module's webhook secret, over `v2.<unix>.<sender>.<raw body>`: the literal `v2.` prefix, the same Unix seconds as the v1 headers, the sender, and the exact raw body with no trailing newline. `<sender>` is `core` or a module id matching `^[a-z0-9][a-z0-9-]{0,63}$`; it never contains a dot. Because v2 has its own header, a verifier that expects exactly `t=…,v1=…` in `X-Togavsu-Signature` keeps working.

### Verifying the sender

```go
sender, err := modulekit.VerifyWebhookSender(secret, request.Header, body, now, 0)
```

It returns a sender only when both the timestamped v1 signature and the v2 signature check out, comparing MACs in constant time. These fail:

- a missing or repeated sender or signature header
- an older signature with no sender binding
- a changed sender, body, or timestamp
- an empty secret
- an expired signature

A tolerance of zero means five minutes either way; a positive tolerance can only shorten that. `VerifyWebhookHeaders` doesn't check the sender. Never use an unverified sender to pick a provider, matter, or record. Store event ids and drop repeats across retries; each retry has a fresh timestamp and signature.

### Signing in tests

- `modulekit.SignWebhookSenderHeaders(secret, now, sender, body)` returns all four headers, or nil for an empty secret or an invalid or reserved module id.
- `modulekit.SignCoreWebhookHeaders(secret, now, body)` signs a synthetic core delivery. The production core uses that separate signer; a module delivery with `created_by` set to `core` is refused.
- In a `coretest.Serve` handler, `sender, body, err := coretest.ReadDelivery(m, request)` reads and verifies a delivery with the real deployment secret.
- `c.DeliverEvents()` runs the production queue and sender signer for contract events, core events, and retries.

## Calendar occupancy and busy

A module service principal with approved `calendar:read` can read firm-wide occupancy:

```text
GET /api/v1/calendar-events?view=occupancy&from_time=…&to_time=…
```

On MCP this is `listCalendarEvent`. It returns intervals for events on matters with no wall, events with no matter, and walled events with no assigned attendee. An event counts as assigned when it has at least one active attendee user; deactivated users don't count. Reactivating an attendee hides that walled interval on the next read. Removing a wall leaves unassigned intervals as they were and adds assigned ones on the next read. The installer's own wall membership grants nothing.

Each interval holds only `starts_at`, `ends_at`, and `all_day`; an id, title, matter, kind, attendee, video, or walled flag is never in it. Every live event gives its own interval, overlaps included, and an interval from a walled event looks exactly like any other, down to its order, paging, caching, and errors. The usual date range and paging limits apply. User, matter, and kind filters are refused, and a viewer can't use occupancy.

`view=busy&user_id=` needs an active user and returns `starts_at`, `ends_at`, and `all_day` across walls for events where that user is an attendee. Unassigned walled events show only on the service occupancy read. Ordinary event lists and gets keep every wall.

<a id="core-update-2i-calendar-video-metadata-and-linked-navigation"></a>
### Calendar events take an optional `video` object

Calendar create, update, get, and list (REST and MCP) take or return an optional `video`:

```json
{"requested":true,"provider":"phone-zoom","host_user_id":null,"provider_meeting_id":null}
```

- `requested` is required on create when `video` is an object.
- `provider` is null or a module id matching `^[a-z][a-z0-9-]{0,40}[a-z0-9]$` (2 to 42 ASCII characters).
- `host_user_id` is null or a core user's UUID. A new or changed host must be active; a host that was already set may stay after deactivation, and unrelated edits still save.
- `provider_meeting_id` is null or an opaque string of 200 characters or fewer. Setting it doesn't change `requested`.
- The join link goes in `location`.

On PATCH, `requested` is optional:

| PATCH sends | Effect |
|---|---|
| No `video` | The stored video stays. |
| `"video": null` | The whole object is cleared. |
| A `video` object | Only the fields it carries change. A null field clears that field; for `requested`, null means false. On an event with no video, the merge starts from false and nulls. |

Two writers changing different fields merge against the current row under the event's lock. A bad video field, including a malformed, missing, or newly assigned deactivated host, returns `validation` naming the field.

Staff and service principals with approved `calendar:write` use the normal calendar write and delegation rules. `video` is readable wherever the event is; occupancy and busy show none of it. `calendar_event.created` and `calendar_event.updated` keep their envelope and carry no `video`; fetch it with `getCalendarEvent`, where the event's wall applies.

The kit exposes `CalendarVideo`, `CalendarVideoPatch`, `CalendarOccupancyBlock`, and `CalendarBusyBlock`. In coretest, `c.CalendarOccupancy(moduleID, from, to)` calls the real service endpoint.

## Network approval

Manifest `network` entries declare exactly one of `host` or `host_setting`, a required `reason`, and an optional `required` (true by default). An absent `network` key means public internet access, the older default. `network: []` means none.

- A fixed `host` is a DNS name with an optional port (443 by default).
- A `host_setting` names a string setting in the same manifest and needs port 25, 465, 587, 143, 993, or 443. On 443 the setting may hold a bare host or an `https` URL with no port or port 443. On a mail port it holds a bare host, or `host:port` with the entry's port.

A `host_setting` entry allows only the currently saved host, through CONNECT, including private, CGNAT, and IPv6 ULA addresses. The core's own interface subnets and unsafe addresses stay refused. Only a firm admin acting directly can save a `host_setting` key, through Admin > Modules or the admin settings API. A module write to one returns 403 `forbidden` and is audited, even with an admin viewer and whatever the network permission's state. A request that mixes one of these keys with others saves nothing; other module settings write as usual. The approval and detail screens show the saved host; manifest defaults grant nothing. Proxy rules and validation are in the kit guide's [Network access](../modules/MODULE-KIT.md#network-access).

`GET /api/v1/modules/{module_id}` lists network decisions next to scope decisions in `permissions`. A network row has a `network` object and a decision key in `scope`, such as `network:api.example.com:443`, `network:*:0`, or `network-setting:imap_host:993`. Send that key to `POST /api/v1/modules/{module_id}/permissions` with `approve` or `decline`, the same as an API scope. These keys never go into an API token. New network entries in an update go through the same pending approval and rollback as scopes.

A blocked connection raises notification kind `module_egress_denied`: one notification per module per UTC day, updated once for each new host.

## Module reports and marketplace alerts

`POST /api/v1/modules/{module_id}/report` takes `{"reason":"..."}`. It needs an admin, `modules:write` on a bearer token, and session CSRF on a cookie write. The module must be an installed or disabled marketplace module. The core sends the module id, installed version, reason, and source `firm` to the marketplace and audits the report as `module.reported`. The caller gets the marketplace's JSON answer with HTTP 200.

The marketplace answer has `status` (`rescan_queued` or `received_protected`), a boolean `hidden`, and an optional `message`. A listing inside its 30-day clean-image protection records the report without being hidden again. The core also accepts `under_review` from older marketplaces.

The core checks the marketplace for alerts on installed modules. Each new alert goes to every active admin, by default as a notification and an email with the operator's note; each admin can turn either off in their notification settings. No alert turns off a module on its own.

| Alert | What happened |
|---|---|
| `flag` | The marketplace flagged the listing, or one version of it. The warning opens "We've been alerted that this item has problems." |
| `pull` | The listing was pulled. It can't be installed from the marketplace again; a firm that has it keeps it. A first malware hit also sends `pull` for that version while automatic verification runs. |
| `malware` | Verification confirmed the hit. The warning tells the admin to disable the module. |
| `restore` | Verification came back clean. It covers the whole listing and replaces pending pull notices; history stays available. |

## Testing against the core

`pkg/modulekit/coretest` is a composed test core for module repositories. It supplies Markdown renditions and a stand-in for the in-process converter. The kit guide's [Testing with coretest](../modules/MODULE-KIT.md#testing-with-coretest) shows a full test.

`modulekit.Accepts()` reports what the core you build against takes. The fields a module developer checks:

- `manifest_fields`: every manifest field path the core reads. `manifest_schema` is a digest of that list and changes whenever a field is added or removed.
- `scopes` and `scope_patterns`: the scopes a manifest can request. `forbidden_scopes` lists the ones a module may never request.
- `core_records`: the records `data` can extend. `core_relations` names their tables.
