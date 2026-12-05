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
- Never print, log or save a password, passphrase, API key, setup code or token. Keep them in shell variables for the one call that needs them, then clear the variables. Don't put them in files, in `.env` or in your report. Capture any answer that can hold a secret (the setup answer, the token answer) in a variable and print only the fields you need. The one exception is the setup code in route A, which you show to the person and nowhere else.
- Steps 6 to 10 need the token to survive from call to call. If your tool starts a fresh shell for every command, run those steps as one script that reads the secrets from environment variables, not as separate commands, and never write a secret into the script file.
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
6. Which modules to install. Togavsu's 12 free modules are Documents, Email, Client portal, LawPay and DocuSeal, QuickBooks, Discovery, Intake, Matter wiki, Workflows, Phone, Phone: Google and Phone: Zoom. Let them pick; "all" is fine.
7. Mail: SMTP host, port, user name, the From address, and an address to send a test message to. Togavsu encrypts mail with STARTTLS (usually port 587); it doesn't speak implicit TLS on port 465. It sends a user name and password only over STARTTLS, so a server without STARTTLS works only as a relay that needs no sign-in. The SMTP password is a secret; ask for it when you set it.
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

Check first: `docker version` and `docker compose version`. If both answer, Docker is ready; skip to step 4.

- Windows: Docker Desktop with the WSL 2 backend. With the person's yes, run `winget install -e --id Docker.DockerDesktop`, then have them start Docker Desktop once and accept its terms themselves. Under Settings > Resources, give it at least 4 CPUs, 8 GB of memory and 40 GB of disk.
- Linux: Docker Engine with the Compose plugin from Docker's own packages for the distribution (docs.docker.com/engine/install). With the person's yes, install it with `sudo`, then `sudo systemctl enable --now docker`. Add the person's user to the `docker` group only if they ask.

After a fresh install, run `docker run --rm hello-world` to prove it works.

## 4. Get the release and check its signatures

Make a folder for the install (for example `~/togavsu` or `C:\togavsu`) and work in it.

Find the newest published release that isn't a release candidate:

```sh
curl -fsSL "https://api.github.com/repos/CharitonMedia/togavsu/releases?per_page=100" | jq -r '[.[] | select(.draft == false and (.tag_name | contains(".rc.") | not))][0] // empty | .tag_name, (.assets[].name)'
```

Release candidates (tags with `.rc.`, such as `v1.0.0-alpha.1.rc.1`) are for testing and put the supervisor on the candidate update channel, so never install one for a firm unless the person names that exact tag. Tell the person which version you are installing; it updates from the public channel.

Empty output means no release is published yet: use the source route at the end of this step.

With a release (tag `$TAG`):

1. Get that release's files: `git clone --depth 1 --branch "$TAG" https://github.com/CharitonMedia/togavsu .` (or download and unpack the tag's source zip on Windows). If the release lists a `compose.yaml` asset, download it over the cloned one.
2. List the images it will run: `docker compose config --images`. The core and supervisor must be `ghcr.io/charitonmedia/togavsu-core:<tag>@sha256:<digest>` and `ghcr.io/charitonmedia/togavsu-supervisor:<tag>@sha256:<digest>`, where `<tag>` is the release tag with its leading `v` (for example `v1.0.0-alpha.1`). Every published release attaches a `compose.yaml` that pins both images this way. If the release has no `compose.yaml` asset, or either image is not pinned to `@sha256:` (for example `togavsu-core:local`), the signed images can't be checked: stop and tell the person. Build that tag from source only if they say so, and then tell them, and say in the report, that no signatures were checked. Don't clone again; the tag is already here.
3. Pull the images, then verify the core and supervisor signatures by the exact digest that was pulled, with the release key in `deploy/release/cosign.pub`. Cosign runs in Docker, so there is nothing to install:

   ```sh
   docker compose pull
   n=0
   for ref in $(docker compose config --images | sort -u | grep -E '^ghcr.io/charitonmedia/togavsu-(core|supervisor)[:@]'); do
     name=${ref%%[:@]*}
     case "$ref" in
       *@sha256:*) dig="$name@${ref#*@}" ;;   # the release compose pins the digest
       *) dig=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$ref" | grep "^$name@sha256:" | head -1) ;;
     esac
     [ -n "$dig" ] || { echo "NO DIGEST FOR $ref"; exit 1; }
     docker run --rm -v "$PWD/deploy/release/cosign.pub:/cosign.pub:ro" \
       ghcr.io/sigstore/cosign/cosign:v2.4.1@sha256:b03690aa52bfe94054187142fba24dc54137650682810633901767d8a3e15b31 verify --key /cosign.pub --insecure-ignore-tlog=true \
       "$dig" > /dev/null || { echo "SIGNATURE CHECK FAILED: $ref"; exit 1; }
     n=$((n+1))
   done
   [ "$n" -eq 2 ] || { echo "EXPECTED 2 SIGNED IMAGES, CHECKED $n"; exit 1; }
   ```

   Checking the digest, never the tag alone, means the image you start is the one whose signature passed; step 5 starts the stack without pulling again.
   In PowerShell, use `"${PWD}\deploy\release\cosign.pub:/cosign.pub:ro"` for the volume, keep the cosign image pinned to the same digest, and get each digest with `docker image inspect` the same way, and check `$LASTEXITCODE` after each run. `--insecure-ignore-tlog=true` skips only the public transparency log, because Togavsu's release signatures are made off GitHub; the signature is still checked against the release key.
