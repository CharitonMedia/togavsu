# A backup waits 3 minutes for each module to pause (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Before a backup copies a module's data folder, it asks the module to finish the work it has started and hold its writes. The supervisor waits up to 3 minutes for each module's answer. A module that hasn't answered by then is copied as it is, and its copy is marked not quiet in the backup. The admins get one email for that module and backup. The module's card shows no red line for this, and the next backup asks the module again and waits the same 3 minutes; no backup skips a module because an earlier one ran out of time.

The other modules don't wait on that module. Each one that answers is let go to write again while the backup waits, and asked again just before the copy. A restore, an update, another backup, a backup delete, or an admin change to a module ends every wait still open at once, with the same result for those modules. A not-quiet copy can be restored, but uninstalling a module with its data deleted never relies on it.

The red line for a module that doesn't come back after a backup (its resume fails) stays as it was. A module that doesn't answer the pause and then also doesn't come back after the backup shows that line, since it can't save anything.

This is the one time limit on the backup's module pause. The core's quiesce and resume calls to a module still have none; the supervisor's limit ends the request.

## Record

- Dec 11, 2026, the question put to Patrick: during the nightly backup, a module that never answers the pause can't be told apart from a slow one without a time limit. Option b: "A limit you set, say 10 minutes. After it, the module's data is copied as it is and marked as an unpaused copy. The admin gets one email and a red line on the module's card, and later backups don't wait on that module."
- Dec 11, 2026, 11:32 AM CT, Patrick: "B. 3 minutes. - but not this: a red line on the module's card, and later backups don't wait on that module."
