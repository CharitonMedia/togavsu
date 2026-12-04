---
name: togavsu-setup
description: Install and set up Togavsu, the law practice management system, for a firm on Windows or Linux with Docker. Use when someone asks to install, set up, deploy or configure Togavsu, or to finish its first-run setup, modules, mail, AI provider or backups.
---

# Install and set up Togavsu

This skill takes a firm from an empty computer to a working Togavsu install: Docker, the signed release, first-run setup, modules, mail, the AI provider, a checked backup and a short report. Read [reference/api.md](reference/api.md) before the first API call. The install guide, [docs/release/INSTALL.md](../../docs/release/INSTALL.md) in the Togavsu repository, has the operating detail this skill leans on.

## Rules that never bend

- Never make up a password, passphrase or key. Ask the person for every one. A password is at least 12 characters.
- Tell the person to write the backup passphrase down and keep it off this computer. Without it no backup can be restored.
- Never turn on Sign In Without a Password (`security.password_optional`). Never run `core setup-test-install` or `core load-sample-firm`; they are for throwaway demo installs only.
- If a signature check fails, stop. Start nothing, and tell the person which image failed.
- Never print, log or save a password, passphrase, API key, setup code or token. Keep them in shell variables for the one call that needs them, then clear the variables. Don't put them in files, in `.env` or in your report.
- Use the API with an admin token for every setting it covers. Open the browser only for the steps marked below.
- Get the person's yes before you install software on their computer, open a firewall port, or approve a module's permissions.
- Don't edit an existing `.env` file. Create one only when none exists.

## 1. Ask first, then work

Ask these questions in one message before you start, and note the answers:

1. Which computer is this, and does it stay on overnight? (Backups run at 1:00 a.m. and updates between 2:00 and 4:00 a.m.)
2. The address staff will use: `localhost` for this computer only, the computer's LAN IP address, or a domain such as `togavsu.yourfirm.com`. A public domain needs DNS pointed at this computer and ports 80 and 443 reachable from the internet; it then gets a public certificate on its own.
3. The firm's name and time zone (an IANA name such as `America/Chicago`).
4. The first admin's name and email.
5. How to handle the admin password and the backup passphrase:
   - A (recommended): the person types both into the setup page in their own browser, then makes an API token for you there.
   - B: the person tells you both, and you finish setup through the API.
6. Which modules to install. List the ones in step 7 and let them pick; "all" is fine.
7. Mail: SMTP host, port, user name, the From address, whether the server uses STARTTLS, and an address to send a test message to. The SMTP password is a secret; ask for it when you set it.
8. AI: the provider (Anthropic, OpenAI, an OpenAI-compatible endpoint with its URL, or a local endpoint with its URL), and which strong and fast models to use. The API key is a secret; ask for it when you set it.

If they don't have an answer for mail or AI yet, finish the rest and list what's left in the report.

## 2. Check the computer

Togavsu needs 4 CPUs, 8 GB of memory and 40 GB of free disk for Docker, and ports 80 and 443 free.

Linux:

```sh
uname -sm; nproc; free -g; df -h .
ss -ltnp '( sport = :80 or sport = :443 )'
```

Windows PowerShell:

```powershell
Get-ComputerInfo -Property OsName,CsNumberOfLogicalProcessors,CsTotalPhysicalMemory
Get-PSDrive -PSProvider FileSystem | Select-Object Name,Free
Get-NetTCPConnection -State Listen -LocalPort 80,443 -ErrorAction SilentlyContinue
```

If something is listening on 80 or 443, tell the person what it is and stop until they free the port. macOS works for testing but isn't supported for a firm.

## 3. Install Docker

Check first: `docker version` and `docker compose version`. If both answer, skip to step 4.

- Windows: Docker Desktop with the WSL 2 backend. With the person's yes, run `winget install -e --id Docker.DockerDesktop`, then have them start Docker Desktop once and accept its terms themselves. Under Settings > Resources, give it at least 4 CPUs, 8 GB of memory and 40 GB of disk.
- Linux: Docker Engine with the Compose plugin from Docker's own packages for the distribution (docs.docker.com/engine/install). With the person's yes, install it with `sudo`, then `sudo systemctl enable --now docker`. Add the person's user to the `docker` group only if they ask.

Run `docker run --rm hello-world` to prove it works.

## 4. Get the release and check its signatures

Make a folder for the install (for example `~/togavsu` or `C:\togavsu`) and work in it.

