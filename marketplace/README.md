# Togavsu marketplace service

Module authors publish signed packages here. Firms find them from inside Togavsu and install from here. Every upload is scanned for malware (ClamAV) and for vulnerabilities and leaked secrets (Trivy) before it's listed. No person reviews a package, and a clean scan isn't a warranty.

The author registration fee defaults to $20 (`author_fee_cents: 2000`), paid once. It's off until the operator sets `fee_mode`. Module prices are the author's business; each author sells and licenses their own modules outside the marketplace.

Listing a module doesn't install it anywhere. At install, a Togavsu admin at the firm approves or declines each permission the module asks for. It installs only once every required permission is approved.

Build the image:

```sh
docker build -f marketplace/Dockerfile -t togavsu-marketplace .
```

To run it from a checkout, give it an operator token of at least 32 bytes and a data directory it can write. The example config points both at system paths. Make a copy that points at your own:

```sh
mkdir -p ~/togavsu-market/data
openssl rand -hex 32 > ~/togavsu-market/operator_token
jq --arg dir ~/togavsu-market '.operator_token_file = $dir + "/operator_token" | .data_dir = $dir + "/data"' \
  marketplace/config.example.json > ~/togavsu-market/config.json
go run ./marketplace/cmd/marketplace -config ~/togavsu-market/config.json
```

It answers on port 8090. The example mail server, `smtp.example.invalid`, doesn't exist; mail waits in the outbox and retries. Uploads stay queued until a scanner answers at `scanner_url` with the token in `scanner_token_file`.

To run it beside a firm's stack, use the Compose `marketplace` profile, which starts this service and its scanner. See `deploy/marketplace/README.md`. The service listens on 8090 inside the stack. The scanner is a separate service with its own internal HTTP endpoint; no scanning tool runs inside the marketplace process.

## Author accounts

An author signs up with a name, an email address, and a password of at least 12 characters. Each email address and each author name can be used once.

Signup sends a verification email. The link works once and expires after 48 hours by default. Asking for a new one sends a fresh link and kills the old one. An author can't publish until the email is verified.

Verification needs mail. The service won't start without `smtp_host`, `mail_from`, and `operator_email`.

An account in `state.json` with no verification fields at all loads as verified. One with `email_verified: false` or an open verification link stays unverified. Fee status doesn't change either way.

Five failed sign-ins lock an account for 15 minutes by default. A good sign-in resets the count. An unknown account, a wrong password, and a locked account all get the same 401. A banned author gets 403 `author_banned` and can't sign up again with the same email.

## The registration fee

`fee_mode` has three values:

- `off`: no payment. This is the default and the committed deployment setting.
- `dummy`: a local checkout page for testing. It accepts only the test card 4242424242424242 and contacts no payment provider.
- `stripe`: a one-time Stripe Checkout session.

A fee is required only when `fee_mode` isn't `off` and `author_fee_cents` is above zero. Setting `author_fee_cents` to `0` turns the requirement off.

In Stripe mode, an author is marked paid only by a signed webhook for `checkout.session.completed` or `checkout.session.async_payment_succeeded`; the return page marks nothing. The event has to match the saved checkout, the Stripe session, the author, the amount, and the currency. The marketplace stores the event ID of each matched payment and ignores a retry of that event.

Point the Stripe webhook at `{public_url}/v1/stripe/webhook` and subscribe it to those two event types only. Events from other products on the same Stripe account, and other event types, get a success answer and are otherwise ignored.

If a banned author pays, the payment is recorded and the ban stays. The operator gets one email per event to decide whether to refund it in the Stripe dashboard.

## Uploading a package

First register a public signing key with `POST /v1/authors/me/keys`. The answer holds a `proof_message`. Sign it with the private key and send the signature to `POST /v1/authors/me/keys/{key_id}/verify`. Only verified keys can sign uploads.

Then upload the signed package file the module kit made, unchanged. If the body carries `digest`, `listing_id`, `version`, or manifest metadata, each must match the package bytes. A body with only `package_base64`, `signature`, and `key_id` is accepted too.

`togavsu-module publish` does all of this for you; see `deploy/marketplace/README.md`.

An upload is refused unless all of these hold:

- The package is a gzip tar with `togavsu-module.yaml` and only the migration files the core allows. It must pass `modulekit.CheckPackage`, the same check a firm's core runs at install.
- The Ed25519 signature, digest, ownership, metadata, and price are valid. A published version never changes.
- The manifest has a `network` key, even if it's empty. Use `network: []` for a module that never connects to the internet. A missing key fails with field `network` and the message `list the internet addresses the module connects to in network:`.
- The container image's registry host is a public DNS name. Single-label names such as `postgres`, `localhost`, and IP addresses are refused. So is a host whose DNS answer includes any private or special-use address. The scanner applies the same rule.

`allowed_insecure_registries` (empty by default) lists exact `host[:port]` registries to exempt, for tests and development only. Set it on the marketplace and the scanner separately.

A good upload answers HTTP 202 with `{listing_id, version, scan_status: "pending"}`.

Uploads to a pulled listing get HTTP 403 `listing_pulled`: "This listing is pulled; new versions can't be uploaded until it is restored." That includes a listing waiting on malware verification and one pulled for good. A banned author gets `author_banned`. Uploads to a listing hidden after a report are still accepted, but their scans can't end the report hold.

A pending or rejected version can't be downloaded. It doesn't show in search, in public listing answers, or in version history. While an update is pending, the last cleared version stays listed. The author can see status and reasons at `GET /v1/authors/me/listings/{id}/versions/{version}`.

## Scan results

One worker takes jobs from a saved queue, one at a time. It sends `package_base64`, `image`, and `digest` to `POST {scanner_url}/v1/scan` with the bearer token from `scanner_token_file`. A restart picks up where the queue left off.

What each result does to a new upload:

| Result | What happens |
| --- | --- |
| Malware | Only that listing is pulled while an automatic recheck runs (below). The operator and author get email. Firms with that version installed get a `pull` alert saying verification is pending. |
| CRITICAL vulnerability or a secret | The version is rejected. The author gets email; the operator doesn't. |
| Image missing, wrong digest, or a port open besides `container.port` | The version is rejected and the author gets email. |
| HIGH vulnerability | The version is listed with a warning. Firms get a `flag` alert. The operator and author get email. |
| Encrypted archive in the package or image | Same as HIGH. It doesn't count as malware. |
| Clean | The version is listed. |

A firm's core picks up these alerts at its next module check. That runs daily by default, and again whenever an admin opens the Modules and marketplace page.

A malware hit records the version, the package and image digests, the findings, and the ClamAV database version. The author's account, keys, and sessions don't change at that point.

A scan that fails or returns `error` stays queued and retries. The wait starts at one minute and doubles to a one-hour cap, and retries never stop. After three failures in a row on a new upload, the operator gets one email.

### Rescans

Listed versions are rescanned every 24 hours by default. A version with no scan status counts as passed and is queued on the first pass. Rejected versions aren't rescanned.

On a rescan, a finding never removes a version firms may be running. A CRITICAL vulnerability or a secret flags the version instead of rejecting it. When the finding is new, firms get a `flag` alert and the operator and author get email.

New malware pulls only that listing pending verification, the same as on upload.

A rescan that can't finish the image scan, such as when the image is gone from its registry, counts as a failure. Three failed rescans in a row flag the version as "Could not be rescanned" and send the same alert and emails. If the image is gone, the flag says so.

Firms decide what to do about installed modules. The marketplace can't turn a module off on a firm's computer.

## Malware verification

A malware hit isn't final until a newer ClamAV database sees it again. Scans of other versions can't clear it.

The worker checks `GET {scanner_url}/v1/database` until the ClamAV database sequence is higher than the one that found the hit. Then it rescans the same package and the same pinned image, and the scan answer must also report the newer database. While it waits, it checks again after the job's retry delay (one minute when nothing has failed), not on every worker tick.

- The same signature at the same location (where and path), in the same version and image, verifies the hit. The author is banned automatically (see below).
- A different detection starts a new pending hit. The operator and author get email again, and the listing stays pulled until that one clears or is verified after another database update.
- A clean recheck puts the listing back the way it was before the hit. An operator pull from before the hit stays, and so do existing flags and report holds. The operator and author get email. Firms get a listing-wide `restore` alert only when the listing ends up unpulled; the pending pull alert stays in their history.
- An error keeps the listing pulled and retries.

## Bans

The only thing that bans an author is verified malware. There's no operator ban button. A ban records the reason and time. All the author's listings are pulled, each signing key they registered is revoked, and their sessions end.

The version with the malware gets a `malware` alert. The author's other listings that weren't already pulled get `pull` alerts. Revoked keys drop out of `/v1/signing-keys` and can't sign uploads.

