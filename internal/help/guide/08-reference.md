# Roles, jobs, and answers

## Who can do what {#roles}
<!-- where: Any screen, or Administrative > Users and roles to change a role | roles: admin, attorney, staff, accountant | keywords: permissions, access, admin rights, user roles, not allowed, denied, missing button, missing menu, paralegal, bookkeeper, client portal, who can see, security, read only, can't see a matter | summary: What the admin, attorney, staff, accountant, and client roles can each see and change, and why a page or button may be missing. -->
### How roles work
Every person who signs in to Togavsu has one or more roles: admin, attorney, staff, accountant, or client. Someone with several roles can do what any of them allows. Your roles show on [My profile](/me/profile) and at the bottom of the sidebar.

Only an admin can change roles, on [Administrative > Users and roles](/admin?tab=users_roles). A change works on the person's next click. The firm must keep at least one active admin.

There are no private matters. Every admin, attorney, and staff member can open every matter.

### What an admin can do
An admin can do everything an attorney or staff member can, on every matter, and is the only one who can:

- open [Administrative](/admin) and change any setting;
- add users, change their roles, help them sign in, and deactivate them;
- install modules, run updates, and make or restore backups;
- read the audit log and problem reports;
- add practice areas, custom fields, and activity, expense, and fee types;
- add or change trust accounts, and reopen a signed trust reconciliation;
- make a firm-wide calendar feed link;
- set the starting layout a role sees, and look at someone else's Pasu board.

### What an attorney can do
An attorney can do all of the firm's casework: open, change, and close matters; add contacts, notes, files, events, and deadlines; log time; run conflict checks and record the decisions; approve and send invoices; record, refund, and reverse payments; and post every kind of trust entry. Attorneys see Social Security numbers, EINs, and every file. They clear Doc Tender's review queue and use Pasu.

An attorney can't open Administrative, change users or settings, or add a practice area or trust account.

Only attorneys have a bar number and can be picked as a matter's **Lead attorney**. The lead attorney gets that matter's trust flags, replenishment requests, and autopay emails.

### What a staff member can do
A staff member, such as a paralegal or legal assistant, can do the same casework, billing, and trust work as an attorney. That includes approving invoices, posting trust withdrawals, recording conflict decisions, and seeing Social Security numbers. They can't open Administrative or change users and settings.

The differences from an attorney are small. A staff member has no bar number, can't be a matter's lead attorney, and starts with a slightly different Home screen.

One setting can narrow staff: an admin can take staff off **Who can sign reconciliations** on [Administrative > Trust](/admin?tab=trust).

### What an accountant can do
An accountant reads the money screens and changes almost nothing. They can open [Invoices](/billing/invoices), [Payments](/billing/payments), every [trust](/trust/ledger) page, and the billing [reports](/billing/reports/ar-aging) with their CSV downloads. They can open invoice PDFs and expense receipts, and no other files.

They can also import trust bank statements and match the lines to the ledger, on [Bank statements](/trust/bank).

An accountant can't open matters, contacts, notes, the calendar, time entries, Doc Tender, or Pasu. They can't post to trust, record a payment, or approve an invoice. An admin can let accountants sign reconciliations with **Who can sign reconciliations**.

### What a client can see
A client signs in at the same address as staff but goes to the client portal, never to a staff screen. A client sees only matters where they're a client party. On those they see files marked **Share with Client**, invoices that have been sent, and their own trust balance. They never see notes, conflict checks, drafts, or anyone else's records.

The portal's pages come from the Client Portal module. Without it, a client who signs in sees "The client portal isn't set up yet."

A closed matter stays in the portal for 14 days by default. An admin changes that with **Client access after closing** on [Administrative > Security](/admin?tab=security).

### Why can't I see a page or button?
- Your role doesn't include it. The page says "You don't have access to this page," or the link isn't in your sidebar at all. Ask an admin to check your roles.
- You hid the panel, or an admin's starting layout hides it. Click **Customize** and look under Hidden panels.
- The thing isn't in the right state. An invoice shows **Send by email** only after **Approve**, a closed matter has no **Close matter** button, and **Apply trust** needs a sent invoice with a balance.
- The feature is off or belongs to a module that isn't installed or enabled. An admin checks [Modules and marketplace](/admin?tab=modules) or the setting for that feature.
- You're on a phone. Tap the menu button at the left of the header to open the sidebar. The **Timers** button and the search menu are hidden on narrow screens.

