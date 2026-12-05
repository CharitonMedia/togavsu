# Working on Togavsu

To install or set up Togavsu for a firm, follow the setup skill in [skills/togavsu-setup/SKILL.md](skills/togavsu-setup/SKILL.md) step by step. It leans on [Installing and running Togavsu](docs/release/INSTALL.md) for detail.
Never invent passwords. Ask the person setting up the installation for them.
Never turn on Sign In Without a Password.
When installing the published signed release, verify the core and supervisor image signatures with the cosign command in the install guide before starting Togavsu. A build from source makes local images with no signatures to check; say so instead of reporting a check.

Contributors building the code must read [docs/build/AGENTS.md](docs/build/AGENTS.md).
