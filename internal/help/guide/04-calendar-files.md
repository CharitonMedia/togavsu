# Calendar, files, and the editor

## Calendar {#calendar}
<!-- template: calendar/calendar.html | path: /calendar, /calendar/connected, /calendar/connected/deleted, /calendar/connected/events/{id}/link, /calendar/court-proposals, /calendar/court-proposals/{id} | where: Sidebar > Calendar | roles: admin, attorney, staff | keywords: day, week, month, firm-wide, court date, event, panels, customize, page setups, appointment, meeting, schedule, hearing, new event, invite, recurring event, reminder, my calendar, block time, vacation | summary: The firm's calendar of events, court dates, and deadlines, by day, week, or month. -->
Sidebar > Calendar shows the firm's events and deadlines. Admins, attorneys, and staff can open it. It opens on this week, firm-wide. The tabs lead to [Court dates to review](/calendar/court-proposals), [Deadlines](/calendar/deadlines), [Available dates](/calendar/available-dates), [Calendar feeds](/calendar/feeds), and [Connected calendars](/calendar/connected).

Overdue deadlines and Reminders show at the top when they have something in them. Click **Customize** to move or hide a panel. Setups work the way they do on the [Matter screen](/help/topics/practice-matter), kept separately for each calendar page.

### Change what the calendar shows
On the Calendar screen:
- **Day**, **Week**, or **Month** sets the view. Weeks start on Monday.
- **‹ Previous**, **Today**, and **Next ›** move through time.
- **Firm-wide** shows everyone. **Mine** shows only events you attend and deadlines you're responsible for.
- Under Filters, pick a **Matter**, a **Kind**, or where the event was **Made in**, and click **Filter**. The kinds are court date, client meeting, deadline, block, and other.

Deadlines show with a flag beside the events. The matter list starts with the first 200. To find another, type part of its number, name, or client's name in the search box beside it.

### Add an event or appointment
1. On Sidebar > Calendar, click **New event**.
2. Type a **Title** and pick a **Kind**, such as court date or client meeting. To block off time, for a vacation or a free afternoon, pick block.
3. Set **Starts** and **Ends**, in the firm's time zone. For an all-day event, tick **All day**; **Ends** is then the last day.
4. Pick a **Matter** if it belongs to one. Closed, archived, and conflict no-go matters aren't listed.
5. Leave **I attend** ticked if you'll be there, and pick **Other attendees**. Hold Ctrl or Cmd to pick more than one.
6. Add a **Location** and **Notes** if you like, and click **Save event**.

Only people at the firm can be attendees. Togavsu doesn't email anyone an invitation. There are no repeating events, so add each date.

### If an event won't save
On the Calendar screen, New event refuses these:
- "Enter a title.": the **Title** is blank.
- "Ends must be after Starts.": fix the times. For an all-day event, **Ends** can be the same day.
- "Choose an available matter or leave Matter blank.": the matter was closed or archived. Pick another, or none.

What you typed stays in the form.

### When event reminders go out
Each person who attends a calendar event gets a reminder in the bell and by email, 1 day before by default. People who don't attend get none, so tick **I attend** or add them under **Other attendees**. An admin changes the day with **Event reminder** in [Administrative > Calendar](/admin?tab=calendar). Anyone can set their own reminder days in [My settings](/help/topics/my-settings).

An event of the kind deadline is still only an event. To track a due date with its own reminders and a done mark, add it on [Deadlines](/calendar/deadlines).

## Event {#calendar-event}
<!-- template: calendar/event.html | path: /calendar/events/{id} | where: Calendar > an event | roles: admin, attorney, staff | keywords: attendees, travel, location, reschedule, move an appointment, cancel an appointment, delete event, change time, busy, edit event, change a hearing date | summary: One calendar event, with its time, place, attendees, and notes. -->
The Event screen shows one calendar event: its kind and time, where it is, who's attending, any notes, and whether it was made in Togavsu or an outside calendar. Click an event on Sidebar > Calendar to open it. If it's tied to a matter, **Open matter** takes you there. Admins, attorneys, and staff can open and change it.

### Change or reschedule an event
1. On the Event screen, click **Edit event**.
2. Change the title, kind, times, matter, place, travel minutes, attendees, or notes. The times are in the firm's time zone. For an all-day event, **Ends** is its last day.
3. Click **Save changes**.

