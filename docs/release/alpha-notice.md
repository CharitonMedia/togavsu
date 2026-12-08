Togavsu is early alpha software. Expect bugs, missing features and changes between releases that can break an install. Back up before every update, and keep a copy off the machine running Togavsu. Test it with sample data before you trust it with live client work. It's provided as is, with no warranty.

Existing installs: pull the new release's compose.yaml and matching deploy files,
then pull and verify its images, recreate the supervisor, and apply the updated
Compose configuration to turn module network limits on. An in-app core update
before those steps keeps existing modules running with their current access and
raises an admin warning that limits are off. Follow
[Module network limits on existing installs](INSTALL.md#module-network-limits-on-existing-installs).

Consultation fees now have an on/off switch and no built-in amounts. The upgrade
turns fees on when a standard or emergency fee was already saved. If you relied
on the old built-in $175/$500 amounts, enter your fees in Admin > Payments and
turn the switch on.
