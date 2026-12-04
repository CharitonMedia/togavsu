# Alpha first-run scope (PR 103)

The `alpha-first-run` task improves installation under core PRD sections 6 and
12 (AC-001), on batch2 with `alpha-lawpay-core` merged in.

`core setup-link` prints the first-run URL with the current setup code filled in.
The setup page removes the code from the address bar and validates it on
submission. A completed install refuses the command. Migration 1802 stores a
retrievable copy sealed with the installed field key; startup, `setup-code` and
the existing wrong-guess limit rotate the code.

Core subcommands (`serve`, `migrate`, `check`, `setup-code` and `setup-link`)
read installed `database_url`, `field_key`, `supervisor_token` and `domain`
secret files when their environment values are absent. Explicit environment
values win. An explicit domain must agree with the installed domain. The
entrypoint retains its superuser-URL guard and migrate-only admin secret.

Caddy uses `default_sni` so IP-address access works. Automatic TLS uses public
ACME certificates for public hostnames, with Let's Encrypt and ZeroSSL fallback,
and internal certificates for localhost, IP addresses, single-label names and
private suffixes. `TOGAVSU_TLS=internal` or `public` overrides that selection;
`auto` restores it. Public certificate issuance still requires an eligible name,
correct DNS and reachable ports 80 and 443.

Supervisor upstream switches preserve the existing Caddy configuration, including
TLS policy, catch-all HTTP readiness and setup-code log redaction. The setup CI
job runs `scripts/check_caddy.py` as a separate executable configuration check
after installing Caddy on PATH. Installed-secret behavior is also covered by
the bootstrap CI checks.

See [Installing and running Togavsu](../release/INSTALL.md) for setup commands,
certificate selection and operator details. Task ownership lists each file in
the implementation branch's remaining diff against batch2 `ed52f4c`.
