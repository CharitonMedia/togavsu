---
name: togavsu-setup
description: Install and set up Togavsu, the law practice management system, for a firm on Windows or Linux with Docker. On a release it checks the core, supervisor, Postgres, Caddy, and optional Laya runtime image signatures before anything starts. It ends with a backup that passed a test restore. Use when someone asks to install or set up Togavsu, or to finish its first-run setup, modules, mail, AI provider, or backups.
---

# Install Togavsu: check the core, supervisor, Postgres, Caddy, and optional Laya runtime signatures by digest before the first start

Work through steps 1 to 11 in order. Read [reference/api.md](reference/api.md) before the first API call. The install guide for the version you install is at `https://github.com/CharitonMedia/togavsu/blob/$TAG/docs/release/INSTALL.md` (use `main` in place of `$TAG` on the source route).

## Rules for every step

- Tell the person what you're doing in plain words.
- Never make up a password, passphrase, or key. Ask the person for every one. The admin password and the backup passphrase each need at least 12 characters.
- Tell the person to write the backup passphrase down and keep it off this computer. Without it no backup can be restored.
- Leave Sign in without a password (`security.password_optional`) off. Never run `core setup-test-install` or `core load-sample-firm`; they're for throwaway demo installs.
- If a signature check fails, stop. Start nothing, and tell the person which image failed.
- Never put a password, passphrase, API key, setup code, or token in your output or in any file; that includes `.env` and your report. Hold each one in a shell variable for the one call that needs it, then clear the variable. Capture any answer that can hold a secret (the setup answer, the token answer) in a variable and print only the fields you need. The one exception is the setup code in route A: show it to the person and nowhere else.
- Steps 6 to 10 need the token to last from call to call. If your tool starts a fresh shell for every command, run those steps as one bash script that reads the secrets from environment variables. Never write a secret into the script file.
- Use the API with an admin token for every setting it covers. Open the browser only for the steps marked below.
- Get the person's yes before you install anything, open a firewall port or change any other network setting, or change a file outside the install folder.
- Don't edit an existing `.env` file. Create one only when none exists.

## 1. Ask first, then work

Ask these in one message before you start, and note the answers:

1. Which computer is this, and does it stay on overnight? By default, backups run at 1:00 a.m. and updates install between 2:00 and 4:00 a.m., in the firm's time zone from question 3. An admin can change both on the admin page later.
2. The address staff will use: `localhost` for this computer only, the computer's IPv4 address on the office network, or a domain such as `togavsu.yourfirm.com`. An IPv6 address won't work. Tell the person the address is fixed once the first start has made the database; starting later under a different one stops the stack with "domain file does not match TOGAVSU_DOMAIN". A public domain needs its DNS pointed at this computer and host ports 80 and 443 reachable from the internet; it then gets a public certificate on its own. Ask whether Togavsu should publish on every IPv4 address (`TOGAVSU_BIND_ADDRESS=0.0.0.0`, the default) or on one local address, and whether HTTP and HTTPS should use host ports other than 80 and 443 (`TOGAVSU_HTTP_PORT`, `TOGAVSU_HTTPS_PORT`). If another web server on the computer already answers on 80 and 443, ask whether it should pass Togavsu's name along; the settings are in Behind a web server you already run, in the install guide (`TOGAVSU_PUBLIC_HTTPS_PORT`, `TOGAVSU_TRUSTED_PROXY`).
3. The firm's name and time zone (an IANA name such as `America/Chicago`).
4. The first admin's name and email.
5. How to handle the admin password and the backup passphrase:
   - A (recommended): the person types both into the setup page in their own browser, then makes an API token for you there.
   - B: the person tells you both, and you finish setup through the API.
6. Which modules to install. The 18 modules are Documents, Email, Client portal, LawPay and DocuSeal, QuickBooks, Discovery, Intake, Matter wiki, Workflows, Phone, Phone: Google, Phone: Zoom, Quick Notes, Today's Docket, Mileage Log, PDF, Texting, and Telnyx texting. Togavsu doesn't charge for any of them. "All" is a fine answer.
7. Mail: SMTP host, port, user name, the From address, and an address for a test message. Togavsu encrypts mail with STARTTLS, usually on port 587, or with implicit TLS on port 465. It sends a user name and password only over an encrypted connection. A server without either works only as a relay that needs no sign-in. Ask for the SMTP password when you set it.
8. AI: the provider (Anthropic, OpenAI, an OpenAI-compatible endpoint with its URL, or a local model with its URL) and which strong and fast models to use. Any one of them starts Doc Tender. Ask for the API key when you set it; a local model may not need one.