Find the newest published release:

```sh
curl -fsSL https://api.github.com/repos/CharitonMedia/togavsu/releases | jq -r '[.[] | select(.draft == false)][0] | .tag_name, (.assets[].name)'
```

With a release (tag `$TAG`):

1. Get that release's files: `git clone --depth 1 --branch "$TAG" https://github.com/CharitonMedia/togavsu .` (or download and unpack the tag's source zip on Windows). If the release lists a `compose.yaml` asset, download it over the cloned one.
2. List the images it will run: `docker compose config --images`. The core and supervisor must be `ghcr.io/charitonmedia/togavsu-core:<version>` and `ghcr.io/charitonmedia/togavsu-supervisor:<version>`. If either is `togavsu-core:local` or `togavsu-supervisor:local`, this compose file builds from source; say so and follow the source route below.
3. Verify both signatures with the release key in `deploy/release/cosign.pub`. Cosign runs in Docker, so there is nothing to install:

   ```sh
   for img in togavsu-core togavsu-supervisor; do
     docker run --rm -v "$PWD/deploy/release/cosign.pub:/cosign.pub:ro" \
       ghcr.io/sigstore/cosign/cosign:v2.4.1 verify --key /cosign.pub --insecure-ignore-tlog=true \
       "ghcr.io/charitonmedia/$img:$VERSION" || { echo "SIGNATURE CHECK FAILED: $img"; exit 1; }
   done
   ```

   In PowerShell, use `"${PWD}\deploy\release\cosign.pub:/cosign.pub:ro"` for the volume and check `$LASTEXITCODE` after each run. `--insecure-ignore-tlog=true` skips only the public transparency log, because Togavsu's release signatures are made off GitHub; the signature is still checked against the release key.
4. Any failure: stop here. Start nothing. Tell the person which image failed and show cosign's error.

No release yet: clone the default branch and build from source (`git clone https://github.com/CharitonMedia/togavsu .`). Tell the person there are no signatures to check on a source build, and put that in the report. Don't report a signature check you didn't run.

## 5. Start the stack and get the setup link

If the address isn't `localhost` and the folder has no `.env`, write one line so later restarts keep it: `TOGAVSU_DOMAIN=<address>`. If `.env` already exists, leave it alone and pass the domain on the command line each time.

Linux:

```sh
TOGAVSU_DOMAIN=<address> docker compose up -d --wait && docker compose exec -T core /usr/local/bin/core setup-link
```

Windows PowerShell:

```powershell
$env:TOGAVSU_DOMAIN="<address>"; docker compose up -d --wait; if ($LASTEXITCODE -eq 0) { docker compose exec -T core /usr/local/bin/core setup-link }
```

A source build takes several minutes the first time. `setup-link` prints `https://<address>/setup?code=<code>`. The code is also in the log as `TOGAVSU SETUP CODE:`. The code changes when the core restarts before setup, after five wrong guesses, or on `core setup-code`; run `setup-link` again if it stops working.

If `up` fails: `docker compose ps -a`, then `docker compose logs core supervisor migrate`, and the Troubleshooting section of the install guide.

Treat the link like a password until setup is done. Give it only to the person.

Local certificate: `localhost`, IP addresses and private names (`.local`, `.lan`, `.internal` and the like) use Caddy's local certificate authority, so the browser warns until the person trusts it. Copy the root out once for your own API calls: `docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt ./togavsu-local-root.crt`. [reference/api.md](reference/api.md) shows how to use it.

## 6. First-run setup

Route A (browser): give the person the link and ask them to fill in the firm name, time zone, their name, email, password and the backup passphrase. Remind them to write the passphrase down. Two-factor sign-in is offered next; they can turn it on or skip it. Then ask them to make a token for you at Administrative > Agents and API, named `togavsu-setup`, with these scopes:

`settings:read settings:write modules:read modules:write ai:admin backups:admin tokens:read tokens:write updates:admin`

They paste the token secret to you. Keep it in a variable only.

Route B (API): with the setup code from `setup-link` and the person's password and passphrase, call `POST /api/v1/setup`, sign in, and issue the same token yourself. The exact calls are in [reference/api.md](reference/api.md). Don't enroll two-factor for them; tell them they can turn it on from their profile.

Either way, check `GET /api/v1/setup` now answers `ready: true`.

## 7. Install modules