If the event is on a connected outside calendar, your change goes there too. Nobody is emailed about the change. **Travel minutes** is only a note; [Available dates](/calendar/available-dates) doesn't count it.

### Cancel or delete an event
On the Event screen, click **Delete event** and confirm. There's no undo. It also comes off any connected outside calendar. Attendees aren't told. If you delete one by mistake, add it again with **New event**.

### If an event won't save or can't be changed
On the Event screen:
- Someone else changed it while you had it open: your entries stay in the form, and what's saved now shows beside each one that differs. Check them and save again.
- The outside calendar refused the change: nothing was saved. Try again, or ask an admin to check [Connected calendars](/calendar/connected).
- It shows only as **Busy**: it's on someone else's own outside calendar. Only they can see or change it.

## Deadlines {#calendar-deadlines}
<!-- template: calendar/deadlines.html | path: /calendar/deadlines | where: Sidebar > Calendar > Deadlines | roles: admin, attorney, staff | keywords: upcoming deadlines, overdue, done, waived, date range, due date, due dates, task, statute of limitations, answer due, filing deadline, add a deadline, limitations, tickler | summary: The list of the firm's deadlines by due date, where you add new ones. -->
Sidebar > Calendar > Deadlines lists deadlines by due date, with who's responsible and the status. It opens on every open deadline, overdue ones included. Admins, attorneys, and staff can use it. Click a deadline to open it.

### Add a deadline
1. On Sidebar > Calendar > Deadlines, click **New deadline**.
2. Pick the **Matter**. Every deadline needs one. Closed, archived, and conflict no-go matters aren't listed.
3. Type a **Title** and pick the **Due** date.
4. Pick who's **Responsible**. It starts as you.
5. Type the reminder days, such as 14,7,1, or leave them blank.
6. Click **Save deadline**.

Blank reminder days use the responsible person's own days from [My settings](/help/topics/my-settings) if they set any. Otherwise the firm's apply, 7 days and 1 day before by default.

### Does Togavsu count the days for a deadline?
No. It doesn't know the court's rules, so it can't work out when an answer to a petition, a reply, or an appeal is due. A person counts the days under the rule that applies, has a second person check the date, and adds the deadline here.

Two things add dates, and somebody has to check both. [Court dates to review](/calendar/court-proposals) holds dates that are printed in a court paper. The Discovery module counts the days to respond to discovery requests, such as interrogatories, and nothing else.

### Find a deadline
On the Deadlines screen, set **From** and **To** dates, a **Status** (open, done, or waived), or a **Matter**, and click **Filter**. Tick **Include overdue** to add open deadlines that were due before the **From** date; they sort to the top with an overdue tag. The Upcoming deadlines widget on Home opens this page on the same dates.

### When deadline reminders go out
The person responsible for a deadline gets each reminder in the bell and by email, unless they turned one off with the **Deadline reminders** ticks on [My settings](/help/topics/my-settings). By default they go out 7 days and 1 day before the due date. An admin changes that with **Deadline reminders** in [Administrative > Calendar](/admin?tab=calendar). Reminders stop once the deadline is done, waived, or past due. After that, it stays in Overdue deadlines at the top of the calendar pages until someone marks it done or waives it.

## Deadline {#calendar-deadline}
<!-- template: calendar/deadline.html | path: /calendar/deadlines/{id} | where: Deadlines > a deadline | roles: admin, attorney, staff | keywords: reminders, responsible, mark done, complete a deadline, waive, extension, move a deadline, delete a deadline, reassign, change due date | summary: One deadline, where you mark it done, waive it, change it, or delete it. -->
The Deadline screen shows one deadline: its due date, status, matter, who's responsible, and how many days ahead the reminders go out. Click a deadline on Sidebar > Calendar or on its Deadlines tab to open it. Admins, attorneys, and staff can change any deadline.

### Mark a deadline done or waive it
On the Deadline screen, click **Mark done** when the work is finished, or **Waive** if the deadline no longer applies. Either one stops the reminders and takes it off the overdue list. A done deadline shows who marked it and when. **Reopen** puts it back on the open list.

### Change a deadline's date, person, or reminders
1. On the Deadline screen, click **Edit deadline**.
2. Change the matter, title, due date, responsible person, or reminder days. Here, blank reminder days mean no reminders.
3. Click **Save changes**.

