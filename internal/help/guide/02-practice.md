# Contacts and matters

## Matters {#practice-matters}
<!-- template: practice/matters.html | path: /practice/matters | where: Sidebar > Matters | keywords: create matter, status, open matters, list -->
Every matter you can see gets a row on Sidebar > Matters with its number, name, and status. A walled matter shows up only for people inside the wall. Click a matter's number to open it, or click **New matter** above the list to start one. **Next page** shows more. The **Matters missing a case number** link at the bottom opens that worklist.

## New matter {#practice-matter-new}
<!-- template: practice/matter_new.html | path: /practice/matters/new | where: Sidebar > Matters > New matter, or New in the top bar | keywords: create matter, open a matter, matter number -->
Type the matter's name and practice area. Pick the billing type: hourly, flat, mixed, contingency, or pro bono. Click **Create matter**. Togavsu gives the matter its number (YYYY-NNNN by default) and opens the matter screen. Add the client, the other parties, and the responsible attorney there.

## Matter screen {#practice-matter}
<!-- template: practice/matter.html | path: /practice/matters/{matter_id} | where: Sidebar > Matters > a matter | keywords: parties, at a glance, details, inline edit, tabs, panels, customize, page setups, timeline, conflict check, notes, edit history -->
The top of the matter screen shows the matter number, practice area, billing type, date opened, lead attorney, paralegal, and client, with the status and markers under them. An "Unchecked conflicts" badge means a party was added or changed after its last conflict check. Run the check on the Conflicts tab to clear it. The buttons at the top are **New event**, **New document**, **Add note**, **Log time**, and **Close matter**. On a closed matter, an attorney or admin can type a reason and click **Reopen matter**.

Tabs split the matter into Overview, People, Notes, Documents, Time and billing, Trust, Calendar, Conflicts, and Timeline, plus a tab for each module that adds one. You see only the tabs and panels your role can read. Client users can't open this screen.

Overview holds At a glance, Details, Upcoming dates, Description, Recent activity, and People on this matter. Trust balance, Custom fields, and Markers sit in the side column. At a glance shows the stage, time logged, days open, invoices, and documents.

To change a field in Details, click **Edit** beside it, change it, and click **Save**. Each field saves on its own and goes in the edit history. Lead attorney and Paralegal are lists of names.

- Custom fields. The practice area decides which ones show. Fill them in and click **Save custom fields**.
- Markers. Pick one from the list and click **Set marker**. To take one off, click the **Remove** button with its name.
- People tab. Type a name under Find a person and click **Find**. Pick the person and a role, tick Primary for the main party, and click **Add party**. If the person isn't listed, click **Not listed? Add a new person**.
- Notes tab. Type a title and body and click **Add note**.
- Documents tab. **Open files** opens the matter's files.
- Time and billing tab. Lists the matter's time entries and invoices. **Log time** opens the Log time panel with this matter picked.
- Trust tab. Shows the balance and the matter's trust activity. **Open trust ledger** opens the matter's trust page.
- Calendar tab. Lists the matter's events. **New event** opens the calendar.
- Conflicts tab. Click **Run conflict check**. Only an attorney can decide a hit: pick clear, escalate, or no-go and click **Record decision**. The reason box is optional, and only attorneys can read what goes in it.
- Timeline tab. The case timeline, newest first, and the edit history, every change with who made it and when.

To arrange the tab you're on, click **Customize**. Each panel then shows **Move up**, **Move down**, **Move to side column** or **Move to main column**, and **Hide**. Hidden panels list under Hidden panels, each with a **Show** button. Each change is kept as you make it, and only you see your arrangement. Click **Done** when you're finished.

**Save as** keeps the page as a named setup. Type a name and click **Save setup**. To have it open first, tick Make this my default before you save. The **Page setup** picker switches setups: pick one and click **Open**. **Manage setups** lists your setups with **Open**, **Make default**, **Overwrite**, **Rename**, and **Delete** buttons. **Reset** lists your setups and the page's Standard layout. Pick one and the page goes back to it exactly.

## Close a matter {#practice-close}
<!-- template: practice/close.html | path: /practice/matters/{matter_id}/close | where: Matter screen > Close | keywords: close reason, warnings, unpaid, trust balance -->
If the matter has an unpaid invoice balance or money left in trust, the page shows a warning first. The warning doesn't block the close. Type a close reason if you want one, then click **Close matter**. An attorney or admin can reopen it later from the matter screen with a reason.

## Matters missing a case number {#practice-needs-case-number}
<!-- template: practice/needs_case_number.html | path: /practice/matters/needs-case-number | where: Sidebar > Matters > Missing case number | keywords: docket, worklist -->
This list shows open matters with no case number that have a court set or a name that looks like it holds a docket number. Click a row to open the matter and fill in the case number. Once you do, the matter drops off the list. Nothing on this page changes a matter by itself.