If they don't have the mail or AI answers yet, finish the rest and list what's left in the report.

## 2. Check the computer

Togavsu needs 4 CPUs, 8 GB of memory, and 40 GB of free disk for Docker. The HTTP and HTTPS host ports must be free on the bind address you will use. Defaults are bind `0.0.0.0`, HTTP 80, HTTPS 443.

Linux:

```sh
uname -sm; nproc; free -h; df -h .
ss -ltnp "( sport = :${TOGAVSU_HTTP_PORT:-80} or sport = :${TOGAVSU_HTTPS_PORT:-443} )"
```

Windows PowerShell:

```powershell
Get-ComputerInfo -Property OsName,CsNumberOfLogicalProcessors,CsTotalPhysicalMemory
Get-PSDrive -PSProvider FileSystem | Select-Object Name,Free
Get-NetTCPConnection -State Listen -LocalPort $(if ($env:TOGAVSU_HTTP_PORT) { $env:TOGAVSU_HTTP_PORT } else { 80 }),$(if ($env:TOGAVSU_HTTPS_PORT) { $env:TOGAVSU_HTTPS_PORT } else { 443 }) -ErrorAction SilentlyContinue
```

If something is listening on the chosen host ports, tell the person what it is. Do not stop that listener unless they ask. Offer another bind address or other host ports instead, then check those. macOS works for testing but isn't supported for a firm.

## 3. Install Docker and jq

Check first: `docker version` and `docker compose version`. If both answer, skip to the resource check at the end of this step.

- Windows: Docker Desktop with the WSL 2 backend. With the person's yes, run `winget install -e --id Docker.DockerDesktop`, then have them start Docker Desktop once and accept its terms themselves.
- Linux: Docker Engine with the Compose plugin, from Docker's own packages for the distribution (docs.docker.com/engine/install). With the person's yes, install it with `sudo`, then run `sudo systemctl enable --now docker`. Add the person's user to the `docker` group only if they ask.

After a fresh install, run `docker run --rm hello-world` to prove it works.

The commands from step 4 on use `jq`. Check `jq --version`. If it's missing, install it with the person's yes: the distribution's `jq` package on Linux, or `winget install -e --id jqlang.jq` on Windows.

Then check what Docker can use: `docker info --format '{{.NCPU}} CPUs, {{.MemTotal}} bytes of memory'`. It needs 4 CPUs and about 8 GB; memory shows in bytes.

On Windows with the WSL 2 backend, those limits come from `%UserProfile%\.wslconfig`. If they're short, tell the person that this file sets the limits for every WSL distribution on the computer, and edit it only with their yes. Under a `[wsl2]` line, set `memory=8GB` and `processors=4`. Then run `wsl --shutdown` and restart Docker Desktop before you run `docker info` again; nothing changes until that restart.

## 4. Get the release and check its signatures

Make a folder for the install (for example `~/togavsu` or `C:\togavsu`) and work in it.

Find the newest published release that isn't a release candidate. In PowerShell, type `curl.exe` wherever this skill says `curl`:

```sh
curl -fsSL "https://api.github.com/repos/CharitonMedia/togavsu/releases?per_page=100" | jq -r --arg rc .rc. '[.[] | select(.draft == false and (.tag_name | contains($rc) | not))][0] // empty | .tag_name, (.assets[].name)'
```

A release candidate has `.rc.` in its tag (for example `v1.1.0-alpha.1.rc.1`) and puts the supervisor on the candidate update channel. Don't install one for a firm. If the person names one, tell them it's a release candidate and stop. Tell the person which version you're installing; it updates from the public channel.

Empty output with no curl error means no release is published; use the source route at the end of this step. If curl shows an error, stop and tell the person; don't fall back to the source route.

With a release (tag `$TAG`):

