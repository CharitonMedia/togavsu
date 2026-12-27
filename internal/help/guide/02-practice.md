# Contacts and matters

## Matters {#practice-matters}
<!-- template: practice/matters.html | path: /practice/matters | where: Sidebar > Matters | keywords: create matter, status, open matters, list -->
Every matter you can see gets a row on Sidebar > Matters with its number, name, and status. Every staff member, attorney, and admin sees every matter. Click a matter's number to open it, or click **New matter** above the list to start one. **Practice areas** beside that button opens the firm's list of areas. **Next page** shows more. The **Matters missing a case number** link at the bottom opens that worklist. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Practice areas {#practice-areas}
<!-- template: practice/areas.html | path: /practice/areas | where: Sidebar > Matters > Practice areas | keywords: practice area, stages, first matter, add area -->
A matter belongs to one practice area. A fresh install has none, so add the firm's areas here before opening the first matter. The table lists each area's name and whether it is active. When the list is empty, the page says to add a practice area before you can open a matter.

An admin types a **Name**, optional **Stages** separated by commas (for example Intake, Active), and clicks **Add practice area**. Adding the same name again, even with different letter case or extra spaces, keeps the one row already on the list. Staff and attorneys can read the list. If they need a new area, the page tells them to ask an admin.

Click **New matter** at the bottom once at least one area is on the list. On New matter, when no area exists yet, an admin can also add one from that form.

## New matter {#practice-matter-new}
<!-- template: practice/matter_new.html | path: /practice/matters/new | where: Sidebar > Matters > New matter, or New in the top bar | keywords: create matter, open a matter, matter number -->
Type the matter's name and pick a practice area. If the firm has no practice area yet, the page says to add one first. An admin can add it there or on Practice areas; staff ask an admin. Pick the billing type: hourly, flat, mixed, contingency, or pro bono. Fill in the firm's custom fields for that practice area; the ones marked required must have a value. Click **Create matter**. Togavsu gives the matter its number (YYYY-NNNN by default) and opens the matter screen. Add the client, the other parties, and the lead attorney there. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Matter screen {#practice-matter}
<!-- template: practice/matter.html | path: /practice/matters/{matter_id} | where: Sidebar > Matters > a matter | keywords: parties, at a glance, details, inline edit, tabs, panels, customize, page setups, timeline, conflict check, notes, edit history -->
The top of the matter screen shows the matter number, practice area, billing type, date opened, lead attorney, assigned staff, and client. The status and any markers sit under that line. An "Unchecked conflicts" badge means a party was added or changed after the last conflict check; run the check on the Conflicts tab to clear it.

At the top, **New event** opens the calendar filtered to this matter and **New document** opens the matter's files. **Add note** jumps to the note form on the Notes tab. **Log time** opens Log time with the matter already picked. **Close matter** opens the close page; on a closed matter, type a reason and click **Reopen matter** instead.

The tabs are Overview, People, Notes, Documents, Time and billing, Trust, Calendar, Conflicts, and Timeline. A module can add a tab of its own after them. A tab shows only if your role can read something on it. Client users can't open this screen; they read their matter in the portal.

Overview opens first. Its main column holds At a glance, Details, Upcoming dates, Description, Recent activity, and People on this matter. Trust balance, Custom fields, and Markers sit in the side column. At a glance shows the stage, time logged, days open, invoices, and documents. Upcoming dates lists the next five events within a year. Recent activity shows the six newest timeline entries.

Details groups the matter's fields under Matter, Court, Billing, and Team. To change one, click **Edit** beside it, change the value, and click **Save**. Each field saves by itself and goes in the edit history. Lead attorney lists the firm's active attorneys; Assigned staff lists every active attorney, staff, and admin user; check everyone who works on the matter.

- Custom fields. The practice area decides which ones show. Fill them in and click **Save custom fields**.
- Markers. Pick one from the list and click **Set marker**. To take one off, click the **Remove** button with its name.
- People tab. Type part of a name under Find a person and click **Find**. Pick the person and a role, tick Primary for the main party, and click **Add party**. The list leaves out people already on the matter and shows 50 names at most. For someone who isn't a contact yet, click **Not listed? Add a new person**. **Edit** beside a person changes their role or Primary. **Remove** takes them off the matter and asks you to confirm; the contact stays, and a client loses portal access to the matter. Togavsu refuses while that person has a trust balance, a pending payment, or a running payment plan on the matter, or is the only client and an invoice is unpaid.
- Notes tab. Type a title and body and click **Add note**.
- Documents tab. Shows how many files the matter has. **Open files** opens them.
- Time and billing tab. The 25 newest time entries and the 25 newest invoices. **Log time** works the same as the button at the top.
- Trust tab. The trust balance and the 25 newest trust entries. **Open trust ledger** opens the matter's full trust page.
- Calendar tab. The matter's events from three months back to a year ahead, 25 at most. **New event** opens the calendar.
- Conflicts tab. Click **Run conflict check**. To decide a hit, pick clear, escalate, or no-go and click **Record decision**. The reason box is optional. Clients never see what goes in it.
- Timeline tab. The case timeline, newest first, then the edit history, which records each change with who made it and when.

**Customize** rearranges the tab you're on. Each panel gets **Move up**, **Move down**, **Move to side column** (or **Move to main column** once it's there), and **Hide**. The top panel in a column has no **Move up**; the bottom one has no **Move down**. Hidden panels collect under Hidden panels, each with a **Show** button. Every click saves right away. Nobody else's screen changes. Click **Done** to leave Customize.

A setup is a saved arrangement of the whole matter screen, every tab included, and it applies to every matter you open. To make one, click **Save as**, type a name, and click **Save setup**. Each person can keep 10 setups per page by default. Tick Make this my default to put a setup first in the Reset list. To switch, pick a setup in the **Page setup** picker and click **Open**. **Manage setups** lists each setup with **Open**, **Make default**, **Overwrite**, **Rename**, and **Delete**. **Reset** lists your setups and the page's Standard layout; pick one and the page goes back to it exactly. Between visits, the page keeps the arrangement you last left it in.

## Close a matter {#practice-close}
<!-- template: practice/close.html | path: /practice/matters/{matter_id}/close | where: Matter screen > Close matter | keywords: close reason, warnings, unpaid, trust balance -->
If the matter has an unpaid invoice balance or money left in trust, the page shows a warning first. The warning doesn't block the close. Type a close reason if you want one, then click **Close matter**. You can reopen it later from the matter screen with a reason. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Matters missing a case number {#practice-needs-case-number}
<!-- template: practice/needs_case_number.html | path: /practice/matters/needs-case-number | where: Sidebar > Matters > Missing case number | keywords: docket, worklist -->
This list shows open matters with no case number that have a court set or a name that looks like it holds a docket number. Click a row to open the matter and fill in the case number. Once you do, the matter drops off the list. Nothing on this page changes a matter by itself. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Contacts {#practice-contacts}
<!-- template: practice/contacts.html | path: /practice/contacts | where: Sidebar > Contacts | keywords: people, organizations, create contact, archive -->
Sidebar > Contacts lists people and organizations by name and kind. Archived contacts come after the active ones, and search still finds them. Click a name to open the contact. To add someone, use **New person** or **New organization**. Click **Customize** to move or hide this screen's panels. Only your screen changes.

## New person {#practice-contact-new}
<!-- template: practice/contact_new.html | path: /practice/contacts/new | where: Sidebar > Contacts > New person, or New in the top bar | keywords: create contact, add person, organization, date of birth, custom fields, attach to matter, paste signature, business card, vcard, duplicate -->
Click **Person** or **Organization** at the top.

To fill the form from something you already have, paste a signature or email into **Paste a signature or email**, or choose a file. The form accepts plain text, HTML, Markdown, a vCard, an email file, a PDF, a Word document, a spreadsheet, or an image of a card or screenshot. You can also type the id of a document already filed in Togavsu. The form uses that document's text copy when you are allowed to read the document, and it does not copy the file onto a matter. Click **Read and review**.

Check every field. Anything the form could not read is left blank. A job title, website, or organization is filled in only when the firm has a contact field for it. Otherwise the page names what it left off. If more than one person or organization was in the material, click **Use** on the one you want. The others stay unselected.

If the text matches a contact you can see, by email, phone, or name, the page names that contact and does not change it. **Update** writes the reviewed fields onto that contact. Fields you leave blank stay as they are, and an email or phone that is already there is not added again. **Create person** or **Create organization** saves a new contact instead. **Cancel** leaves nothing behind. Reading the material does not save a contact, and a second click of Create or Update does not save a second copy.

A password-protected, damaged, or oversized file is not saved. The largest capture is the firm's largest upload, and at most 20 MB, because the file is read in memory and then discarded. The form stays open so you can type the contact. When the firm has no AI provider, or the provider does not answer, the form still fills what it can read directly. An image or a scanned page is read on the server when it can be, and by the firm's document AI only when that reading is configured and the material is not telling a program what to do. Togavsu does not follow instructions written inside the paste or the file, and it does not open links in it. An SSN or EIN in the material is not copied onto the form.

For a person, fill in at least one name box: prefix, first, middle, last, or suffix. Preferred name, aliases, and date of birth are optional. For an organization, type the legal name. Entity type, DBA, formation state, and formation date are optional.

Gender, marital status, employer, and other details the firm tracks are custom fields. They show under Identity once an admin sets them up.

Add an email, a phone with its label, and an address if you have them. Type a phone with or without dashes and parentheses. Start a number outside the US with +, and leave off any extension. **Add phone** opens a second phone; pick which phone is primary. To put the contact on a matter now, open **Attach to a matter with a role**, search for the matter by name or number, and pick the role. The list suggests your newest open matters. For an older one, type its full number or name.

Type the SSN or EIN here. Togavsu encrypts it when you save. The contact page shows the last four digits, and **Show** brings up the full number.

Click **Create person** or **Create organization**. Togavsu saves the contact and opens the contact screen. If it refuses a value, it saves nothing and shows the form again with the problem at the top. Everything you typed stays except the SSN or EIN. **Cancel** goes back to the list. Click **Customize** to move or hide this screen's panels. Only your screen changes.

## Contact screen {#practice-contact}
<!-- template: practice/contact.html | path: /practice/contacts/{contact_id} | where: Sidebar > Contacts > a contact | keywords: phones, emails, addresses, custom fields, ssn, date of birth, date of death, link to matter -->
The top of the contact screen shows whether it's a person or an organization, any preferred name or DBA, and whether it's archived. **Archive contact** keeps the contact and its history. **Unarchive contact** brings it back.

The Identity panel lists the name and every other identity field, such as date of death for a person or formation state for an organization. Click **Edit** beside a field, change it, and click **Save**. The name opens a box for each part; click **Save contact** when you're done.

The firm's contact custom fields show under Details in the Identity panel, each with its own **Edit**. To change them all at once, open **Edit all custom fields** in the Custom fields panel and click **Save custom fields**.

The Contact info panel lists emails, phones, and addresses. Click **Add email**, **Add phone**, or **Add address** to add one, and tick Primary to make it the main one. **Edit** changes a row and **Remove** takes it off. A removed row ends today and stays in the edit history. Changing the number, email, or address itself ends the old row today and starts a new one; the edit history keeps both. A change to only the label or the Primary tick edits the row in place.

The Matters panel lists the matters where the contact is the client, then the ones where the contact has another role. To add the contact to a matter, open **Link to matter**, search for the matter by name or number, pick a role, and click **Link**. The list suggests your newest open matters. For an older one, type its full number or name.

The SSN or EIN shows its last four digits, like ***-**-6789. Click **Show** to see the full number for a form, deed or filing; the edit history records who looked and when. Click **Set** or **Replace** to type a new one. Attorneys, staff and admins all see and set it. Clients and accountants don't.

Edit history lists every change and every Show, with when, who, and the old and new values. Click **Customize** to move or hide this screen's panels. Only your screen changes.

## Notes {#practice-notes}
<!-- template: practice/notes.html | path: /practice/notes | where: Communications > Notes | keywords: search notes, pinned, tags -->
Use Communications > Notes to find a note on any matter or contact you can see. Search the title and body, or narrow the list by tag or by a From and To date. Pick a matter, or type an author's user id in **Author user id**, to narrow it further. The matter list shows only matters you can see. It starts with the first 200 by default, the API maximum page size setting. To find any other, type part of its number, name or client's name in the search box beside it. If search isn't working, the list turns back into a box where you can type the matter's id, the last part of its page address. A user's id is the last part of the address that user's **Edit** link opens on Administrative > Users and roles, so only an admin can look it up. Click **Filter** to apply. Pinned notes come first, then the newest. A page holds 25 notes by default. Click **Next page** for more. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Activities Feed {#practice-activity}
<!-- template: practice/activity.html | path: /practice/activity | where: Activity > Activities Feed | keywords: recent activity, clients, staff, agents -->
By default, the Activities Feed shows the last 30 days of activity across the firm, newest first. It's grouped under Today, Yesterday, Earlier this week, Earlier this month, and Earlier.

The tabs at the top filter to All, Clients, Staff, or Agents, with a count on each. Click a staff member's name to see only that person's activity. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

## Practice search page {#practice-search}
<!-- template: practice/search.html | path: /practice/search | where: Header > Search > full results | keywords: search results -->
This page shows the full results of a search, grouped by scope. It runs the same search as the box in the header. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.
