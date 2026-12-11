# A failed update leaves the database changes once the new core has started (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

When an update's migrations committed and the new core never started, the supervisor puts the database back by itself: it undoes those migrations in place with their down sections while the old core keeps serving, or restores the pre-update backup when a migration has no down section.

Once the new core has started, it may have saved data on the new schema through its startup work, background jobs or staff requests, and undoing the migrations or restoring the backup could delete that data. So any later failure, a failed health check included, leaves the database changes in place. The old core keeps running, and the admin gets an email naming the backup taken just before the update. Restoring it is the admin's call. This replaces the core PRD's earlier line that a failed health check restores the backup when a migration ran.

The new core counts as started unless Togavsu can confirm it never did: Docker shows its container still created and never started. When Docker's reply to the start is lost and Togavsu can't check the container, or the update journal can't be read, the database changes stay and the admin is emailed which backup to restore, as after any start.

A fault writing the update journal before the new core starts gets the same rollback as any other failure there. The supervisor takes a backup before every update starts. It undoes the committed migrations in place, or restores that backup when it can't, then stops the update and emails the admin what failed.

The same holds for every failure before the new core starts: the update is never left half done. Until then only the old core has written to the database, so the supervisor undoes the update's changes, or restores the pre-update backup when the undo can't run, fails, or ends with an outcome Togavsu can't confirm, and when it can't tell which migrations went in. A restore swaps the whole database in and ends every session on the old one, so an undo still running can't change it afterwards. The Dec 11 01:58 answer below, that going back is the admin's call, covers a new core that started: there, firm data may have been saved after the backup. A held undo whose new core never started restores the backup like any other failure before that point.

When Docker's reply is lost while core migrate runs, the supervisor still reads core migrate's saved report. It keeps the one-shot container until the report is in the journal or saved to the log folder. A report counts only when it is complete; one cut off partway is an unknown outcome, and the pre-update backup is restored.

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

### Dec 11, 2026, 16:49:51: the update journal fault

Question (16:39:12):

> One question on the failed-update undo (PR 201). I applied your earlier answer here, and the review wants it confirmed in your words because it changes the PRD.
>
> 1. During an update, if Togavsu can't write its update records and the database changes can't be undone in place, I set it to leave the changes, stop the update, and email the admin what failed with the pre-update backup. The PRD had it restore that backup automatically, which would throw away anything written after the backup. I based this on your "We're not going to make the decision to delete data that is an Admin decision." Is that right for this case?

Patrick's answer (PR 201 part):

> pr 201: No that is exactly what I told you not to do.
> Okay. So the situation during an update, if the Gosu can't write its update record and database changes can't be undone, you have it set to leave changes, stop the update, and email admin. This is what I can't fucking comprehend. If it can't write its update records and database changes can't be undone, I don't see how this is fucking possible. Okay? So, that's where I'm totally not following. If it can't write the fucking update, then it hasn't done anything. It's not doing a partial fucking update. Unless you're saying that database changes as it started the update can't be undone. Well, that's bullshit. You roll it back. Before you start an update, you take a fucking snapshot, right?

This covers the third and fourth paragraphs of the Decision section. The new core hasn't started in this case, so the PRD's rollback stands: undo in place, or restore the pre-update backup. The same answer applies to every other failure before the new core starts: nothing is left partial, and the pre-update backup is restored whenever the undo can't put the database back.