## How do I... {#common-jobs}
<!-- where: Several screens; each job below links to them | roles: admin, attorney, staff | keywords: how to, steps, tutorial, walkthrough, new client, new case, open a file, billing, retainer, deposit, court date, hearing, find a document, share, print, export, close a case, reset password, new employee, former employee | summary: Step-by-step answers for everyday jobs that cross more than one screen. -->
### Open a new matter for a new client
1. Click **New** in the header, then **New person**. Fill in the client and click **Create person**. For a company, click **Organization** at the top first.
2. Click **New** > **New matter**. Type a name, pick the practice area and billing type, and click **Create matter**. Togavsu gives it a number and opens it.
3. On the matter's People tab, type part of the client's name and click **Find**. Pick the client and the role client, tick Primary, and click **Add party**. Add the other side the same way.
4. On the Overview tab, set **Lead attorney** under Details.
5. On the Conflicts tab, click **Run conflict check** and decide each hit.

If the practice area list is empty, an admin adds one on [Practice areas](/practice/areas). More: [New person](/help/topics/practice-contact-new), [New matter](/help/topics/practice-matter-new).

### Bill a matter, from time to a paid invoice
1. Log the time and expenses on [Money > Time Entries](/billing/time).
2. Open [Money > Billing / Generate](/billing). On the matter's row, click **Generate draft invoice**.
3. Check the draft. To change it, open **Edit draft**, make the change, and click **Save draft**.
4. Click **Approve**, then **Send by email**. If you'll deliver it yourself, click **Mark sent (download)** instead.
5. When the money comes, open the invoice's Collections panel. Use **Record payment** for a check, cash, or other outside payment, or **Apply trust** to pay from the client's trust funds.

The invoice reads paid when the balance reaches zero. If **Send by email** says the client has no email address, add one to the client's contact. A flat-fee matter is billed differently; see [Billing / Generate](/help/topics/billing-worklist).

### Put a client's retainer or deposit in trust
1. Open [Money > Trust > Trust Ledger](/trust/ledger) and click **New entry**.
2. Pick the trust account and the matter, and leave the type at **Deposit**.
3. Type the amount, pick the method, and type a description. For a check you can add its number. Set **Check or slip date**; it can't be after today.
4. Click **Post entry**.

The matter's trust balance goes up right away. An entry can't be edited or deleted, so fix a mistake with **Reverse** and post it again. A deposit a client pays online through LawPay posts by itself; don't enter it a second time. If there is no trust account to pick, an admin adds one on [Bank statements](/trust/bank).

### Pay an invoice from trust
The invoice must be sent and have a balance, and the client must have money in trust.

1. Open the invoice from [Money > Invoices](/billing/invoices).
2. In the Collections panel, under Apply trust, pick the **Funding account** and check the amount.
3. Click **Apply trust**.

Togavsu records the payment on the invoice and a transfer to operating in the trust ledger, so don't post the transfer yourself. It keeps the books only. Move the money between the bank accounts yourself.

To undo it, open the payment from the invoice and click **Reverse**; reverse it there, not in the ledger. For a flat fee, use **Apply flat fee** on [Billing / Generate](/billing) instead.

### Set a court date and its deadline
1. Open the matter and click **New event**. The calendar opens on that matter.
2. Click **New event** there. Type a title, pick the kind **Court date**, and set the start and end. Add the place and who attends, then click **Save event**.
3. Open [Calendar > Deadlines](/calendar/deadlines) and click **New deadline**. Pick the matter, type what is due, set the due date and who is responsible, and click **Save deadline**.

A court date doesn't make a deadline by itself. Reminders go to the responsible person by email and in the bell.

If you have the court's scheduling order, choose the file on the matter screen beside **Propose court dates** and click it. Togavsu reads the dates and lists them for you to accept or decline under [court dates to review](/calendar/court-proposals).

### Find a document
1. Press Ctrl-K, pick **Files** in the menu beside the search box, and type part of the file's name or words inside it.
2. If you know the matter, open its Documents tab, click **Open files**, and use **Search files** there. Check the folders, and **Trash** for a file someone threw out.
3. If a new file isn't where you expect, look in [Doc Tender](/doc-tender/review). It may be waiting for someone to say which matter it's for.

