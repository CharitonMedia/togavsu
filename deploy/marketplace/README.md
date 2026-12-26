# Running the marketplace beside a firm's stack

The Compose `marketplace` profile adds two containers: `togavsu-marketplace` on port 8090 and `togavsu-marketplace-scanner` on port 8091. Neither port is published on the host. A plain `docker compose up` doesn't start them.

The marketplace joins the firm stack's default network and a separate `marketplace_scanner` network. The scanner joins only `marketplace_scanner`, which has internet access for pulling images and downloading scanner databases.

What the service does, its API, and every setting are in `marketplace/README.md`. This page covers deployment.

## Before the first start

The committed `deploy/marketplace/config.json` won't start as is. Email verification is always on and needs mail, and the file leaves `smtp_host` and `mail_from` empty. Set both, and check `operator_email`, before you start it.

```sh
docker compose --profile marketplace up -d --build
```

## Tokens

The bootstrap step writes two random tokens once, each in its own volume:

- `/marketsecrets/operator_token` lets the operator sign in to the marketplace.
- `/scannersecrets/scanner_token` lets the marketplace call the scanner.

Each file is owned by root, group 65532, mode 0640, in a directory with mode 0750. The marketplace mounts both volumes read-only. The scanner mounts only `scannersecrets`, read-only. It can't read the operator token or the SMTP and Stripe credentials. The core, the supervisor, and Caddy mount neither volume.

If `marketsecrets` holds a `scanner_token` and `scannersecrets` doesn't, bootstrap copies it across unchanged. Bootstrap then deletes `marketsecrets/scanner_token`.

Keep the operator token away from module authors.

## SMTP and Stripe credentials

The committed config reads them from these files:

- `/marketsecrets/smtp_password`
- `/marketsecrets/stripe_secret`
- `/marketsecrets/stripe_webhook_secret`

Put each file in the `marketsecrets` volume with the same owner and mode as the operator token. Create only the ones you use. You can mount Docker secrets instead and point `smtp_password_file`, `stripe_secret_file`, and `stripe_webhook_secret_file` at them. Never put a credential value in the JSON.

## Volumes

| Volume | Mounted at | Holds |
| --- | --- | --- |
| `marketdata` | `/var/lib/togavsu-marketplace` | Marketplace state and package files. Back it up. |
| `scannerdb` | `/var/lib/clamav` | ClamAV databases. |
| `scannercache` | `/var/cache/trivy` | Trivy database and analysis cache. |

Keep `scannerdb` and `scannercache` across restarts. Without them the scanner downloads its databases again.

Each scan works in `/tmp/togavsu-scanner/scan-*` and deletes it when the request ends, even on failure. The scanner reads an exported image tar as an archive and never unpacks it to a directory.

## The scanner

The scanner image runs ClamAV, freshclam, Trivy, and crane as UID:GID 65532:65532. The marketplace image runs none of them. Both amd64 and arm64 are supported.

The Dockerfile pins ClamAV and freshclam 1.5.5 from Ubuntu 26.04's security updates (resolute-security) and checks both packages against their published SHA-256 before installing. It compiles Trivy 0.77.0 and crane 0.22.1 from their release source archives, each checked against its pinned SHA-256. To upgrade a tool, change its version and checksum together. Ubuntu's mirrors keep only the newest revision of a package; when a security update replaces the pinned one, the pin has to be updated before the image builds.

On first start the scanner downloads its databases with `freshclam` and `trivy image --download-db-only`. That needs internet access and can take several minutes. `GET /healthz` on port 8091 answers 503 until both databases are there, then 200.

The scanner tries to update its databases every six hours by default. A failed update is logged, and the existing databases keep working. Scans and updates take turns on one lock: a scan never runs against a database mid-update.

ClamAV, freshclam, crane, and Trivy run only as commands. The scanner listens on its API port, which refuses requests from loopback addresses before reading them. During a scan it also opens a proxy on 127.0.0.1 for crane and Trivy; that proxy applies the registry rules below and accepts only CONNECT requests and absolute-form HTTP proxy requests.

### Scan API

The marketplace calls `POST /v1/scan` with `Authorization: Bearer <scanner_token>` and this JSON:

- `package_base64`
- `image`, without a digest
- `digest`: `sha256:` and 64 lowercase hex digits