1. Download `https://github.com/CharitonMedia/togavsu/releases/download/$TAG/togavsu-install-$TAG.zip` and unzip it (`unzip`, or `Expand-Archive` in PowerShell). Work in the `togavsu` folder it makes. That folder holds the release's pinned `compose.yaml` and the `deploy/` files it needs, release keys included. A clone works too: `git clone --depth 1 --branch "$TAG" https://github.com/CharitonMedia/togavsu .`, then download the release's `compose.yaml` asset over the cloned one.
2. List the pinned release images, including the optional runtime: `docker compose --profile laya --profile laya-train config --images`. The core, supervisor, Postgres, Caddy, and optional Laya runtime lines must end in `@sha256:<digest>`: `ghcr.io/charitonmedia/togavsu-core:<tag>@sha256:<digest>`, `ghcr.io/charitonmedia/togavsu-supervisor:<tag>@sha256:<digest>`, `ghcr.io/charitonmedia/togavsu-postgres:<tag>@sha256:<digest>`, `ghcr.io/charitonmedia/togavsu-caddy:<tag>@sha256:<digest>`, and `ghcr.io/charitonmedia/togavsu-laya:<tag>@sha256:<digest>`, where `<tag>` keeps its leading `v` (for example `v1.1.0-alpha.1`). Every published release's `compose.yaml` pins all five this way. If any of those lines lacks `@sha256:` (for example `togavsu-core:local`), there's nothing signed to check: stop and tell the person. Build that tag from source only if they say so, from a clone of the tag; tell them, and say in the report, that no signatures were checked.
3. Pull the images, then check the core, supervisor, Postgres, Caddy, and optional Laya runtime signatures against the pinned digests, with the release key in `deploy/release/cosign.pub`. Cosign runs in Docker; there's nothing to install.

   ```sh
   docker compose pull
   n=0
   for ref in $(docker compose --profile laya --profile laya-train config --images | sort -u | grep -E '^ghcr.io/charitonmedia/togavsu-(core|supervisor|postgres|caddy|laya)[:@]'); do
     case "$ref" in
       *@sha256:*) ;;
       *) echo "NOT PINNED TO A DIGEST: $ref"; exit 1 ;;
     esac
     docker run --rm -v "$PWD/deploy/release/cosign.pub:/cosign.pub:ro" \
       ghcr.io/sigstore/cosign/cosign:v3.1.7@sha256:14c59b6bf8c81a92558aef3628978860e0ca4997797cff8d1bb363d61266134d verify --key /cosign.pub --insecure-ignore-tlog=true \
       "${ref%%[:@]*}@${ref#*@}" > /dev/null || { echo "SIGNATURE CHECK FAILED: $ref"; exit 1; }
     n=$((n+1))
   done
   [ "$n" -eq 5 ] || { echo "EXPECTED 5 SIGNED IMAGES, CHECKED $n"; exit 1; }
   ```

   The profiles in `config` only list the images. On a new install, the ordinary `pull` and `up` don't pull or start Laya. Step 5 starts the stack with `--pull never`; nothing new comes down after this check. Every image a release runs is one of these five, so the check covers all of them.

   In PowerShell:

   - take each core, supervisor, Postgres, Caddy, and Laya line from `docker compose --profile laya --profile laya-train config --images`, and stop on any line without `@sha256:`;
   - mount the key with `"${PWD}\deploy\release\cosign.pub:/cosign.pub:ro"`;
   - keep the cosign image pinned to the same digest;
   - check `$LASTEXITCODE` after each run.

   `--insecure-ignore-tlog=true` skips only the lookup in the public transparency log, which doesn't hold Togavsu's release signatures. Cosign still checks each signature against the release key.
4. Any failure: stop here. Show the person cosign's error.

Source route, only when no release is published: `git clone https://github.com/CharitonMedia/togavsu .`; step 5 builds it. Tell the person a source build has no signatures to check. It never updates itself; there's no tested update path for it yet. Put both in the report. Don't report a signature check you didn't run.

## 5. Start the stack

