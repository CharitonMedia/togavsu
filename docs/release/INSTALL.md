# Installing and running Togavsu

This is the firm's install and operations guide for the Togavsu core (PRD sections 2, 6 and 12). The in-app user guide at /help covers every screen and admin tab; this page covers what happens outside the app: installing with Docker Desktop, first-run setup, updates, backups, restore and removal.

Status: the tagged, signed release is not published yet. Until it is, build the images from this repository's source on your computer. See [README.md](README.md) for what is still pending before the release.

## What you need

- A computer that stays on overnight (updates run in the update window, default 2:00 to 4:00 a.m.; backups run at 1:00 a.m. by default).
- Docker Desktop on Windows or macOS, or Docker Engine with the Compose plugin on Linux. Give Docker at least 4 CPUs, 8 GB of memory and 40 GB of disk; Doc Tender's readers and the editor build use most of that.
- Ports 80 and 443 free on the computer. Togavsu answers on one domain through its own reverse proxy (caddy).
- A domain name or IPv4 address for the firm's install, or `localhost` for a single computer. Public hostnames get an automatic public certificate; localhost, IP addresses and private names use a local certificate that browsers ask you to trust. IPv6 addresses are not accepted as the install address; use a hostname instead.

For a public certificate, point the domain's DNS at this computer and make ports 80 and 443 reach the install from the internet.

## Install

1. Until the signed release is published, build from source: `git clone https://github.com/CharitonMedia/togavsu` and `cd togavsu`. Once it is published, download `togavsu-install-<version>.zip` from the release page for your version and unzip it. It holds `compose.yaml` and the `deploy/` folder it needs, in a folder named `togavsu`.
2. Open a terminal in that folder.
3. Start the stack, naming the domain staff will use (leave it out for `localhost`):
   - macOS or Linux: `TOGAVSU_DOMAIN=togavsu.yourfirm.com docker compose up -d --wait && docker compose exec -T core /usr/local/bin/core setup-link`
   - Windows PowerShell: `$env:TOGAVSU_DOMAIN="togavsu.yourfirm.com"; docker compose up -d --wait; if ($LASTEXITCODE -eq 0) { docker compose exec -T core /usr/local/bin/core setup-link }`
4. The first start generates the database passwords, the supervisor's token and the field encryption key into Docker volumes. You edit no file and set no environment value other than the domain. A one-time `migrate` step migrates the database and locks the trust ledger and audit log so that the running app can only add to them; the core then seeds its reference rows on its own. Only that step and the supervisor can read the database administrator's password (the `adminsecrets` volume); the running core never can, and it refuses to start on a database whose ledgers are not locked.
5. Open the setup link printed by that command. The setup code is already filled in.

Nothing else is needed. If `docker compose up` stops with an error, run `docker compose ps -a` and `docker compose logs core supervisor` and see Troubleshooting below.

## First-run setup

Open the printed setup link. To print it again, run `docker compose exec core /usr/local/bin/core setup-link`. It includes the current code and refuses an installation that is already set up. Keep the link private until setup finishes. The page fills in the code and removes it from the address bar; it still checks the code when you submit.

The code changes whenever the core starts before setup is complete, after five wrong guesses from any source, or when you run `docker compose exec core /usr/local/bin/core setup-code`. Run `setup-link` again if your link stops working. Letter case, spaces and hyphens do not matter. The install log still prints the code. Guesses and setup-link query strings are not logged; the hash and encrypted code are deleted when setup finishes.

