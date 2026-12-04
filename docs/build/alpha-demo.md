# Alpha public demo scope (PR 105)

The `alpha-demo` task builds the free hosted demo that resets every hour, under
core PRD sections 5, 6 and 8.7, on batch2 with `alpha-lawpay-core` merged in. It
is built manually in PR 105 and held in the controller, so no controller lane
starts for it.

Patrick approved the hosted demo on Dec 3, 2026 ("I would like a free to play
hosted test site that resets every hour") and approved the demo's one-click role
sign-in buttons on Dec 4, 2026 at 5:24 PM CT.

Required behavior:

- The demo is a separate core build selected by the Go build tag `demo`. No
  setting, flag or environment variable turns it on in a normal install.
  Release builds must not contain the demo's setup commands, host-only setup
  routes or sample firm; release health reports `"demo": false` and the release
  image label `togavsu.demo` is `false`, checked by
  `scripts/release/check-non-demo.sh`.
- `core setup-test-install` and `core load-sample-firm` exist only in the demo
  build. They reach the running core only through `/internal/v1` routes that
  answer loopback callers holding the supervisor secret. Setup refuses a
  finished install and requires an `@example.test` admin; it never prints a
  password or passphrase. The sample firm is fictional, loads once per install
  (an audit record marks the start of a load) and sends no email.
- The sign-in screen offers Admin, Attorney, Staff, Accountant and Client
  buttons that sign in the matching sample accounts with no password, through
  regular audited sessions. A button refuses an account outside
  `@example.test`, an account changed from its sample form (name, email, roles,
  active state, linked contact or forced password change) and an account with
  two-factor set up. Two-factor setup is refused on those accounts, and a typed
  password sign-in to them fails. There is no typed password-free sign-in.
- Outbound mail goes only to `TOGAVSU_DEMO_SMTP` or is held and reported as not
  sent. Payments record fictional charges and refunds; no card is charged and no
  third-party payment script loads. AI, module execution and install, the
  marketplace, updates, outbound webhooks, backups and restores and storage
  reconfiguration are refused inside their services. External-service and
  security settings and the editor run limits are locked; ordinary firm
  settings stay editable. Uploads are capped at 10 MiB.
- Every full page shows a banner with the next hourly reset in the firm's time
  zone, styled from the core; htmx fragments and file downloads get no banner.
  The supervisor recognizes the demo image label and skips scheduled work,
  backups and update checks.
- The hourly wipe and rebuild run on the hosting machine, outside this
  repository; `docs/release/DEMO.md` describes the build, setup and limits.

Acceptance cases. The release build must still pass each case below exactly as
written; the demo build changes only what this list names, and nothing else:

- AC-001: the release build reaches first-run setup as written. The demo build
  is set up by `core setup-test-install` instead, and refuses a second setup.
- AC-035: the release build's fresh install and seed data stay as written. The
  demo build loads the fictional sample firm once per install, on top of them.
- AC-008: invoices still draft, approve, send and void; in the demo build the
  send goes only to `TOGAVSU_DEMO_SMTP` or is held and reported as not sent.
- AC-018: audit records every demo write, sign-in buttons included; backups and
  restores are refused in the demo build only.
- AC-029: every setting keeps its admin tab and default; the demo build refuses
  changes to the locked external-service, security and editor run limit
  settings.
- AC-030: the demo build adds no environment read outside bootstrap and no
  tunable outside the registry, and the release build still passes the check.
- AC-039: the demo build caps uploads at 10 MiB; versions and wall checks are
  unchanged, and the release build keeps the 1 GB resumable upload.
- AC-042: editor runs behave as written; the demo build locks their limits.

Required checks: the core and supervisor tests must cover the release build
without the demo code and the demo build's sign-in, settings lock, mail, payment
and banner behavior.