Every listing pulled by a verified-malware ban is marked in saved state and can never be restored. That includes the author's listings with no malware hit of their own and hits still pending that later clear. Unbanning doesn't remove the mark.

Unbanning lets the author sign in again. Keys and listings stay as they are; the author has to register a new key. New listings made after the unban aren't affected.

## Reports

Anyone can report a module through `POST /v1/reports` or the form on its listing page. A report needs a reason. It can name a version and a contact email. Reporting a pulled listing answers 410 `yanked`.

Unless clean-rescan protection applies (below), a report hides the listing at once. It drops out of search and its package downloads answer HTTP 410 `under_review`. Every listed version is queued for a rescan, and the operator gets an email with the module, version, reason, and contact. Hiding sends firms no alert.

While the rescan runs, the listing page says `Hidden while an automatic rescan runs after a report`. If the rescan comes back worse, the page says the last automatic rescan found new security issues and the listing returns when a rescan clears them.

How a report hold ends:

1. A rescan whose findings are no worse than before the report closes the reports and lifts the hold, however many reports came in. The operator gets `rescan clean; listing restored`.
2. A worse result (other than malware) flags the version and keeps the listing hidden with its reports open. It rescans again every `rescan_hours` until the findings are no worse than before the report.
3. A rescan that can't run keeps the listing hidden and retries with the one-minute-to-one-hour backoff, forever. After three failed tries the operator gets one notice that the listing is still hidden because its scan can't run.

Nothing else ends a report hold. An author can't delete or withdraw a published version, and pulling the image from the registry only makes the rescan fail, which keeps the hold, its retries, and its notices going through restarts.

### Clean-rescan protection

For 30 days after a clean report rescan, new reports on the same image digest are recorded without hiding the listing again. That covers a new version that ships the same image. A different image digest gets no protection. During those 30 days, if reports come from 3 distinct IPs (`report_threshold`), the operator gets one email.

### Report limits

- One report per IP address per module every 30 days (`report_window_days`). Closed reports count.
- Ten reports per IP address per rolling day (`reports_per_ip_per_day`).
- 20 report requests per address per minute (`report_requests_per_minute`), counted apart from sign-in traffic.

## Pull and restore

The operator can flag a version or pull a listing by hand. Restore lifts an operator pull. It refuses these listings:

- Pulled by a verified-malware ban
- With a verified malware hit
- Waiting on malware verification
- Owned by a banned author
- Not pulled

A listing that's both pulled and report-held stays hidden after Restore until its report rescans clear it.

The operator page at `/operator` shows reports, unsent mail, hidden and pulled listings, and banned authors. The Restore and Unban forms use the same session and CSRF checks as the flag and pull forms. The listing report form also needs its CSRF token and cookie.

## Mail

Each email is saved in the same atomic state write as the action that caused it. A separate loop sends the saved mail. A failed send stays queued; the signup, upload, report, or scan that queued it still goes through. Failed messages retry after 1, 2, 4 minutes and so on, up to 60 minutes (`mail_retry_minutes`, `mail_retry_max_minutes`). Attempts and the last error show on the operator page.

Delivery is at least once. If the service crashes after the SMTP server takes a message but before state is saved, that message can go out twice.

On `smtp_security` auto, port 465 uses TLS from the start and port 587 requires STARTTLS. Set `implicit_tls` when the server on 587 needs TLS from the start. `starttls` is refused on port 465, since a send there would wait on the server forever. No other port is accepted.

## Secrets

SMTP passwords, Stripe secrets, the scanner token, and the operator token are read from files. Config holds paths, never the secret values. Don't put secret values in the repository.

In the Compose deployment, the operator token is in `/marketsecrets` and the scanner token alone is in `/scannersecrets`. The bootstrap step writes both volumes. The marketplace mounts both read-only; the scanner mounts only `scannersecrets`. The deployment config points `smtp_password_file`, `stripe_secret_file`, and `stripe_webhook_secret_file` at files in `/marketsecrets`. Create only the files for services you turn on.

## Data

`data_dir` holds `state.json` and a `packages/` directory of package files named by SHA-256. State is written to a synced temporary file, then renamed into place. Back up the whole directory.

## API and pages

Public endpoints:

| Method | Path | Result |
| --- | --- | --- |
| POST | `/v1/authors` | `{name, email, password}`. Creates an account and sends the verification email. |
| POST | `/v1/sessions` | `{email, password}` returns `{token}`. |
| GET | `/verify-email?token=` | Uses a verification link and shows a confirmation page. |
| GET | `/v1/listings?q=` | Cleared, visible listings. The provider's price and disclaimer are in `price_note`. |
| GET | `/v1/listings/{id}` | Cleared versions, with flags and pull state. Hidden listings can still be read. |
| GET | `/v1/listings/{id}/versions/{version}/package` | The signed package. Pending or rejected: 404. Hidden: 410 `under_review`. Pulled: 410 `yanked`. |
| GET | `/v1/signing-keys` | Verified keys that aren't revoked. |
| GET | `/v1/alerts?module_id=&since=` | Flag, pull, malware, and restore alerts. Repeat `module_id` for several modules. `since` is an RFC 3339 time. |
| POST | `/v1/reports` | `{module_id, version?, reason, contact_email?, source?}`. `source` is `firm` or `web`. Answers 202 with `hidden: true` and `status: rescan_queued`, or, during clean-rescan protection, `hidden: false` and `status: received_protected`. |
| GET/POST | `/fee/{checkout_id}` | Checkout return page, and the payment form in dummy mode. |
| POST | `/v1/stripe/webhook` | Signed Stripe events. Used only in Stripe mode. |
| GET | `/healthz` | 204 when the web service is up. It says nothing about the scanner. |

Author endpoints need `Authorization: Bearer {token}`:

| Method | Path | Result |
| --- | --- | --- |
| GET | `/v1/authors/me` | `id`, `name`, `email`, `email_verified`, `fee_paid`, `banned`. |
| POST | `/v1/authors/me/verify-email` | Sends a new verification email if the address isn't verified yet. |
| POST | `/v1/authors/me/fee` | Returns `{checkout_url}`. Refused when the fee is off or already paid. |
| GET/POST | `/v1/authors/me/keys` | List keys, or register `{public_key_pem}`. |
| POST | `/v1/authors/me/keys/{key_id}/verify` | `{signature}` over `proof_message`. |
| POST | `/v1/authors/me/packages` | The signed package file, with an optional `price_note`. Answers 202 pending. Needs a verified email, the fee if one applies, and no ban; otherwise 403 `email_unverified`, `fee_unpaid`, or `author_banned`. |
| GET | `/v1/authors/me/listings/{id}/versions/{version}` | Scan status, reasons, and error count for a version you own. |
| PATCH | `/v1/authors/me/listings/{id}/price` | Change the provider price, `sales_url`, or both. The package doesn't change. |

The first upload takes its price from the manifest: a string, or `{amount_cents, currency, interval, note}` with `interval` set to `month` or `year`. `price_note` is used only when the manifest has no price.

Operator API endpoints need the operator bearer token:

| Method | Path | Body |
| --- | --- | --- |
| POST | `/v1/operator/listings/{id}/flag` | `{note, version?}` |
| POST | `/v1/operator/listings/{id}/pull` | `{note?}` |
| POST | `/v1/operator/listings/{id}/restore` | None. Lifts an operator pull; see Pull and restore for what it refuses. |
| POST | `/v1/operator/authors/{id}/unban` | None. Keys stay revoked. |

Pages: `/` (search), `/listings/{id}` (listing and report form), `/publish` (how an author publishes here; it names `public_url` in the publish command and mentions the author fee only when one is due), and `/operator`. Forms post to `/listings/{id}/report`, `/operator/login`, `/operator/logout`, `/operator/listings/{id}/flag`, `/operator/listings/{id}/pull`, `/operator/listings/{id}/restore`, and `/operator/authors/{id}/unban`.

Per-address limits cover signup, author sign-in, and operator sign-in (`ip_requests_per_minute`, 20 a minute together), plus the report routes (their own 20 a minute). Over the limit answers HTTP 429 `rate_limited`.

The client address is normally the connection's own address. A request from an address inside a `trusted_proxies` CIDR uses the last `X-Forwarded-For` entry instead. If that entry isn't a valid address, the connection's address is used.

## Settings

Config is JSON. Fields you leave out take the defaults in `fixed.json`. Unknown fields stop startup, except `require_email_verification`, which is ignored with a log line; email verification is always on. Every `*_file` value is a path, never the secret itself.