If the folder has no `.env`, write the settings later restarts must keep: `TOGAVSU_DOMAIN=<address>` when the address isn't `localhost`, plus `TOGAVSU_BIND_ADDRESS`, `TOGAVSU_HTTP_PORT`, and `TOGAVSU_HTTPS_PORT` when they are not the defaults. Behind another web server, add `TOGAVSU_PUBLIC_HTTPS_PORT` and `TOGAVSU_TRUSTED_PROXY`, and change that server's own settings only with the person's yes. If `.env` already exists, leave it alone and pass the same names on the command line each time.

Run port preflight before the first start. It reads `.env`, refuses invalid bind or port values, and stops if a host port is already taken on that address, if another install here uses the same `COMPOSE_PROJECT_NAME`, or if Docker has no address range left for Togavsu's networks. It does not edit shipped files or the other listener.

- Linux: `python3 deploy/install/preflight.py` (or `sh deploy/install/preflight.sh`)
- Windows PowerShell: `powershell -ExecutionPolicy Bypass -File deploy\install\preflight.ps1`

If preflight fails, show the person the message, change only `.env` or the shell values, and run preflight again. For the network message, get the person's yes and run it once with `--fix-networks` (`preflight.ps1` takes it too); it saves free ranges in a new `compose.override.yaml`. Never remove another project's containers or networks to make room.

Start it:

- Linux: `TOGAVSU_DOMAIN=<address> docker compose up -d --wait --pull never`
- Windows PowerShell: `$env:TOGAVSU_DOMAIN="<address>"; docker compose up -d --wait --pull never`

Pass the same bind and port values on that command when they are not in `.env`. The setup page is `https://<address>/setup` on HTTPS port 443, or `https://<address>:<port>/setup` when the port staff type (`TOGAVSU_PUBLIC_HTTPS_PORT`, or `TOGAVSU_HTTPS_PORT` without it) is not 443.

On the source route, leave `--pull never` off; the stack builds every image it runs from the Dockerfiles in the repository, including the database (`togavsu-postgres`) and the web server (`togavsu-caddy`), and those builds download their base images. A source build takes about ten minutes the first time.

Get the setup code in step 6. `docker compose exec -T core /usr/local/bin/core setup-code` makes a new one-time setup code and prints it as `TOGAVSU SETUP CODE: XXXX-XXXX-XXXX`. Any earlier code stops working, along with any setup link made from it. `docker compose exec -T core /usr/local/bin/core setup-link` prints the setup URL, including a nondefault HTTPS host port.

Right after the first start, the supervisor may try a backup before setup has stored the backup passphrase. That attempt fails and queues a "Nightly backup failed" notice, which arrives once mail is set up. Tell the person to expect it; step 9 checks that later backups work.

If `up` fails, run `docker compose ps -a`, then read the logs with the setup code line filtered out. The core writes the code to its log at every start.

```sh
docker compose logs bootstrap migrate core supervisor | grep -v 'TOGAVSU SETUP CODE:'
```

In PowerShell, end that with `| Select-String -NotMatch 'TOGAVSU SETUP CODE:'`. If a setup code shows in your output anyway, run `setup-code` again before setup; the exposed code stops working. Then read Troubleshooting in the install guide.

### Local certificate

`localhost`, IP addresses, and private names (`.local`, `.lan`, `.internal`, and the like) use Caddy's local certificate authority. So does any address when `TOGAVSU_TLS=internal` is set, in `.env` or in the shell that starts the stack. Don't decide from the address: ask the running Caddy, as below. On a local certificate the browser shows Not secure until the computer trusts it.

1. Copy the certificate out for your own API calls, in the install folder. Delete any `togavsu-local-root.crt` and `togavsu-local-root.der` left there first, so a file from an earlier install is never used. Then run these two commands. The first prints the mode the running Caddy uses and, only when that is `internal`, sets the root aside inside that container:

   ```sh
   docker compose exec -T caddy sh -c 'rm -f /tmp/togavsu-local-root.crt && . /etc/caddy/tls-mode.sh && echo $TOGAVSU_TLS && test $TOGAVSU_TLS = internal && cp /data/caddy/pki/authorities/local/root.crt /tmp/togavsu-local-root.crt'
   docker compose cp caddy:/tmp/togavsu-local-root.crt ./togavsu-local-root.crt
   ```

   If the first prints `public`, Togavsu uses a public certificate: there is nothing to copy or trust, so skip the rest of this part. The root left in Caddy's volume is from before; never copy it out another way. If either command fails otherwise, stop and use no file.
