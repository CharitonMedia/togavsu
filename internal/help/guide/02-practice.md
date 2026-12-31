# Contacts and matters

## Matters {#practice-matters}
<!-- template: practice/matters.html | path: /practice/matters | where: Sidebar > Matters | roles: admin, attorney, staff | keywords: create matter, status, open matters, list, case, cases, file, find a case, client matter, delete a matter, archive a matter, merge matters, duplicate matter, on hold, prospect | summary: The list of the firm's matters, with each one's number, name, and status. -->
Sidebar > Matters lists the firm's matters with each one's number, name, and status. Open matters come first, newest first. Every admin, attorney, and staff member sees every matter. Accountants and clients can't open this screen. Click a matter's number to open it. **Next page** shows more. Archived matters are left out.

This list has no filter. To jump to one matter, type its number, name, or case number in the search box in the header, or use the [Practice search page](/practice/search).

**New matter** above the list starts a matter, and **Practice areas** beside it opens the firm's list of areas. The **Matters missing a case number** link opens that worklist. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### What a matter's status means
The Matters list and the matter screen show each matter's status:
- `open`: the matter is active. New matters start here.
- `prospect`: not yet a client.
- `on_hold`: paused.
- `closed`: someone closed it on the matter screen.
- `conflict_no_go`: a conflict check ended in No-go. This one is final.

The screens can close a matter, reopen it, and record a No-go. No screen sets prospect or on hold. That takes an agent or a script with an API token, which an admin issues on [Agents and API](/help/topics/admin-agents_api).

### Delete, archive, or merge a matter
No matter screen has a button to delete, archive, or merge a matter. When the work is done, or the matter was opened by mistake, open it and click **Close matter**. A closed matter stays on the Matters list and keeps its history.

Archiving a matter, which takes it off the list, and merging two matters into one are done by an agent or a script with an API token. A merge moves the second matter's records to the first and archives the second. An admin issues tokens on [Agents and API](/help/topics/admin-agents_api).

## Practice areas {#practice-areas}
<!-- template: practice/areas.html | path: /practice/areas | where: Sidebar > Matters > Practice areas | roles: admin, attorney, staff | keywords: practice area, stages, first matter, add area, case type, matter type, area of law, family law, estate planning, criminal, rename a practice area, matter stage, pipeline | summary: The firm's list of practice areas, where an admin adds the areas and stages that matters use. -->
A matter belongs to one practice area. The Practice areas screen, at Sidebar > Matters > Practice areas, lists each area's name and whether it's active. A fresh install has none, so add the firm's areas before you open the first matter. Admins, attorneys, and staff can read the list. Only an admin can add to it. Click **New matter** at the bottom once there's at least one area.

### Add a practice area
You need to be an admin. Anyone else sees a line that says to ask one.
1. Open Sidebar > Matters and click **Practice areas**.
2. Type the **Name**.
3. In **Stages**, type the steps a matter goes through, separated by commas, for example Intake, Active. You can leave this blank.
4. Click **Add practice area**.

Adding a name that's already there, even with different capitals or extra spaces, keeps the one row on the list. An admin can also add the first area from the New matter form.

### Rename a practice area, change its stages, or turn it off
The Practice areas screen only adds areas. Renaming one, changing its stages, or making it inactive takes an agent or a script with an API token. An admin issues tokens on [Agents and API](/help/topics/admin-agents_api). A new matter can't use an inactive area. Type the stages with care when you add the area, because a matter's **Stage** must be one of them when the area has any.

## New matter {#practice-matter-new}
<!-- template: practice/matter_new.html | path: /practice/matters/new | where: Sidebar > Matters > New matter, or New in the top bar | roles: admin, attorney, staff | keywords: create matter, open a matter, matter number, new case, add a case, start a file, open a case, flat fee, hourly, contingency, pro bono, custom fields, case number format | summary: The form that opens a new matter and gives it its number. -->
The New matter form opens a matter. Admins, attorneys, and staff can use it. Before you start, the firm needs at least one [practice area](/practice/areas).

### Open a new matter
1. Click **New matter** on Sidebar > Matters, or use New in the top bar.
2. Type the matter's **Name**.
3. Pick the **Practice area**. The firm's custom fields for that area show below it. Fill in the ones marked required.
4. Under **Billing type**, pick **Hourly**, **Flat fee**, **Mixed**, **Contingency**, or **Pro bono**.
5. Click **Create matter**.