4. Any failure: stop here. Start nothing. Tell the person which image failed and show cosign's error.

No release yet: clone the default branch and build from source (`git clone https://github.com/CharitonMedia/togavsu .`). Never fall back to this when a release exists; build that release's tag instead. Tell the person there are no signatures to check on a source build, and put that in the report. Don't report a signature check you didn't run.

## 5. Start the stack

If the address isn't `localhost` and the folder has no `.env`, write one line so later restarts keep it: `TOGAVSU_DOMAIN=<address>`. If `.env` already exists, leave it alone and pass the domain on the command line each time.

Start it. Linux: `TOGAVSU_DOMAIN=<address> docker compose up -d --wait --pull never`. Windows PowerShell: `$env:TOGAVSU_DOMAIN="<address>"; docker compose up -d --wait --pull never`. `--pull never` starts exactly the images you verified in step 4. On the source route, leave `--pull never` off: the stack still has to pull its database and web server images.

A source build takes about ten minutes the first time; let it finish. Start the stack on its own, as above, and get the setup code in step 6, so the code never lands in your output.

`docker compose exec -T core /usr/local/bin/core setup-code` makes a new one-time setup code and prints it as `TOGAVSU SETUP CODE: XXXX-XXXX-XXXX`; any earlier code stops working. The setup page is `https://<address>/setup`, and `https://<address>/setup?code=<code>` fills the code in where the version supports it.

Right after the first start, the supervisor may try a backup before setup has stored the backup passphrase. That attempt fails and queues a "Nightly backup failed" notice, which arrives once mail is set up. Tell the person to expect it; step 9 checks that later backups work.

If `up` fails: `docker compose ps -a`, then the logs with the setup code line filtered out, because the core writes the code to its log:

```sh
docker compose logs core supervisor migrate | grep -v 'TOGAVSU SETUP CODE:'
```

In PowerShell, end that with `| Select-String -NotMatch 'TOGAVSU SETUP CODE:'`. If a setup code shows in your output anyway, run `setup-code` again before setup so the exposed one stops working. Then read the Troubleshooting section of the install guide.

Treat the setup code like a password until setup is done. Give it only to the person.

Local certificate: `localhost`, IP addresses and private names (`.local`, `.lan`, `.internal` and the like) use Caddy's local certificate authority, so the browser warns until the person trusts it. Copy the root out once for your own API calls: `docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt ./togavsu-local-root.crt`. [reference/api.md](reference/api.md) shows how to use it.

## 6. First-run setup

Route A (browser): run `setup-code` and give the person the setup page's address and the code, in your message to them only, and ask them to fill in the firm name, time zone, their name, email, password and the backup passphrase. Remind them to write the passphrase down. Two-factor sign-in is offered next; they can turn it on or skip it. Then ask them to make a token for you at Administrative > Agents and API, named `togavsu-setup`, with these scopes:

`settings:read settings:write modules:read modules:write ai:admin backups:admin tokens:read tokens:write updates:admin`

They paste the token secret to you. Keep it in a variable only.

Route B (API): capture the code from `setup-code` into a variable without printing it, then with the person's password and passphrase call `POST /api/v1/setup`, sign in, and issue the same token yourself. The exact calls are in [reference/api.md](reference/api.md). Don't enroll two-factor for them; tell them they can turn it on from their profile.

Either way, check `GET /api/v1/setup` now answers `ready: true`.

## 7. Install modules

Modules come from the core release you installed in step 4 (`$TAG`), so they match that core. Its `modules.json` asset lists each module's id, version and package hash, and the release attaches each signed package as `<id>.signed.json`:

```sh
curl -fsSL "https://github.com/CharitonMedia/togavsu/releases/download/$TAG/modules.json" | jq -r '.modules[] | [.id, .version, .package_sha256] | @tsv'
```