Doc Tender renames new files, so search for the client's name or the matter number if the old file name finds nothing. More: [Matter files](/help/topics/files-matter).

### Share a file with a client
1. Open the matter's Documents tab and click **Open files**.
2. On the file's row, turn on **Share with Client**. It takes effect at once. Turn it off to take the file away again.

The client can see the file only in the client portal, so the Client Portal module has to be on and the client needs a sign-in. On the matter, the module's Portal access panel sends one: click "Send portal access" beside the client's name. Togavsu emails them a temporary password, which they change at first sign-in.

Sharing sends no email about the file itself. New files start unshared, and moving a file to another matter turns sharing off.

### Give a client a portal sign-in or a new password
The Client Portal module must be on. Open the client's matter and find the Portal access panel. The client has to be a client party on the matter and have an email on their contact.

- "Send portal access" emails a sign-in address and a temporary password.
- "Temporary password" shows you a new one, once, to read to a client who is stuck.
- "Turn off" stops their sign-in, and "Turn on" restores it.

A client who forgot their password can also use **Forgot your password?** on the sign-in page.

### Add a new staff member or attorney
This takes an admin.

1. Open [Administrative > Users and roles](/admin?tab=users_roles).
2. Under Add a user, type the name and email, and tick the roles.
3. Type a starting password of at least 12 characters. For someone who bills time, fill in the default hourly rate. For an attorney, add the bar number and state.
4. Click **Add user**.

Togavsu doesn't email them. Tell them the address and starting password yourself, and have them change it on [My profile](/me/profile). They sign in with their email. Then set who works on which matter: edit **Lead attorney** and **Assigned staff** on each matter.

### Reset a colleague's password
An admin can't see or set another user's password. The colleague does it:

1. On the sign-in page, click **Forgot your password?**
2. Type the account's email and click **Send reset instructions**.
3. Open the emailed page address, paste the token, and set a new password. The token works once and lasts 15 minutes by default.

This needs the firm's mail server to be set up on [Administrative > Notifications and mail](/admin?tab=notifications_mail). If the email goes to an old address, an admin first corrects it on [Administrative > Users and roles](/admin?tab=users_roles) with **Edit**. If they still know their password, they change it on [My profile](/me/profile).

### Close a user's account when someone leaves
An admin opens [Administrative > Users and roles](/admin?tab=users_roles), clicks **Edit** on the person's row, and clicks the Deactivate button. Their sessions, API tokens, and connected devices stop at once. Their time, notes, and history stay.

First, move their open work: change **Lead attorney** and **Assigned staff** on their matters, and the responsible person on their open deadlines. You can't deactivate yourself or the firm's last active admin. There's no way to delete a user, and **Reactivate** turns one back on.

### Close a matter
1. Send and collect any open invoices, and refund or apply what's left in trust.
2. Cancel a running payment plan, because LawPay keeps charging until you do.
3. On the matter screen, click **Close matter**. The page warns you about unpaid invoices, a trust balance, or a running plan, but lets you close anyway.
4. Type a reason and a close date if you want them, then click **Close matter**.

The client can still see the matter in the portal for 14 days by default. Doc Tender doesn't process files on a closed matter. To open it again, type a reason on the matter screen and click **Reopen matter**. More: [Close a matter](/help/topics/practice-close).

### Print or export something
- An invoice: open it and click **Download PDF**, then print the PDF.
- Billing reports: open [Reports](/billing/reports/ar-aging), run one, and click **Export CSV**. A CSV opens in Excel.
- Trust balances and reconciliations: click **Download CSV** on [Trust Balances](/trust/balances) or [Reconciliation](/trust/reconciliation).
- One client's trust ledger: open the matter's trust page and click **Download CSV** on the Ledger panel.
- A file: click **Download** on its row in the matter's files.
- This guide: open [Help & Training](/help) and pick the PDF.

Other screens have no print button. Use your browser's own Print command, Ctrl-P. The core has no button that downloads a whole matter's files at once; the Documents and templates module adds one.

