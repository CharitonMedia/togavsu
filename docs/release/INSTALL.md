# Install Togavsu: Docker on Windows or Linux, with configurable bind address and ports

Pick a computer that stays on overnight. By default, backups start at 1:00 a.m. and updates install between 2:00 and 4:00 a.m., in the firm's time zone from first-run setup. Until setup saves that zone, the times are UTC. An admin can change them under Administrative > Updates and Administrative > Backups and logs.

Help for every screen and admin tab is inside the app under Help & Training (`/help`).

Install from a signed release when the [release page](https://github.com/CharitonMedia/togavsu/releases) lists one. A tag with `.rc.` in it, such as `v1.1.0-alpha.1.rc.1`, is a release candidate; its nightly updates come from the candidate list. Don't install one for a firm. If the page lists no other release, build from this repository's source. A source build never updates itself. There's no tested way to update one yet.

## What you need

- Docker Engine with the Compose plugin on Linux, or Docker Desktop with the WSL 2 backend on Windows. Docker Desktop on macOS works for testing; don't run a firm on it.
- At least 4 CPUs, 8 GB of memory, and 40 GB of disk set aside for Docker.
- The host ports Togavsu will publish, free on the bind address you choose. Defaults are `0.0.0.0` (every IPv4 address), HTTP port 80, and HTTPS port 443. Togavsu's own web server, Caddy, answers on both host ports.
- Python 3, used by the port preflight before the first start.
- The address staff will type: a domain name, an IPv4 address, or `localhost` for one computer. An IPv6 address won't work as the install address; give the computer a hostname instead.

A public domain gets a real certificate on its own once its DNS points at this computer and the HTTP and HTTPS host ports reach it from the internet. Public certificates need host ports 80 and 443. Certificates, below, covers every other address.

To publish on one address, or on other host ports, put these names in `.env` (or the shell that starts Togavsu). Leave a name out to keep its default. Do not edit `compose.yaml`.

| Name | Default | Meaning |
|---|---|---|
| `TOGAVSU_BIND_ADDRESS` | `0.0.0.0` | IPv4 address Caddy publishes on. Use `127.0.0.1` to stay on this computer, or another local address when a wildcard bind would collide with a listener on a different address. |
| `TOGAVSU_HTTP_PORT` | `80` | Host port for HTTP. Caddy still listens on 80 inside the container. |
| `TOGAVSU_HTTPS_PORT` | `443` | Host port for HTTPS. |
| `TOGAVSU_PUBLIC_HTTPS_PORT` | same as `TOGAVSU_HTTPS_PORT` | The port in the address staff type. Setup links, HTTP-to-HTTPS redirects, and other generated `https://` links include it when it is not 443. Set it only when another web server passes requests to Togavsu. |
| `TOGAVSU_TRUSTED_PROXY` | none | Whose word Togavsu takes for a visitor's address: `host` for a web server on this computer, or the IP addresses or CIDR ranges of one elsewhere, separated by spaces. |

Staff then open `https://<address>/`, or `https://<address>:<port>/` when the public HTTPS port is not 443.

### Behind a web server you already run

If nginx, Apache, IIS or another web server already answers on ports 80 and 443, leave it in place and have it pass one name to Togavsu. Point a name such as `togavsu.yourfirm.com` at the computer, and put this in `.env` before the first start:

```sh
TOGAVSU_DOMAIN=togavsu.yourfirm.com
TOGAVSU_BIND_ADDRESS=127.0.0.1
TOGAVSU_HTTP_PORT=18080
TOGAVSU_HTTPS_PORT=18443
TOGAVSU_PUBLIC_HTTPS_PORT=443
TOGAVSU_TRUSTED_PROXY=host
```

Togavsu then listens only on this computer, on 18080 and 18443, and staff still open `https://togavsu.yourfirm.com/`. Your web server holds the public certificate for that name; Togavsu uses its own local certificate behind it. With nginx, once it has a certificate for the name:

```nginx
server {
    listen 443 ssl;
    server_name togavsu.yourfirm.com;
    ssl_certificate     /etc/letsencrypt/live/togavsu.yourfirm.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/togavsu.yourfirm.com/privkey.pem;

    client_max_body_size 0;
    location / {
        proxy_pass https://127.0.0.1:18443;
        proxy_ssl_server_name on;
        proxy_ssl_name $host;
        proxy_http_version 1.1;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 300s;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

Pass requests to the HTTPS port, not the HTTP one, which only redirects. Send the name along as shown (`Host` and the TLS server name), because Togavsu answers only to its own address. On `127.0.0.1` the traffic never leaves the computer, so nginx doesn't need to check Togavsu's local certificate. When the web server is on another computer, bind Togavsu to a private address, put that server's address in `TOGAVSU_TRUSTED_PROXY`, and have it check the certificate with the file from Copying the certificate out, below.

Use `TOGAVSU_TRUSTED_PROXY=host` only with `TOGAVSU_BIND_ADDRESS=127.0.0.1`. On an address other computers can reach, they could pass for your web server and give any address they like. Without `TOGAVSU_TRUSTED_PROXY`, Togavsu records every visitor under your web server's address, and the limits on public pages count all of them as one.

## Install

1. Get the files.
   - From a release: download `togavsu-install-<tag>.zip` from the release page and unzip it. You get a folder named `togavsu` holding `compose.yaml` and the `deploy/` files it needs.
   - From source: `git clone https://github.com/CharitonMedia/togavsu`, then `cd togavsu`.
2. Open a terminal in that folder.
3. Skip the domain line for `localhost`. For any other address, make a file named `.env` in the folder with `TOGAVSU_DOMAIN=togavsu.yourfirm.com`. Add the bind address and ports when you are not using the defaults, or the six lines above when Togavsu sits behind another web server. Docker Compose reads `.env` every time it runs. Togavsu records the address when it creates its database on the first start and won't start under a different one later.
4. On a release, follow [Check a release's signatures](#check-a-releases-signatures) before the first start. A source build has no signatures to check.
5. Check the bind address and host ports, then start the stack and print the setup link. The same commands work in PowerShell when you use `python` in place of `python3`.

   ```sh
   python3 deploy/install/preflight.py
   docker compose up -d --wait
   docker compose exec -T core /usr/local/bin/core setup-link
   ```

   On Linux you can run `sh deploy/install/preflight.sh` instead of `python3`. On Windows, `powershell -ExecutionPolicy Bypass -File deploy\install\preflight.ps1` does the same check. Preflight reads `.env`, refuses invalid values, and stops when something on this computer is in the way:

   - The HTTP or HTTPS host port is taken on that bind address. Preflight names the program when it can and prints `.env` lines that work.
   - Another Togavsu install here uses the same Docker Compose project name, so this one would take over its containers and data. For a second install, put the `COMPOSE_PROJECT_NAME` line it prints in `.env`.
   - Docker has no address range left for Togavsu's three networks, which happens on a computer that runs many Docker projects. Run `python3 deploy/install/preflight.py --fix-networks`, and preflight saves free ranges in a new `compose.override.yaml`. Keep that file through upgrades.

   Preflight never edits `compose.yaml`, stops another program, or touches another project's containers or networks. Fix what it names, then run it again until it passes.

   A source build takes about ten minutes the first time.
6. Do this step on every install, except one behind a web server you already run: browsers see that server's certificate, so go on to step 7. On `localhost`, an IP address, a private name, or any address in internal mode (Certificates, below), trust the local certificate on this computer so the browser doesn't show Not secure. On a public certificate there is nothing to trust, and you go on to step 7.

   On Linux, run `sh deploy/trust/trust-local-certificate.sh` the way you ran `docker compose up`: without `sudo` if you started Togavsu without it. The script asks the running Togavsu which certificate it uses; on a public certificate it says so and trusts nothing. It asks Docker as you, so it reaches the same Togavsu, and uses `sudo` only to add the certificate, which can ask for your password. It prints the certificate's SHA-256 fingerprint and SHA-1 thumbprint; keep both for staff computers.

   On Windows, the script doesn't ask Togavsu itself. Follow Copying the certificate out, under Certificates below. If its first command prints `public`, go on to step 7. Otherwise keep the fingerprint and the thumbprint it has you read, then, in PowerShell opened as administrator, in the same folder, run this with the reachable host, the HTTP host port, and the SHA-256 fingerprint in place of `AB:CD:...`. Use `localhost` when `TOGAVSU_BIND_ADDRESS` is `0.0.0.0` or `127.0.0.1`; otherwise use the bind address or the address staff type. Use `80` unless `TOGAVSU_HTTP_PORT` is set:

   ```powershell
   powershell -ExecutionPolicy Bypass -File deploy\trust\trust-local-certificate.ps1 -Address localhost -HttpPort 80 -Fingerprint AB:CD:...
   ```

   When Caddy publishes on another address or HTTP port, pass those values, for example `-Address 192.168.1.10 -HttpPort 18080`.

   Then close and reopen the browser. Certificates, below, covers staff computers.
7. Open the setup link. The setup code is already in it.

The first start writes the database passwords, the supervisor's token, and the field encryption key into Docker volumes. A one-time `migrate` step then sets up the database and locks the trust ledger and the audit log. From then on the app can add entries to either one but can't change or delete them. The core refuses to start on a database whose ledgers aren't locked. It never gets the database administrator's password; only the `migrate` step and the supervisor can read that (the `adminsecrets` volume).

Right after the first start, the supervisor may try a backup before setup has stored the backup passphrase. That try fails and queues a "Nightly backup failed" email, which goes out once mail is set up; it's expected.

If `docker compose up` stops with an error, run `docker compose ps -a` and `docker compose logs bootstrap migrate core supervisor`, then check Troubleshooting below. That output includes the setup code; read First-run setup before you share it.

## First-run setup

Anyone holding the setup link can create the first admin. Until setup is done, keep the link private, along with the core's log, which prints the same code.

To print the link again, run `docker compose exec core /usr/local/bin/core setup-link`. It refuses once setup is finished. The code changes:

- when the core restarts before setup is finished;
- after five wrong guesses, from anywhere;
- when you run `docker compose exec core /usr/local/bin/core setup-code`.

If your link stops working, run `setup-link` again. Letter case, spaces, and hyphens in the code don't matter.

Setup asks for:

- the firm name;
- the first admin's name, email, and a password of 12 characters or more;
- the backup passphrase, also 12 characters or more.

**Write the backup passphrase down and keep it somewhere other than this computer.** No backup can be restored without it. Each archive is encrypted with AES-256 using that passphrase. The passphrase also guards the key to the firm's saved passwords and API keys inside each backup, so anyone holding a backup and its passphrase can read them.

Setup then signs you in and opens one page for the rest: the modules you want, the firm's details, the kinds of cases you take, and the mail account Togavsu sends from. Every box is optional. Modules install in the background while you fill in the page, and what you leave shows as a short list at the top of Administrative.

Two-factor sign-in is under My profile. It stays optional for every role until an admin requires it under Administrative > Security. If you turn it on, save the recovery codes; you see them once.

Open Help & Training > Getting started > Admin next. It walks through every admin tab. Do these two first:

- Administrative > Notifications and mail. Until SMTP is set, Togavsu can't email trust flags, reminders, invoices, password resets, or the failure notices described below. Togavsu sends over STARTTLS, usually on port 587, or implicit TLS on port 465. Mail encryption (`mail.smtp_security`) picks by port on its default, auto.
- Administrative > AI and inference. Doc Tender reads no files until this tab has a key for Anthropic, OpenAI, or an OpenAI-compatible endpoint, or the address of a local model picked as the primary provider. Files still come in and wait.

## Install modules

Modules add features such as email, a client portal, and intake. They install from Administrative > Modules and marketplace. A new install looks for them on the public Togavsu marketplace, `https://marketplace.togavsu.com`, with no setup, so the server needs to reach that address over https.

1. Open Administrative > Modules and marketplace and click the module you want, or click **Install several at once** and untick any you don't want.
2. Read what it can see, change, and connect to. You can untick an optional permission.
3. Click **Approve and install**. The install keeps going if you leave the page.
4. The module's card then says how it's doing: Installing while the container comes up, and Running once it answers. If it says Failed, open it: **Technical details** has the module's error, and **Try again** starts the same module again instead of installing a second copy.

The second way is from a file. Use it when the server can't reach the marketplace or the module isn't listed there. Download the module's `<id>.signed.json`, pick it under **Install from a file** on the same tab, and click **Install**. A file from Chariton Media, or from any maker who has published on the marketplace, installs with no key step: Togavsu gets the maker's key from the marketplace. Only a file from a maker the marketplace doesn't know needs one. Add that maker's public key under **Trusted signing keys** first.

To use a different marketplace, change **Marketplace address** on that tab. A saved address stays through updates.

## Certificates

Setting up optional Pasu models? See [Pasu HTTPS setup for one computer or a small office](PASU-HTTPS.md). The model connection uses its own HTTPS endpoint and does not have to be available to install Togavsu.

Caddy picks the certificate from the address. A dotted public hostname gets a public certificate from Let's Encrypt, with ZeroSSL as the fallback. `localhost`, IP addresses, and names with private endings such as `.local`, `.lan`, `.home`, `.internal`, `.test`, and `.localhost` get Caddy's local certificate, and so does any address when `TOGAVSU_TRUSTED_PROXY` or `TOGAVSU_TLS=internal` is set, in `.env` (below) or in the shell that starts Togavsu. Browsers show Not secure on a local certificate until the computer trusts it.

Trust it once on each computer staff use. Copy `deploy/trust/trust-local-certificate.ps1` (Windows) or `deploy/trust/trust-local-certificate.sh` (Mac and Linux) to the staff computer and run it as administrator with the address staff type, the HTTP host port (`TOGAVSU_HTTP_PORT`, or 80 when that name is unset), and the SHA-256 fingerprint from install step 6. On Windows, in PowerShell opened as administrator:

```powershell
powershell -ExecutionPolicy Bypass -File trust-local-certificate.ps1 -Address togavsu.lan -HttpPort 80 -Fingerprint <SHA-256 fingerprint>
```

When HTTP is published on another host port, pass that port with `-HttpPort`. On a Mac or Linux, in Terminal, run `sudo sh trust-local-certificate.sh togavsu.lan <SHA-256 fingerprint>`, and add the HTTP host port as a third argument when it is not 80. On a Mac it adds the certificate to the System keychain, and macOS can ask for an administrator password in a window; allow it. The script downloads the certificate from `http://<address>/togavsu-local-root.crt` on HTTP port 80, or from `http://<address>:<TOGAVSU_HTTP_PORT>/togavsu-local-root.crt` when that port is not 80. That download isn't protected, so the script trusts the certificate for every user on that computer only when it is exactly one certificate and its fingerprint matches; otherwise it changes nothing. Then close and reopen the browser. Help & Training > Trust the local certificate (`/help/topics/trust-local-certificate`) has the same steps, but staff can read it only once their computer trusts the certificate, so give them these. The certificate lasts ten years; trust it again only after a reinstall with new data.

Firefox on Windows and Mac uses the computer's list when Settings > Privacy & Security > Certificates > **Allow Firefox to automatically trust third-party root certificates you install** is ticked; tick it if Firefox still warns. Firefox on Linux, and sometimes Chrome on Linux, keep a list of their own; see By hand, below.

### Copying the certificate out

By hand, below, an older install, and a Windows computer that runs Togavsu (install step 6) need the certificate as a file. On the computer that runs Togavsu, in the Togavsu folder, copy it out in two steps. The first prints the mode Togavsu uses and, only when that is `internal`, sets the root aside inside the running Caddy:

```sh
docker compose exec -T caddy sh -c 'rm -f /tmp/togavsu-local-root.crt && . /etc/caddy/tls-mode.sh && echo $TOGAVSU_TLS && test $TOGAVSU_TLS = internal && cp /data/caddy/pki/authorities/local/root.crt /tmp/togavsu-local-root.crt'
docker compose cp caddy:/tmp/togavsu-local-root.crt ./togavsu-local-root.crt
```

Delete any `togavsu-local-root.crt` left in the folder from before first. If the first command prints `public`, stop: Togavsu uses a public certificate, and the root left in Caddy's volume is from before, so don't hand it out. If either command fails, stop and don't use any file; the copy fails on purpose if Caddy was replaced in between. Read the file's two values there: on Windows, `certutil -dump togavsu-local-root.crt` shows the thumbprint as `Cert Hash(sha1)` and the fingerprint as `Cert Hash(sha256)`, and if it shows no `Cert Hash(sha256)` line, `certutil -decode togavsu-local-root.crt togavsu-local-root.der` followed by `certutil -hashfile togavsu-local-root.der SHA256` prints the fingerprint; on a Mac or Linux, `openssl x509 -in togavsu-local-root.crt -noout -fingerprint -sha1` prints the thumbprint, and the same with `-sha256` prints the fingerprint.

### Older installs

The nightly update replaces only the core, so an install set up before the trust scripts can show the help topic while its own files lack them. If the install folder has no `deploy/trust` folder, or `http://<address>/togavsu-local-root.crt` answers 404 on a local certificate, copy the new release's `deploy/caddy/Caddyfile` and `deploy/trust` folder from the install zip over the old ones, then run `docker compose restart caddy`. The full update under Module network limits on existing installs, below, covers these too. Until then, copy the certificate out as above and follow By hand on each staff computer.

### By hand

Only for a computer that can't run the script, an older install, or a browser with its own list. Use only a file copied out as above and carried over on a USB drive or a shared folder only you can write to. Never trust a file downloaded over the network this way: only the script checks a download safely. Check the file's value against the one read on the computer that runs Togavsu before you trust it.

1. On Windows, double-click the file, open **Details**, and check that **Thumbprint** matches the SHA-1 thumbprint. If it doesn't, stop. Otherwise go back to **General** and click **Install Certificate**. Pick **Local Machine**, then **Place all certificates in the following store**, then **Browse**, and pick **Trusted Root Certification Authorities**. Click **Next**, then **Finish**.
2. On a Mac, double-click the file and add it to the System keychain. In Keychain Access, double-click Caddy Local Authority and check that the SHA-256 fingerprint matches. If it doesn't, delete it. Otherwise open **Trust** and set **When using this certificate** to **Always Trust**.
3. In Firefox on Linux, and in Chrome on Linux if it still warns, check the SHA-256 fingerprint, then import the file as an authority trusted for websites: in Firefox under Settings > Privacy & Security > Certificates > **View Certificates** > Authorities > **Import**, and in Chrome under Settings > Privacy and security > Security > **Manage certificates**.
4. Close and reopen the browser.

### Choosing the mode

To force a mode, add the line `TOGAVSU_TLS=internal` or `TOGAVSU_TLS=public` to `.env`, then run `docker compose up -d --wait`. Remove the line, or set it to `auto`, to go back to picking by address. Public mode can't get a public certificate for a private name.

## A released install updates its core each night

Inside the update window, the supervisor:

1. checks Chariton Media's release list for a newer core;
2. checks the new image's signature against the Togavsu release key. The key ships inside the supervisor image (`/usr/share/togavsu/cosign.pub`, the same file as `deploy/release/cosign.pub` in this repository); you don't install it;
3. backs up the database;
4. runs the new version's migrations;
5. starts the new core and waits for its health check;
6. points Caddy at the new core and stops the old one.

In a load test, an update with no database change swapped cores with zero failed requests. An update that runs a migration hasn't been tested under load yet. An unsigned image, or one signed by any other key, is refused.

If the signature check, a migration, or the health check fails, the update stops. The old version keeps running. Every admin gets an email about the failure once mail is set up; until then, the notice waits in the supervisor's outbox (`mail-outbox.jsonl` in the `mail_outbox` volume).

A failed update puts the database back by itself when the new core never started. This needs the supervisor from this release or later. The nightly update replaces only the core, so update the supervisor once with the steps under Module network limits on existing installs, below; an older supervisor leaves a failed update's database changes in place. A release's database changes go in one at a time. If one of them fails, or the new core won't start, the supervisor undoes the changes that went in, using each change's down step. It writes down which changes went in as soon as they do, and keeps the container that ran them until that list is written down, so a supervisor that stops partway through an update still knows what to undo when it starts again. If it can't write the list down, it undoes the changes right then. If it stopped before writing the list, or lost Docker's answer while the changes ran, it reads the list from that container's saved log when it starts again. The old core keeps serving the whole time, and anything staff saved during the update stays. If the container that ran the changes can't be removed, the supervisor waits until it's gone, then undoes them, and emails the admin each time. If that delayed undo fails, the supervisor restores the pre-update backup.

Once the new core starts, the supervisor stops undoing. A core that has started can save data in its startup work and background jobs before Caddy sends it a single request. So when an update fails after that point (the new core fails its health check, Caddy won't switch to it, or the supervisor can't confirm where Caddy sends requests), the old core keeps serving, the database changes stay in place, and the admin gets an email naming the backup to restore. Going back is the admin's call, because restoring that backup removes anything saved since. Togavsu never deletes work staff saved.

The supervisor restores the pre-update backup instead when a change has no down step, when the undo fails or Docker shows it never ran, or when it can't tell whether the undo finished or which of the update's changes went in (Postgres can drop its answer to a change that did go in). Before the new core starts, a failed update never stays half done. If the undo finishes and a check right after it reports an error, the changes still count as undone, so the supervisor restores nothing and the email says what the check reported. A restore stops Togavsu while the backup loads, and anything saved after the backup is gone from the live database. The supervisor takes a safety backup just before the restore, so that work is still in Backups. The admin email says which of the two happened. If the supervisor has no pre-update backup to fall back on, the email says the changes are still in place and tells the admin which backup to restore.

Administrative > Updates sets the window and has **Pause automatic updates**. The supervisor reads them before each scheduled update, in the firm's time zone, so a change needs no restart. The same tab has **Update now** and the update history. An update an admin starts runs right away, even outside the window or while updates are paused. Nothing else updates outside the window.

The nightly update replaces only the core. To update the supervisor, Caddy, and Postgres, follow the steps under Module network limits on existing installs, below. Those containers restart for a moment. The firm's data stays in its volumes.

### Check a release's signatures

Run these in the install folder. Start nothing until all five checks pass.

1. Download the images and list the ones the install will run:

   ```sh
   docker compose pull
   docker compose --profile laya --profile laya-train config --images
   ```

2. Find the lines that start with `ghcr.io/charitonmedia/togavsu-core`, `ghcr.io/charitonmedia/togavsu-supervisor`, `ghcr.io/charitonmedia/togavsu-postgres` (the database), `ghcr.io/charitonmedia/togavsu-caddy` (the web front door) and `ghcr.io/charitonmedia/togavsu-laya` (the optional category runtime). Each one reads `<name>:<tag>@sha256:<digest>`, with a 64-character digest. The core line shows twice, once for `migrate`; the Postgres line three times, for `bootstrap`, `postgres` and `dbinit`; and the Laya line twice, once for `laya-train`. The repeats are the same image. If any line has no `@sha256:`, stop. That `compose.yaml` doesn't pin the signed images.
3. Check each image by its digest. Put the digest from that image's line in place of `<digest>`:

   ```sh
   cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-core@sha256:<digest>
   cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-supervisor@sha256:<digest>
   cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-postgres@sha256:<digest>
   cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-caddy@sha256:<digest>
   cosign verify --key deploy/release/cosign.pub --insecure-ignore-tlog=true ghcr.io/charitonmedia/togavsu-laya@sha256:<digest>
   ```

The profiles in `config` only list the optional runtime. The ordinary `pull` and `up` don't pull or start Laya on a new install.

Don't check by tag (`togavsu-core:<tag>`). A tag can move on the registry; Compose starts the digest written in `compose.yaml`.

`--insecure-ignore-tlog=true` skips only a lookup in Sigstore's public log, which doesn't hold Togavsu's signatures. Cosign still checks each signature against the release key. If cosign isn't installed, step 4 of the setup skill (`skills/togavsu-setup/SKILL.md`) runs it in Docker.

### Enable the optional Laya runtime

For setup, see [Train a decision model with your AI](https://github.com/CharitonMedia/togavsu/blob/main/internal/help/guide/06-doc-tender.md#train-a-decision-model-with-your-firms-ai-doc-tender-category-model) or [Configure cloud classification](https://github.com/CharitonMedia/togavsu/blob/main/internal/help/guide/06-doc-tender.md#configure-a-cloud-provider-for-doc-tender-doc-tender-cloud). Both guides are available in Doc Tender under Categories.

The signed runtime has no trained model files. If your firm already uses Laya, keep a copy of the old Compose files and make sure you have a model your firm is authorized to use. The new runtime cannot use weights baked into an old image.

Update the supervisor and Compose files together before your next core-only update (see [Upgrade an older install](#upgrade-an-older-install), below). An older supervisor does not attach a replacement core to the private decision-service network. Until that network is present, the core does not send documents to a plaintext Compose alias; it uses the AI tab's categorizing model instead.

1. Put the authorized model in `laya-models/firm-model/` under your install folder. Keep the model's directory structure intact, including `model.safetensors`, `encoder/` and `tokenizer/`. Do not put client documents or training files in that model folder. Make the files readable by the runtime's container user (UID 65532).
2. Set `TOGAVSU_LAYA_MODEL_DIR=/var/lib/togavsu-laya/firm-model` in your existing `.env` file without changing the other settings.
3. Prepare the runtime for your install type:
   - **Signed release:** Verify the pinned Laya image digest as shown above, then run `docker compose --profile laya pull laya`.
   - **Source install:** From the source checkout, run `docker compose --profile laya build laya`. This builds the CPU runtime locally and does not use or verify a signed image.

   Then run `docker compose --profile laya up -d --pull never --force-recreate laya` from the install folder. This moves an older Laya container onto the new private network without deleting its mounted model folder.
4. Check that the runtime loaded the model. The container being up isn't enough:

   ```sh
   docker compose --profile laya exec -T laya python -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8000/health').read().decode())"
   ```

   Look for `"ok": true` and the name of your model. If the check fails, leave the address unset for a new install or restore your previous working runtime.
5. In **Administrative > Doc Tender**, set **Category model address** to `http://laya:8000`. Set **Categorizing model** under **Administrative > AI** for files the optional runtime can't classify. Clear the address to use the selected AI model for all categories not decided by a rule.

### Use another internal decision service

A compatible service can run under a Compose alias starting with `laya`, such as `http://laya-decision:8000`. For plaintext HTTP, put that service on the install's private `category_model` network. HTTP also works on loopback. A service elsewhere on the firm's private network must use HTTPS with a certificate the core trusts. Public addresses aren't accepted. Use the base address with no path, credentials, or query string.

The service receives `POST /v1/categorize` with JSON fields `name` and `text`. Return HTTP 200 and JSON with a firm `category` key and a numeric `confidence` from 0 to 1. The `model` and `device` fields are optional. An unavailable service, an unknown category or a confidence below the firm's cutoff sends the decision to the categorizing model selected on the AI tab. Use an endpoint your firm authorizes to read document text.

### Upgrade an older install

Follow these steps on every install whose `compose.yaml` and `deploy/` files come from an earlier release, v1.0.0-alpha.1 included. The nightly update replaces only the core, so those files stay as they were until you replace them. Module installs and updates, module network limits, and the optional decision service all need the new files.

1. Take a backup and schedule a maintenance window with no update or restore running. Record the version the firm is serving. If the firm uses an optional decision service, pause Doc Tender in **Administrative > Doc Tender** before maintenance and keep it paused until you verify that service again. This avoids sending queued files to the AI fallback while the service is offline. Keep a copy of the old install files and keep the existing volumes.
2. Copy the new release's `compose.yaml` and matching `deploy/` files from the install zip into the existing project folder. Leave `.env` and any `compose.override.yaml` as they are. If you edited `deploy/caddy/Caddyfile` by hand so Togavsu would trust a web server in front, the copy undoes that: add `TOGAVSU_TRUSTED_PROXY` to `.env` instead (Behind a web server you already run, above). [Pull and verify the new images](#check-a-releases-signatures). Make sure the release you copied is not older than the version already serving.
3. From the same Compose project, run `sh deploy/upgrade/recompose-core.sh` (use WSL on Windows and include your usual Compose project options if you use them). Requests pause during this step. A plain `docker compose up` can start a second core after a nightly update. The maintenance script stops the current serving core even if Compose did not create it, clears Caddy's saved upstream, and starts one Compose core on the new networks. It keeps any supervisor-owned core stopped for diagnosis, along with the backups and all volumes. If it stops with an error, fix the reported step and run the script again. It carries on from where it stopped. Don't start a core any other way.
4. Open the site and confirm `/api/v1/health` shows the expected version. Future core updates keep the private decision network attached.
5. v1.0.0-alpha.1 ran a Laya container by default. Laya is optional now, and the new Compose file can't start while that container holds the old network, so the maintenance script stops and removes it. It removes only the container. Your mounted models and every volume stay. If you are keeping Laya, follow [the optional Laya setup steps](#enable-the-optional-laya-runtime) to start it on the new network. If you aren't, clear the category model address. If Doc Tender was on before maintenance, turn it back on only after the service you are keeping passes its health check, or after you have cleared the optional address and confirmed the desired categorizing model on the AI tab.

### Module network limits on existing installs

A nightly core update can arrive before you've updated the install's Compose files and supervisor. The core still starts. Existing modules keep the access they have now. Until you finish the steps below, module network limits stay off and every admin sees a notice about it.

To turn the limits on, in this order:

1. Copy the new release's `compose.yaml` and its matching `deploy/` files from the install zip over the old ones. Keep the existing volumes.
2. Pull and check the new images with [Check a release's signatures](#check-a-releases-signatures) before you start them.
3. From the install folder, run `sh deploy/upgrade/recompose-core.sh` (use WSL on Windows and include your usual Compose project options if you use them). Requests pause during this step. The script recreates the supervisor on the new image and module network settings and starts one core on the modules network. Before it starts that core, it rebuilds the database's indexes when needed: an install made before v1.1.0-alpha.1 built them under the older PostgreSQL image, which sorts text differently, and the script prints one line for each database it rebuilds. A large database takes longer, and the script sets no time limit, so let it finish. If it stops and says unfinished module work is holding locks, a module's interrupted change would block the rebuild and only a core can finish it: run the `docker start` command the message gives, wait a minute, then run the script again. Don't use a plain `docker compose up` here: after a nightly update it can start a second core. Restarting the old core container doesn't add the modules network.

These are the first three steps of [Upgrade an older install](#upgrade-an-older-install). Follow that section's remaining steps to check the result.

The core then logs `module_egress=enabled` at startup and clears the admin notice. Later core updates use the new supervisor's module network setup.

## Backups run every night and before every update

A backup holds the database, every module's tables included, the file bytes from every storage backend that has backups turned on, and the data folder of each module that keeps files on disk. Before the copy, each module is asked to finish the work it has started. A module that hasn't answered within 3 minutes is copied as it is, every admin gets one email naming it, and the next backup asks it again. Local copies stay on the backup volume for 30 days by default.

On the 1st of each month, by default, the supervisor restores the newest backup into a temporary database and compares record counts. Each backup gets a checksum when it's written and again when it's copied. A failed backup or test restore is emailed to every admin, the same as a failed update.

Administrative > Backups and logs sets the backup time, the test-restore day, and how long local copies stay. The supervisor reads them before each run, in the firm's time zone, so a change needs no restart. **Log retention** there removes old files from the supervisor's log folder. Before the supervisor removes a core or module container, as when an update replaces the core, it saves that container's logs to that folder, so they're kept as long as the setting says. If the save fails or takes more than 10 seconds, no file is kept and the removal goes ahead. Logs of containers still running stay in Docker, under the server's own logging settings.

The same tab has **Back up now**, a **Download** link on each backup, and **Backup destinations**. A destination gets a copy of every automatic backup and keeps its own retention. It can be a local or network path, S3-compatible storage, or SFTP.

**Keep at least one copy off this computer.** A dead disk takes every backup stored on it.

Each backup carries the field encryption key, sealed with the backup passphrase. That key locks the firm's saved secrets, such as the mail server password, AI provider keys, storage backend credentials, module secrets, and two-factor sign-in, so a restore on another computer opens them with no extra step.

## Backup and update jobs through the API

Each of these has a screen under Administrative, and an agent or script can do the same through the API. Make a token under Administrative > Agents and API with the scope listed. Send it in an `Authorization: Bearer <token>` header, to `https://<your address>` plus the path shown. The update and backup calls also work over `/mcp`, downloading and uploading a backup file included. Over `/mcp` the file moves in parts: download with a `Range` header and upload with `Content-Range` (see [docs/api/mcp.md](../api/mcp.md#raw-files)).

An older supervisor sends the whole backup for every part. When that happens, the core saves one copy of the backup and sends each part from that copy, so the server needs free disk space as big as the backup. The core deletes the copy after it sends the last part. Big backups download faster after you update the supervisor with the steps under Module network limits on existing installs.

| Job | Call | Scope |
|---|---|---|
| Start an update now | `POST /api/v1/updates` | `updates:admin` |
| Read the update history | `GET /api/v1/updates` | `updates:admin` |
| Make a backup now | `POST /api/v1/backups` | `backups:admin` |
| Download a backup as one encrypted file | `GET /api/v1/backups/{backup_id}/download` | `backups:admin` |
| Add a backup destination | `POST /api/v1/backup-destinations` | `backups:admin` |
| Restore a backup | the steps below | `backups:admin` |
| Call off a restore waiting on its countdown | `DELETE /api/v1/restores/scheduled` | `backups:admin` |

## Restore a backup

A restore stops work for everyone while it runs. Togavsu warns every signed-in user first with a countdown, so they can save what they're working on.

In the dashboard, open Administrative > Backups and logs > **Restore a backup**. Pick a backup on this server or choose a downloaded backup file, set how many minutes to warn signed-in users (0 starts it at once), add a reason they see if you like, enter the backup passphrase, tick the box, and click **Restore**.

Through the API:

1. Find the backup. `GET /api/v1/backups` lists the ones this install holds. For a downloaded file, send its bytes to `POST /api/v1/backup-uploads?backup_id=<the file name without .tgbk>`. The answer holds an `upload_token`. A large file can go in parts, each with a `Content-Range` header; the restore takes the token once `complete` is `true`.
2. Set the restore: `POST /api/v1/restores` with `backup_id` or `upload_token`, plus `passphrase`. The passphrase must match this install's backup passphrase. Add `reason`, up to 300 characters, to tell staff why; they see it with the countdown. The answer is 202 with `status` `scheduled` and `starts_at`, the time the restore starts.
3. Until then, `GET /api/v1/restores/scheduled` shows the waiting restore and its `seconds_left`. `DELETE /api/v1/restores/scheduled` calls it off, and staff see that it was called off.
4. At `starts_at`, Togavsu starts the restore as the admin who set it. It's the newest one in `GET /api/v1/restores`; follow it with `GET /api/v1/restores/{restore_id}`.

The countdown lasts `backups.restore_warning_minutes` minutes, 10 by default. Change it with **Restore warning** under Administrative > Backups and logs, or send `warning_minutes` (0 to 240) with one restore. `warning_minutes` 0 skips the countdown and starts the restore at once, for an emergency; the answer is then 201 with the restore's `id`. A wrong passphrase or a bad source is refused before anything is set, so a refused request never starts a countdown. Only one restore can wait at a time. Another one answers `conflict` until the waiting one starts or you call it off.

What staff see:

- A banner on every page with the countdown, the reason, and the date of the backup Togavsu goes back to. In the last minute it tells them to save now.
- While the restore runs, a box over the page they're on. What they typed stays on the page under it, and nothing on it tries to save until Togavsu is back. Then the box offers **Reload page** and **Close**.
- Anyone who loads a page while the core is stopped gets a page saying Togavsu isn't answering, which tries again every 10 seconds. API and `/mcp` callers get 503 `unavailable` with `Retry-After: 10`.
- After it finishes, a notice for 24 hours says when Togavsu was restored and from which backup, or that the restore didn't finish.

The countdown lives only in the running core. If the core restarts during the countdown, for an update or a server restart, the waiting restore is dropped and nothing starts later on its own. The core's log notes it. Set the restore again if you still need it.

**Going back to an older core.** A finished upload is saved as `<token>.uploaded.tgbk` in the `backup-uploads` folder of the `core_data` volume (`/var/lib/togavsu-core/backup-uploads` inside the core). An older core, from before uploads were saved this way, reads only `<token>.tgbk`. If you go back to one, rename each `.uploaded.tgbk` file in that folder to `.tgbk` before you restore it, or the older core won't find the upload.

The supervisor checks the file and takes a safety backup of the current state. Then it restores the database, the file bytes, and each module's data folder, and brings the core back with no step from you. Until the files are back in place, Togavsu shows "Togavsu is finishing a restore" and takes no work.

The restore's status lists each module's data folder under `module_data`. A module installed after the backup keeps its folder as it is and stays stopped, because the restored database doesn't have it; install it again to use it. A module whose installed version differs from the backup's gets its folder back and stays stopped until you install the backup's version. A module that was disabled and enabled after the backup has new logins, so its line says to reconnect it. If a module's folder can't be put back, the rest of the restore still finishes, the status says which module, and every admin gets an email naming the safety backup that holds the folder from before the restore. Run the restore again once the module is fixed.

Modules whose copies, versions and logins match resume after file import; uncertain modules remain stopped and are listed under `modules_stopped`. Read each reason before starting one. To reconnect an enabled module after correcting the problem, use Reconnect under Administrative > Modules.

Work staff saved after that backup isn't lost. While the restore runs, the supervisor collects every record that differs from the backup and lists it under Administrative > Backups and logs > **Work saved after a restore**, grouped by matter. Bring records back one at a time or all at once, or leave them out. The list stays until you delete it. Through the API it is `GET /api/v1/carryovers`, with `bring-back` and `leave-out` under each list.

To move Togavsu to a new computer, install it there ([Install](#install)), finish first-run setup with a throwaway admin, and restore the latest backup from the old computer. The restored firm's users, settings, and files replace the throwaway setup.

The backup carries the key to the firm's saved secrets (the mail server password, AI provider keys, storage backend credentials, module secrets, and two-factor sign-in), so they keep working on the new computer. A backup made before Togavsu started carrying that key still restores there, but those secrets won't open. The restore's status (`reenter` in `GET /api/v1/restores/{restore_id}`) and the restore notice list each one to enter again under Administrative, and users listed under two-factor sign-in set it up again. Make a fresh backup on the old computer right before you move and none of this comes up.

## Removing Togavsu

`docker compose down` stops the stack and keeps every volume. `docker compose up -d --wait` brings the same firm back.

**`docker compose down -v` deletes the firm for good.** It removes the database, the files, the backups on the local backup volume, and the generated keys in the `appsecrets`, `adminsecrets`, and `backupkey` volumes. Download a backup first and keep the backup passphrase.

## Troubleshooting

- **The browser warns about the certificate.** On a local certificate, that computer doesn't trust it yet; see Certificates, above. If it did before, Togavsu may have been reinstalled with new data, which makes a new certificate: run the trust script again. For a public domain, check DNS, inbound ports 80 and 443, and `docker compose logs caddy`. Public mode gets and renews the certificate on its own.
- **Preflight or `docker compose up` says a host port is in use.** Leave the other listener running. Set `TOGAVSU_BIND_ADDRESS` to a free local address, or set `TOGAVSU_HTTP_PORT` and `TOGAVSU_HTTPS_PORT` to free ports, in `.env`. Run `python3 deploy/install/preflight.py` again, then start Togavsu. Do not edit `compose.yaml`. A public certificate still needs host ports 80 and 443 reachable from the internet. If the other listener is a web server you want to keep, see Behind a web server you already run, above.
- **Links or redirects carry a port staff can't reach.** Togavsu is behind another web server and `TOGAVSU_PUBLIC_HTTPS_PORT` isn't set. Put `TOGAVSU_PUBLIC_HTTPS_PORT=443` in `.env` and run `docker compose up -d --wait`. If the nightly update has replaced the core since the install, wait for a maintenance window and follow Upgrade an older install, above.
- **Startup fails with "all predefined address pools have been fully subnetted".** Docker has no address range left for Togavsu's networks. Run `python3 deploy/install/preflight.py --fix-networks`, then start Togavsu again. An install with older files has no such option: copy `deploy/install` from the new release's install zip first.
- **Preflight says a bind address or port is invalid.** Use an IPv4 address for `TOGAVSU_BIND_ADDRESS` and whole numbers from 1 to 65535 for the two ports. HTTP and HTTPS must use different host ports.
- **Startup fails with "domain file does not match TOGAVSU_DOMAIN".** It shows in `docker compose logs bootstrap`, with the address this install was first started under. Put that address back in `.env`. If that address was a mistake and nobody has finished first-run setup, start over with the right one: correct `.env`, run `docker compose down --volumes`, then start Togavsu again. **That command erases the database and every file in it, so never run it on an install a firm has used.**
- **The core keeps restarting.** Run `docker compose logs core`. If it says "the append-only tables are not sealed", the `migrate` step didn't run or failed. Read `docker compose logs migrate`, fix what it reports, then run `docker compose up -d --wait` again.
- **Something inside Togavsu is wrong.** Use Report a problem at the bottom of the sidebar. The report is saved and emailed to the firm's admins.
