# Alpha first-run scope (PR 103)

The `alpha-first-run` task improves installation under core PRD sections 6 and
12 (AC-001), on batch2 with `alpha-lawpay-core` merged in. It is built manually
in PR 103 and held in the controller, so no controller lane starts for it.

Required behavior:

- `core setup-link` must print the first-run URL with the current setup code
  filled in, and must refuse a completed install. The setup page must remove the
  code from the address bar and still validate it on submission. A new migration
  must store a retrievable copy of the code sealed with the installed field key;
  startup, `setup-code` and the existing wrong-guess limit must rotate it.
- Core subcommands (`serve`, `migrate`, `check`, `setup-code` and `setup-link`)
  must read the installed `database_url`, `field_key`, `supervisor_token` and
  `domain` secret files when their environment values are absent. Explicit
  environment values win, and an explicit domain must agree with the installed
  domain. The entrypoint keeps its superuser-URL guard and migrate-only admin
  secret.
- Caddy must answer IP-address installs (no SNI). Public hostnames must get
  automatic public ACME certificates; localhost, IP addresses, single-label names
  and private suffixes must get internal certificates. `TOGAVSU_TLS=internal` or
  `public` must override that selection and `auto` must restore it. A public
  certificate still requires an eligible name, correct DNS and reachable ports
  80 and 443.
- Supervisor upstream switches must preserve the existing Caddy configuration,
  including TLS policy, catch-all HTTP readiness and setup-code log redaction.

Required checks: the setup CI job must validate the Caddy configuration in each
TLS mode with Caddy on PATH, and the bootstrap CI checks must cover reading the
installed secrets. The install guide must give the setup-link command and the
certificate selection rules.
