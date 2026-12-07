# Contacts and matters

## Matters {#practice-matters}
<!-- template: practice/matters.html | path: /practice/matters | where: Sidebar > Matters | keywords: create matter, status, open matters, list -->
Lists every matter you can see; walled matters are absent unless you are inside the wall. Filter by status. The New matter button above the list opens the form for a new matter.

## New matter {#practice-matter-new}
<!-- template: practice/matter_new.html | path: /practice/matters/new | where: Sidebar > Matters > New matter, or New in the top bar | keywords: create matter, open a matter, matter number -->
Opens a new matter with its name, practice area and billing type; the matter gets its number (YYYY-NNNN by default). Create matter saves it and opens the matter screen, where you add the client, parties and responsible attorney; Cancel goes back to the list.

## Matter screen {#practice-matter}
<!-- template: practice/matter.html | path: /practice/matters/{matter_id} | where: Sidebar > Matters > a matter | keywords: parties, at a glance, details, inline edit, tabs, panels, customize, page setups, timeline, conflict check, notes, edit history -->
**What it does.** The header shows the number, name, type, billing, date opened, lead attorney and paralegal, with the status and markers. The action row has New event, New document, Add note, Log time and Close matter. Tabs split the matter into Overview, People, Notes, Documents, Time and billing, Trust, Calendar, Conflicts and Timeline, plus a tab for each module that adds one. Overview holds At a glance, Details, upcoming events, recent activity, people, the trust balance, custom fields and markers.

**How to use it.** In Details, choose **Edit** beside a field, change it and choose **Save**; each field saves on its own and goes in Edit history, with the same checks as before. Pick the lead attorney and paralegal from a list of names, and add a party by choosing a person by name on the People tab. Choose **Customize** to move panels up or down, between the main and side columns, or hide them; hidden panels list under Hidden panels with a Show button. Your arrangement is yours alone and stays after you reload. **Save as** keeps the page as a named setup, the setup picker switches between setups, and **Manage setups** renames, deletes or makes one your default so it opens first. **Reset** offers your saved setups and the page's standard arrangement. Run the conflict check on the Conflicts tab; attorneys decide each hit. Timeline lists every event newest first, and Edit history shows each change from the audit log. Panels you have no rights to never show, and client users can't open this screen.

**Where.** Sidebar > Matters, then a matter.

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
Adds a person or an organization by name. Create contact saves it and opens the contact screen, where you add more addresses, emails, phones and custom fields; Cancel goes back to the list.

## Contact screen {#practice-contact}
<!-- template: practice/contact.html | path: /practice/contacts/{contact_id} | where: Sidebar > Contacts > a contact | keywords: phones, emails, addresses, custom fields, ssn -->
Shows the contact's names, addresses, emails and phones with their history, matters, notes, custom fields and edit history. SSN and EIN show redacted to roles without attorney-only access.

## Notes {#practice-notes}
<!-- template: practice/notes.html | path: /practice/notes | where: Communications > Notes | keywords: search notes, pinned, tags -->
Every note you can see across matters and contacts. Search the title or body and filter by matter, author, tag and dates. Pinned notes come first, then newest, 25 a page.

## Activities Feed {#practice-activity}
<!-- template: practice/activity.html | path: /practice/activity | where: Activity > Activities Feed | keywords: recent activity, clients, staff, agents -->
The last 30 days of activity across the firm, newest first, grouped under Today, Yesterday, Earlier this week and Earlier this month. Tabs filter to clients, staff and agents; staff chips filter to one person. Walled matters stay hidden.

## Practice search page {#practice-search}
<!-- template: practice/search.html | path: /practice/search | where: Header > Search > full results | keywords: search results -->
The full-page view of a search, grouped by scope. It uses the same search service as the header box.