If someone else changed it while you were editing, your entries stay in the form and what's saved now shows beside each one that differs. Check them and save again.

### Delete a deadline
On the Deadline screen, **Delete deadline** is for a deadline entered by mistake. Use **Waive** if it's real but no longer applies. Togavsu asks you to confirm. No more reminders go out, and the audit log keeps what it said. If a module uses the deadline, Togavsu names the module and doesn't delete it.

## Court dates to review {#calendar-court-dates}
<!-- where: Sidebar > Calendar > Court dates to review | roles: admin, attorney, staff | keywords: scheduling order, court notice, hearing notice, trial date, proposed dates, docketing, calendar a hearing, court rules, import court dates, accept, decline, continuance, notice of hearing | summary: The list of dates Togavsu found in court papers, which wait for someone to accept them. -->
Sidebar > Calendar > Court dates to review lists dates that Togavsu found in scheduling orders and court notices. Nothing goes on the calendar until someone accepts it. Doc Tender adds dates here when it reads a court filing or notice, and you can add a scheduling order yourself. Admins, attorneys, and staff can use it, and by default they're notified when new dates are waiting.

### Get court dates from a scheduling order
1. Open Sidebar > Calendar > Court dates to review.
2. Under **File**, choose the order, up to 20 MB, or drop it on the box.
3. Pick the **Matter**.
4. Click "Propose dates".

Togavsu saves the order as a file on the matter. The dates show in the list once its text has been read, which can take a few minutes. You can also start from the matter screen with **Scheduling order** and **Propose court dates**.

### Accept or decline a court date
On Court dates to review:
1. Click **Review** on a row.
2. Read the supporting passage, and click "Open the cited version" to see the document.
3. Fix the title, kind, date, time, place, or matter if they're wrong.
4. Tick "The date is in the document, not an instruction to the software".
5. To put the title and place on the calendar, tick "Put this title and place on the calendar." Leave it off for a firm-only document.
6. Click **Accept**, **Decline**, or "Review later".

To handle several at once, tick them in the list and click "Accept selected" or "Decline selected". If one can't be accepted, none are.

### What accepting a court date does
What happens when you accept on Court dates to review depends on the kind:
- `hearing`, `appearance`, or `trial` adds a court date to the calendar for the matter's lead attorney, or for you if there isn't one. With no end time it runs one hour. With no time at all it's an all-day event.
- `deadline` adds a [deadline](/calendar/deadlines) with reminders.
- `cancellation` deletes the event it names.
- `reschedule` moves the event it names.

A cancellation or reschedule needs the "Existing event id". It's the last part of that event's page address.

### If a court date can't be accepted
On Court dates to review, a date can wait or be refused because:
- No matter is picked, or the matter is closed. Pick an open one.
- The document isn't filed on the matter you picked. File it there first.
- The document has a newer version, or someone changed the date while you had it open. Reload and read it again.
- The date was already accepted.
- The order gives only relative language, such as "30 days before trial", with no date. Work out the date and type it.

If it overlaps another event, the page says so. Accepting keeps both.

## Available dates {#calendar-available}
<!-- template: calendar/available.html | path: /calendar/available-dates | where: Sidebar > Calendar > Available dates | roles: admin, attorney, staff | keywords: hearing, pleading, letter, half days, notice of available dates, availability, free dates, open dates, when is the attorney free, unavailable dates, conflict letter | summary: Lists the days an attorney is free, as a pleading or a letter to the court. -->
Sidebar > Calendar > Available dates lists the weekdays an attorney is free and writes them up as a pleading and a letter. Admins, attorneys, and staff can use it. It never changes the calendar.

### List an attorney's available dates
1. On Available dates, type a name, matter number, or case number in Find matter, click **Search**, and pick the matter. This fills in the court, caption, parties, and case number. Do it first, because picking a matter reloads the page and resets the dates.
2. Pick the **Attorney**.
3. Check the **Start date**, which fills in as today. Leave the end date blank to look 3 months ahead by default.
4. Tick **Include half days** to also list days with only the morning or the afternoon free. The split is at noon.
5. Check the rest of the fields, and click **List available dates**.

The list comes out as a pleading and as a letter. Each has **Copy** and a download button, which saves a plain text file.