Togavsu numbers the matter, opens it as of today, and takes you to the matter screen. Add the client, the other parties, and the lead attorney there. **Cancel** leaves without saving.

### How matters are numbered
Togavsu gives each new matter its number when you click **Create matter**. By default it's the year and a four-digit count, like 2026-0042. You can't type the number on the New matter form or change it later. An admin changes the pattern for new matters with **Matter number format** in [Administrative > Firm profile](/admin?tab=firm_profile).

### If New matter won't save
- The page says to add a practice area first: the firm has none. An admin can type **Practice area name** and click **Add practice area** right there. Anyone else asks an admin.
- "Choose a practice area.": pick one from the list.
- A field "is required": fill in that custom field.
- A custom field for money takes cents. Type 2500 for $25.00.
- There's no **Create matter** button: the Matter panel is hidden on your screen. Click **Customize** and show it.

## Matter screen {#practice-matter}
<!-- template: practice/matter.html | path: /practice/matters/{matter_id} | where: Sidebar > Matters > a matter | roles: admin, attorney, staff | keywords: parties, at a glance, details, inline edit, tabs, panels, customize, page setups, timeline, conflict check, notes, edit history, case page, add client to case, opposing counsel, judge, change attorney, statute of limitations, reopen, no-go, decline a client, hourly rate, evergreen, save layout | summary: One matter's page, with its people, details, notes, documents, billing, trust, calendar, conflicts, and history. -->
The matter screen holds everything about one matter. Open it from Sidebar > Matters. Admins, attorneys, and staff can use it. Clients can't; they read their matter in the portal.

The top shows the matter number, practice area, billing type, date opened, lead attorney, assigned staff, and client. The status and any markers sit under that line. **Unchecked conflicts** means a party was added or changed since the last conflict check. Run the check on the Conflicts tab to clear it.

The tabs are Overview, People, Notes, Documents, Time and billing, Trust, Calendar, Conflicts, and Timeline. A module can add its own after them. A tab shows only if your role can read something on it.

### The buttons at the top of a matter
On the matter screen:
- **New event** opens the calendar filtered to this matter.
- **Court dates** opens the dates found in this matter's court papers that wait for review.
- **New document** opens the matter's files.
- **Add note** jumps to the note form on the Notes tab.
- **Log time** opens Log time with this matter picked.
- **Close matter** opens the close page. A closed matter shows **Reopen matter** instead.

Under the buttons, **Scheduling order** takes a file. Choose the order and click **Propose court dates**. Togavsu saves the file on the matter, reads it, and lists the dates it finds under [Court dates to review](/calendar/court-proposals). Nothing goes on the calendar until someone accepts it.

### What the matter's Overview tab shows
Overview is the first tab on the matter screen. Its main column holds these panels:
- At a glance: the stage, time logged, days open, invoices, and documents. Days open stops counting when the matter closes.
- Details: the matter's fields, each with **Edit**.
- Upcoming dates: the next five events within a year.
- Description.
- Recent activity: the six newest timeline entries.
- People on this matter: the first five, with a link to all of them.

The side column holds Trust balance, Custom fields, and Markers.

### Change a matter's details
On the matter's Overview tab, Details groups the fields under Matter, Court, Billing, and Team. They include the name, practice area, stage, description, court, case number, county, billing type, lead attorney, and assigned staff.
1. Click **Edit** beside the field.
2. Change the value and click **Save**.

Each field saves by itself and goes in the edit history. If Togavsu refuses a value, the reason shows beside the field and the old value stays. Type dollar amounts like 1,500.00.

The date in **Statute of limitations** is a note on the matter. To get reminders for it, add a [deadline](/calendar/deadlines) too.

### Record who referred the client
On the matter's Overview tab, find Matter in Details and click **Edit** beside **Referral source**. Pick one and click **Save**. No screen adds a new source to that list: an admin adds it through the API (`/api/v1/referral-sources`). Until then, write it in **Description**.

### Set the lead attorney or assigned staff
On the matter's Overview tab, find Team in Details and click **Edit** beside **Lead attorney** or **Assigned staff**. The lead attorney list has the firm's active attorneys. Assigned staff lists every active attorney, staff member, and admin; tick everyone who works on the matter. Click **Save**.