| Setting | Default | Meaning |
| --- | --- | --- |
| `public_url` | empty | Public marketplace address used in email and checkout links. |
| `trusted_proxies` | `[]` | Proxy CIDRs allowed to supply the last `X-Forwarded-For` entry. |
| `allowed_insecure_registries` | `[]` | Exact registry `host[:port]` exemptions, for tests and development only. |
| `smtp_host` | empty | SMTP server. Required; empty stops startup. |
| `smtp_port` | `587` | `465` (TLS) or `587` (STARTTLS). |
| `smtp_security` | `auto` | `auto` (by port), `starttls` or `implicit_tls`. |
| `smtp_user` | empty | SMTP user. Empty skips SMTP sign-in. |
| `smtp_password_file` | empty | SMTP password file. |
| `mail_from` | empty | Sender address. Required. |
| `operator_email` | empty | Gets reports and exception mail. Required. |
| `mail_retry_minutes` | `1` | First retry delay for a failed message. |
| `mail_retry_max_minutes` | `60` | Longest retry delay. |
| `author_fee_cents` | `2000` | One-time author fee in cents. `0` turns it off. |
| `author_fee_currency` | `usd` | Three-letter currency code. |
| `author_fee_period` | `once` | The only value allowed. |
| `fee_mode` | `off` | `off`, `dummy`, or `stripe`. |
| `stripe_url` | `https://api.stripe.com` | Stripe API address. Tests point it at a local fake. |
| `stripe_secret_file` | empty | Stripe API secret file. |
| `stripe_webhook_secret_file` | empty | Stripe webhook signing secret file. |
| `stripe_webhook_skew_seconds` | `300` | How far a webhook timestamp may be off. |
| `scanner_url` | `http://togavsu-marketplace-scanner:8091` | Internal scanner address. |
| `scanner_token_file` | `/scannersecrets/scanner_token` | Scanner bearer token file, at least 32 bytes. |
| `rescan_hours` | `24` | Time between rescans of listed versions. |
| `reject_severities` | `["CRITICAL"]` | Vulnerability severities that reject a new upload. Uppercase. |
| `flag_severities` | `["HIGH"]` | Vulnerability severities that list with a warning. |
| `reject_secrets` | `true` | Reject uploads with secret findings. |
| `report_threshold` | `3` | Distinct reporting IPs that trigger one operator email during clean-rescan protection. |
| `report_window_days` | `30` | One report per IP per module in this window. |
| `reports_per_ip_per_day` | `10` | Reports allowed per IP in a rolling day. |
| `login_max_failures` | `5` | Failed sign-ins before lockout. |
| `login_lockout_minutes` | `15` | How long a lockout lasts. |
| `ip_requests_per_minute` | `20` | Per-address requests a minute, shared by author sign-in, signup, and operator sign-in. |
| `report_requests_per_minute` | `20` | Per-address report requests a minute, shared by the API and the listing-page form. |
| `email_token_hours` | `48` | Verification link lifetime. |
| `listen` | `:8090` | HTTP listen address. The deployment config uses `0.0.0.0:8090`. |
| `data_dir` | `/var/lib/togavsu-marketplace` | State and package files. |
| `operator_token_file` | `/run/secrets/marketplace_operator_token` | Operator token, at least 32 bytes. The deployment config uses `/marketsecrets/operator_token`. |
| `secure_cookies` | `true` | Send browser cookies over HTTPS only. The deployment config sets `false`. |
| `author_session_hours` | `12` | Author session lifetime. |
| `operator_session_minutes` | `60` | Operator browser session lifetime. |
| `read_header_timeout_seconds` | `10` | Time limit for a client to send request headers. |
| `max_json_bytes` | `65536` | Largest ordinary JSON body. Uploads get the package allowance on top. |
| `min_operator_token_bytes` | `32` | Shortest operator token accepted. |
| `currency_code_length` | `3` | Currency code length for provider listing prices. |
| `cents_per_major_unit` | `100` | Converts provider listing prices for display. |
| `max_sales_url_runes` | `2048` | Longest author sales-page URL. |

## Tests

```sh
go test ./marketplace/... ./internal/marketplace
go vet ./...
```

Tests make signing keys in memory and keep test secrets in temporary directories. Scanner and Stripe calls go to `httptest` servers; DNS and mail are injected, and the test HTTP helper refuses outside hosts. No test contacts Stripe, a registry, or an SMTP server. Upload tests run the same network-aware manifest check the core uses. The `go run` command starts the background loops with `Market.Start`; tests drive `ScanTick`, `RescanTick`, and `MailTick` directly with an injected clock.
