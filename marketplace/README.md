# Togavsu marketplace service

The marketplace lists signed modules. It checks the author's email, collects a one-time
registration fee when enabled, checks that a package would pass core install checks,
and sends it to a separate scanner before listing it. No human approves submissions.
An automatic scan is a safety check, not a warranty.

Module authors still sell and license their own modules. Togavsu does not sell modules,
collect module subscriptions, issue licenses, renew them, or refund module purchases.
The $20 author registration fee is separate from every module's price.

Build and run:

```sh
docker build -f marketplace/Dockerfile -t togavsu-marketplace .
go run ./marketplace/cmd/marketplace -config marketplace/config.example.json
```

The optional Compose `marketplace` profile runs this service and its scanner. See
`deploy/marketplace/README.md` for deployment. The service listens inside the stack on
8090. Keep its state directory on persistent storage. The scanner has its own internal
HTTP endpoint and never runs inside the marketplace process.

## Author accounts and the registration fee

An author signs up with a name, email, and password of at least 12 characters. Signup
queues a verification email. The link works once and expires after 48 hours by default.
Resending creates a fresh link and invalidates the old one. Authors must verify their
email before publishing. Authors created before verification was introduced
load as email verified; newer unverified accounts stay unverified. Fee status is unchanged.
Author email verification needs SMTP. An empty `smtp_host` refuses startup.

The default fee is 2000 USD cents, paid once per author. The committed config has
`fee_mode: "off"`, so no payment is required until the operator enables it. `dummy`
shows a local checkout page. It accepts only test card 4242424242424242 and contacts no
payment provider. `stripe` creates a one-time Stripe Checkout session. The author becomes
paid only after a signed `checkout.session.completed` or
`checkout.session.async_payment_succeeded` webhook matches the saved checkout,
Stripe session, author, paid amount, and currency. Opening the return URL never marks an
author paid. Webhook event IDs are stored so retries do not charge or grant access twice.
Configure the Stripe webhook endpoint at `{public_url}/v1/stripe/webhook` to send only
`checkout.session.completed` and `checkout.session.async_payment_succeeded`.
Events from other products on the same Stripe account and other event types are
acknowledged and ignored. A banned author's paid checkout is recorded without lifting
the ban; the operator receives one email per event to decide on a refund in the Stripe dashboard.

Five failed sign-ins lock an account for 15 minutes by default. A successful sign-in
resets the failure count. Unknown accounts, bad passwords, and locked accounts get the
same 401 answer. Banned accounts cannot sign in or sign up again with their email.

## Uploads, scans, and rescans

A package must be a core-compatible gzip tar archive with `togavsu-module.yaml`, plus
only the migration files the core permits. The marketplace keeps its existing Ed25519
signature, digest, ownership, metadata, price, and immutable-version checks. It also runs
`modulekit.CheckPackage`. The manifest must explicitly include `network`. Use
`network: []` when a module needs no outbound internet. A missing key returns validation
field `network`: `list the internet addresses the module connects to in network:`.
The shared manifest validator checks each network entry. Both the marketplace and
scanner require an explicit public DNS registry host, reject single-label hosts,
localhost and IP literals, and refuse the host if any resolved address is private or
special-use. `allowed_insecure_registries`, empty by default, is an exact host[:port]
override for tests/dev only; configure it independently on both services.

Register a public signing key and prove possession by signing the returned `proof_message`.
Upload the kit's signed package file unchanged. Its `digest`, `listing_id`, `version`, and
manifest metadata, when supplied, must match the package bytes. The old body with just
`package_base64`, `signature`, and `key_id` still works.

Uploads to pulled listings return HTTP 403 `listing_pulled` with the detail
"This listing is pulled; new versions can't be uploaded until it is restored."
This includes pending malware verification and permanent verified-malware pulls.
Banned authors remain refused with `author_banned`. Uploads during a report hold
remain allowed; their scans cannot clear that hold.