Anyone at the firm can open the matter either way, except accountants. Being assigned doesn't limit who sees it. A [new pleading](/help/topics/editor-pleading) signs as the lead attorney, so set one first.

### Two clients on one matter, such as spouses
Make a contact for each person, and add both on the matter's People tab with the role client. Only one of them can be **Primary**; ticking it for the second takes it off the first. Trust deposits go under the primary client, and an emailed invoice goes to every client on the matter who has an email address. If each spouse needs their own bill or their own money in trust, open a matter for each.

### Set a matter's rate, flat fee, or trust minimum
On the matter's Overview tab, Billing in Details has:
- **Billing type**: hourly, flat fee, mixed, contingency, or pro bono.
- **Flat fee**: the fee in dollars.
- **Matter rate**: an hourly rate for this matter.
- **Evergreen minimum**: how low the trust balance can go before the client owes more. Leave it blank to use the firm's default. Type 0 for no minimum on this matter.

Click **Edit** beside one, type the amount like 1,500.00, and click **Save**.

### Fill in a matter's custom fields
Custom fields sit in the side column of the matter's Overview tab. The practice area decides which ones show. Fill them in and click **Save custom fields**. A date goes in as year, month, day, like 2026-10-15, money goes in as cents, so 2500 is $25.00, and a yes-or-no field takes `true` or `false`.

No screen creates a new custom field. That takes an agent or a script with an API token, which an admin issues on [Agents and API](/help/topics/admin-agents_api).

### Add or remove a matter's marker
A marker is a label on the matter, such as Pro bono or Zero fee. It shows at the top of the matter screen. On the Overview tab, pick one under **Marker** and click **Set marker**. The **Also asked about** marker also needs a practice area. To take a marker off, click the **Remove** button with its name.

### Add a client, opposing party, or judge to a matter
On the matter screen, open the People tab.
1. Type part of the name in **Find a person** and click **Find**.
2. Pick the person and a **Role**, such as client, opposing party, opposing counsel, judge, or witness.
3. Tick **Primary** if this is the main person in that role. Each role has one, so this replaces the old one.
4. Click **Add party**.

The list shows 50 names at most and leaves out archived contacts and people already on the matter. For someone who isn't a contact yet, click **Not listed? Add a new person**. Adding someone brings up the **Unchecked conflicts** badge, so run a conflict check next. An admin edits the list of roles with **Party roles** in [Administrative > Practice](/admin?tab=practice).

### Change someone's role or take them off a matter
On the matter's People tab, **Edit** beside a person changes their role or Primary. **Remove** takes them off the matter. It opens a box for a reason, which you can leave blank; then click **Remove from matter**. The contact itself stays. A client you remove loses portal access to that matter.

Togavsu refuses to remove a client, or change them to another role, while money depends on them: a trust balance, a pending payment, or a running payment plan on the matter. It also refuses for the only client while an invoice is unpaid. Settle that first, then try again.

### Add a note to a matter
On the matter screen, open the Notes tab or click **Add note** at the top. Type a title and a body, then click **Add note**. The note shows who wrote it and when. A note that came from an old system also shows its original author and date, and who imported it.

The screen can't change, pin, or delete a note once it's saved. If one is wrong, add another that corrects it. To search every matter's notes, open [Notes](/practice/notes).

### See a matter's documents, time, invoices, and trust
On the matter screen:
- The Documents tab shows how many files the matter has. **Open files** opens them.
- The Time and billing tab shows the 25 newest time entries, the 25 newest invoices, and the matter's payment plans. **Log time** adds an entry, and **New payment plan** starts a plan when plans are on.
- The Trust tab shows the balance and the 25 newest entries. **Open trust ledger** opens the full ledger.
- The Calendar tab shows events from three months back to a year ahead, 25 at most.

### Run a conflict check
On the matter screen, open the Conflicts tab and click **Run conflict check**. Do it after you add or change a party.

Togavsu compares the name, preferred name, and aliases of everyone on the matter with the firm's other contacts, people on other matters, and stored conflict records. Names that sound alike count too. A matching birth date raises the score and a different one lowers it. Each hit gets a score up to 100, and hits of 60 or more show by default. An admin changes that with **Lowest conflict score shown** in [Administrative > Practice](/admin?tab=practice).

