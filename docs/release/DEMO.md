# Public demo: a separate `demo` build that the host wipes every hour

The public demo runs its own build of the core, compiled with the Go build tag `demo`. No setting switches a normal install into a demo. Published release images are **never demo builds**. The demo's setup commands and its fictional sample firm are compiled only into the demo build.

**Never put real client data or real credentials in a public demo.**

To confirm a running install isn't a demo build:

1. In the install folder, print the core's image id: `docker inspect --format '{{.Image}}' "$(docker compose ps -q core)"`
2. On that same computer, from a clone of this repository with `curl` and `python3` installed, run `sh scripts/release/check-non-demo.sh https://<your address> <image id>`.

The check passes only when the install's `/api/v1/health` reports `"demo": false` and the image's `togavsu.demo` label is `false`. The install has to be running, since the check reads its health page.

## Build

```sh
docker build -f deploy/core.Dockerfile --build-arg TOGAVSU_BUILD_TAGS=demo -t togavsu-core:demo .
```

`TOGAVSU_BUILD_TAGS` takes `demo` for the demo or no value for a release. Any other value fails the build. For local development, `go build -tags demo ./cmd/core` builds the demo core binary. Images you build yourself are local and unsigned.

## What the demo host has to provide

The stock `compose.yaml` builds `togavsu-core:local` with no build tag. That's a release build. Run the setup commands below on it and they stop with `core: unknown command`. Nothing in this repository runs a stack on `togavsu-core:demo` yet. The host has to supply:

- a Compose setup whose `core` and `migrate` services both run `togavsu-core:demo`, with a database and file volumes of the demo's own;
- the supervisor version that matches the core. It reads the core image's `togavsu.demo=true` label and then runs no backups or update checks for that image;
- a Caddy rule that blocks `/internal/v1/*` from outside, which the stock Caddyfile lacks. The core already refuses those paths to any caller without the supervisor's secret;
- a mail catcher for `TOGAVSU_DEMO_SMTP` (see What the demo turns off);
- the hourly wipe (see the last section);
- network isolation for the demo;
- the six preloaded modules' signed package files and their container images, already in the demo's Docker engine (see Modules in the demo);
- a folder of signed package files for the demo marketplace to list, mounted into the core with `TOGAVSU_DEMO_CATALOG` set to its path (see The demo marketplace).

## Set up the demo stack

With the demo core running, run:

```sh
docker compose exec core /usr/local/bin/core setup-test-install \
  --firm-name "Chariton Valley Law Group (Sample)" --time-zone America/Chicago \
  --admin-email admin@example.test --admin-name "Fictional Demo Admin"
docker compose exec core /usr/local/bin/core load-sample-firm
```

`setup-test-install` refuses an install that's already set up. The admin email has to end in `@example.test`. The command runs the normal first-admin setup with a random password and a random backup passphrase. Neither one is printed. It retires the setup code too. The supervisor gets its own copy of the passphrase.

`load-sample-firm` adds a fictional firm: people and a business; attorney, staff, accountant, and client accounts; matters; a past No-Go conflict decision; time and expenses; draft and delivered invoices; trust activity; plain text documents; and upcoming calendar items. Dates count from the day you run it, in the firm's time zone. Invoices are delivered as files. No sample email goes out. Sample accounts get random passwords nobody sees.

Then preload each of the six modules from its signed package file, one command per module:

```sh
for m in client-portal documents intake discovery workflows matter-wiki; do
  docker compose exec -T core /usr/local/bin/core load-demo-module --package - < "$m.signed.json" || exit 1
done
```

The sample load runs once per stack. The audit log marks the **start** of each load. A second run is refused, even after an interrupted first one. To load again, reset the stack first.

## Signing in

The demo sign-in screen prints one login above the normal form: username `Demo`, password `Demo`, in any letter case. It signs the visitor in as the sample firm's admin. The login is a fixed value in the demo build's code, not an account in the database, so every hourly reset keeps it. A normal build refuses it and runs the usual email and password check.

Under the form are buttons for Admin, Attorney, Staff, Accountant, and Client. Demo/Demo and the buttons take the same path: visitors from the internet can use them, a post from another site is refused, each opens a normal audited session, and any account outside `@example.test` is refused. Demo/Demo skips the admin account's own password and the failed-sign-in lockout, as the Admin button does.