2. Read the file's SHA-256 fingerprint and SHA-1 thumbprint, and note both for the report; they aren't secrets. On Linux, `openssl x509 -in togavsu-local-root.crt -noout -fingerprint -sha256`, and the same with `-sha1`. On Windows, `certutil -dump togavsu-local-root.crt` shows them as `Cert Hash(sha256)` and `Cert Hash(sha1)`; if it shows no `Cert Hash(sha256)` line, run `certutil -f -decode togavsu-local-root.crt togavsu-local-root.der`, then `certutil -hashfile togavsu-local-root.der SHA256`.
3. With the person's yes, trust the certificate on this computer with the release's script, so their browser stops showing Not secure. It adds one certificate to the computer's trusted list, for every user.
   - Linux: `sh deploy/trust/trust-local-certificate.sh`, as the same user that ran `docker compose up`, with `sudo` in front only if you started the stack with `sudo`. The script asks Docker as that user, so it reaches the same stack, and runs `sudo` itself only to add the certificate. It prints the fingerprint it trusted; that must equal the one from 2. If `sudo` asks for a password, don't ask the person for it: give them the command to run themselves.
   - Windows: `powershell -ExecutionPolicy Bypass -File deploy\trust\trust-local-certificate.ps1 -Address localhost -HttpPort 80 -Fingerprint <the SHA-256 fingerprint from 2>`, in PowerShell opened as administrator. Use the reachable host in place of `localhost` when Togavsu is bound to one address other than `127.0.0.1`, and put the configured HTTP host port in place of `80` when `TOGAVSU_HTTP_PORT` is not 80. If this session isn't an administrator, give the person that command to run themselves. The script downloads the certificate from that host and HTTP port and trusts it only when its fingerprint matches.
   - If the script stops, show the person what it said, and report this computer's trust as the script describes it. Don't assume nothing changed: on Linux, a run that fails late can leave the certificate file in place with trust unknown, and its message then says so and how to finish or undo it.
   - If the install folder has no `deploy/trust` folder, the release came out before the scripts. Skip this item and say in the report that the browser will show Not secure until the certificate is trusted by hand (By hand, under Certificates in the install guide on `main`).

Your own API calls use the copied file whether or not the computer trusts the certificate. [reference/api.md](reference/api.md) shows how.

## 6. First-run setup

Route A (browser): run `setup-code`. In your message to the person, and nowhere else, give them the setup page's address and the code. Ask them to fill in the firm name, time zone, their name, email, password, and the backup passphrase, and remind them to write the passphrase down. Setup offers two-factor sign-in next; they can turn it on or skip it. If they turn it on, they must save the recovery codes on that page; Togavsu shows them once. Then ask them to make a token for you at Administrative > Agents and API, named `togavsu-setup`, with these scopes:

`settings:read settings:write modules:read modules:write ai:admin backups:admin tokens:read tokens:write updates:admin`

They paste the token secret to you. Keep it in a variable only.

Route B (API): capture the code from `setup-code` into a variable without printing it. Call `POST /api/v1/setup` with the person's password and passphrase. Then sign in and issue the same token yourself. The exact calls are in [reference/api.md](reference/api.md). Don't enroll two-factor for them; tell them they can turn it on from their profile.

Either way, check that `GET /api/v1/setup` answers `ready: true`.

## 7. Install modules

Modules come from the core release you installed in step 4 (`$TAG`), so they match that core. The release's `modules.json` lists each module's id, version, and package hash. Each signed package is attached to the release as `<id>.signed.json`:

```sh
curl -fsSL "https://github.com/CharitonMedia/togavsu/releases/download/$TAG/modules.json" | jq -r '.modules[] | [.id, .version, .package_sha256] | @tsv'
```

Install no modules when either of these is true; tell the person why and list the modules in the report:

- the release has no `modules.json`, or you took the source route;
- `GET /api/v1/trusted-signing-keys` is empty or lacks the Chariton Media module key (the core installs only packages signed by a key in that list).

A chosen module missing from `modules.json` isn't published for this version. Skip that one and list it in the report.

For each module the person chose:

