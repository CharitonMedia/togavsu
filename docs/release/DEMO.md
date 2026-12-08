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
- network isolation for the demo.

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

These are off: AI, running and installing modules, the marketplace, updates, outbound webhooks, backups and restores, and storage changes. Their settings are locked. So are the settings for mail, LawPay, the payment processor, security, and files, plus the editor's run limits. Eight of those stay editable:

- LawPay's consult fee, emergency fee, minimum deposit, and maximum deposit;
- the file settings for default folders, upload size, upload chunk size, and drop-folder wait.

No upload can pass 10 MiB, whatever the upload size setting says. That includes resumable and editor uploads.

## The hourly reset is yours to run

The core shows the reset time but never runs the wipe. At the top of every hour, destroy and rebuild the demo's database and file volumes. Every session and stored secret goes with them.