Accepted uploads return HTTP 202 with `{listing_id, version, scan_status: "pending"}`.
If a listing is pulled after an upload, its pending upload scan jobs stay queued and
are skipped while pulled; malware verification and other listings can still run.
An in-flight result cannot lift a pull or ban. After restore, pending uploads must
pass a fresh scan before listing or download; permanently pulled ones stay private.
Pending and rejected versions cannot be downloaded and do not appear in search, public
listing responses, or version histories. A pending update leaves the last cleared version
listed. Authors can read the private version-status endpoint to see status and reasons.

One scan worker processes one durable queue at a time through `POST {scanner_url}/v1/scan`,
with the bearer token from `scanner_token_file`. It sends `package_base64`, `image`, and
`digest`. A restart resumes queued work. Verdicts work as follows:

- A malware hit pulls only that listing pending automatic verification and emails the
  operator and author. The hit keeps the version, package and image digests, findings
  and scanner database version. Accounts, keys and sessions stay unchanged. Firms get
  a version-specific `pull` alert immediately, stating that verification is pending.
- A CRITICAL vulnerability or secret finding rejects a new version and emails the author.
  The operator does not receive ordinary rejection mail.
- An unavailable image, wrong digest, or exposed port other than `container.port` rejects
  the version and emails the author.
- A HIGH vulnerability flags the version. It is listed with a warning, generates a flag
  alert for firms, and emails the operator and author.
- A clean result passes the version.
- A failed scanner request or error verdict stays queued. After three consecutive failures
  on a version, the operator gets one email. Later ticks keep retrying.

Listed versions are rescanned every 24 hours by default. Old state files without
`scan_status` count as passed and are queued on the first rescan pass. New malware pulls
only that listing pending verification. A new reject-level vulnerability in an already listed
version raises a version flag and emails both parties. Image and secret rejections stay
unavailable. Firms decide what to do with installed modules. There is no remote disable.

## Reports, hidden listings, and bans

Anyone can report a module through the public API or its listing-page form. A report
needs a reason and can include a version and contact email. Unless the same image
is in its 30-day clean-report-rescan protection, it immediately hides the listing
from search and stops package downloads with HTTP 410 code `under_review`.
While the rescan is pending, its page says `Hidden while an automatic rescan runs after a report`.
After a worse result, the page explains that the last automatic rescan found new security issues
and the listing returns when a rescan clears them. Hiding sends no firm alert.

Outside that protection, each report queues a rescan and emails the operator the
module, version, reason, and contact. One report is allowed per client IP per module
every `report_window_days` (default 30), including reports already closed. The default
daily limit is ten reports per IP. The separate `report_requests_per_minute` setting
limits report requests to 20 per address per minute; sign-in traffic uses its own counter.

A clean report rescan closes those reports and restores the listing regardless of
report count. The operator gets `rescan clean; listing restored`. For 30 days after
that scan, reports on the same image digest, including a new version with that image,
are recorded without hiding it again. Three distinct IPs reporting again (the default
`report_threshold`) email the operator once during that period. A different image digest
gets no inherited protection. Worsened non-malware findings flag the version and keep
the listing hidden and reports open. Automatic report rescans continue on the configured
rescan cadence until findings are no worse than before the report, then close the reports
and restore the listing with current flag reasons. New uploads record their own scan
results but do not lift the report hold; the held versions' own report rescans must
clear it. Published versions are immutable and cannot be deleted or yanked by the
author. Removing a registry image leaves the report rescan incomplete and keeps the
hold and automatic retries. The operator email explains automatic recovery; no operator
action is required. Restore cannot end a report hold, close its reports, or change its
baselines and queued report rescans. It only lifts an eligible operator or ban pull;
a listing that is also report-held stays hidden until its report rescans clear it.
Report-only holds have no Restore button, and both Restore routes refuse them.
Malware pulls it pending automatic verification.