## Contacts {#practice-contacts}
<!-- template: practice/contacts.html | path: /practice/contacts | where: Sidebar > Contacts | keywords: people, organizations, create contact, archive -->
Sidebar > Contacts lists people and organizations by name and kind. Archived contacts come after the active ones, and search still finds them. Click a name to open the contact. To add someone, use **New person**.

## New person {#practice-contact-new}
<!-- template: practice/contact_new.html | path: /practice/contacts/new | where: Sidebar > Contacts > New person, or New in the top bar | keywords: create contact, add person, organization, date of birth, custom fields, attach to matter -->
Click **Person** or **Organization** at the top.

For a person, fill in at least one name box: prefix, first, middle, last, or suffix. Preferred name, aliases, and date of birth are optional. For an organization, type the legal name. Entity type, DBA, formation state, and formation date are optional.

Gender, marital status, employer, and other details the firm tracks are custom fields. They show under Identity once an admin sets them up.

Add an email, a phone with its label, and an address if you have them. Type a phone with or without dashes and parentheses. Start a number outside the US with +, and leave off any extension. **Add phone** opens a second phone; pick which phone is primary. To put the contact on a matter now, open **Attach to a matter with a role**, search for the matter by name or number, and pick the role. The list suggests your newest open matters. For an older one, type its full number or name.

Attorneys and admins can type the SSN or EIN here. Togavsu encrypts it and never shows it again.

Click **Create person** or **Create organization**. Togavsu saves the contact and opens the contact screen. If it refuses a value, it saves nothing and shows the form again with the problem at the top. Everything you typed stays except the SSN or EIN. **Cancel** goes back to the list.

## Contact screen {#practice-contact}
<!-- template: practice/contact.html | path: /practice/contacts/{contact_id} | where: Sidebar > Contacts > a contact | keywords: phones, emails, addresses, custom fields, ssn, date of birth, date of death, link to matter -->
The top of the contact screen shows whether it's a person or an organization, any preferred name or DBA, and whether it's archived. **Archive contact** keeps the contact and its history. **Unarchive contact** brings it back.

The Identity panel lists the name and every other identity field, such as date of death for a person or formation state for an organization. Click **Edit** beside a field, change it, and click **Save**. The name opens a box for each part; click **Save contact** when you're done.

The firm's contact custom fields show under Details in the Identity panel, each with its own **Edit**. To change them all at once, open **Edit all custom fields** in the Custom fields panel and click **Save custom fields**.

The Contact info panel lists emails, phones, and addresses. Click **Add email**, **Add phone**, or **Add address** to add one, and tick Primary to make it the main one. **Edit** changes a row and **Remove** takes it off. A removed row ends today and stays in the edit history. Changing the number, email, or address itself ends the old row today and starts a new one; the edit history keeps both. A change to only the label or the Primary tick edits the row in place.

The Matters panel lists the matters where the contact is the client, then the ones where the contact has another role. To add the contact to a matter, open **Link to matter**, search for the matter by name or number, pick a role, and click **Link**. The list suggests your newest open matters. For an older one, type its full number or name. You won't see a matter you're walled off from.

The SSN or EIN shows only as On file or Not on file, and only to attorneys and admins. They can click **Set** or **Replace** to type a new one. Everyone else sees Attorney only.

Edit history lists every change, with when, who, and the old and new values.

## Notes {#practice-notes}
<!-- template: practice/notes.html | path: /practice/notes | where: Communications > Notes | keywords: search notes, pinned, tags -->
Use Communications > Notes to find a note on any matter or contact you can see. Search the title and body, or narrow the list by tag or by a From and To date. The Matter id and Author user id boxes narrow it too. A matter's id is the last part of its page address, after /practice/matters/. A user's id is the last part of the address that user's **Edit** link opens on Administrative > Users and roles, so only an admin can look it up. Click **Filter** to apply. Pinned notes come first, then the newest. A page holds 25 notes by default. Click **Next page** for more.

## Activities Feed {#practice-activity}
<!-- template: practice/activity.html | path: /practice/activity | where: Activity > Activities Feed | keywords: recent activity, clients, staff, agents -->
By default, the Activities Feed shows the last 30 days of activity across the firm, newest first. It's grouped under Today, Yesterday, Earlier this week, Earlier this month, and Earlier.

The tabs at the top filter to All, Clients, Staff, or Agents, with a count on each. Click a staff member's name to see only that person's activity. Activity on a matter you're walled off from is left out of the list and the counts.

## Practice search page {#practice-search}
<!-- template: practice/search.html | path: /practice/search | where: Header > Search > full results | keywords: search results -->
This page shows the full results of a search, grouped by scope. It runs the same search as the box in the header.