The scanner answers when the scan is done. The answer has `verdict`, `error`, `encrypted`, `malware`, `vulnerabilities`, `secrets`, `image`, and `engine`. Encrypted archives, vulnerabilities, and secrets are findings; the marketplace decides what they mean.

A registry that confirms the manifest or repository doesn't exist is reported as unavailable in `image`. Registry sign-in errors, network errors, and server errors return verdict `error`. So does a tool failure or an incomplete scan. The scanner scans every Linux platform in an image index and labels each finding with its platform.

`GET /v1/database`, with the same token, reports the ClamAV database version. The marketplace uses it to time malware rechecks.

### ClamAV limits

The defaults are 2048M per file, 8192M total scan size, one million archive members, and 64 levels of nesting. That allows a 2 GB (decimal) image archive. ClamAV can't scan a single file of 2 GiB or more, whatever the settings say. A larger image, or one that trips a decompression limit, can't get a clean verdict.

The scanner runs `clamscan` with `--alert-encrypted=yes`. An encrypted archive flags the version with a warning; it doesn't count as malware. It also runs with `--alert-exceeds-max=yes` and treats `Heuristics.Limits` and other limit warnings as errors. `--max-scantime=0` turns off clamscan's 2-minute limit on one scan, which a large image can't finish in.

Image exports stream to disk under a size cap, which defaults to the total scan size. An export over the cap is an error. Raise the archive settings when you need to, within ClamAV's limits.

### Registry hosts

An image's registry host must be a public DNS name. Single-label names such as `postgres`, `core`, and `supervisor` are refused, as are localhost and IP addresses. Every address the name resolves to must be public; an answer that mixes public and private addresses is refused. The scanner and the marketplace use the same address rules as the core's module proxy, which also block cloud metadata, CGNAT, and IPv6 transition addresses.

For an isolated test or development setup only, you can exempt exact registries. In the marketplace JSON, set `allowed_insecure_registries` to a list of `host[:port]` entries; the default is `[]`. On the scanner, set `-allowed-insecure-registries` or `ALLOWED_INSECURE_REGISTRIES` to a comma-separated list. Both have to allow the same registry. Wildcards aren't accepted. Keep both empty in a real deployment.

### Scanner settings

Set these environment variables on `togavsu-marketplace-scanner`, or pass the matching flags. A flag wins over its environment variable. Token values never go in Compose or a config file.

| Environment | Flag | Default |
| --- | --- | --- |
| `LISTEN` | `-listen` | `:8091` |
| `ALLOWED_INSECURE_REGISTRIES` | `-allowed-insecure-registries` | Empty (tests and development only) |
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

`deploy/marketplace/config.json` is mounted read-only at `/etc/togavsu-marketplace/config.json`. It sets `scanner_url` to `http://togavsu-marketplace-scanner:8091` and `scanner_token_file` to `/scannersecrets/scanner_token`, the same file the scanner reads through `TOKEN_FILE`.

The committed values:

- `public_url` is `https://marketplace.togavsu.com`. Change it to your own address; email links use it.
- `operator_email` is `pnolan@nemolegal.com`. Exception mail and reports go there. Change it to your own address.
- `fee_mode` is `off`. The fee settings are `2000`, `usd`, and `once`: with `stripe` on, each author pays $20 one time. `dummy` runs a test checkout that takes no money.
- `secure_cookies` is `false`, and `listen` is `0.0.0.0:8090`.

Mail needs `smtp_host`, port 465 or 587, `mail_from`, and `operator_email`. Add `smtp_user` and `smtp_password_file` if your server needs a sign-in. With `smtp_security` on its default, `auto`, port 465 uses TLS from the start and 587 requires STARTTLS. Port 465 needs TLS from the start, so use `auto` or `implicit_tls` there; the service refuses `starttls` on 465 and won't start. Set `implicit_tls` if your server on 587 needs TLS from the start. Failed messages stay in the operator outbox and retry after 1, 2, 4 minutes and so on, capped at 60 (`mail_retry_minutes: 1`, `mail_retry_max_minutes: 60`).

The safety defaults in the committed file:

| Fields | Values |
| --- | --- |
| `rescan_hours` | `24` |
| `reject_severities`, `flag_severities`, `reject_secrets` | `["CRITICAL"]`, `["HIGH"]`, `true` |
| `report_threshold` | `3` distinct reporting IPs during the 30-day clean-rescan protection trigger one operator email |
| `report_window_days` | `30` days between reports from one IP on one module, closed reports included |
| `reports_per_ip_per_day` | `10` |
| `login_max_failures`, `login_lockout_minutes` | `5` failures, `15` minutes |
| `ip_requests_per_minute` | `20` per address, shared by author sign-in, signup, and operator sign-in |
| `report_requests_per_minute` | `20` per address, not in the file; the built-in default applies |
| `email_token_hours` | `48` |
| `stripe_url`, `stripe_webhook_skew_seconds` | `https://api.stripe.com`, `300` |
| `trusted_proxies` | `[]` |

### Behind a proxy

The shipped Caddy config doesn't route to the marketplace. If you put it behind Caddy or another proxy, set `trusted_proxies` to the CIDR the proxy connects from, such as `["172.18.0.0/16"]`, but only if that is your stack network. Check with `docker network inspect togavsu_default`. The proxy has to put the client's address last in `X-Forwarded-For`.

Without this setting, every request looks like it came from the proxy. Per-address limits then count all traffic as one address, and so does the distinct-reporter count.

### Stripe

Point the Stripe webhook at `{public_url}/v1/stripe/webhook` and subscribe it only to `checkout.session.completed` and `checkout.session.async_payment_succeeded`. Other event types, and events from other products on the same Stripe account, are acknowledged and ignored. If a banned author pays, the payment is recorded, the ban stays, and the operator gets one email per event to decide on a refund in the Stripe dashboard.

## Malware, bans, and reports

`marketplace/README.md` has the full rules. The short version for an operator:

- A malware hit pulls only that listing. It drops out of search and can't be installed from the marketplace. Firms with that version get a `pull` alert, `Malware hit; pulled pending automatic verification`, at their next module check (daily by default). The core lists it under **Marketplace alerts** and tells each admin in the app or by email, as that admin's notification settings say. Installed copies keep running.
- The hit is checked again once the scanner has a newer ClamAV database. The scanner refreshes its databases every six hours; while a hit waits, the marketplace asks for the newer version once a minute, backing off only after a failed check. The same signature at the same place verifies it and bans the author: listings pulled, signing keys revoked, sessions ended. A generic malware verdict alone never verifies a hit. A clean recheck clears a pull that came only from the hit, and firms get a `restore` alert.
- A listing pulled by a verified-malware ban stays pulled for good, through restarts and unbans. The operator page and the restore API both refuse it, and they refuse a listing still waiting on verification.
- Unban lets the author sign in again. Keys and listings stay as they are; the author registers a new key for new listings.
- A report hides the listing and queues an automatic rescan, unless the same image had a clean report rescan in the last 30 days. The API answers HTTP 202 with `status: rescan_queued, hidden: true` or `status: received_protected, hidden: false`, plus an optional message. Only a rescan with findings no worse than before the report lifts the hold. A new upload or Restore can't, and a listing with only a report hold has no Restore button.

## Use with the core

1. In Togavsu, open **Administrative > Modules and marketplace**. Add the publishing author's public key under **Trusted signing keys**. Over plain http, `togavsu-marketplace` can't vouch for any key; the firm has to trust it.
2. On the same page, set **Marketplace address** to `http://togavsu-marketplace:8090`.
3. Publish. The name `togavsu-marketplace` resolves only inside a container on the stack's `togavsu_default` network, so run `togavsu-module` in one. Run this from the directory that holds `signing.key`, `password.txt`, and the signed package, with `/path/to/togavsu` changed to your Togavsu checkout. The first command tags the marketplace image's build stage, which is Ubuntu 26.04 with the pinned Go release and the checkout at `/src`:

```sh
docker build --target build -f /path/to/togavsu/marketplace/Dockerfile -t togavsu-go /path/to/togavsu
docker run --rm --network togavsu_default -v "$PWD":/work togavsu-go \
  go -C /src run ./cmd/togavsu-module publish \
  -market http://togavsu-marketplace:8090 \
  -key /work/signing.key -name "Your Name" -email you@example.com \
  -password-file /work/password.txt /work/module.signed.json
```

The author has to verify their email, pay the registration fee if it's on, and include `network:` in the manifest. Each upload stays pending until its scan finishes. See also `docs/modules/MODULE-KIT.md`.