## Words Togavsu uses {#words}
<!-- where: Words you see across Togavsu's screens | roles: admin, attorney, staff, accountant | keywords: glossary, terms, definitions, what does it mean, vocabulary, meaning, jargon, wip, iolta, evergreen, ar aging, retainer | summary: Plain meanings for the terms on Togavsu's screens. -->
### Words about matters and people
- **Matter**: one case or job for a client, with its own number. Other programs call it a case or file.
- **Practice area**: the kind of work a matter is, such as probate. The firm keeps the list.
- **Stage**: where a matter stands. Each practice area has its own stages.
- **Contact**: a person or organization the firm knows, whether or not they're a client.
- **Party**: a contact on a matter, with a role such as client or opposing counsel.
- **Lead attorney**: the attorney who answers for the matter and gets its alerts.
- **Marker**: a label on a matter, such as Pro bono.
- **Custom field**: an extra blank an admin adds to matters or contacts.
- **Conflict check**: a search for people on the matter who may be a conflict. A hit gets a decision: **Clear**, **Escalate**, or **No-go**.

### Words about billing
- **Flat fee**: one set price for the matter. Time on it isn't billed by the hour.
- **Unbilled**: work that isn't on an invoice yet. **Unbilled WIP** is its value; WIP is work in progress.
- **Billing increment**: the smallest slice of time billed, 6 minutes by default. Time rounds up to it.
- **Draft**: an invoice nobody has sent. It has to be approved first.
- **Void**: to cancel an invoice and put its time back to unbilled.
- **Write off**: to give up part of a balance. The invoice stays.
- **AR aging**: unpaid invoices sorted by how late they are. AR is accounts receivable.
- **Collections**: the part of an invoice where you apply trust, record payments, and write off.
- **Payment plan**: installments that LawPay or a payment module charges on a schedule.
- **Autopay**: a client's permission to charge each new invoice on a matter up to a limit.

### Words about trust money
- **Trust**: client money the firm holds. Many people call a deposit into it a retainer.
- **IOLTA**: the pooled trust account that pays its interest to a legal aid program.
- **Operating**: the firm's own money.
- **Trust ledger**: the list of every trust entry. Entries are never edited or deleted.
- **Reversal**: a new entry that cancels an earlier one.
- **Apply trust**: to pay an invoice from the client's trust money.
- **Evergreen minimum**: the lowest trust balance a matter should hold.
- **Replenishment**: a request that a client add money to trust, opened when the balance drops below the minimum or by hand.
- **Trust flag**: an alert that a trust balance went below zero.
- **Reconciliation**: a comparison of the bank statement, the ledger, and the clients' balances on one date. **Sign off** locks it.

### Words about documents
- **Doc Tender**: the part of Togavsu that reads each new file, names it, and gives it a category and summary.
- **Exception**: a file Doc Tender couldn't finish by itself. Exceptions wait in its review queue.
- **Needs attention**: the tag on a file with an open exception.
- **Markdown copy**: a plain-text copy of a file that search reads.
- **Version**: one saved state of a file. Saving again adds a version and keeps the old one.
- **Record**: a file marked **Keep as a record**, which nobody can replace or throw out.
- **Share with Client**: the switch that puts a file in the client's portal.
- **Quarantined**: held back because a virus scanner flagged it.

### Words about Pasu and tasks
- **Pasu**: the place for task boards, the task inbox, bots, and AI chat.
- **My Board** and **Firm Board**: columns of task cards, yours and everyone's.
- **Handoff**: a task sent to a colleague's Pasu inbox. It becomes theirs when they accept it.
- **General office**: a task that belongs to no matter.

### Words about screens and setup
- **Widget**: a box on Home.
- **Panel**: a box on any other screen. **Customize** moves or hides it.
- **Setup** and **layout**: a saved arrangement of a page. Home calls it a layout.
- **Standard layout**: how a page looks before you arrange it.
- **Module**: an add-on an admin installs to add screens, such as email or texting.
- **Marketplace**: the list of modules that can be installed from inside Togavsu.
- **Private module**: a module a firm builds and signs for itself.
- **Reset to default**: on an Administrative tab, puts one setting back to its original value.
- **Audit log**: the list of every change, with who made it and when. Admins read it.
- **Token**: a password for a program. An API token lets a script or AI agent work as a user.
- **Client portal**: the pages a client sees after signing in.