1. Download `https://github.com/CharitonMedia/togavsu/releases/download/$TAG/<id>.signed.json` into a scratch folder. Check that its SHA-256 (`sha256sum`, or `Get-FileHash -Algorithm SHA256` in PowerShell) equals the module's `package_sha256` in `modules.json`. If it doesn't, stop and tell the person; don't upload it.
2. Upload it: `POST /api/v1/modules` as multipart, with the file in the field `package`. The core checks the signature against its trusted keys. If it refuses the signer, stop and tell the person. Never add a trusted signing key yourself.
3. The answer lists the permissions the module asks for, each with its reason. The person decides them in the browser, signed in as the admin: Administrative > Modules and marketplace (`/admin?tab=modules`): click the module's card, read what it asks for, and click **Approve and install**. The banner at the top approves every waiting module together. Don't approve with the setup token. Approving gives the module a token that can hold only scopes the approver holds. The setup token holds only the setup scopes; most modules ask for more and fail with `scope_denied`. The admin's own session holds every admin scope. Declining a required permission cancels that module's install.
4. After the approval the module's card shows Installing, then Running. `GET /api/v1/modules/<id>` agrees: `status` `installed`, `enabled` true, and `startup` `starting`, then `running`. Wait for `running`, then check that its container is running; its status starts with `Up`:

   ```sh
   docker ps --filter label=togavsu.module --format '{{.Names}}  {{.Status}}'
   ```

   If `startup` turns `failed`, the card says Failed. Open it: **Technical details** has the module's error, and **Try again** starts the same module again instead of installing a second copy. Press it once. If it fails again, leave it, tell the person, and list it in the report.

## 8. Mail, the AI provider, and billing types

Mail: `PATCH` each of `mail.smtp_host`, `mail.smtp_port`, `mail.smtp_username`, `mail.smtp_from`, and `mail.smtp_starttls` (true unless the server is a no-sign-in relay without STARTTLS). Leave `mail.smtp_security` on `auto`: port 465 uses implicit TLS and other ports use STARTTLS. Set it to `starttls` or `implicit_tls` only when the server needs the other one on its port. Set the password with `PUT /api/v1/mail/smtp-password`, then `POST /api/v1/mail/test` to the address they gave. A 400 names the problem. "unencrypted connection" means a user name is set on a server without STARTTLS; "does not offer STARTTLS" means the server can't encrypt. "couldn't start implicit TLS" means the server on that port doesn't speak TLS from the start, or its certificate isn't trusted; try `starttls`, or check the port. Tell the person which one, and fix it with their answer. Don't drop the user name on your own. Ask the person whether the test message arrived.