Two-factor can't be set up on the accounts behind the buttons, which keeps one visitor from locking the next one out. The buttons never stand in for a second factor either: an account that has one is refused.

Until the next reset, visitors can't change the button accounts' details or turn them off. Accounts that visitors create stay editable.

A banner on every page shows the next hourly reset in the firm's time zone.

## What the demo turns off

Set `TOGAVSU_DEMO_SMTP=host:port` under the `core` service's `environment:` in the demo's Compose file to send every outbound message to your mail catcher. The demo connects with no SMTP sign-in and no TLS. If the value is empty, mail is held and reported as not sent. Mail settings inside the app can't override it. Don't point it at an internet mail relay.

Payments are fictional: charges and refunds post through the normal billing and trust records without touching a card. The payment form loads no third-party script.

These are off: AI, installing modules from a file, updating modules, changing module settings, updates, outbound webhooks, backups and restores, and storage changes. Their settings are locked. So are the settings for mail, LawPay, the payment processor, security, and files, plus the editor's run limits. Eight of those stay editable:

- LawPay's consult fee, emergency fee, minimum deposit, and maximum deposit;
- the file settings for default folders, upload size, upload chunk size, and drop-folder wait.

No upload can pass 10 MiB, whatever the upload size setting says. That includes resumable and editor uploads.

## Modules in the demo

The demo runs six modules: Client Portal, Documents, Intake, Discovery, Workflows and Matter wiki. The host's reset preloads them after the sample firm with `load-demo-module`. The Client button then lands on a working client portal with the sample client's matters, documents, invoices and messages, and the firm side gets each module's tabs and panels.

`load-demo-module` takes one module's signed package file (the `.signed.json` its release publishes), on standard input with `--package -` or as a path inside the core container. It runs the same signature and package checks as an install from the Modules tab: the package has to be signed by a trusted key, such as the built-in Chariton Media key. It accepts only the six modules the demo build lists, and refuses any other package even when its signature passes. It then approves the permissions the module asks for as the sample firm's admin and turns it on. Network permissions are declined; the demo reaches nothing outside its own stack.

The supervisor starts each module's container from the image and digest its package names. The demo's network has no internet, so put those images in the demo's Docker engine ahead of time; the supervisor uses a local copy when one is there.

Visitors can use the modules the way a firm's staff and clients do, including Intake's public pages under `/p/intake/`. They can't update, turn off, remove or change the settings of a preloaded module. Anything a module does with AI fails, since AI is off, and modules hear no core events, so nothing that waits on an event (a workflow trigger, a wiki build when Doc Tender finishes a file) starts by itself.

## The demo marketplace

The demo's network has no internet, so its marketplace is a folder on the demo host. Set `TOGAVSU_DEMO_CATALOG` on the `core` service to a folder mounted into the core, and put signed package files (`*.signed.json`) in it. The Modules tab lists each file as a marketplace listing with its version, author, price, permissions and network hosts. A file that can't be read as a signed package is left out. Without the folder, the tab says the marketplace can't be reached. A release build ignores the variable.

Put there the modules that need an outside account: Email, LawPay and DocuSeal, QuickBooks, Phone, Phone for Zoom and Phone for Google. Visitors can browse them; each shows "Browse only in the public demo" and can't be installed. The demo publishes no flags or pulls, and its signing keys are the core's own trusted keys.

The demo build names one listing a visitor may install, `quick-notes`, so a visitor can see how a marketplace install goes. Once its signed package file is in the folder and its image is in the demo's Docker engine, the Install button installs it through the normal checks (a trusted signature, then the visitor's permission decisions, with network permissions refused), and a visitor can then turn it off, back on, or remove it. Until the reset, it stays as the visitor left it. Every other module stays out of reach of the install, permission, enable, disable and remove forms.

## The hourly reset is yours to run

The core shows the reset time but never runs the wipe. At the top of every hour, destroy and rebuild the demo's database and file volumes. Every session and stored secret goes with them.

Consultation fees stay editable: `lawpay.consult_fee_enabled`, `lawpay.consult_fee_cents`, and `lawpay.emergency_fee_cents`. Fresh installs start with charging on, a $175 standard fee and a $500 emergency fee. The demo sample firm loader keeps charging on and sets fictional standard and emergency fees of $150 and $400.