### What counts as a busy day
On Available dates, a day is busy when the attorney has a court date, a block, an all-day event, or an event that came in from their connected outside calendar. A client meeting or another timed event made in Togavsu doesn't make a day busy. Weekends are never listed. Togavsu doesn't know court holidays, so check for those yourself. The list doesn't say why a day is busy.

If someone's missing from the attorney list, their role isn't attorney.

## Calendar feeds {#calendar-feeds}
<!-- template: calendar/feeds.html | path: /calendar/feeds | where: Sidebar > Calendar > Calendar feeds | roles: admin, attorney, staff | keywords: ical, google, outlook, revoke, subscribe, iphone calendar, apple calendar, phone calendar, ics, share my calendar, read-only calendar | summary: Read-only links that show the Togavsu calendar in Google, Outlook, or Apple Calendar. -->
Sidebar > Calendar > Calendar feeds makes read-only links that another calendar app can subscribe to. Admins, attorneys, and staff can make one for themselves. Changes go one way, from Togavsu to the other app. For changes that go both ways, use [Connected calendars](/calendar/connected).

### See your Togavsu calendar on your phone or in Outlook
1. On Calendar feeds, click **New link for my calendar**.
2. Click **Copy** right away. The link is shown once.
3. In Google, Outlook, or Apple Calendar, add a calendar by its address and paste the link.

Your feed has the events you attend and the open deadlines you're responsible for. It leaves out notes and attendees. Admins also get **New firm-wide link**, which has everything on the firm's calendar.

### Turn off a calendar feed link
Anyone holding a feed link can read it, so don't share it. On Calendar feeds, click **Revoke** on any link you've stopped using or that got out. It stops working for good. To start again, make a new link. You see your own links; an admin sees everyone's.

If the page says feeds are off, an admin turned off **iCal feeds** in [Administrative > Calendar](/admin?tab=calendar). While it's off, no links can be made and the old ones don't work.

## Connected calendars {#calendar-connected}
<!-- where: Sidebar > Calendar > Connected calendars | roles: admin, attorney, staff | keywords: google calendar, outlook calendar, microsoft 365, office 365, two-way sync, sync calendar, calendar not syncing, link calendar, service account, tenant id, client secret, unlink, restore deleted event, exchange | summary: Two-way sync between Togavsu and Google Calendar or Microsoft 365. -->
Sidebar > Calendar > Connected calendars keeps Togavsu and Google Calendar or Microsoft 365 in step, both ways. An admin connects the firm's account once. Then the firm and each person can link a calendar. Attorneys and staff see only Your calendar. Admins also see Accounts, Firm calendar, and People's calendars.

### Connect the firm's Google account
Only an admin can do this. You need a Google service account and its JSON key file.
1. On Connected calendars, find Google under Accounts.
2. Paste the whole key file into **Service account key**.
3. If the firm has Google Workspace with domain-wide delegation, type an admin's address in **Workspace admin email for domain-wide delegation**. Togavsu can then reach each person's calendar.
4. Click "Save Google account".

Without delegation, share each calendar with the service account email the page shows, and give it Make changes to events. The key is stored encrypted and never shown again.

### Connect the firm's Microsoft 365 account
Only an admin can do this. You need an Entra app registration with the application permission Calendars.ReadWrite.
1. On Connected calendars, find Microsoft 365 under Accounts.
2. Type the **Tenant id**, **Client id**, and **Client secret**.
3. Click "Save Microsoft 365 account".

The secret is stored encrypted and never shown again. A personal Outlook.com account can't be connected. Use a read-only [calendar feed](/calendar/feeds) for one of those.

### Link your own Google or Outlook calendar
On Connected calendars, find Your calendar. Pick the account, type the calendar's id, or leave it blank to use the calendar at your Togavsu email, and click "Link your calendar". Then click **Test**, which writes a test event and deletes it.

Your calendar gets the events you attend or created. If the page says an admin sets your calendar, **Users pick their own calendar** is off in [Administrative > Calendar](/admin?tab=calendar). If it says an admin needs to connect an account first, ask one to. An admin can link the firm's calendar, which gets every event, and other people's calendars.

### What a connected calendar sends and brings in
Togavsu sends each event's title, matter number, place, and video link to connected calendars, but not its notes. An admin changes that with **What outside calendars show** in [Administrative > Calendar](/admin?tab=calendar). Items on the Deadlines tab aren't sent.