A failed report rescan stays queued and keeps the listing hidden. Retries back off
from one minute, doubling to a one-hour cap, and continue indefinitely. After three
failed attempts, the operator gets one notice that the listing is still hidden
because its scan cannot run. The retry schedule and notification survive restarts.

The existing worker checks authenticated `GET {scanner_url}/v1/database`. It waits for
an increased ClamAV database sequence before rescanning the hit's package and pinned
image. The scan response must also report a newer database. The same ClamAV signature at the same where/path location in the
same version and image verifies the hit and automatically bans the author. A different
detection starts a new pending hit and emails the operator and author again; the listing
stays pulled until that detection clears or returns after a further database update. A clean
recheck clears the pull, preserves existing flags and emails the operator and author.
When the listing is restored, a listing-wide `restore` alert supersedes the pending
pull notices. The core shows this clearance as the newest dashboard/history entry and
notifies admins through the usual alert channels; previous alerts remain as history.
Installed copies keep running throughout.
An error keeps the listing pulled and retries with the existing scan backoff. Scans
of other versions cannot clear the hit. No human check is needed.

A ban records a reason and time, pulls all the author's listings, revokes all their keys,
and drops all their sessions. The malware version emits a `malware` alert; the author's
other listings emit `pull`. Revoked keys disappear from `/v1/signing-keys` and cannot sign
new uploads. Unbanning permits sign-in again. It does not restore keys or pulled listings;
the author must register a new key. Every listing pulled by a verified-malware ban
is permanently marked in saved state and cannot be restored, including listings
without their own malware hit and pending hits that later clear. Unban never clears
that marker. New listings created after unban are unaffected. Pending-only pulls
still clear after a clean recheck. Listings pulled by a manual operator ban remain
restorable after unban; Restore also refuses while malware verification is pending.

The operator page shows reports, unsent mail, hidden listings, and banned authors.
Restore and unban forms use the same session and CSRF checks as flag and pull forms.
The listing report form also requires its CSRF token and cookie.

## Mail and persistence

Mail is saved in the same atomic state transaction as the action that creates it.
A separate sender loop drains the durable outbox. A failed send never fails a signup,
upload, report, or scan result, and never drops a message. Attempts and the last error
appear on the operator page. Delivery is at least once; a crash after SMTP accepts a
message but before state saves can result in a duplicate.

Configure `smtp_host` before starting; author email verification needs SMTP.
Set `public_url` before sending verification links. Set `operator_email`
for exception mail. SMTP port 465 uses implicit TLS. Port 587 requires STARTTLS. SMTP
passwords, Stripe secrets, scanner tokens, and the operator token are read from files,
never embedded in config. Mount them as Docker secrets or files beside the operator token
in `/marketsecrets`. The scanner token alone lives in `/scannersecrets`; only the
marketplace and scanner mount that volume. The scanner cannot read `marketsecrets`.
The deployment config points to `smtp_password`, `stripe_secret`,
and `stripe_webhook_secret` there. Create those files only for the services you enable.
Do not put secret values in the repository.

`data_dir` holds `state.json` and package files named by SHA-256. State writes use a synced
temporary file and atomic rename. Keep a backup of the entire directory. Old documents
load without a migration command. The command calls `Market.Start`; tests call
`ScanTick`, `RescanTick`, and `MailTick` directly with an injected clock and dependencies.

## API and pages

Public endpoints:

