# Marketplace beside the firm stack

The optional `marketplace` Compose profile starts `togavsu-marketplace` and
`togavsu-marketplace-scanner`. Only the marketplace joins the firm stack's default
network. Both services share a separate `marketplace_scanner` network; the scanner
joins only that network, with internet access for registry and database downloads. A normal
`docker compose up` does not start them. They expose 8090 and 8091 internally.
Neither service publishes a host port.

## Start

Configure SMTP in `deploy/marketplace/config.json` before starting. Email verification
is always required and needs SMTP; the committed deployment leaves `smtp_host` empty
and refuses to start until it is configured. Existing authors without verification records are
migrated as verified; newer unverified accounts stay unverified.

```sh
docker compose --profile marketplace up -d --build
```

The marketplace image runs the web service. The separate scanner image runs
ClamAV, freshclam, Trivy and crane as UID:GID 65532:65532. The marketplace itself
runs no scanning tools. The scanner image supports amd64 and arm64. Its Dockerfile
pins ClamAV and freshclam 1.4.6 from Debian bookworm-security, Trivy 0.77.0 and
crane 0.22.1. It verifies the published SHA-256 checksums before installation.
Update the versions and checksums together when upgrading the tools. Debian may
retire an old package revision from its mirrors, requiring a pin update.

Bootstrap writes two independent random tokens once, in separate volumes:

- `/marketsecrets/operator_token` authenticates the marketplace operator.
- `/scannersecrets/scanner_token` authenticates marketplace scan requests.

Each file is root:65532, mode 0640, in a directory with mode 0750. Bootstrap mounts
both volumes to write them. The marketplace mounts `marketsecrets` and
`scannersecrets` read-only; the scanner mounts only `scannersecrets` read-only.
The scanner cannot read the operator token or SMTP/Stripe credentials. The core,
supervisor and Caddy mount neither volume. Bootstrap moves an existing shared
scanner token into `scannersecrets`, preserves its value and removes the old copy.
Keep the operator token private from module authors.

Marketplace state lives in `marketdata` at `/var/lib/togavsu-marketplace`.
`scannerdb` holds ClamAV databases at `/var/lib/clamav`. `scannercache` holds the
Trivy database and analysis cache at `/var/cache/trivy`. Keep both scanner volumes
across restarts to avoid downloading the databases again. Scan files live under
`/tmp/togavsu-scanner/scan-*` and are removed after each request, including failures.
The scanner reads the exported image tar as an archive. It does not unpack that
tar into a directory.

On first start the scanner downloads its databases with `freshclam` and
`trivy image --download-db-only`. These downloads need internet access. They may
take several minutes. `GET /healthz` on scanner port 8091 returns 503 until both
databases are present, then 200. A failed update is logged. Existing databases
remain usable. Scans and updates share one mutex, so concurrent scans wait and
cannot use a database while the scanner updates it. The scanner retries database
updates every six hours by default.

The scanner answers authenticated `POST /v1/scan` requests synchronously. Send
`Authorization: Bearer <scanner_token>` and JSON with `package_base64`, `image`
(without a digest) and `digest` (`sha256:` plus 64 lower-case hex digits). Its
response contains `verdict`, `error`, `malware`, `vulnerabilities`, `secrets`,
`image` and `engine`. Vulnerabilities and secrets remain findings for the
marketplace policy to assess. A confirmed missing manifest or repository is reported as unavailable in `image`.
Registry authorization, network and server failures return verdict `error`.
A missing image rejects an upload. A missing image on a listed version flags it,
alerts firms and emails the operator and author. The version stays in rescan rotation.
The scanner scans every linux platform in an image index and labels its findings
with the platform. A tool failure or incomplete scan returns verdict `error`.

ClamAV defaults here are 2048M per file, 8192M aggregate scan size, one million
archive members and 64 levels of nesting. They allow a 2 GB decimal image archive.
ClamAV has a hard per-file ceiling just below 2 GiB regardless of settings. A larger
image or a decompression limit cannot receive a clean verdict. The scanner enables
`--alert-encrypted=yes` so encrypted archives flag the version with a warning. They do
not count as malware. It also enables `--alert-exceeds-max=yes` and treats `Heuristics.Limits` and limit warnings as
errors. Image exports stream through a disk size cap equal to the aggregate scan
size by default. An export over the cap is an error. Raise archive settings when needed, within the engine's limits.

Registry image hosts must be explicit public DNS names. Single-label names such as
`postgres`, `core` and `supervisor`, localhost and IP literals are refused. Every
resolved address must be public; mixed public/private DNS answers are refused.
The scanner and marketplace apply the same address classification as the core
module proxy, including metadata, CGNAT and IPv6 transition addresses.
The scanner API refuses loopback peers before reading requests, and its local
proxy accepts only CONNECT or absolute-form HTTP proxy requests.
The image runs no other listeners: ClamAV, freshclam, crane and Trivy run as
commands, without clamd, a freshclam daemon or a Trivy server.