It checks the outside calendars every 5 minutes by default, and brings in events from 30 days back to 365 days ahead. A change to the title, time, or place made outside comes into Togavsu. An event from someone's own outside calendar shows to everyone else only as **Busy**.

### If a connected calendar isn't syncing
On Connected calendars, each linked calendar shows when it was last read and its last problem.
1. Click **Test**. It says whether Togavsu can read and write that calendar.
2. Fix what it names. Most often the calendar isn't shared with the service account, or the id is wrong.
3. Click **Sync now**. This also retries changes that failed.

If the page says sending is paused, an admin turned on **Pause sending to outside calendars** in [Administrative > Calendar](/admin?tab=calendar). Changes wait until it's off. **Unlink** stops the sync; events already on the calendar stay.

### Get back an event deleted in Google or Outlook
When someone deletes a Togavsu event in a connected Google or Outlook calendar, a court date, or an event of the kind deadline, is put back, and its owner and the matter's lead attorney are told. Any other kind is deleted in Togavsu too. To restore one, open Connected calendars, click "Events deleted in outside calendars", and click **Restore**. An event deleted inside Togavsu can't be restored there.

### Put an outside calendar event on a matter
Open an event that came in from an outside calendar, and click **Link it to a matter**. You can do this for events on your own calendar or the firm's.
1. Type the matter's name or number in **Find a matter** and click **Search**.
2. Pick the matter and the **Kind**.
3. Click "Link to this matter".

It becomes a Togavsu event on that matter and goes out to the linked calendars.

## Matter files {#files-matter}
<!-- template: files/matter_files.html | path: /practice/matters/{matter_id}/files | where: Matter screen > Documents > Open files | roles: admin, attorney, staff | keywords: upload, folders, versions, download, zip, status, customize, page setups, documents, add a document, share with client, delete a file, trash, move a file, new folder, restore a deleted file, attach, scan | summary: One matter's files and folders, where you upload, sort, share, and delete them. -->
The matter's files screen holds every file on one matter. Open the matter and click **New document**, or **Open files** on its Documents tab. Admins, attorneys, and staff can use it.

Each file shows its folder, size, number of versions, and tags. The tags cover its status, its Doc Tender progress, and anything that needs attention. See [Doc Tender](/help/topics/doc-tender) for how it reads and names files. Click **Customize** to move or hide the Upload, Folders, and Files panels; the [Matter screen](/help/topics/practice-matter) topic covers setups.

### Upload files to a matter
1. On the matter's files screen, click the folder they belong in, if any.
2. Drag the files onto the upload box, or click it to pick them.

Files go up in pieces, 8 MB each by default, and a dropped connection picks up where it stopped. The largest file you can upload is 2 GB by default. If you upload something the matter already has, Togavsu warns you. After the upload, Doc Tender reads each file and may rename it.

### Keep a file as a record
On the matter's files screen, tick **Keep as a record** before you upload, for example for a text message saved in full. The file then shows **Kept as record**. Nobody, admins included, can replace its contents, put it in the trash, or move it to another matter. You can still rename it or move it to another folder. This can't be undone.

### Share a file with the client
On the matter's files screen, or on the file's own page, turn on **Share with Client**. The matter's client can then see and download the file in the portal. New files start with it off. Turning it off takes the file away at once. Moving the file to another matter turns it off too.

### Add, rename, or delete a folder
On the matter's files screen, use the Folders panel.
- To add one, type a name in **New folder** and click **Add folder**.
- To rename one, click the folder, type the new name, and click **Rename folder**.
- To delete one, click the folder and click **Delete this folder**. It has to be empty, so move its files out first, trashed ones too.

Two folders can't have the same name. New matters start with Correspondence, Pleadings, Discovery, Evidence, Client documents, Billing, and Notes. An admin changes that with **Default matter folders** in [Administrative > Files and storage](/admin?tab=files_storage).

### Move files to another folder
On the matter's files screen, tick the files, pick a folder under **Move the ticked files to**, and click **Move to folder**. To move a file to another matter, open the file and use **Move to matter**. Once you move a file, Doc Tender leaves it where you put it.

### Find a file on a matter
On the matter's files screen, click a folder to see only its files, or **All files** for everything. To search, type in **Search files** and click **Search**. It looks at names and at the text inside files that Doc Tender has read. The list shows 50 files a page by default; click **Next page** for more. If a file isn't there, check **Trash**.