Before there is a matter, such as when somebody calls for an appointment, look the names up with the search in the header: the caller, the spouse or the other side, and any company. It finds contacts by name and alias, but it isn't the conflict check. For that, open the matter first, add everybody on its People tab, and run the check before anyone gives advice.

The check clears the **Unchecked conflicts** badge until a party is added or changed again. It only finds possible matches. An attorney has to judge them.

### Decide a conflict hit
On the matter's Conflicts tab, each hit has a decision list: clear, escalate, or no-go.
1. Pick one.
2. Type a reason if you want. Clients never see it.
3. Click **Record decision**.

Clear and Escalate only record what you decided. Escalate doesn't message anyone, so tell the attorney yourself. No-go does much more: it can refund the consultation fee, emails the client, erases intake details, and ends the matter. It can't be undone, so Togavsu asks you to confirm before it starts. Read the next part of this topic, about No-go, before you pick it.

### What a No-go decision does
Recording No-go on a matter's Conflicts tab turns the client away. It can't be undone. When you click **Record decision** and confirm, Togavsu:
1. Refunds the latest completed payment in full, if it was a consultation fee paid by card through LawPay to the operating account. Any other payment isn't refunded, and the record says why.
2. Emails the client that the firm can't represent them.
3. Erases the birth date given at intake, the opposing party, and the matter's description.
4. Sets the status to `conflict_no_go`, for good.
5. Locks the client's portal account.
6. Writes a sealed audit record.

### If a No-go says it's not finished
A No-go on the matter's Conflicts tab needs a client on the matter with a current email address, and the firm's outgoing mail has to be set up. The page then says recorded or not finished, with a message for each step.

If the refund fails or doesn't apply, the rest goes ahead, and the email tells the client the firm will contact them about the fee. If the client email fails, nothing is erased and the status stays, but a refund that already went through stands. If the last step fails, the refund and the email both stand. Togavsu doesn't try again by itself. Read the messages, fix what they name, and check the client's payments before you record No-go again.

### See who changed something on a matter
On the matter screen, open the Timeline tab. The case timeline comes first, newest at the top. Edit history is under it: when, who, their role, the field, and the old and new values.

### Reopen a closed matter
On a closed matter's screen, type a **Reopen reason** and click **Reopen matter**. The reason is required. Admins, attorneys, and staff can all do it. The matter goes back to the status it had before it closed. The last close date and reason stay in its record, and Doc Tender picks up the files it was holding.

### Move or hide panels on a matter
On the matter screen, **Customize** rearranges the tab you're on. Each panel gets **Move up**, **Move down**, **Move to side column** (or **Move to main column** once it's there), and **Hide**. Hidden panels collect under Hidden panels, each with a **Show** button. Every click saves right away, and nobody else's screen changes. Click **Done** when you're finished. If a panel is missing from your screen, look here first.

### Save a page setup
A setup is a saved arrangement of a whole page. On the matter screen it covers every tab and applies to every matter you open. Other pages with a **Page setup** picker work the same way, each with its own setups.
1. Arrange the page with **Customize**.
2. Click **Save as**, type a **Setup name**, and click Save setup. Tick **Make this my default** to put it first.
3. To switch, pick one in the **Page setup** picker and click **Open**.

**Manage setups** lists each one with **Open**, **Make default**, **Overwrite**, **Rename**, and **Delete**. **Reset** puts the page back to one of your setups or to the Standard layout. You can keep 10 setups per page by default. Between visits, the page keeps the arrangement you last left it in.

While customizing, an admin can also pick a role under **Use as the starting layout for** and click **Set starting layout**.

## Close a matter {#practice-close}
<!-- template: practice/close.html | path: /practice/matters/{matter_id}/close | where: Matter screen > Close matter | roles: admin, attorney, staff | keywords: close reason, warnings, unpaid, trust balance, close a case, end a case, finish, case is over, close date, payment plan still charging, client portal access ends | summary: The page that closes a matter and warns about money still on it. -->
This page closes a matter. Open the matter and click **Close matter**. Admins, attorneys, and staff can close one, and it can be reopened later. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### Close a matter
1. On the matter screen, click **Close matter**.
2. Read any warning under Money on this matter. It lists unpaid invoices, money left in trust, and a payment plan that's still running. A warning doesn't stop you.
3. Type a close reason if you want one.
4. Set the close date, or leave it blank for today. It can't be before the date the matter was opened.
5. Click **Close matter**.