## Modules you can add {#modules-list}
<!-- where: Administrative > Modules and marketplace | roles: admin, attorney, staff, accountant | keywords: add-ons, docusign, Email, Texting, Telnyx texting, Phone and meetings, Zoom, Google Voice and Meet, Client Portal, Intake, DocuSeal signing, Documents and templates, PDF, Discovery, Matter wiki, Workflows, QuickBooks Sync, Mileage Log, Quick Notes, Today's Docket | summary: What each of the 18 modules does and which screens it adds once an administrator installs it and turns it on. -->
### How modules get added to Togavsu
A module is an add-on, what other programs call a plugin, app, or integration. Togavsu has 18 of them, and a firm can build its own. None works until an administrator installs it and turns it on in [Administrative > Modules and marketplace](/admin?tab=modules). If you don't see a screen described here, that module isn't on in your firm, or your role can't open it.

Each module's settings are on its card on that tab. After a module is on, its own help shows under Module topics on [Help & Training](/help). Installing, updating, and removing one is covered in [Modules and marketplace](/help/topics/admin-modules). A few modules need a second one to work, such as Texting and Telnyx texting; an admin links the pair on the same tab.

Admins, attorneys, and staff use the modules. Accountants get only a few, such as QuickBooks Sync and Quick Notes.

### Modules for email, texting, and calls
- Email: brings Gmail, Microsoft 365, Outlook.com, or IMAP mail into Togavsu and files it to matters. Adds Mail and Unfiled email under Communications, and a Mail tab on each matter.
- Texting: two-way text messages (SMS) with clients, filed on the matter. Adds Texts under Communications and a Texts tab on each matter. Needs a provider: Telnyx texting or Zoom.
- Telnyx texting: carries Texting's messages through Telnyx. Adds a setup screen for admins.
- Phone and meetings: a call log, click to call, and meeting records. Adds Calls under Communications and a Calls and meetings tab on each matter. Needs Zoom or Google Voice and Meet.
- Zoom: connects Zoom Phone and Zoom Meetings to Phone and meetings, and Zoom texts to Texting. Adds Zoom under Communications.
- Google Voice and Meet: connects those two services to Phone and meetings. Adds its own link under Communications.

An administrator installs these on [Modules and marketplace](/admin?tab=modules).

### Modules for clients, intake, and signing
- Client Portal: the pages a client sees after signing in, with their documents, invoices, messages, and account. Adds Messages under Communications, a Messages tab, and a Portal access panel on each matter.
- Intake: takes new matters by phone, through a public form, or by questionnaire. Adds Intake to the sidebar, New intake call under **New**, and a Questionnaires tab on each matter.
- DocuSeal signing: sends fee agreements and other documents for electronic signature through DocuSeal. Adds Fee agreements and Signature requests under Documents, and panels for both on each matter. It takes no payments.

An administrator installs these on [Modules and marketplace](/admin?tab=modules). Without Client Portal, clients have nothing to see when they sign in.

### Modules for documents and casework
- Documents and templates: fills the firm's Word templates from a matter, and downloads a matter's files as a zip. Adds Templates under Documents and a Templates and downloads tab on each matter.
- PDF: opens, marks up, redacts, and Bates numbers PDFs, builds exhibit binders, and prepares court filings. Adds PDF under Documents and a PDF tab on each matter.
- Discovery: handles written discovery, from requests and client answers to objections and productions. Adds Discovery under Litigation and a Discovery tab on each matter.
- Matter wiki: builds a page of facts for each matter from its documents, each with its source. Adds a Wiki tab on each matter.
- Workflows: applies a standard list of tasks, deadlines, and events to a matter. Adds Workflow templates under Litigation, Tasks under Activity, and a Workflow tab on each matter.

An administrator installs these on [Modules and marketplace](/admin?tab=modules).

### Modules for money
- QuickBooks Sync: sends invoices, payments, and trust entries to QuickBooks Online. It goes one way; nothing in QuickBooks changes Togavsu. Adds QuickBooks under Money for admins and accountants, and a QuickBooks tab on each matter.
- Mileage Log: logs trips you drive for a matter and turns each one into an expense at the firm's rate. Adds Mileage Log under Money. An admin has to set the rate first.

An administrator installs these on [Modules and marketplace](/admin?tab=modules). Card payments through LawPay are built in and need no module; see [Payments](/help/topics/admin-payments).

