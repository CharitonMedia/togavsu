# Togavsu

Togavsu is a source-available practice-management system for solo and small law firms.
Your firm runs its own installation with Docker and a Postgres database.
Staff work in a browser.

The core includes:

- Contacts, matters, notes and conflict checks.
- Time entries, expenses, invoices and payments.
- Trust ledgers, balances and reconciliation.
- Calendars, deadlines and reminders.
- Matter files, file versions and a document editor.

## Alpha warning

Togavsu's first public version is `v1.0.0-alpha.1`.
Test it before trusting it with client data. Keep backups, including a copy off the computer running Togavsu.
Some work still needs the API; the [install guide](docs/release/INSTALL.md) identifies those limits.

## Install

Tell Claude Code or Codex to set up Togavsu using the [setup instructions](skills/togavsu-setup/SKILL.md).
The agent will need your answers about the firm and its passwords.

To install by hand, follow [Installing and running Togavsu](docs/release/INSTALL.md).
Use Windows 11 with Docker Desktop, or Linux with Docker Engine and the Compose plugin.
The guide also covers updates, backups and restoring an installation.

## Modules

Modules add features to the core and run as separate processes.
Install modules from Administrative > Modules and marketplace, then review and approve their requested permissions.
Each module's signed package is also attached to that module's own release in its `CharitonMedia/togavsu-<module>` repository.

## License

Togavsu is free for a firm's own practice.
Hosting it for others needs a commercial license from Chariton Media; see [LICENSE](LICENSE).

## Report a bug

Open a [GitHub issue](https://github.com/CharitonMedia/togavsu/issues) with what you tried, what happened and your Togavsu version.
Leave out client information, passwords and other private details.
See [CONTRIBUTING.md](CONTRIBUTING.md) for feature requests and the alpha contribution policy.

## Report a security problem

Follow [SECURITY.md](SECURITY.md) to report it privately.