Deal with a running payment plan first. LawPay keeps charging the client until someone cancels the plan, even after the matter closes.

### What happens after a matter closes
- The matter stays on the Matters list with the status closed, and everything on it can still be read.
- The client's portal access to it ends 14 days later by default. An admin changes that with **Client access after closing** in [Administrative > Security](/admin?tab=security).
- Doc Tender stops working on its files.
- Matter lists on forms, such as New event, leave it out.
- Court dates can't be accepted onto it.

Money left in trust stays there until someone moves it. To undo the close, type a reason on the matter screen and click **Reopen matter**.

## Matters missing a case number {#practice-needs-case-number}
<!-- template: practice/needs_case_number.html | path: /practice/matters/needs-case-number | where: Sidebar > Matters > Missing case number | roles: admin, attorney, staff | keywords: docket, worklist, docket number, cause number, court case number, no case number, missing number, add case number | summary: A worklist of open matters that look like court cases but have no case number. -->
This list shows open matters with no case number that either have a court set or have a name that looks like it holds one, such as 23AR-CV00825. Matters on hold, prospects, and closed matters aren't listed. Nothing on this page changes a matter by itself. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### Take a matter off the missing case number list
1. On Matters missing a case number, click the matter's row.
2. On the matter's Overview tab, find Court in Details.
3. Click **Edit** beside **Case number**, type it, and click **Save**.

The matter drops off the list. The patterns that count as a docket number in a name are **Case number formats** in [Administrative > Practice](/admin?tab=practice).

## Contacts {#practice-contacts}
<!-- template: practice/contacts.html | path: /practice/contacts | where: Sidebar > Contacts | roles: admin, attorney, staff | keywords: people, organizations, create contact, archive, client list, clients, address book, companies, delete a contact, delete a client, merge contacts, duplicate contact, find a client, old client, former client, past client | summary: The list of every person and organization the firm keeps as a contact. -->
Sidebar > Contacts lists people and organizations by name and kind. Clients, opposing parties, judges, and everyone else are all contacts; the role comes from the matter. Admins, attorneys, and staff can open it. Click a name to open the contact. To add someone, click **New person** or **New organization**.

This screen has no search box of its own. Use the search box in the header to find someone by name, alias, email, or phone number. Click **Customize** to move or hide this screen's panels. Only your screen changes.

### Find an archived contact
Sidebar > Contacts lists only active contacts. Click **Show archived contacts** to see the archived ones, and **Show active contacts** to go back. The search in the header finds both. An archived contact can't be picked when you add a person to a matter. To use one again, open it and click **Unarchive contact**.

### Delete a client or contact
You can't delete a contact in Togavsu, because matters, invoices, and trust records point to it. Archive it instead: open the contact from Sidebar > Contacts and click **Archive contact**. It leaves the active list and keeps its history. **Unarchive contact** brings it back.

To take someone off one matter, use **Remove** on that matter's People tab.

### Merge duplicate contacts
No contact screen has a merge button. Merging two contacts into one takes an agent or a script with an API token, which an admin issues on [Agents and API](/help/topics/admin-agents_api). One contact stays and gets the other's records, and the other is archived. If Togavsu answers that a merge is in progress, wait a moment and try again.

If one of the two was never used, just open it and click **Archive contact**.

## New person {#practice-contact-new}
<!-- template: practice/contact_new.html | path: /practice/contacts/new | where: Sidebar > Contacts > New person, or New in the top bar | roles: admin, attorney, staff | keywords: create contact, add person, organization, date of birth, custom fields, attach to matter, paste signature, business card, vcard, duplicate, add a client, new client, new company, import contact, scan card, phone format, ssn, ein | summary: The form that adds a person or an organization as a contact. -->
This form adds a contact. Open it with **New person** or **New organization** on Sidebar > Contacts, or New in the top bar. Admins, attorneys, and staff can use it. Click **Person** or **Organization** at the top to switch. Click **Customize** to move or hide this screen's panels. Only your screen changes.