### Modules for the Home screen
- Quick Notes: sticky notes only you can see. Adds a Quick Notes widget for Home and a Quick Notes link under Activity.
- Today's Docket: lists your calendar items for today. Adds one widget for Home and nothing else.

An administrator installs these on [Modules and marketplace](/admin?tab=modules). Then, on Home, click **Edit layout**, pick the widget under **Add widget**, and click **Add**. Many other modules have Home widgets too, such as unread texts, unfiled email, and discovery due.

## What Togavsu doesn't do {#not-here}
<!-- where: Any screen | roles: admin, attorney, staff, accountant | keywords: missing feature, not included, no such button, alternative, other program, integration | summary: Things people look for in Togavsu that it doesn't have, and what to use in their place. -->
### Payroll, bills the firm owes, and taxes
Togavsu keeps the money side of your matters: time, invoices, payments, and trust. It has no payroll, no 1099s, no bills from the firm's own vendors, no check printing, and no tax returns. Use your accounting program for those. The QuickBooks Sync module sends invoices, payments, and trust entries to QuickBooks Online. To record what you paid for one matter, such as a filing fee, use [Expenses](/billing/expenses).

### Filing with a court, legal research, and legal answers
Togavsu doesn't file anything with a court. It makes the pleading as a Word file, and you file it through your court's own system. It has no legal research and doesn't look up cases or statutes. It doesn't work out a deadline from a court rule either: you enter the due date on [Deadlines](/calendar/deadlines).

### Faxes, desk phones, and paper mail
Togavsu can't send or receive a fax. A contact can hold a fax number, for your records only. It doesn't control your desk phone: ring tones and voicemail greetings are set with your phone company. The Phone and meetings module can log calls from Zoom Phone or Google Voice. Togavsu doesn't mail paper; download the PDF and print it.

### Phone apps, working offline, and other languages
Togavsu has no app in the App Store or Google Play. Open its address in the browser on your phone; the screens fit themselves to it. It needs a connection to the firm's server, so it doesn't work offline. The screens are in English only.

### Clio, MyCase, and other practice programs
Togavsu doesn't sync with another practice management program. When you switch, an admin can bring in the invoice balances clients still owe on [Migration import](/admin?tab=migration). Matters, contacts, time, and files don't come over that way.

### Time off, staff hours, and hiring
Togavsu has no time clock for employees, no vacation or sick days, and no hiring tools. Time entries are the work you do on a matter. To show that you're away, add an event to the [Calendar](/calendar).

## When something goes wrong {#problem}
<!-- where: Any screen | roles: admin, attorney, staff, accountant | keywords: error, broken, not working, bug, help, support, locked out, forgot password, can't log in, can't sign in, lost phone, 2fa, access denied, 404, not saving, down, offline, slow, kicked out, logged out, keeps signing me out | summary: What to do when you can't sign in, a page refuses you or won't load, or a save fails. -->
### Togavsu signed me out
Togavsu signs you out after a stretch with no activity: 12 hours by default, or the shorter time you set on [My settings](/me/settings). You're also signed out when your password is changed or reset somewhere else, or an admin deactivates your account.

Sign in again and you land on Home. Anything you typed and didn't save is usually gone. If a box says **Sign in to save**, copy what you typed before you reload the page.

If it happens too often, look at the minutes under Sign-out on My settings. An admin sets the firm's limit with **Idle sign-out time** on [Administrative > Security](/admin?tab=security).

### I forgot my password
1. On the sign-in page, click **Forgot your password?**
2. Type your account's email and click **Send reset instructions**.
3. The email holds a reset token. Open **I have a reset token** on the same page, paste the token, type a new password of at least 12 characters, and click **Set new password**.
4. Sign in with the new password. Two-factor still asks for its code if it's on.

The token works once and lasts 15 minutes by default. Togavsu shows the same message whether or not the email has an account. If nothing arrives, check your spam folder and the spelling, then ask an admin whether the mail server is set up on [Administrative > Notifications and mail](/admin?tab=notifications_mail). If email isn't an option, an admin can give you [a temporary password](/help/topics/admin-user).

### Sign-in says the account is locked
Five wrong passwords or codes within 15 minutes lock an account for 15 minutes. Those are the defaults. Wait, then try again, or ask an admin to [unlock your account](/help/topics/admin-user) now. A password reset by email doesn't lift the lock early.

