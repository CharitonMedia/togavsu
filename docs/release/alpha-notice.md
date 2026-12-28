Togavsu is an early alpha. Expect some bugs and changes between releases. Back up before every update, and keep a copy off the machine running Togavsu. Test it with sample data before you trust it with live client work. It's provided as is, with no warranty. See [Known issues](https://github.com/CharitonMedia/togavsu/blob/main/KNOWN_ISSUES.md) for confirmed release limitations.

Existing installs: pull the new release's compose.yaml and matching deploy files,
then pull and verify its images and run deploy/upgrade/recompose-core.sh to turn
module network limits on. A plain docker compose up can start a second core. An in-app core update
before those steps keeps existing modules running with their current access and
raises an admin warning that limits are off. Follow
[Module network limits on existing installs](INSTALL.md#module-network-limits-on-existing-installs).
