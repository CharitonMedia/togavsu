# Calendar, files, and the editor

## Calendar {#calendar}
<!-- template: calendar/calendar.html | path: /calendar, /calendar/connected, /calendar/connected/deleted, /calendar/connected/events/{id}/link, /calendar/court-proposals, /calendar/court-proposals/{id} | where: Sidebar > Calendar | keywords: day, week, month, firm-wide, court date, event, panels, customize, page setups -->
Click **Day**, **Week**, or **Month** at the top. The calendar opens firm-wide, with everyone's events; click **Mine** to see only yours. To narrow it down, pick a matter, a kind (court date, client meeting, deadline, block, or other), or both, and click **Filter**. The matter list shows only matters you can see. Click **New event** to add one; its matter list leaves out closed, archived, and conflict no-go matters. Each matter list starts with the first 200 by default, the API maximum page size setting. To find one that isn't there, type part of its number, name or client's name in the search box beside the list. If search isn't working, the list turns back into a box where you can type the matter's id, the last part of its page address. The Today's calendar widget on Home opens this page on today, in day view.

Panels make up each calendar page: the calendar, an event, Deadlines, a deadline, Available dates, and Calendar feeds. Overdue deadlines and Reminders start at the top of each and show only when they have something in them, or while you customize. Court dates to review, a court date review, Connected calendars, Deleted in outside calendars, and Link to a matter have panels too. Click **Customize** to move or hide a panel. Setups work the way they do on the [Matter screen](/help/topics/practice-matter), kept separately for each page.

## Event {#calendar-event}
<!-- template: calendar/event.html | path: /calendar/events/{id} | where: Calendar > an event | keywords: attendees, travel, location -->
Shows one event: its kind and time, where it is, who's attending, and any notes. If it's tied to a matter, **Open matter** takes you there.

Click **Edit event** to change it. The times are in the firm's time zone. For an all-day event, **Ends** is its last day. If the event is on a connected outside calendar, your change goes there too. An event on someone else's own outside calendar can't be edited. **Delete event** removes it.

If someone else changes the event while you're editing, Togavsu doesn't save over them. Your entries stay in the form, and what's saved now shows beside each one that differs. Check them, then save again.

## Deadlines {#calendar-deadlines}
<!-- template: calendar/deadlines.html | path: /calendar/deadlines | where: Sidebar > Calendar > Deadlines | keywords: upcoming deadlines, overdue, done, waived, date range -->
Set the **From** and **To** dates and a status, then click **Filter**. Deadlines list by due date. Tick **Include overdue** to add open deadlines that are already past due; they sort to the top with an overdue tag. The Upcoming deadlines widget on Home opens this page on the same dates.