Caddy automatically uses public certificates for dotted hostnames other than IP addresses and private suffixes such as `.local`, `.lan`, `.home`, `.internal`, `.test` and `.localhost`. It uses its normal ACME issuers (Let's Encrypt with ZeroSSL fallback). To force a mode, set `TOGAVSU_TLS=internal` or `TOGAVSU_TLS=public` before starting Compose (`$env:TOGAVSU_TLS="internal"` in PowerShell); unset it or use `auto` to restore automatic selection. Forcing public mode does not make a private name eligible for a public certificate.

Existing installs receive the setup-code table through migration 1750, after batch2 migration 1700. A firm that already has its name and first admin keeps its completed setup; the upgrade does not print or require a setup code.

First-run setup asks for:

- the firm name and time zone,
- the first admin's name, email and password (at least 12 characters),
- the backup passphrase. Every backup archive is encrypted with it (AES-256), and restore asks for it. It also protects the key that unlocks saved passwords and API keys inside each backup, so anyone with a backup and its passphrase can read them. Write it down and keep it somewhere other than this computer: without it no backup can be restored.

Then it offers two-factor sign-in. You can skip it and sign in with your password, or scan the QR code with an authenticator app and enter the six-digit code. If you turn it on, save the recovery codes it shows once. Two-factor is optional for every role by default; an admin can require it under Administrative > Security.

After setup, follow Help & Training > Getting started > Admin, which walks through every admin tab. The two settings to do first are Administrative > Notifications and mail (SMTP, so trust flags, reminders, invoices and password resets can be emailed) and Administrative > AI and inference (a provider key, so Doc Tender starts processing files; until then it stores and lists every file and waits).

## Updates

Togavsu updates itself with no restart and no interruption:

- Each night in the update window the supervisor checks the registry for a newer core image, verifies its Cosign signature against the Togavsu release public key that ships in the supervisor image (`/usr/share/togavsu/cosign.pub`, the same file as `deploy/release/cosign.pub` in the repository), backs up the database, runs the migrations, starts the new core, waits for its health check, switches caddy to it and stops the old one. You install no key.
- Release signatures are made off GitHub by the Togavsu integration lead with a private key that is never stored on GitHub, and they are not written to the public Sigstore transparency log. That is why compose.yaml sets `COSIGN_VERIFY_FLAGS` to `--insecure-ignore-tlog=true`: it skips only the log lookup. The signature itself is always checked against the release key, and an unsigned image, or one signed by any other key, is refused.
- To check a release yourself: `cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-core:<version>` (and the same for `togavsu-supervisor` and `togavsu-laya`, Doc Tender's category model).
- A failed signature check, migration or health check stops the update and keeps the running version. The supervisor does not replay the pre-update backup on its own, so commits made after that snapshot are kept; if a migration failed, restore that backup by hand (Restore, below). Automatic rollback of a failed migration is pending (docs/platform/pending.md, AC-016).
- The failure notice for the admins is written to the supervisor's mail outbox (`mail-outbox.jsonl` in the supervisor data volume). Sending it through the firm's mail is pending (`PONYTAIL-DEBT.md`).
- Administrative > Updates sets the window and pauses updates. Starting an update now and the update history are in the API today (`POST` and `GET /api/v1/updates`, admin role or an `updates:admin` token); the dashboard buttons for them are pending. Updates never run outside the window unless an admin starts one.

The supervisor container itself, caddy and Postgres are updated by pulling the new release's `compose.yaml` and running `docker compose up -d --wait` again. That restarts those containers briefly; the core's data stays in its volumes.

### Module network limits on existing installs

An in-app core update can arrive before the installation's Compose configuration
and supervisor are updated. In that case the core starts and existing modules keep
their current access, but the module egress proxy stays off. Admins receive a
persistent notification that module network limits are off.

To turn the limits on, follow this order:

1. Pull the new release's `compose.yaml` and its matching `deploy/` files (from the
   install zip), keeping the existing Compose project and volumes.
2. Pull the release's images with `docker compose pull`. Verify the core,
   supervisor and `togavsu-laya` signatures using the Cosign command above before
   starting them.
   Local images built from source have no release signatures to verify.
3. Recreate the supervisor with `docker compose up -d --force-recreate supervisor`
   so it uses the new image and module network configuration.
4. Apply the rest of the new Compose configuration with
   `docker compose up -d --wait`. The core must be recreated on the modules network;
   restarting an old container does not add that network or its alias.

The core then reports `module_egress=enabled` at startup and removes the admin
warning. Future core updates use the updated supervisor's module network placement.

## Backups

- Automatic: a full backup every night (the database with every module schema, and the file bytes from every storage backend with backups on) and one before every update, kept 30 days on the local backup volume by default. Module data volumes are not in the archive yet (pending, docs/platform/pending.md).
- Administrative > Backups and logs sets the nightly backup time, the local retention, the log retention and the monthly test-restore day.
- Making a backup now, downloading one as one encrypted file, and adding destinations (a local or network path, S3-compatible storage, or SFTP) that receive a copy of every automatic backup with their own retention are in the API today: `/api/v1/backups` and `/api/v1/backup-destinations`, admin role or a `backups:admin` token, also on `/mcp`. The dashboard screens for them are pending.
- Every backup is checksummed when written and when copied. Once a month the supervisor test-restores the newest backup into a temporary database and compares record counts. A failure notice goes to the supervisor's mail outbox, as for updates.
- Keep at least one destination off this computer. A backup only on the computer's own disk does not survive losing the computer.

## Restore

Restore is the one operation that interrupts users. Tell them before you start: the dashboard warning, upload and destination picker for restore are pending (docs/platform/pending.md, AC-018), so restore runs through the API today, as an admin or with a `backups:admin` token.

1. Pick the backup: `GET /api/v1/backups` lists the ones this installation holds. For a downloaded file, send its bytes to `POST /api/v1/backup-uploads?backup_id=<the file name without .tgbk>`; the answer carries an `upload_token`.
2. `POST /api/v1/restores` with either `backup_id` or `upload_token`, and `passphrase`, the backup passphrase.
3. The supervisor checks the file, takes a safety backup of the current state, restores the database and the file bytes, and brings the core back with no manual step. Until the restored files are back in place, Togavsu shows a page saying it is finishing a restore and takes no work, so nothing done in that time can be lost. `GET /api/v1/restores/{restore_id}` shows its progress.

Module data volumes are not restored yet (pending).

To move Togavsu to a new computer: install it there (Install, steps 1 to 4), complete first-run setup with a throwaway admin, then restore the latest backup from the old computer. The restored firm's users, settings and files replace the throwaway setup.

A backup carries the key that unlocks the firm's saved secrets (the mail server password, AI provider keys, storage backend credentials, module secrets and two-factor sign-in), sealed with the backup passphrase. Restored on another computer, those secrets keep working with no extra step. A backup made before this was added does not carry it. Restoring one on another computer still completes, but those secrets cannot be opened there: the restore's status (`reenter` in `GET /api/v1/restores/{restore_id}`) and the restore notice list each one to enter again under Administrative, and users listed under two-factor sign-in set it up again. Make a fresh backup on the old computer before you move, so the move needs none of this.

## Removing Togavsu

`docker compose down` stops the stack and keeps every volume, so `docker compose up -d --wait` brings the same firm back. `docker compose down -v` deletes the database, the files, the backups on the local backup volume and the generated keys (the `appsecrets`, `adminsecrets` and `backupkey` volumes) for good; download a backup first, and keep the backup passphrase.

## Troubleshooting

- The browser warns about the certificate: localhost, IP addresses, private names and `TOGAVSU_TLS=internal` use Caddy's local CA. Trust that CA on staff computers. For a public domain, check DNS, incoming ports 80 and 443 and `docker compose logs caddy`; public mode obtains and renews the certificate automatically.
- `docker compose up` says port 80 or 443 is in use: stop the other web server on the computer, or run Togavsu on a computer of its own.
- The core keeps restarting: `docker compose logs core`. The core never prints passwords, keys or tokens. "refusing to serve: the append-only tables are not sealed" means the `migrate` step has not run or failed: `docker compose logs migrate`, then `docker compose up -d --wait` again.
- Report a problem from inside Togavsu with the sidebar's Report a problem link; the report goes to the firm's admins.