### Add a person
1. On Sidebar > Contacts, click **New person**.
2. Fill in at least one name box: prefix, first, middle, last, or suffix. Preferred name, aliases, date of birth, and SSN are optional.
3. Add an email, a phone with its label, and an address if you have them. **Add phone** opens a second phone; pick which one is primary.
4. To put the person on a matter now, open **Attach to a matter with a role**, search for the matter, and pick the role.
5. Click **Create person**.

Togavsu saves the contact and opens its screen. **Cancel** saves nothing. The typed form doesn't warn you about duplicates, so search for the name first.

### Add a company or organization
1. On Sidebar > Contacts, click **New organization**.
2. Type the **Legal name**. It's the only field you need.
3. Fill in the entity type, DBA, formation state, formation date, and EIN if you have them.
4. Add an email, a phone, and an address.
5. Click **Create organization**.

The new organization opens on its contact screen. A person who works there is a separate contact.

### Fill the form from a signature, card, or file
On the New person form, you can start from something you already have.
1. Paste it into **Paste a signature or email**, or choose a file. It takes plain text, HTML, Markdown, a vCard, an email file, a PDF, a Word document, a spreadsheet, or a picture of a card, up to 20 MB. You can also type the id of a document already filed in Togavsu.
2. Click **Read and review**.
3. Check every field. What it couldn't read stays blank. If it found more than one person, click **Use** on the one you want.
4. Click **Create person** or **Create organization**.

Reading the material saves nothing, and the file isn't kept. An SSN or EIN in it is never copied to the form; type it yourself.

### If the form says the contact may already exist
After **Read and review** on the New person form, Togavsu looks for a contact with the same email, phone, or name, and names the one it finds. It doesn't change that contact.
- **Update** writes the reviewed fields onto the existing contact. Fields you leave blank stay as they are, and an email or phone it already has isn't added twice. An SSN, EIN, or matter you filled in isn't saved this way.
- **Create person** or **Create organization** saves a new contact anyway.
- **Cancel** leaves nothing behind.

### If a new contact won't save
When the New person form refuses a value, it saves nothing and shows the problem at the top. What you typed stays, except the SSN or EIN.
- Phone: type it like (660) 555-0100, with or without the punctuation. Start a number outside the US with +. Leave off any extension.
- Email: type the full address.
- Name: a person needs at least one name box, and an organization needs its legal name.
- Matter: pick one from the list. It suggests your newest open matters. For an older one, type its full number or name.

## Contact screen {#practice-contact}
<!-- template: practice/contact.html | path: /practice/contacts/{contact_id} | where: Sidebar > Contacts > a contact | roles: admin, attorney, staff | keywords: phones, emails, addresses, custom fields, ssn, date of birth, date of death, link to matter, social security number, ein, change phone number, change address, client moved, name change, married name, deceased, archive a client | summary: One person's or organization's page, with their details, matters, and history. -->
The contact screen shows one person or organization: Identity, Contact info, Custom fields, Matters, and Edit history. Open it from Sidebar > Contacts. The top shows any preferred name or DBA, and whether the contact is archived. Admins, attorneys, and staff can use it. Click **Customize** to move or hide this screen's panels. Only your screen changes.

### Change a contact's name or birth date
On the contact screen, the Identity panel lists the name and every other identity field, such as date of death for a person or formation state for an organization. Click **Edit** beside a field, change it, and click **Save**. The name opens a box for each part; click **Save contact** when you're done. For a married or former name, add the other name under **Aliases** so search and conflict checks still find it.

### Change a phone number, email, or address
On the contact screen, use the Contact info panel.
- **Add email**, **Add phone**, or **Add address** adds one. Tick **Primary** to make it the main one.
- **Edit** changes a row. A new number, email, or address ends the old row today and starts a new one, and the edit history keeps both. A change to only the label or Primary edits the row in place.
- **Remove** takes a row off right away. It stays in the edit history.

### Fill in a contact's custom fields
Details the firm tracks beyond the standard ones, such as gender, marital status, or employer, are custom fields. On the contact screen, they show under Details in the Identity panel, each with its own **Edit**. To change them all at once, open **Edit all custom fields** in the Custom fields panel and click **Save custom fields**. No screen creates a new custom field; that takes an agent or a script with an API token.

### See or set an SSN or EIN
On the contact screen, the SSN or EIN shows only its last four digits, like ***-**-6789. Click **Show** to see the full number for a form, deed, or filing. The edit history records who looked and when. Click **Set** or **Replace** to type a new one. Togavsu encrypts it when it saves. Admins, attorneys, and staff can see and set it. Clients and accountants can't.