AI: `PUT /api/v1/ai/providers/<provider>/key`, where provider is `anthropic`, `openai`, or `openai_compatible`; only `openai_compatible` takes `base_url`. `POST /api/v1/ai/providers/<provider>/check` must answer `ok: true`. Then set `ai.primary_provider` to `anthropic`, `openai`, or `compatible` (the setting's name for an OpenAI-compatible endpoint), and set `ai.primary_strong_model` and `ai.primary_fast_model`. Until one of those keys is set, or a local model's address with `ai.primary_provider` set to `local`, Doc Tender stores files and reads none of them.

For a local model, set its address with `PUT /api/v1/ai/providers/local/key` and `{"base_url": ...}`, set `ai.primary_provider` to `local`, and set `ai.primary_strong_model` and `ai.primary_fast_model`. The local endpoint needs no key. Send `api_key` too only if the endpoint asks for one, and don't make one up. `POST /api/v1/ai/providers/local/check` must answer `ok: true`. The address and the `local` primary provider together start Doc Tender; no cloud key is needed.

Activity and expense types: time entries pick an activity type and expenses pick an expense type from two firm lists. A new install starts with Call, Meeting, Research, Drafting, Court appearance, and Travel, and with Filing fee, Copies, Postage, Mileage, and Service of process. Tell the person the starter lists are there to keep or change. They change them in the browser at Administrative > Time and billing > Activity and expense types (`/billing/types`), or through `/api/v1/activity-types` and `/api/v1/expense-types`. Don't change the lists yourself unless they ask.

## 9. Backups

1. Tell the person the backup schedule: 1:00 a.m. each night in the firm's time zone, local copies kept 30 days, and a test restore on the 1st of each month. These are the `backups.nightly_time`, `backups.local_retention_days`, and `backups.test_restore_day` settings, and the supervisor reads them before each run. If the person wants other values, `PATCH` them; a time of day is `HH:MM` in 24-hour form.
2. Make one backup now: `POST /api/v1/backups`. It answers `202` with `status: completed`; note its `id`.
3. Test-restore it with the helper in this skill. It runs inside the supervisor and restores the backup into a temporary database to compare record counts; nothing live changes.

   ```sh
   docker compose exec -T supervisor bash -s <backup_id> < <skill folder>/scripts/test-restore.sh
   ```

   On Windows, from PowerShell: `Get-Content -Raw <skill folder>\scripts\test-restore.sh | docker compose exec -T supervisor bash -s <backup_id>`. Its first line must read `HTTP/1.1 200 OK` and its last line `{"status":"ok"}`. Any other answer means the test restore failed; stop and show the person.
4. Tell the person that every backup also stays on this computer's disk, and that a copy off the computer needs a destination (Administrative > Backups and logs > Backup destinations, or `/api/v1/backup-destinations`; see the install guide). Tell them every backup also holds each module's data folder, copied after each module finishes the work it has started, and a restore puts those folders back along with the database. Tell them every module a restore stopped stays stopped until an admin starts it, and the restore email names each one. Tell them a module that doesn't finish its work within 3 minutes is copied as it is, and the admins get one email about it. Tell them each backup carries the field encryption key, sealed with the backup passphrase, so a restore on another computer opens the saved secrets (mail server password, AI provider keys, storage credentials, module secrets, two-factor sign-in), and anyone with a backup and its passphrase can read them.

Never use `POST /api/v1/restores`. It replaces the live firm.

## 10. Final checks

- `GET /api/v1/health` answers `status: ok`.
- `security.password_optional` is `false`. If it's `true`, tell the person that this install was made as a test install and must not hold client data.
- `payments.processor` is `lawpay`, the default.
- Tell the person the update window: 2:00 to 4:00 a.m. in the firm's time zone. `updates.window_start`, `updates.window_end`, and `updates.paused` move or pause it; change them only if the person asks.
- Only the chosen HTTP and HTTPS host ports are published: `docker compose ps --format '{{.Name}} {{.Ports}}'`. Defaults are 80 and 443.
- Make every other check first. Then list the tokens (`GET /api/v1/api-tokens`) and revoke any other `togavsu-setup` token you made. The one you're using goes last: `DELETE /api/v1/api-tokens/<id>` with that token answers `204`, and the token stops working. In route A that token is the one the person made; if the call fails, tell them to remove it at Administrative > Agents and API.
- Delete the scratch package downloads and unset every secret variable. Keep `togavsu-local-root.crt`; it holds nothing secret, and trusting a certificate by hand needs it.

## 11. Report

End with a short report in plain words:

- The address to open, the Togavsu version, and whether the signatures were checked. A source build reports version `dev`; give the git tag or commit instead, and say it's a source build with no signatures and no automatic updates.
- The first admin (name and email only).
- The modules installed and running, and any that couldn't be installed, with the reason.
- Mail: set or not, and whether the test arrived. AI: provider, models, and check result, or that Doc Tender waits on a key.
- The backup made, the test restore result, the nightly time, and where backups are kept.
- If `.env` already existed and you passed the domain on the command line, say that every later `docker compose` command needs `TOGAVSU_DOMAIN` set the same way.
- What the person still has to do:
  - on a local certificate, trust it on each staff computer. Give the address, the SHA-256 fingerprint, and the SHA-1 thumbprint from step 5, and point them to Certificates in the install guide: copy the script from `deploy/trust` to the staff computer (the `.ps1` for Windows, the `.sh` for Mac and Linux) and run it with the address and the fingerprint. If the install folder has no `deploy/trust` folder, say so, and point them instead to Older installs under Certificates in the install guide on `main`: until the install is updated, staff follow By hand there with the kept `togavsu-local-root.crt`. Say too whether this computer trusts it yet;
  - keep the backup passphrase safe;
  - add a backup destination off this computer;
  - finish anything left from the steps above.

Never put a password, passphrase, key, setup code, or token in the report.
