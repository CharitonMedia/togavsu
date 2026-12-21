# Working on Togavsu

To install or set up Togavsu for a firm, follow [skills/togavsu-setup/SKILL.md](skills/togavsu-setup/SKILL.md) step by step. The [install guide](docs/release/INSTALL.md) has the detail the skill points to.

- Never invent a password. Ask the person setting up the install for each one.
- Never turn on Sign in without a password.
- On an install from the signed release, check the core, supervisor, and optional Laya runtime image signatures with the three `cosign verify` commands in the install guide before you start Togavsu. A build from source makes local images with no signatures; report that no check was possible.

Agents working on Togavsu's own code follow [docs/build/AGENTS.md](docs/build/AGENTS.md) instead.