An admin can change **Failed sign-ins before lockout** and **Lockout length** on [Administrative > Security](/admin?tab=security).

If sign-in says "wrong email or password" and you're sure of both, ask an admin whether your account is still active. A deactivated account gets the same message.

### I lost my phone or authenticator app
1. Sign in with your email and password.
2. On the code page, type one of your saved recovery codes, tick **This is a recovery code**, and click **Verify**. Each code works once.
3. Open [My profile](/me/profile) and use **Set up two-factor** to move it to the new phone. Then make new recovery codes there.

If you're still signed in on some computer, do step 3 there first; it needs only your password.

With no recovery code and no open session, ask an admin to [turn two-factor off for you](/help/topics/admin-user). Then sign in with your password and turn it on again with the new phone. Nobody can do that for the firm's only admin, so that person should keep recovery codes somewhere safe.

### A page says I don't have permission
"You don't have access to this page," "Not available to your role," and "your role doesn't allow this" all mean your role doesn't include that page or action. Going back and trying again won't help. Ask an admin to check your roles on [Administrative > Users and roles](/admin?tab=users_roles), or ask someone with the role to do it. [Who can do what](/help/topics/roles) lists what each role has.

"Page not found" is different. The address is wrong, or the record was removed. Search for the record instead of using an old bookmark.

### A page won't load or Togavsu isn't answering
- A box says **Togavsu isn't answering right now**: keep the page open. What you typed stays on it, and the box goes away when Togavsu is back. An update takes a minute or two, usually between 2 and 4 a.m.
- A banner counts down to a restore: save now. Nobody can use Togavsu while it runs, and work saved after the backup won't be there until an admin brings it back.
- A page says **Module unavailable**: that module is off or restarting. Try again in a moment, then tell an admin.
- One page fails and others work: reload it, then use **Report a problem**.
- Nothing loads for anyone: tell your admin. If it's only you, check your internet connection or VPN.
- The browser says Not secure: see [Trust the local certificate](/help/topics/trust-local-certificate).

### My change didn't save because someone else changed it
Togavsu won't write over a colleague's work without telling you. On an event or deadline, your entries stay in the form and what's saved now shows beside each one that differs. Check them, then click **Save changes** again to replace what's there. On an Administrative tab, the setting you changed shows its new value and asks you to check it and save again.

Pasu tasks work the same way: reload the board, then make the change again.

A document opens for one editor at a time. If someone has it open, you see their name and can still download it. The lock frees when they close the editor, or about 5 minutes after their browser stops answering.

### A form was refused or says to reload the page
"This form is out of date" or "couldn't verify this form" means the page sat open too long or you signed in again in another tab. Copy what you typed, reload the page, and send it again.

If a box says **Togavsu may have saved this**, don't press the button again yet. Reload and look for the record first, so you don't enter a payment or time entry twice.

Any other refusal says why in a red line at the top of the page or beside the field. Fix that and save again.

### An email from Togavsu didn't arrive
Check the spam folder and the address on the contact or user first. Then ask an admin to look at [Administrative > Notifications and mail](/admin?tab=notifications_mail). Until a mail server and **System mail from address** are filled in there, Togavsu can't send invoices, reminders, password resets, or portal sign-ins. The top of that tab says whether the last password reset mail went out.

### Tell someone about a problem
Click **Report a problem** near the bottom of the sidebar, say what you were doing and what happened, and click **Send report**. It goes to your firm's admins with the page you were on, and stays on [Administrative > System](/admin?tab=system). It doesn't go to Togavsu's makers. On a phone, tap the menu button at the left of the header first. If you can't sign in, call or email your admin instead. The [Sidebar](/help/topics/sidebar) topic has more.

### Where admins look when something is wrong
- [Administrative > System](/admin?tab=system): problem reports, and the audit log of who changed what.
- [Administrative > Backups and logs](/admin?tab=backups): recent backups, restores, and work saved after a restore.
- [Administrative > Updates](/admin?tab=updates): **Update history**, with why an update failed.
- [Administrative > Modules and marketplace](/admin?tab=modules): each module's status and **Reconnect**.
- [Administrative > Notifications and mail](/admin?tab=notifications_mail): the mail server.
- [Doc Tender](/doc-tender/review): files that couldn't be finished.

For the server's own log, run `docker compose logs core` in the Togavsu folder on the computer that runs it.