If the release has no `modules.json` (or you took the source route), no modules can install yet; tell the person, skip modules and list them in the report. A chosen module that isn't in the list isn't published for this version; skip it and list it in the report. Check `GET /api/v1/trusted-signing-keys` too: the core installs only packages signed by a key in that list. If the list is empty or lacks the Chariton Media module key, modules can't install yet; tell the person, skip modules and list them in the report.

For each module the person chose:

1. Download `https://github.com/CharitonMedia/togavsu/releases/download/$TAG/<id>.signed.json` into a scratch folder, and check its SHA-256 (`sha256sum`, or `Get-FileHash -Algorithm SHA256` in PowerShell) equals that module's `package_sha256` in `modules.json`. If it doesn't, stop and tell the person; don't upload it.
2. Upload it: `POST /api/v1/modules` as multipart with the file in the field `package`. The core checks the signature against its trusted keys. If it refuses the signer, stop and tell the person; never add a trusted signing key yourself.
3. The answer lists the permissions the module asks for, each with its reason. Have the person decide them in the browser, signed in as the admin: Administrative > Modules and marketplace (`/admin?tab=modules`), under Installed modules, choose Approve or Decline for each permission and press Save decisions. Approving gives the module its own token, and the core lets the approver grant only scopes it holds itself; the setup token holds only setup scopes, so approving with it fails with `scope_denied` for most modules, while the admin's own session holds every admin scope. Declining a required permission cancels that module's install.
4. Check `GET /api/v1/modules/<id>` shows `installed` and `enabled`, and that its container is healthy:

   ```sh
   docker ps --filter label=togavsu.module --format '{{.Label "togavsu.module"}}  {{.Status}}'
   ```

A module that isn't in this release's `modules.json` can't be installed yet. List it in the report.

## 8. Mail and the AI provider

Mail: `PATCH` each of `mail.smtp_host`, `mail.smtp_port`, `mail.smtp_username`, `mail.smtp_from` and `mail.smtp_starttls` (true unless the server is a no-sign-in relay without STARTTLS); set the password with `PUT /api/v1/mail/smtp-password`; then `POST /api/v1/mail/test` to the address they gave. A 400 names the problem: "unencrypted connection" means a user name is set on a server without STARTTLS, and "does not offer STARTTLS" means the server can't encrypt. Tell the person which, and fix it with their answer rather than dropping the user name on your own. Ask the person whether the test message arrived.

AI: `PUT /api/v1/ai/providers/<provider>/key` (provider is `anthropic`, `openai`, `openai_compatible` or `local`; only the last two take `base_url`), then `POST /api/v1/ai/providers/<provider>/check` must answer `ok: true`. Then set `ai.primary_provider` (`anthropic`, `openai`, `compatible` or `local`; note `compatible`, not `openai_compatible`), `ai.primary_strong_model` and `ai.primary_fast_model`. Until a provider is set, Doc Tender stores files and waits.

## 9. Backups

1. Read the backup settings: `backups.nightly_time` (default 01:00), `backups.local_retention_days` (30) and `backups.test_restore_day`. Tell the person, and change them only if they ask.
2. Make one backup now: `POST /api/v1/backups`. It answers `202` with `status: completed` when done; note its `id`. Look at `GET /api/v1/backups` too: if an automatic backup failed before setup (step 5), the next one should be listed as completed.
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
- `updates.paused` is `false`; note the update window (`updates.window_start` and `updates.window_end`).
- Only ports 80 and 443 are published: `docker compose ps --format '{{.Name}} {{.Ports}}'`.
- Revoke the setup token last: `DELETE /api/v1/api-tokens/<id>` with that token answers `204`, which confirms it. After that the token no longer works, so make every other check first. Revoke every `togavsu-setup` token you made. For a token the person made (route A), revoke it too, or tell them to at Administrative > Agents and API.
- Delete the scratch package downloads and unset every secret variable. Keep `togavsu-local-root.crt`; staff need it to trust the local certificate.

## 11. Report

End with a short report in plain words:

- The address to open, the Togavsu version, and whether the signatures were checked. A source build reports version `dev`; give the git tag or commit instead and say it's a source build with no signatures.
- Who the first admin is (name and email only).
- Modules installed and healthy, and any that couldn't be installed and why.
- Mail: set, and whether the test arrived. AI: provider, models, check result.
- The backup made, the test restore result, the nightly time and where backups are kept.
- What the person still has to do: trust the local certificate on staff computers, keep the backup passphrase safe, add an off-computer backup destination, and anything left from the steps above.

Never put a password, passphrase, key, setup code or token in the report.