### Delete a file, or get one back
On the matter's files screen, click **Move to trash** beside the file. It goes at once, without asking. To get it back, click **Trash** in the Folders panel, then **Restore** beside the file. The trash never empties itself.

A file kept as a record has no **Move to trash** button. Deleting a trashed file for good has no button on this screen. It takes an admin working through the API with a token from [Agents and API](/help/topics/admin-agents_api).

### Download files, or a whole matter as a zip
On the matter's files screen, click **Download** beside a file, or **Open** to view it in the browser. When Doc Tender has made a Markdown copy, its name shows as a link beside the file. If a scanner quarantined a file, Togavsu asks before it opens.

There's no button that downloads several files as one zip. That takes an agent or a script with an API token, through `/api/v1/file-archives`. An admin issues tokens on [Agents and API](/help/topics/admin-agents_api).

## A file {#files-file}
<!-- template: files/file.html | path: /files/{file_id} | where: Matter screen > Documents > Open files > a file's name | roles: admin, attorney, staff, accountant | keywords: summary, needs attention, process, re-run, doc tender, customize, page setups, rename a file, old version, previous version, restore version, who downloaded, document type, category, draft, final, executed, filed, received, wrong matter | summary: One file's page, with its summary, details, actions, versions, and history. -->
The file page shows one file in five panels: Summary, Details, Actions, Versions, and History. Open it by clicking the file's name in a matter's files. Admins, attorneys, and staff can use everything on it. An accountant can open only receipts and invoice PDFs, and can't change them.

Details shows the folder, size, versions, who has access, and what Doc Tender read from the file. A link to a file shows its summary when you hover over it, tab to it, or press and hold it on a phone. **Customize** moves or hides panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

### Rename a file or move it
On the file page, use the Actions panel.
- To rename it, type the new **Name** and click **Rename**. The ending, such as .docx, stays the same. Doc Tender won't rename it after that.
- To put it in another folder, pick the **Folder** and click **Move to folder**.
- To put it on another matter, pick the matter and click **Move to matter**. The file leaves its folder and stops being shared with the client. A record can't be moved to another matter.
- A file that isn't on any matter shows **File on matter** instead.

### Set a file's status, category, or document type
On the file page:
- **Set status** in the Actions panel marks the file as draft, final, executed, filed, or received.
- **Set category** in the Actions panel picks a category. One you set stays; Doc Tender won't change it.
- **Document type** in the Details panel saves as soon as you pick one. If there are none to pick, an admin adds them in the Doc Tender settings.

None of these sends anything or sets a deadline.

### Open an old version of a file, or bring it back
On the file page, the Versions panel lists every saved version with who saved it and when. **Open** or **Download** gets you that version. **Restore** makes it the current one. Togavsu asks you to confirm, then saves the old contents as a new version, so nothing is lost. A file kept as a record can't be restored to another version.

### See who downloaded or changed a file
On the file page, the History panel lists each change and each download, with when, who, and what it was before and after. It doesn't list who only looked at the file.

### Run Doc Tender on a file again
On the file page, the Summary panel has **Process with Doc Tender** for a file it never ran on, and **Re-run naming and category** for one it finished. Neither shows when the matter is closed. A **Needs attention** line at the top names what Doc Tender couldn't finish. You can still open, download, and edit the file.

### If a file won't open or its buttons are missing
On the file page:
- "That file does not exist, or you do not have access to it.": the link is wrong, or your role can't read the file.
- The Actions panel has no rename or move: the file is in the trash. Restore it from **Trash** on the matter's files screen.
- There's no **Edit**: the file is a record, or it's a type the editor can't change, such as a PDF.
- Togavsu asks before it opens: a scanner quarantined that version. Don't open it unless you know where it came from.

## Storage {#files-storage}
<!-- template: files/storage.html | path: /files/admin/storage | where: Administrative > Files and storage > Storage backends | roles: admin | keywords: backends, test, move files, encryption, customize, page setups, s3, dropbox, network drive, disk, storage full, where are files kept, integrity check, migrate files | summary: Where the firm's files are kept, with tests and moves between storage backends. -->
The Storage screen lists every storage backend, which is a place files are kept, with its kind, encryption, health, and the **Default**, **Backed up**, and **Drop folder** columns. New files go to the default one. A backend that backups skip says so under **Backed up**. Only an admin can open it, from [Administrative > Files and storage](/admin?tab=files_storage). Click **Test** to check one.

