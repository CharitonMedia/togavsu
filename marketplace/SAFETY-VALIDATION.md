# Lane M validation and integration notes

December 6, 2026. Branch `mkt-m`. Starting revision: `db72978`.

## Changes

The service now requires verified author email and the applicable one-time registration
fee before publishing. It supports email resend and expiry, optional DNS TXT verification,
account lockout, per-IP request limits, and trusted proxy handling. Signup keeps its
existing three response fields. The profile endpoint exposes the new account status.

Uploads run `modulekit.CheckPackage`, require an explicit network key, and enter a durable
pending scan queue. The HTTP scanner worker applies malware, vulnerability, secret, image,
and port decisions. It retries scanner failures, sends one warning after three failures,
and resumes after restart. Pending and rejected uploads stay out of public reads.

Periodic rescans, report takedowns, distinct-reporter thresholds, bans, key revocation,
operator restore/unban, and a durable SMTP outbox are implemented. The command starts the
three background loops. Tests drive ticks directly and use HTTP scanner/Stripe fakes,
an injected DNS resolver, and an injected mail sender. No test contacts a registry,
Stripe, or SMTP.

Production changes are in `marketplace/market.go`, `store.go`, `config.go`, `fixed.json`,
`server.go`, the new `safety.go`, `safety_http.go`, `scans.go`, `fees.go`, and `outbox.go`,
the marketplace command and templates, plus `deploy/marketplace/config.json` and the
`KindMalware` constant in `internal/marketplace/wire.go`. The README documents all settings
and endpoints. Compose, the scanner, and core install/egress code are unchanged.

## Results

Environment: Go 1.22.12. Docker is unavailable. Both provided Postgres test database
variables are set. No dependency was added. No shell script changed, so `bash -n` does
not apply.

- `gofmt` on changed Go files: clean.
- `go vet ./...`: passed.
- `git diff --check`: passed.
- `python3 -m unittest discover -s tests -p test_catalog.py`: 11 passed.
- `python3 scripts/release/check_debt.py`: passed; 112 markers and 70 ledger entries.
- The focused normal marketplace run for email verification, dummy checkout, signed
  Stripe checkout/webhooks, login lockout, IP limits, install-check/network refusal,
  outbox retry/old state, config, no module billing, local-only test helpers, and signing
  key claim ownership: passed.
- `go test ./marketplace/... ./internal/marketplace`: failed, with 30 top-level failures.
  Twenty-four marketplace cases depend on the missing shared network parser change.
  Six shared Postgres cases use the old publication fixture described below. There
  were no panics. This is not a passing integrated revision.
- A temporary Go build overlay added only acceptance of the `network` field to the old
  shared manifest struct. With this overlay, `go test ./marketplace/...` and
  `go test -race ./marketplace/...` passed. This preview exercised service transitions
  using valid empty network lists. It did not test lane C's network validation or core
  enforcement. The overlay was removed and is not committed.

The new safety suite contains 18 test groups, including each scan verdict, partial
malware findings, scanner connection failure, durable retry, pending update visibility,
rescan malware/critical findings, reports below and at threshold, distinct IPs and report
window expiry, rejected historical uploads, report-form and operator CSRF, and ban/unban
key behavior.

Existing marketplace tests now use verified authors, core-compatible gzip/block-YAML
packages, 202 responses, and a fake scanner. The old test that prohibited all SMTP,
Stripe, and fee settings conflicts with the December 6 contract. Its assertions now
allow author registration and mail while retaining the checks against module sales,
subscriptions, licenses, refunds, and payment details in public listings.

## Work left for integration

1. Merge lane C's shared manifest/network validator. The current shared parser refuses
   `network` as an unknown field. Lane M deliberately keeps the real
   `modulekit.CheckPackage` gate. It has no bypass or duplicate network validator.
2. Update the publication fixture in `internal/marketplace/ac015_pg_test.go`. It currently
   creates raw tar packages with a minimal JSON manifest, does not verify the author,
   and expects immediate HTTP 201 publication. It needs core-compatible gzip/block YAML,
   explicit network, verified email, a local fake scanner, 202 acceptance, and a scan
   tick before listing/install assertions. This fixture is outside lane M's permitted
   shared-package change. The affected cases are `TestPGFlagAndPullAlertInstalledFirms`,
   `TestPGVersionFlagAndSchedule`, `TestPGHTTPRoutes`, `TestComposeMarketplaceHTTPTrust`,
   `TestCachedMarketplaceKeysSurviveUnsetAddress`, and
   `TestPGCurrentVersionFlagStaysOnThatVersion`. The Postgres suites were run against the
   provided databases, but those six cases stop at publication.
3. Reconcile the old marketplace Login entry in `PONYTAIL-DEBT.md`, which still says
   there is no lockout or IP limit. Lane M removed that obsolete source marker and
   implemented both controls. The ledger is outside this lane's file scope.
4. After integration, rerun the normal marketplace and shared Postgres suites. Live
   scanner tools, Docker deployment, real Stripe, and SMTP delivery were not exercised.

The simplification review retained the existing atomic JSON store and shared install
checker, used only existing dependencies and the standard library, and added no new
shortcut markers. The existing single-process/state-size ceiling still applies.

Lane diff: 3,150 added, 128 removed; net +3,022 lines. The debt ledger still has 70 entries.
