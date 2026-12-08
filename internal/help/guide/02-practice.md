# Contacts and matters

## Matters {#practice-matters}
<!-- template: practice/matters.html | path: /practice/matters | where: Sidebar > Matters | keywords: create matter, status, open matters, list -->
Lists every matter you can see; walled matters are absent unless you are inside the wall. Filter by status. The New matter button above the list opens the form for a new matter.

## New matter {#practice-matter-new}
<!-- template: practice/matter_new.html | path: /practice/matters/new | where: Sidebar > Matters > New matter, or New in the top bar | keywords: create matter, open a matter, matter number -->
Opens a new matter with its name, practice area and billing type; the matter gets its number (YYYY-NNNN by default). Create matter saves it and opens the matter screen, where you add the client, parties and responsible attorney; Cancel goes back to the list.

## Matter screen {#practice-matter}
<!-- template: practice/matter.html | path: /practice/matters/{matter_id} | where: Sidebar > Matters > a matter | keywords: parties, at a glance, timeline, conflict check, notes, edit history -->
The header shows the number, name, status, client, responsible attorney and markers. At a Glance shows stage, trust balance, time logged, days open, invoices and files. Tabs hold parties, time, expenses, invoices, trust, calendar and deadlines, notes and module tabs. Run the conflict check from here; attorneys decide each hit. The Case Timeline lists every event newest first, and Edit history shows each change from the audit log.

## Close a matter {#practice-close}
<!-- template: practice/close.html | path: /practice/matters/{matter_id}/close | where: Matter screen > Close | keywords: close reason, warnings, unpaid, trust balance -->
A matter can always close. An unpaid invoice balance or a nonzero trust balance shows a warning you acknowledge; neither blocks the close. An attorney or admin can reopen it later with a reason.

## Matters missing a case number {#practice-needs-case-number}
<!-- template: practice/needs_case_number.html | path: /practice/matters/needs-case-number | where: Sidebar > Matters > Missing case number | keywords: docket, worklist -->
Lists open matters with no case number that have a court or something shaped like a docket number in the name. Each row opens the matter; filling the case number removes it. The page changes no data.

## Contacts {#practice-contacts}
<!-- template: practice/contacts.html | path: /practice/contacts | where: Sidebar > Contacts | keywords: people, organizations, create contact, archive -->
Lists people and organizations. The New person button above the list opens the form for a new contact. Archived contacts stay searchable.

## New person {#practice-contact-new}
<!-- template: practice/contact_new.html | path: /practice/contacts/new | where: Sidebar > Contacts > New person, or New in the top bar | keywords: create contact, add person, organization -->
Adds a person or an organization. Pick Person or Organization at the top. A person has name parts, preferred name, aliases and date of birth; an organization has legal name, entity type, DBA and where and when it was formed. Under Identity, both also show the firm's custom fields for contacts, so details such as gender, marital status or employer appear there when an admin has set them up as custom fields. Both take an email, up to two phones with one primary and an address, and can be attached to a matter with a role. Attorneys and admins can set the SSN or EIN here; it is encrypted and never shown again. Create person or Create organization saves it and opens the contact screen; Cancel goes back to the list.

## Contact screen {#practice-contact}
<!-- template: practice/contact.html | path: /practice/contacts/{contact_id} | where: Sidebar > Contacts > a contact | keywords: phones, emails, addresses, custom fields, ssn -->
Shows the contact in panels: Identity, Contact info, Matters, Custom fields and Edit history. Edit changes one field in place. Identity lists the firm's contact custom fields under Details, each with its own Edit; the Custom fields panel edits them all at once. In Contact info, add, edit or remove phones, emails and addresses and mark one of each primary; a removed row ends today and stays in the edit history. Matters lists the matters the contact is a client on and other roles, and Link to matter adds the contact to a matter with a role. The SSN or EIN only shows as on file or not, and only to attorneys and admins, who can set or replace it. Walled matters and contacts stay hidden as before.

## Notes {#practice-notes}
<!-- template: practice/notes.html | path: /practice/notes | where: Communications > Notes | keywords: search notes, pinned, tags -->
Every note you can see across matters and contacts. Search the title or body and filter by matter, author, tag and dates. Pinned notes come first, then newest, 25 a page.

## Activities Feed {#practice-activity}
<!-- template: practice/activity.html | path: /practice/activity | where: Activity > Activities Feed | keywords: recent activity, clients, staff, agents -->
The last 30 days of activity across the firm, newest first, grouped under Today, Yesterday, Earlier this week and Earlier this month. Tabs filter to clients, staff and agents; staff chips filter to one person. Walled matters stay hidden.

## Practice search page {#practice-search}
<!-- template: practice/search.html | path: /practice/search | where: Header > Search > full results | keywords: search results -->
The full-page view of a search, grouped by scope. It uses the same search service as the header box.