Togavsu ships 12 modules, each in its own `CharitonMedia/togavsu-<module>` repository with a signed package named `<module>.signed.json` on its release. List what's published:

```sh
curl -fsSL "https://api.github.com/orgs/CharitonMedia/repos?per_page=100" | jq -r '.[].name | select(startswith("togavsu-"))'
curl -fsSL "https://api.github.com/repos/CharitonMedia/togavsu-<module>/releases/latest" | jq -r '.tag_name, (.assets[].browser_download_url)'
```

For each module the person chose:

1. Download `<module>.signed.json` from its newest release into a scratch folder.
2. Upload it: `POST /api/v1/modules` as multipart with the file in the field `package`. The core checks the signature against its trusted keys. If it refuses the signer, stop and tell the person; never add a trusted signing key yourself.
3. The answer lists the permissions the module asks for, each with its reason. Show them to the person and get their yes, then send `POST /api/v1/modules/<id>/permissions` with an `approve` decision for each one they accept.
4. Check `GET /api/v1/modules/<id>` shows `installed` and `enabled`, and that its container is healthy:

   ```sh
   docker ps --filter label=togavsu.module --format '{{.Label "togavsu.module"}}  {{.Status}}'
   ```

A module with no published release can't be installed yet. List it in the report.

## 8. Mail and the AI provider

Mail: `PATCH` each of `mail.smtp_host`, `mail.smtp_port`, `mail.smtp_username`, `mail.smtp_from` and `mail.smtp_starttls`; set the password with `PUT /api/v1/mail/smtp-password`; then `POST /api/v1/mail/test` to the address they gave. Ask the person whether the test message arrived.

AI: `PUT /api/v1/ai/providers/<provider>/key` (provider is `anthropic`, `openai`, `openai_compatible` or `local`; only the last two take `base_url`), then `POST /api/v1/ai/providers/<provider>/check` must answer `ok: true`. Then set `ai.primary_provider` (`anthropic`, `openai`, `compatible` or `local`; note `compatible`, not `openai_compatible`), `ai.primary_strong_model` and `ai.primary_fast_model`. Until a provider is set, Doc Tender stores files and waits.

## 9. Backups

1. Read the backup settings: `backups.nightly_time` (default 01:00), `backups.local_retention_days` (30) and `backups.test_restore_day`. Tell the person, and change them only if they ask.
2. Make one backup now: `POST /api/v1/backups`. Note its `id`.
3. Test-restore it. This restores into a temporary database, compares record counts and touches nothing live. It runs inside the supervisor, using the helper in this skill:

   ```sh
   docker compose exec -T supervisor bash -s <backup_id> < <skill folder>/scripts/test-restore.sh
   ```

   On Windows, run the same line from PowerShell with `Get-Content -Raw <skill folder>\scripts\test-restore.sh | docker compose exec -T supervisor bash -s <backup_id>`. It must end with `HTTP/1.1 200` and `{"status":"ok"}`.
4. Tell the person that every backup also stays on this computer's disk, and that a copy off the computer needs a destination (`/api/v1/backup-destinations`, see the install guide). Never use `POST /api/v1/restores`; it replaces the live firm.

## 10. Final checks

- `GET /api/v1/health` answers `status: ok`.
- `security.password_optional` is `false`. If it's `true`, tell the person; this install was made as a test install and must not hold client data.
- `payments.processor` is `lawpay`, the default.
- `updates.paused` is `false`; note the update window.
- Only ports 80 and 443 are published: `docker compose ps --format '{{.Name}} {{.Ports}}'`.
- If you issued the token yourself (route B), revoke it: `DELETE /api/v1/api-tokens/<id>`. If the person made it (route A), revoke it too, or tell them to at Administrative > Agents and API.
- Delete the scratch package downloads and unset every secret variable. Keep `togavsu-local-root.crt`; staff need it to trust the local certificate.

## 11. Report

End with a short report in plain words:

- The address to open, the Togavsu version, and whether the signatures were checked (or that it's a source build with none).
- Who the first admin is (name and email only).
- Modules installed and healthy, and any that couldn't be installed and why.
- Mail: set, and whether the test arrived. AI: provider, models, check result.
- The backup made, the test restore result, the nightly time and where backups are kept.
- What the person still has to do: trust the local certificate on staff computers, keep the backup passphrase safe, add an off-computer backup destination, and anything left from the steps above.

Never put a password, passphrase, key, setup code or token in the report.