| Method | Path | Result |
| --- | --- | --- |
| POST | `/v1/authors` | `{name, email, password}`; creates an account and queues verification. |
| POST | `/v1/sessions` | `{email, password}` returns `{token}`. |
| GET | `/verify-email?token=` | Consumes a verification link and shows a confirmation page. |
| GET | `/v1/listings?q=` | Cleared, visible listings. Rendered provider price and disclaimer stay in `price_note`. |
| GET | `/v1/listings/{id}` | Cleared versions, with flags and pull state. Hidden listings remain readable. |
| GET | `/v1/listings/{id}/versions/{version}/package` | Signed package. Pending/rejected: 404. Hidden: 410 `under_review`. Pulled: 410 `yanked`. |
| GET | `/v1/signing-keys` | Verified keys that have not been revoked. |
| GET | `/v1/alerts?module_id=&since=` | Flag, pull, malware, and restore alerts. Repeat `module_id` to filter multiple modules. |
| POST | `/v1/reports` | `{module_id, version?, reason, contact_email?, source?}`; HTTP 202 with `hidden: true`, `status: rescan_queued`, or `hidden: false`, `status: received_protected` during clean-image protection. Source may be `firm` or `web`. |
| GET/POST | `/fee/{checkout_id}` | Checkout return page and local dummy payment form. |
| POST | `/v1/stripe/webhook` | Signed Stripe events; enabled only in Stripe mode. |
| GET | `/healthz` | Service HTTP health. This does not prove the scanner is healthy. |

Author endpoints require `Authorization: Bearer {token}`:

| Method | Path | Result |
| --- | --- | --- |
| GET | `/v1/authors/me` | `id`, `name`, `email`, `email_verified`, `fee_paid`, `banned`. |
| POST | `/v1/authors/me/verify-email` | Queues a new verification email if needed. |
| POST | `/v1/authors/me/fee` | Returns `{checkout_url}`. |
| GET/POST | `/v1/authors/me/keys` | List keys or register `{public_key_pem}`. |
| POST | `/v1/authors/me/keys/{key_id}/verify` | `{signature}` over `proof_message`. |
| POST | `/v1/authors/me/packages` | Signed package file and optional `price_note`; returns 202 pending. Requires verified email, applicable fee paid, and no ban. Refusal codes: `email_unverified`, `fee_unpaid`, `author_banned` (403). |
| GET | `/v1/authors/me/listings/{id}/versions/{version}` | Scan status, reasons, and error count for an owned version. |
| PATCH | `/v1/authors/me/listings/{id}/price` | Provider price and/or `sales_url`. Does not replace a package. |

The first upload takes the manifest's string or structured price
`{amount_cents, currency, interval, note}`; `interval` is `month` or `year`. `price_note`
is a fallback when the manifest has no price. Price edits preserve package bytes.

Operator API endpoints require the operator bearer token:

| Method | Path | Body |
| --- | --- | --- |
| POST | `/v1/operator/listings/{id}/flag` | `{note, version?}`. |
| POST | `/v1/operator/listings/{id}/pull` | `{note?}`. |
| POST | `/v1/operator/listings/{id}/restore` | Lifts an operator or ban pull unless permanently pulled by a verified-malware ban, awaiting malware verification, or its author is banned. Report holds remain untouched; report-only holds are refused. |
| POST | `/v1/operator/authors/{id}/unban` | Unbans an author; keys stay revoked. |

Pages are `/` (search), `/listings/{id}` (listing and report form), and `/operator`.
Forms post to `/listings/{id}/report`, `/operator/login`, `/operator/logout`,
`/operator/listings/{id}/flag`, `/operator/listings/{id}/pull`,
`/operator/listings/{id}/restore`, and `/operator/authors/{id}/unban`.

The IP request limit applies to signup, author sign-in, reports, the listing report form,
and operator sign-in. HTTP 429 uses code `rate_limited`. Normally the client IP comes
from `RemoteAddr`. Only a matching `trusted_proxies` CIDR permits X-Forwarded-For; the
last entry is used. Invalid forwarded addresses fall back to the peer address.

## Settings

Config is JSON. Omitted fields use `fixed.json`; unknown fields are refused except
the retired email verification switch, which is ignored with a startup log message.
The committed deployment config keeps fee collection off; email verification is always required.
Configure SMTP before starting it. All secret-file values
below are paths, never the secret contents.

