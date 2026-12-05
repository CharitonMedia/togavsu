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

## Early alpha

Togavsu is early alpha software.
Expect bugs, missing features and changes between releases that can break an install.
Back up before every update, and keep a copy off the machine running Togavsu.
Test it with sample data before you trust it with live client work.
It's provided as is, with no warranty.

Some work still needs the API; the [install guide](docs/release/INSTALL.md) identifies those limits.

## Install

Follow [Installing and running Togavsu](docs/release/INSTALL.md), or have Claude Code or Codex do it for you with the [setup skill](skills/togavsu-setup/SKILL.md). The agent asks for your answers about the firm and its passwords; it never makes a password up.

- Claude Code: run `/plugin install togavsu-setup --marketplace CharitonMedia/togavsu` (on versions before 2.1.275, run `/plugin marketplace add CharitonMedia/togavsu`, then `/plugin install togavsu-setup@togavsu`), and ask it to install Togavsu.
- Codex: open this repository and ask it to install Togavsu. [AGENTS.md](AGENTS.md) points it at the skill.
- Any other agent: give it the `skills/togavsu-setup` folder from this repository.

The [install guide](docs/release/INSTALL.md) lists the supported systems and what each needs.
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