For isolated tests/dev only, `allowed_insecure_registries` is an exact list of
registry host[:port] entries, default `[]`, in marketplace JSON. Configure the
scanner independently with `-allowed-insecure-registries` or the comma-separated
`ALLOWED_INSECURE_REGISTRIES` environment variable. Both must explicitly allow
the same test registry. Keep this list empty in deployment; no wildcard is accepted.

## Scanner settings

Set these environment variables on `togavsu-marketplace-scanner`, or pass the
matching command flags. Flags override environment values. No token value goes
in Compose or a config file.

| Environment | Flag | Default |
| --- | --- | --- |
| `LISTEN` | `-listen` | `:8091` |
| `ALLOWED_INSECURE_REGISTRIES` | `-allowed-insecure-registries` | Empty (tests/dev only) |
| `TOKEN_FILE` | `-token-file` | `/scannersecrets/scanner_token` |
| `WORK_DIR` | `-work-dir` | `/tmp/togavsu-scanner` |
| `CLAMAV_DB_DIR` | `-clamav-db` | `/var/lib/clamav` |
| `TRIVY_CACHE_DIR` | `-trivy-cache` | `/var/cache/trivy` |
| `DB_REFRESH_INTERVAL` | `-db-refresh-interval` | `6h` |
| `CLAMSCAN` | `-clamscan` | `clamscan` |
| `FRESHCLAM` | `-freshclam` | `freshclam` |
| `TRIVY` | `-trivy` | `trivy` |
| `CRANE` | `-crane` | `crane` |
| `CLAMAV_MAX_FILESIZE` | `-max-filesize` | `2048M` |
| `CLAMAV_MAX_SCANSIZE` | `-max-scansize` | `8192M` |
| `MAX_EXPORT_SIZE` | `-max-export-size` | ClamAV max scan size |
| `CLAMAV_MAX_FILES` | `-max-files` | `1000000` |
| `CLAMAV_MAX_RECURSION` | `-max-recursion` | `64` |

## Marketplace configuration

`deploy/marketplace/config.json` is mounted read-only at
`/etc/togavsu-marketplace/config.json`. The marketplace safety implementation owns
these fields. Set `scanner_url` to `http://togavsu-marketplace-scanner:8091` and
`scanner_token_file` to `/scannersecrets/scanner_token`, the same file the scanner
reads through `TOKEN_FILE`.

The committed public address is `https://marketplace.togavsu.com`. Exception mail
goes to `pnolan@nemolegal.com`. `fee_mode` stays `off`.

Behind Caddy, set `trusted_proxies` to the stack network's CIDR, for example
`["172.18.0.0/16"]` only if that is the actual stack network. Check it with
`docker network inspect <stack>_default`. Caddy must supply the client address as
the final `X-Forwarded-For` entry. Without this setting the service counts Caddy's
address for per-IP limits and the distinct-reporter count.

Mail delivery needs `smtp_host`, port 465 or 587, `mail_from` and `operator_email`.
Set `smtp_user` and `smtp_password_file` if the server requires authentication.
Failed messages stay in the operator outbox and retry after 1, 2, 4 minutes and so on,
capped at 60 minutes.

A malware hit pulls only that listing. It disappears from search and cannot be
installed from the marketplace. The hit record keeps the version, package digest,
image digest, findings and `engine.clamav_db` from the scan. The operator and author
get an email. The author keeps their account, signing keys and sessions. Firms with
the affected version installed get an immediate version-specific `pull` alert:
`Malware hit; pulled pending automatic verification`, delivered by the core through
its dashboard and email channels. Installed copies keep running.

The existing scan worker checks authenticated `GET /v1/database` for the ClamAV
database sequence. It waits for a higher sequence than the hit used. The scanner
already refreshes its databases on its normal schedule. The worker then rescans
the same package and pinned image. It also checks the database in that response.
The same ClamAV signature at the same location (where/path), on that version and
image, verifies the hit. A different detection starts a new pending hit and requires
its own verification after another database update. A generic malware verdict alone
cannot verify a hit. Verification automatically bans the author, revokes their
marketplace signing keys, ends their sessions and
pulls their other listings. Firms with the affected version installed get the
malware alert. The operator and author get the ban emails. No human check is needed.

A clean recheck clears a pending-only malware pull and emails the operator and author.
Existing flags and other reasons to keep the listing hidden still apply. Report
rescans must finish before a report-hidden listing returns. A listing-wide `restore`
alert supersedes pending pull notices and reaches firm admins through the core;
previous alerts stay in history. An error or incomplete image scan (unavailable
image, wrong digest, or no completed image scan) keeps the listing pulled and retries
with the existing scan backoff. Waiting for a newer database also backs off instead
of polling every worker tick. A scan of another
version cannot clear the hit.