### Link a contact to a matter
On the contact screen, the Matters panel lists the matters where the contact is the client, then the ones where they have another role.
1. Open **Link to matter**.
2. Search for the matter by name or number. The list suggests your newest open matters. For an older one, type its full number or name.
3. Pick the role and click **Link**.

To take the contact off a matter, open that matter and use **Remove** on its People tab.

### Archive or unarchive a contact
On the contact screen, **Archive contact** takes the contact off the active list and keeps its history and matters. **Unarchive contact** brings it back. There's no delete.

### See who changed a contact
On the contact screen, Edit history lists every change, and every time someone clicked **Show** on an SSN or EIN. Each line has when, who, and the old and new values.

## Notes {#practice-notes}
<!-- template: practice/notes.html | path: /practice/notes | where: Communications > Notes | roles: admin, attorney, staff | keywords: search notes, pinned, tags, find a note, case notes, memo, memos, call notes, who wrote, edit a note, delete a note | summary: A search over the notes on every matter and contact. -->
Communications > Notes finds a note on any matter. Admins, attorneys, and staff can open it. Pinned notes come first, then the newest. A page holds 25 notes by default; click **Next page** for more. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### Can clients see notes?
No. Clients never see a note on a matter or a contact, in the portal or anywhere else. On an invoice it depends on the box: **Client message** prints on the invoice, and **Internal notes** doesn't.

### Find a note
On Communications > Notes, fill in any of these and click **Filter**:
- **Search** looks in the title and body.
- **Matter** limits the list to one matter.
- **Author** limits it to one person at the firm.
- **Tag** finds notes with that tag.
- **From** and **To** set a date range.

The matter list starts with the first 200. To find another, type part of its number, name, or client's name in the search box beside it.

### Add, change, or delete a note
The Notes screen only finds notes. To add one, open the matter and use **Add note** on its Notes tab. No screen edits, pins, tags, or deletes a saved note. If one is wrong, add another note that corrects it.

## Activities Feed {#practice-activity}
<!-- template: practice/activity.html | path: /practice/activity | where: Activity > Activities Feed | roles: admin, attorney, staff | keywords: recent activity, clients, staff, agents, what happened, news feed, log, who did what, what changed today, history, bot activity | summary: What clients, staff, and agents did across the firm lately, newest first. -->
Activity > Activities Feed shows what happened across the firm, newest first. It's grouped under Today, Yesterday, Earlier this week, Earlier this month, and Earlier. Each line has the time and who did it, and **Open matter** opens the matter it's about. Click **Next page** for older activity. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### See what one person or an agent did
On the Activities Feed, the tabs at the top filter to All, Clients, Staff, or Agents, with a count on each. Click a staff member's name to see only that person's activity.

### If the activity you want isn't there
The Activities Feed covers the last 30 days by default. An admin changes that with **Activities feed window** in [Administrative > Lists and search](/admin?tab=lists_search). For older changes, open the matter and look at its Timeline tab, or open the contact and look at Edit history.

## Practice search page {#practice-search}
<!-- template: practice/search.html | path: /practice/search | where: Header > Search > full results | roles: admin, attorney, staff, accountant | keywords: search results, find, look up, search documents, search inside files, full text, find a client, phone number lookup, case number lookup, find an invoice | summary: Full search results across matters, people, invoices, and files. -->
The Practice search page shows results grouped by kind: matters, people, invoices, and files. It runs the same search as the box in the header. You only get results your role can read, so an accountant gets invoices and nothing else. Click **Customize** to move, hide, or show this page's panels. Only your screen changes.

### Search for a matter, person, invoice, or file
On the Practice search page, type at least two characters in **Search**, pick a **Scope** if you want only one kind, and click **Search**.
- Matters match on number, name, or case number.
- People match on name, alias, email, or phone number.
- Invoices match on number.
- Files match on name and on the text inside, once Doc Tender has read the file.

### If search doesn't find it
The Practice search page shows only the best few matches of each kind, with no next page. Type more of the name or number, or pick one **Scope** to see a few more. To search one matter's files, open the matter's files and use **Search files**. To search notes, use [Notes](/practice/notes).