| Setting | Default | Meaning |
| --- | --- | --- |
| `public_url` | empty | Public marketplace origin for email and checkout links. |
| `trusted_proxies` | `[]` | Proxy CIDRs allowed to supply the last X-Forwarded-For entry. |
| `allowed_insecure_registries` | `[]` | Exact registry host[:port] overrides for tests/dev only. |
| `smtp_host` | empty | Required SMTP server for author email verification. Empty refuses startup. |
| `smtp_port` | `587` | `465` for implicit TLS or `587` for required STARTTLS. |
| `smtp_user` | empty | SMTP authentication user. Empty skips authentication. |
| `smtp_password_file` | empty | SMTP password file. |
| `mail_from` | empty | Sender email address. Required when sending. |
| `operator_email` | empty | Recipient for exceptions and reports. |
| `author_fee_cents` | `2000` | One-time author fee. Zero disables the fee requirement. |
| `author_fee_currency` | `usd` | Three-letter currency. |
| `author_fee_period` | `once` | Only supported period. |
| `fee_mode` | `off` | `off`, `dummy`, or `stripe`. |
| `stripe_url` | `https://api.stripe.com` | Stripe API origin. Tests use a local fake. |
| `stripe_secret_file` | empty | Stripe API secret file. |
| `stripe_webhook_secret_file` | empty | Stripe webhook signing secret file. |
| `stripe_webhook_skew_seconds` | `300` | Allowed webhook timestamp difference. |
| `scanner_url` | `http://togavsu-marketplace-scanner:8091` | Internal scanner origin. |
| `scanner_token_file` | `/scannersecrets/scanner_token` | Shared scanner bearer token file, at least 32 bytes. |
| `rescan_hours` | `24` | Interval between scans of listed versions. |
| `reject_severities` | `["CRITICAL"]` | Vulnerability severities that reject a new upload. Use uppercase. |
| `flag_severities` | `["HIGH"]` | Vulnerability severities that list with a warning. |
| `reject_secrets` | `true` | Reject secret findings. |
| `report_threshold` | `3` | Distinct repeat reporter IPs that email the operator once during clean-rescan protection. |
| `report_window_days` | `30` | Per-IP, per-module duplicate-report window. |
| `reports_per_ip_per_day` | `10` | Report allowance in a rolling day. |
| `login_max_failures` | `5` | Failed sign-ins before account lockout. |
| `login_lockout_minutes` | `15` | Account lock duration. |
| `ip_requests_per_minute` | `20` | Combined per-address request allowance for author sign-in, registration and operator sign-in. |
| `report_requests_per_minute` | `20` | Separate per-address request allowance shared by the API and listing-page report routes. |
| `email_token_hours` | `48` | Verification link lifetime. |
| `listen` | `:8090` | HTTP listening address. Deployment config uses `0.0.0.0:8090`. |
| `data_dir` | `/var/lib/togavsu-marketplace` | Persistent state and packages. |
| `operator_token_file` | `/run/secrets/marketplace_operator_token` | Operator token, at least 32 bytes. Deployment config uses `/marketsecrets/operator_token`. |
| `secure_cookies` | `true` | Send browser cookies only over HTTPS. Local deployment config uses false. |
| `author_session_hours` | `12` | Author session lifetime. |
| `operator_session_minutes` | `60` | Operator browser session lifetime. |
| `read_header_timeout_seconds` | `10` | Existing HTTP request-header bound. |
| `max_json_bytes` | `65536` | Ordinary JSON body bound; uploads add the package allowance. |
| `min_operator_token_bytes` | `32` | Minimum operator token length. |
| `currency_code_length` | `3` | Provider listing price currency width. |
| `cents_per_major_unit` | `100` | Provider listing price display conversion. |
| `max_sales_url_runes` | `2048` | Maximum author sales-page URL length. |

## Tests

```sh
go test ./marketplace/... ./internal/marketplace
go vet ./...
```

Tests generate signing keys in memory and store test secrets only in temporary directories.
Scanner and Stripe requests use `httptest` servers. DNS and mail are injected. The test
HTTP helper refuses outside hosts. No test contacts Stripe, a registry, or an SMTP server.
Successful-upload tests also exercise the core's shared network-aware manifest validator.
