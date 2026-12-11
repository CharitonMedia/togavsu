# A failed update leaves the database changes once the new core has started (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

When an update's migrations committed and the new core never started, the supervisor puts the database back by itself: it undoes those migrations in place with their down sections while the old core keeps serving, or restores the pre-update backup when a migration has no down section.

Once the new core has started, it may have saved data on the new schema through its startup work, background jobs or staff requests, and undoing the migrations or restoring the backup could delete that data. So any later failure, a failed health check included, leaves the database changes in place. The old core keeps running, and the admin gets an email naming the backup taken just before the update. Restoring it is the admin's call. This replaces the core PRD's earlier line that a failed health check restores the backup when a migration ran.

The supervisor never restores the backup because the update journal couldn't be written. It leaves the changes and emails the admin the backup to restore.

When Docker's reply is lost while core migrate runs, the supervisor still reads core migrate's saved report. It keeps the one-shot container until the report is in the journal or saved to the log folder. A report counts only when it is complete; one cut off partway is an unknown outcome, and the database is left as it is.

## Record

- Dec 11, 2026, Patrick, answering two numbered questions about PR 201 (1: what a failure after the new core starts does; 2: whether to read the saved report when Docker's reply is lost): "1b" and "2 yes"
- Dec 11, 2026, Patrick said earlier in the same review that Togavsu doesn't decide to delete data; that is the admin's decision.
