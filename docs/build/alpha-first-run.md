# Alpha first-run scope (PR 103)

This is the built scope of the `alpha-first-run` task, based on batch2 with
`alpha-lawpay-core` merged in. LawPay behavior is outside this task.

`core setup-test-install --firm-name NAME --time-zone ZONE --admin-name NAME
--admin-email EMAIL` finishes a fresh disposable installation from its running
core container. It requires no setup screen, password or two-factor enrollment.
It creates the first admin with no usable password, enables `install.test_install`
and `security.password_optional`, retires the first-run setup code, and generates
a backup passphrase. That passphrase stays in the encrypted setting and syncs to
the supervisor's passphrase file; the command does not print it. A completed
installation refuses another setup. These are operator commands for fictional
test data, not an agent's installation procedure for a real firm.

`core load-sample-firm` adds fictional users, contacts, matters, a historical
No-Go decision, time and expenses, invoices, trust activity, documents and
calendar items. It requires test-install mode and email-only sign-in. It sends
no sample email. The sample-load marker records the start, so another load is
refused even after interruption; restore or reset the disposable copy to retry.
Both commands use loopback transport authenticated with the supervisor secret
and respect the restore hold. Caddy blocks `/internal/v1/*` at the public edge.

`core setup-link` prints the first-run URL with the current setup code filled in.
The setup page removes the code from the address bar and still validates it on
submission. A completed install refuses the command. Normal first-run setup
continues to ask for the firm's details, admin password and backup passphrase.

All core subcommands (`serve`, `migrate`, `check`, `setup-code`, `setup-link`,
`setup-test-install`, `load-sample-firm`) read installed `database_url`,
`field_key`, `supervisor_token` and `domain` secret files when their environment
values are absent. Explicit environment values win. The installed-domain
mismatch refusal remains in force.

Caddy uses `default_sni` so IP-address access works. Automatic TLS uses public
ACME certificates for public hostnames, with Let's Encrypt and ZeroSSL fallback,
and internal certificates for localhost, IP addresses, single-label names and
private suffixes. `TOGAVSU_TLS=internal` or `public` overrides that selection;
`auto` restores it. A public override cannot make an ineligible name eligible.
See [Installing and running Togavsu](../release/INSTALL.md) for commands and
operator details.

## Test-install sign-in (core PRD sections 5 and 8.24)

On installs with `install.test_install=true`, email-only sign-in, with no
password or two-factor, works from loopback and private-network clients only.
The allowed addresses are loopback, RFC 1918, RFC 4193 ULA, unicast link-local
and `100.64.0.0/10`. Empty and wrong passwords may use the password-optional path
only from those clients. Other clients must pass the normal password check;
the test admin has no usable password, so those attempts receive the ordinary
failed sign-in message and count toward lockout.

Only the immediate Caddy proxy (identified by the bundled service's current
addresses) or loopback may supply the forwarded client address. Caddy overwrites
`X-Forwarded-For` with its own socket client's address. Headers from direct
clients are ignored; malformed forwarded addresses cannot enable email-only
sign-in. Non-test installs keep the existing Sign In Without a Password behavior,
including the existing two-factor rules.