**Customize** moves or hides the Storage backends, Move files, and Storage alerts panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

### Move all files to another storage backend
Only an admin can do this, on the Storage screen.
1. Click **Test** on the backend you're moving to.
2. Under Move files, pick **From** and **To**, and click **Move all files**.
3. Watch the status. Togavsu copies every file, then checks each copy.
4. When it's waiting for your confirmation, click **Confirm and delete old copies**.

The last step deletes the old copies and can't be undone. Until then, both sets are kept. A move that stops picks up again when Togavsu restarts.

### If Storage shows an alert or a failed move
On the Storage screen, Storage alerts lists any file that failed its integrity check, which means the stored copy no longer matches what was saved. If a move failed, the alerts say why. The old copies are still there, because nothing is deleted until you confirm. Click **Test** on both backends, fix what it names, and start the move again.

## Document editor {#editor-edit}
<!-- template: editor/edit.html | path: /files/{file_id}/edit | where: Matter screen > Documents > Open files > a file > Edit | roles: admin, attorney, staff | keywords: lawcraft, edit lock, save version, word, edit a document, locked file, someone is editing, unlock, docx, read only, can't edit, not saved | summary: LawCraft, the built-in editor for a matter's documents. -->
The document editor, LawCraft, opens DOCX, DOC, ODT, RTF, HTML, Markdown, and text files in the browser. Admins, attorneys, and staff can use it. Any other file opens read only, with **Download**, and with **Preview** once a PDF preview has been made.

### Edit a document
1. Open the file's page and click **Edit**.
2. Make your changes and save. The page shows Unsaved changes, Saving, or the version it saved.
3. Click **Close editor** when you're done. It asks first if something isn't saved.

Each save adds a new version, and the older ones stay on the file page. **Matter files** goes back to the matter's files. Exporting a PDF or picture downloads it to your computer and doesn't save it on the matter.

### If a document is locked or someone else is editing
Opening a file in the document editor locks it to you. Anyone else who opens it sees who has it and since when, and can still download the current version, or preview it when it has a preview.

Ask that person to click **Close editor**, which frees the lock at once. If they only closed the tab, the lock ends by itself, after 5 minutes by default. An admin changes that with **Edit lock timeout** in [Administrative > Document editor](/admin?tab=document_editor).

### If the editor won't open or save
- The document editor needs a browser with WebGPU or WebGL2. If the page says yours has neither, use a current desktop browser with graphics acceleration on, or download the file.
- It says the file is no longer locked to you: the lock ran out, for example while your computer slept. Download a copy of your work before you leave the page, then open the file again.
- There's no **Edit** on the file page: the file is kept as a record, is in the trash, or is a type the editor can't change.

## New pleading {#editor-pleading}
<!-- template: editor/pleading.html | path: /matters/{matter_id}/pleadings/new | where: Document editor > New pleading from this matter | roles: admin, attorney, staff | keywords: court profile, caption, motion, notice, answer, petition, draft a motion, signature block, certificate of service, court form, template, bar number | summary: Starts a motion, notice, answer, or petition with the caption filled in from the matter. -->
New pleading starts a court document with the matter's caption, a signature block, and a certificate of service already written. Admins, attorneys, and staff can use it. The court, county, case number, and parties come from the matter. The firm's details come from [Administrative > Firm profile](/admin?tab=firm_profile).

### Start a pleading
1. Open any of the matter's documents in the document editor.
2. Click **New pleading from this matter**.
3. Pick the **Document type**: motion, notice, answer, or petition.
4. Type a **Title**.
5. Click **Create and edit**.

The new Word file is saved in the matter's Pleadings folder and opens in the editor. Read the caption and the certificate of service before you file it, and check them against your court's rules. Togavsu doesn't file anything with the court.

### If New pleading says something is missing
New pleading names what it needs. It takes all of these:
- On the matter's People tab: a client and an opposing party.
- On the matter's Overview tab, under Details: the county, the lead attorney, and the case number. A petition doesn't need a case number.
- In [Administrative > Firm profile](/admin?tab=firm_profile), set by an admin: the firm's name, full address, phone, and email.
- For the lead attorney: a bar number on their user record.

Fill in the missing piece and click **Create and edit** again. If the sides are the wrong way around, check **Client position** in the matter's details.
