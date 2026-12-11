# A failed update leaves the database changes once the new core has started (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

When an update's migrations committed and the new core never started, the supervisor puts the database back by itself: it undoes those migrations in place with their down sections while the old core keeps serving, or restores the pre-update backup when a migration has no down section.

Once the new core has started, it may have saved data on the new schema through its startup work, background jobs or staff requests, and undoing the migrations or restoring the backup could delete that data. So any later failure, a failed health check included, leaves the database changes in place. The old core keeps running, and the admin gets an email naming the backup taken just before the update. Restoring it is the admin's call. This replaces the core PRD's earlier line that a failed health check restores the backup when a migration ran.

The supervisor never restores the backup because the update journal couldn't be written. It leaves the changes and emails the admin the backup to restore.

When Docker's reply is lost while core migrate runs, the supervisor still reads core migrate's saved report. It keeps the one-shot container until the report is in the journal or saved to the log folder. A report counts only when it is complete; one cut off partway is an unknown outcome, and the database is left as it is.

## Record

Each answer below is quoted word for word, with the question it answered. Times are UTC.

### Dec 11, 2026, 12:54:51: the failure after the new core starts, and the lost wait reply

Question (12:33:50):

> Two parts of the undo work on PR 201 have now failed three fixes each, so they need your call.
>
> 1. A new core starts some work before the switch-over. It rebuilds the finance totals and the setup code, and it writes the module network notice. An undo can't reverse that work, and the hold built to stop it has failed review three times.
> a. Keep the new core's whole startup read-only until the switch. That's a bigger change to startup, and more review rounds are likely.
> b. Once the new core has started, a later failure leaves the database changes in place. The old core keeps running, and the admin gets an email naming the backup to restore. Automatic undo still covers a failed database change and anything before the new core starts. The hold and its three findings go away. I suggest this one, because Togavsu already handles it this way whenever it can't be sure.
>
> 2. Suppose the supervisor loses Docker's reply while a database change runs, and then it restarts. It can miss the change's saved report and close the update with no email, leaving the changes in place. The fix is small: read the saved report in that case too, and keep the one-time container until its list is written down. Should I build it? I suggest yes.

Patrick's answer:

> 1b
> 2 yes

This covers the second and fourth paragraphs of the Decision section.

### Dec 11, 2026, 01:58:34: a delayed undo that can't reverse in place

Question (01:52:35):

> Sometimes the undo has to wait because the new version won't shut down right away. If Togavsu then can't reverse the update's changes in place, should it restore the pre-update backup anyway? Restoring drops whatever staff saved since the update, though a safety backup keeps a copy. I suggest it skip the restore, leave the changes in place, and email the admin which backup to restore.

Patrick's answer:

> skip it - that is an admin call.

### Dec 11, 2026, 02:50:38: who decides to delete data

Question (02:40:51):

> One more on the Togavsu update undo, so call this question 3. Sometimes Togavsu can't confirm which version the web server is running, so staff may save work through the new version for a while. If it later finds the old version serving and undoes the update, the undo deletes what staff saved in the update's new tables, such as trust reconciliation sign-offs.
>
> 3. Should it take a backup right before that undo and then undo, or skip the undo and email the admin, like your answer on the failed restore?

Patrick's answer (question 3 part):

> 3, i think you misunderstood my previous answer. My previous answer is that we don't. We're not going to make the decision to delete data that is an Admin decision. If they want to roll something, delete data that's something that they can decide. I 'm not going to make that decision for them.

### The update journal fault

The third paragraph of the Decision section, no backup restore when the update journal can't be written, follows the 01:58:34 and 02:50:38 answers above. Restoring the pre-update backup on its own deletes data written after that backup, and those answers put that call with the admin. So the supervisor leaves the changes, stops, and emails the admin what failed and the backup to restore. This is the one case before the new core starts where it doesn't restore the backup.