Click **New deadline** to add one. Pick its matter by name (closed, archived, and conflict no-go matters aren't listed), then give it a title and a due date. A blank responsible user means you. With the reminder days left blank, reminders go out 7 days and 1 day before by default.

## Deadline {#calendar-deadline}
<!-- template: calendar/deadline.html | path: /calendar/deadlines/{id} | where: Deadlines > a deadline | keywords: reminders, responsible -->
Shows the due date, the status, who's responsible, and how many days ahead the reminders go out. Click **Mark done** or **Waive** to close it. A done deadline shows who marked it and when. **Reopen** puts it back on the open list.

Click **Edit deadline** to change its title, due date, matter, responsible person, or reminder days. Leave the reminder days blank for no reminders. If someone else changes it while you're editing, it works as it does for an [event](/help/topics/calendar-event).

**Delete deadline** is for a deadline entered by mistake; use **Waive** if it no longer applies. No more reminders go out, and the audit log keeps what it said. If a module uses the deadline, Togavsu names the module and doesn't delete it.

## Available dates {#calendar-available}
<!-- template: calendar/available.html | path: /calendar/available-dates | where: Sidebar > Calendar > Available dates | keywords: hearing, pleading, letter, half days -->
Pick the attorney and check the start date, which fills in as today. Leave the end date blank to look 3 months ahead by default. Tick **Include half days** to also list days with only the morning or only the afternoon free; the split is at noon. Click **List available dates** to get the weekdays when that attorney has no court date or block, and no all-day event.

A court date on a matter you can't see still counts as busy. The list doesn't say why a day is busy.

To fill in the court, caption, parties, and case number, type a name, matter number, or case number in **Find matter**, click **Search**, and pick the matter from the list. Do this first, because picking a matter reloads the page and resets any dates you set. You can also type those fields yourself. The dates come out two ways, as a pleading and as a letter, each with **Copy** and **Download**. This page never changes the calendar.

## Calendar feeds {#calendar-feeds}
<!-- template: calendar/feeds.html | path: /calendar/feeds | where: Sidebar > Calendar > Feeds | keywords: ical, google, outlook, revoke -->
Click **New link for my calendar** to get a read-only iCal link for Google or Outlook. Admins also get **New firm-wide link**. Copy the link right away. It's shown once.

Anyone holding the link can read the feed. Click **Revoke** on any link you've stopped using. Two-way sync takes a module. If an admin turned iCal feeds off, this page says so and won't make links.

## Matter files {#files-matter}
<!-- template: files/matter_files.html | path: /practice/matters/{matter_id}/files | where: Matter screen > Documents > Open files | keywords: upload, folders, versions, download, zip, status, customize, page setups -->
Drag files onto the upload box, or click it to pick them. Files go up in pieces, 8 MB each by default, and a dropped connection picks up where it stopped. The largest file you can upload is 2 GB by default.

Under **Folders**, click a folder to see only its files, **All files** to see everything, or **Trash** for what's been thrown out. Each file has **Open** and **Download** buttons, plus **Move to trash**. In Trash, that last button is **Restore**. When Doc Tender has made a Markdown copy, its name shows as a link beside the file. If a scanner quarantined a version, you have to confirm before it opens.

The **Share with Client** switch, in the list and on the file's own page, decides whether the matter's client can see and download the file in the portal. New files start with it off, and turning it off takes the file away at once. Moving a file to another matter turns it off too.

Check **Keep as a record** before you upload to keep the new files as records, for example a text message saved in full. A record shows **Kept as record**. Nobody, admins included, can replace its contents, put it in the trash or move it to another matter, so it has no **Move to trash** button. You can still rename it or move it to another folder.

Each file also shows its Doc Tender status. Doc Tender names new files and records a category on each. Anything it can't settle goes to its review queue; the file itself stays in this list. See [Doc Tender](/help/topics/doc-tender) for what it does with each file type and how it builds names.

This screen can't move a file to another folder or set its status (draft, final, executed, filed, or received). It can't make a zip download or restore an older version either. Those take an agent or a script with an API token, working through `/api/v1/files` and `/api/v1/file-archives`. An admin issues tokens on [Agents and API](/help/topics/admin-agents_api).

Click **Customize** to move or hide the Upload, Folders, and Files panels. **Save as** keeps an arrangement as a setup; the [Matter screen](/help/topics/practice-matter) topic covers the rest.

## A file {#files-file}
<!-- template: files/file.html | path: /files/{file_id} | where: Matter screen > Documents > Open files > a file's name | keywords: summary, needs attention, process, re-run, doc tender, customize, page setups -->
One file with its Doc Tender summary, folder, size, versions and access, and Open, Download and Edit. When Doc Tender could not finish the file, a Needs attention line names what failed; the file stays listed, viewable and downloadable. Attorneys, staff and admins get Process with Doc Tender for a file it never ran on and Re-run naming and category for a finished one. Neither runs on a closed matter. A file kept as a record shows **Kept as record** and has no Edit; its contents never change. Every link to a file shows the file's summary when you hover over it, tab to it, or press and hold it on a phone.

**Customize** moves or hides the Summary, Details, and Open and download panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## Storage {#files-storage}
<!-- template: files/storage.html | path: /files/admin/storage | where: Administrative > Files and storage > Storage backends | keywords: backends, test, move files, encryption, customize, page setups -->
The table lists every storage backend with its kind, encryption, health, and the **Default**, **Backed up**, and **Drop folder** columns. A backend that backups skip says so under **Backed up**. Click **Test** to check one.

To move everything to another backend, pick **From** and **To** under Move files and click **Move all files**. When the copy is done, click **Confirm and delete old copies**. Storage alerts lists any file that failed its integrity check.

**Customize** moves or hides the Storage backends, Move files, and Storage alerts panels; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## Document editor {#editor-edit}
<!-- template: editor/edit.html | path: /files/{file_id}/edit | where: Matter screen > Documents > Open files > a file > Edit | keywords: lawcraft, edit lock, save version -->
Opens DOCX, DOC, ODT, RTF, HTML, Markdown, and text files in LawCraft. Any other file opens read only, with **Download**, and with **Preview** once a PDF preview has been made.

Opening a file locks it to you. Anyone else who opens it sees who has it and since when, and can still download the current version, or preview it when it has a preview. Click **Close editor** when you're done; that frees the lock at once. If you just close the tab, the file stays locked to you for up to 5 minutes by default. Each save adds a new version.

## New pleading {#editor-pleading}
<!-- template: editor/pleading.html | path: /matters/{matter_id}/pleadings/new | where: Document editor > New pleading from this matter | keywords: court profile, caption -->
Pick the document type and give it a title. Then click **Create and edit**. LawCraft writes the caption, the body, the signature block, and the certificate of service. The court, county, case number, and parties come from the matter, and the firm's details come from the Firm profile tab. The new file is saved in the matter's Pleadings folder and opens in the editor.
