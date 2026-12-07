# Public demo build

A public demo is a separate build of the core, compiled with the Go build tag
`demo`. It cannot be enabled by a setting, flag or environment variable on a
normal installation. Published release images are **never demo builds**, and the
demo's setup commands, host-only setup routes and fictional sample firm exist
only in demo-tagged source files, so a release binary does not contain them.
Release acceptance requires `/api/v1/health` to report `"demo": false` and the
shipped image's `togavsu.demo` label to be `false`; the fresh-install acceptance
script runs `scripts/release/check-non-demo.sh` to check both.

## Build

The Dockerfile supports empty tags for release or `demo` for the public demo;
unsupported variants fail the build:

```sh
docker build -f deploy/core.Dockerfile --build-arg TOGAVSU_BUILD_TAGS=demo -t togavsu-core:demo .
```

For local development, use `go build -tags demo ./cmd/core`. A source build makes
local, unsigned images; it has no release signatures to verify.

## Set up a demo stack

Use a separate, isolated demo stack with its own database and file volumes. Keep
the core service running; these commands reach it over its loopback-only,
supervisor-authenticated connection, so the site sees the new data immediately:

```sh
docker compose exec core /usr/local/bin/core setup-test-install \
  --firm-name "Chariton Valley Law Group (Sample)" --time-zone America/Chicago \
  --admin-email admin@example.test --admin-name "Fictional Demo Admin"
docker compose exec core /usr/local/bin/core load-sample-firm
```

`setup-test-install` refuses a finished installation and requires an
`@example.test` admin. It runs the normal first-admin setup with a random password
and backup passphrase that nobody sees, retires the setup code and syncs the
passphrase to the supervisor's passphrase file; it never prints either secret.

`load-sample-firm` adds fictional people and a business, attorney, staff,
accountant and client accounts, matters, a historical No-Go conflict decision,
time and expenses, draft and delivered invoices, trust activity, plain text
documents and upcoming calendar items. Invoice delivery is by file; no sample
email is sent. Dates are relative to the run date in the firm's time zone. Sample
accounts get random passwords nobody sees. An audit-log entry marks the **start**
of a load, so a second run is refused even after an interruption; reset the demo
stack before trying again.

Caddy for the demo stack must block `/internal/v1/*` from outside. The core also
answers those paths only from loopback with the supervisor secret.

## Signing in

The demo sign-in screen prints one login above the normal sign-in form:
username `Demo`, password `Demo` (any letter case). It signs the visitor in as the
sample firm's admin. The login is a fixed value in the demo build's code, not an
account in the database, so every hourly reset keeps it; a normal build refuses
it and goes through the usual email and password check. Under the form, buttons
offer Admin, Attorney, Staff, Accountant and Client. Demo/Demo and the buttons
take the same path: they work from public client addresses, refuse posts from
another site, use regular audited sessions, and refuse accounts outside
`@example.test`. Demo/Demo skips the admin account's own password and the
failed-sign-in lockout, the same way the Admin button does. Two-factor can't be set up on the accounts behind the buttons, so a
visitor can't lock the next one out, and the buttons never stand in for a second
factor: an account that has one is refused. The accounts behind the
buttons can't be renamed, given another email or roles, deactivated, or forced to
change their password until the next reset; accounts visitors create stay fully
editable. These refusals come before anything is written. A No-Go on a matter
whose client is the Client-button account records that account as not locked
instead of failing. A permanent banner shows the next hourly reset in the firm's time zone.

## What the demo turns off

Set `TOGAVSU_DEMO_SMTP=host:port` **in the demo core container's hosting
configuration** to route every outbound message to the hosting operator's mail
catcher, without SMTP authentication or TLS. With that variable empty, mail is
held and reported as not sent. Runtime mail settings cannot override it. Do not
point it at an Internet mail relay.

Payments record fictional charges and refunds through the usual billing and
trust records; no card is charged and no third-party payment script loads. AI,
module execution and installation, the marketplace, updates, outbound webhooks,
backups/restores and storage reconfiguration are unavailable. Use the matching
supervisor version: it recognizes the core image's immutable `togavsu.demo=true`
label and skips scheduled work, refuses backups and update checks, and never
prunes backup destinations for that image. External-service and security
settings are locked; ordinary firm settings remain editable. Uploads are limited
to 10 MiB each, including resumable and editor uploads.

**Never put real client data or real credentials in a public demo.** The hosting
operator supplies network isolation and destroys and rebuilds the database and
file volumes at the top of every hour, including every session, token and secret.
The core displays this reset promise; it does not schedule or perform the wipe.