Unban allows the author to sign in again. It does not restore keys or listings.
Every listing pulled by a verified-malware ban stays pulled permanently, including
the author's other listings without a verified hit and pending hits that later clear.
The saved listing marker survives restart and unban. Both the operator page and
restore API refuse these listings, as well as listings awaiting verification.
A manual operator ban keeps its existing behavior: after unban, its listings can
be restored individually. New listings created after unban are unaffected; the
author must register a new signing key because revoked keys stay revoked.

A report hides the listing and queues an automatic rescan unless the same image is
within 30 days of a clean report rescan. The API answers HTTP 202 with
`status: rescan_queued, hidden: true` or `status: received_protected, hidden: false`,
plus an optional message. Worse non-malware findings keep the hold and reports open;
automatic rescans continue until findings are no worse than the pre-report baseline.
A new upload or operator Restore cannot clear that hold. Report-only holds offer no
Restore action.

The safety settings and defaults are:

| Fields | Meaning and default |
| --- | --- |
| `public_url` | Public address used in emailed links. Set it to the deployed address. |
| `trusted_proxies` | CIDRs allowed to supply the final X-Forwarded-For entry. Default `[]`. |
| `smtp_host`, `smtp_port`, `smtp_user` | Mail server required for author email verification. Port 465 uses TLS; 587 uses STARTTLS. An empty host refuses startup. |
| `smtp_password_file`, `mail_from`, `operator_email` | SMTP password path, sender address and exception recipient. Set them for mail delivery. |
| `mail_retry_minutes`, `mail_retry_max_minutes` | Per-message retry backoff: `1` minute initially, capped at `60` minutes. |
| `author_fee_cents`, `author_fee_currency`, `author_fee_period` | One-time author registration: `2000`, `usd`, `once`. |
| `fee_mode` | `off` in the committed config. `dummy` uses a local test checkout. `stripe` enables payment. |
| `stripe_url` | `https://api.stripe.com`. |
| `stripe_secret_file`, `stripe_webhook_secret_file` | Secret file paths for Stripe payment and webhook verification. |
| `stripe_webhook_skew_seconds` | Webhook timestamp allowance: `300`. |
| `scanner_url`, `scanner_token_file` | Internal scanner URL and shared token path, as above. |
| `rescan_hours` | Periodic marketplace rescan interval: `24`. |
| `reject_severities`, `flag_severities`, `reject_secrets` | `['CRITICAL']`, `['HIGH']`, `true`. A malware hit pulls the listing pending an automatic recheck. |
| `report_threshold`, `report_window_days`, `reports_per_ip_per_day` | `3` distinct repeat IPs for a once-only operator email during the 30-day clean-rescan protection; `30` days between reports from one IP on one module, even after closure; `10` reports per IP per day. Report rescans that clear the findings close reports and lift the report hold; other pull reasons still apply. |
| `report_requests_per_minute` | `20` report requests per address per minute, counted separately from sign-in and registration. |
| `login_max_failures`, `login_lockout_minutes`, `ip_requests_per_minute` | `5` failed attempts, `15` minutes, `20` requests per IP per minute on protected public forms. |
| `email_token_hours` | Email verification lifetime: `48`. |

Point the Stripe webhook endpoint at `{public_url}/v1/stripe/webhook` and subscribe
only to `checkout.session.completed` and `checkout.session.async_payment_succeeded`.
Events from other products on the same Stripe account and other event types are
acknowledged and ignored. A banned author's paid checkout is recorded, the ban stays
in force, and the operator receives one email per event to decide on a refund in the Stripe dashboard.

Mount SMTP and Stripe credentials as Docker secrets under `/run/secrets/`, or
place files beside the operator token in `marketsecrets` with the same file
permissions. Set the corresponding `*_file` fields to those paths. Never put
credential values in JSON. Separate Docker secrets keep payment and mail
credentials out of the scanner container. Files in `marketsecrets` are visible only to the marketplace.

The marketplace does not sell or bill modules. Their providers do. The separate
one-time author registration fee and emails about authors, scan findings and
reports are marketplace safety features. Submissions pass an automatic gate;
there is no human approval step.

## Use with the core

1. Add the publishing author's public key under **Trusted local signing keys**. Plain
   http to `togavsu-marketplace` confers no marketplace key trust.
2. Set **Marketplace Address** (Settings → Modules) to
   `http://togavsu-marketplace:8090`.
3. On the same Docker network, publish with:

```sh
togavsu-module publish \
  -market http://togavsu-marketplace:8090 \
  -key signing.key -name "Your Name" -email you@example.com \
  -password-file password.txt module.signed.json
```

The author must verify their email, pay the registration fee when enabled, and
supply `network:` in the manifest. Uploads stay pending until the scan finishes.
See `marketplace/README.md` and `docs/modules/MODULE-KIT.md`.
