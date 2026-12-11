# A failed update leaves the database changes once the new core has started (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The table under "Updates without restarts" in togavsu-core-prd.md section 6 is the policy for a failed update. It has three rows: no snapshot yet (nothing applied, the admin is emailed), snapshot taken and the new core never started (a committed undo stays, anything else restores the snapshot, and nothing is left partial), and the new core started (the changes stay and the admin is emailed which snapshot to restore). It replaces the PRD's earlier line that a failed health check restores the backup when a migration ran.

The answers below set those rows. The Dec 11 12:54 answer ("1b") and the 01:58 and 02:50 answers set row 3: once the new core has started, deleting data is the admin's call. The 16:49 answer sets rows 1 and 2: an update that couldn't write its records hasn't done anything, and a failure before the new core starts is rolled back from the snapshot taken before the update began. The 12:54 answer ("2 yes") also has the supervisor read a core migrate report whose Docker reply was lost.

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
