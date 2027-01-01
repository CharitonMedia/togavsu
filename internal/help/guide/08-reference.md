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

### Staff and accountant side by side
- Matters, contacts, notes, calendar, files, Doc Tender, and Pasu: staff can open and change them. An accountant can't open them.
- Time entries and expenses: staff enter them. An accountant can't enter any.
- Invoices, payments, and trust: staff do all of the work. An accountant can only read.
- Bank statements for trust: both import them and match the lines. Only staff can post an entry that's missing.
- Billing reports and their CSV files: both.
- Administrative: neither.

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

### A client hands you a check
First, ask what the check is for.

- If it pays an invoice: open the invoice from [Money > Invoices](/billing/invoices). In the Collections panel, under Record outside payment, check the amount, pick the method check, type the check number under Reference, and click **Record payment**. It can be less than the balance, but not more. For a check that covers two invoices, record a part on each.
- If it's a retainer, a deposit, or a flat fee not earned yet: it belongs in trust. On the [Trust Ledger](/trust/ledger), click **New entry** and post a **Deposit**. Never record it as a payment.
- If you don't know: ask the attorney before you enter it. Trust money recorded as a payment has to be reversed and entered again.

Then take the check to the right bank account yourself. Togavsu keeps the books only, and it doesn't print a receipt, so write one by hand if the client wants it. On a flat-fee matter, the fee itself is paid from trust, not with **Record payment**.

### A client wants to pay by card over the phone
- For a consultation fee: [Take consultation payment](/billing/take-payment) charges the card while you talk.
- For installments: a [payment plan](/help/topics/billing-plans) can be started by phone.
- For any other invoice, Togavsu has no screen that takes a card by phone. Charge it on LawPay's own site. Then open the invoice, and under Record outside payment pick the method card and click **Record payment**.
- With the Client Portal module, the client can pay online. The money goes into trust, and you apply it to the invoice.

Never write a card number in a note, a task, or a chat.

### Tell a client what they owe
Open each of the client's matters from their contact page. The matter's Time and billing tab lists its invoices with the balance due. Add them up; no screen shows one total for a client with several matters, and there is no statement of account.

To send it, open an invoice and click **Download PDF**, then mail the PDF. For everyone who owes, run AR aging on [Reports](/billing/reports/ar-aging).

### Send an invoice again
An invoice that was sent has no button to send it again. Open it, click **Download PDF**, and send the PDF from your own mail. If it went to a wrong address, correct the email on the client's contact first, so that the next invoice goes to the right one. You don't have to void an invoice only because it went astray.

### Write down a phone call with a client
Without an add-on, Togavsu keeps no call log. On the matter, click **Add note**, put who called and about what in the title, and write what was said. It keeps your name and the time by itself. To bill the call, use **New** > **Log time** as well. Clients never see notes.

With the Phone and meetings module, calls through Zoom Phone or Google Voice land on the matter by themselves.

### Scan paper mail and get it on the right matter
Scan it to a PDF with your scanner's own program. Open the matter's files and drop the PDF on the upload box. [Doc Tender](/help/topics/doc-tender) reads it, scans too, names it, and picks a folder. A date it finds in a court paper waits under [Court dates to review](/calendar/court-proposals).

Handwriting may be misread, so check what it made of a handwritten form.

### Write a letter with the client's name and address on it
- With the Documents and templates module, a Word template fills in the name and address from the matter.
- Without it, ask a bot such as **Letters** to write the text in the matter's chat. It doesn't get the address from the matter, so type it in. Copy the text into a Word file and upload it, or keep a finished letter in the matter's files and change it in the [editor](/help/topics/editor-edit).

Togavsu doesn't print envelopes or labels.

### Dictate your time at the end of the day
Togavsu doesn't turn dictation into time entries by itself. Open a chat with a bot, press the microphone, and talk through your day. Ask it for a list with the matter, the hours, and the description of each. Then enter each one on [Time Entries](/billing/time). A bot can't enter time for you.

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

- "Send portal access" emails a sign-in address and a temporary password. An admin can put the firm's own words at its top with **Note in the portal invitation** on [Administrative > Security](/admin?tab=security).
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
Nobody can see another user's password. The colleague sets a new one:

1. On the sign-in page, click **Forgot your password?**
2. Type the account's email and click **Send reset instructions**.
3. Open the emailed page address, paste the token, and set a new password. The link works once and lasts 15 minutes by default.

This needs the firm's mail server to be set up on [Administrative > Notifications and mail](/admin?tab=notifications_mail). If the email goes to an old address, an admin first corrects it on [Administrative > Users and roles](/admin?tab=users_roles) with **Edit**. If they still know their password, they change it on [My profile](/me/profile).

When email isn't an option, or the account is locked, an admin can give them a temporary password or unlock the account. [Edit a user](/help/topics/admin-user) has the steps.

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

## From first call to closed file {#whole-jobs}
<!-- where: Several screens, in the order you use them | roles: admin, attorney, staff, accountant | keywords: start to finish, whole process, walkthrough, workflow, case from beginning to end, estate plan, divorce, month end, daily routine, morning, go live, checklist, first week | summary: Whole jobs from start to finish, each step with the page that has the details. -->
### Get the firm ready before the first day on Togavsu
An administrator does this, in this order. Each step needs the ones before it.

1. [Firm profile](/admin?tab=firm_profile): name, address, logo, and time zone.
2. [Notifications and mail](/admin?tab=notifications_mail): the mail server. Without it, no invoices, reminders, or password resets go out.
3. [Users and roles](/admin?tab=users_roles): everyone's account, with rates and bar numbers. Make a second administrator.
4. [Time and billing](/admin?tab=time_billing): rates, rounding, payment terms, and **Starting invoice number**, set above your last old invoice.
5. [Practice areas](/practice/areas): nobody can open a matter without one.
6. [Bank statements](/trust/bank): each trust account. Then [Payments](/admin?tab=payments), to connect LawPay.
7. [AI and inference](/admin?tab=ai): one connection and a model for **Everyday work**. Until then, files are stored but not read.
8. [Backups and logs](/admin?tab=backups): a destination off this computer, then **Back up now**. Put the backup passphrase somewhere safe.
9. [Modules and marketplace](/admin?tab=modules): the add-ons you need. See [Which add-on does that job](/help/topics/which-module).

After that, enter contacts and open matters, bring over [what clients still owe](/help/topics/admin-migration), and post [opening trust balances](/help/topics/other-programs). Try one made-up matter from start to finish before you use a client's.

### An estate plan from first call to signing
1. Add the client under **New** > **New person**. For a couple, add each spouse as a contact of their own.
2. Open the matter: **New** > **New matter**, with the flat fee billing type. Type the amount under **Flat fee** on its Overview tab.
3. On the People tab, add both spouses as clients. One of them is **Primary**.
4. On the Conflicts tab, click **Run conflict check**.
5. Post the client's check as a **Deposit** on the matter's Trust page.
6. Put the work on the board as tasks, with due dates.
7. Write the documents. The [editor](/help/topics/editor-edit) opens Word files. Filling your own templates from the matter takes the Documents and templates module.
8. Set the signing as an event on the [Calendar](/calendar).
9. Upload the signed papers to the matter's files.
10. When the fee is earned, click **Apply flat fee** on [Billing / Generate](/billing).
11. Click **Close matter**.

Electronic signing takes the DocuSeal signing module. Whether a document may be signed that way is the attorney's call; a will usually has rules of its own.

### A divorce or other hourly case from consult to closing
1. Add the client and the other spouse as contacts, open the matter as hourly, and put both on the People tab with their roles.
2. Click **Run conflict check** before anyone gives advice.
3. Charge the consultation on [Take consultation payment](/billing/take-payment), if the firm charges one.
4. Post the retainer as a trust **Deposit**, and set an **Evergreen minimum** so the lead attorney hears when it runs low.
5. When the court gives a number, type it on the matter's Overview tab.
6. Put hearings on the [Calendar](/calendar) and due dates on [Deadlines](/calendar/deadlines). Togavsu doesn't count days from a court rule.
7. Upload what the court sends. [Doc Tender](/help/topics/doc-tender) names it, and the dates it finds wait under [Court dates to review](/calendar/court-proposals).
8. Log time as you go, with a timer or on [Time Entries](/billing/time).
9. Each month, bill the matter and pay the invoice with **Apply trust**.
10. At the end, bill the last time, refund what is left in trust, and click **Close matter**.

### What to look at every morning
- **Home**: today's calendar, upcoming deadlines, trust alerts, and pending conflict checks. Click **Edit layout** to add what's missing.
- The bell: what came in for you since yesterday.
- Pasu > **My Board**: **Late** and **Due this week**. Your **Inbox** there holds tasks that a colleague sent you.
- [Court dates to review](/calendar/court-proposals): dates that nobody has accepted yet aren't on the calendar.
- [Doc Tender](/doc-tender/review): files that wait for a person.

A bot can tell you all of your tasks, deadlines, and calendar each morning. Give your Personal Assistant [a regular job](/help/topics/pasu-bot-jobs) for that.

### Month end for a bookkeeper or accountant
1. Ask the office to send all of the month's invoices and to record every payment first. Nothing in Togavsu closes or locks a billing month.
2. On [Bank statements](/trust/bank), import each trust account's statement and match its lines. A line with no ledger entry needs an attorney, staff member, or admin to post it.
3. Open **Worksheet** for the statement's end date. It compares the bank, the ledger, and the clients' balances, which is the three-way reconciliation.
4. Have someone who may sign [sign it off](/help/topics/trust-signoff), and download the report there.
5. On [Reports](/billing/reports/ar-aging), run AR aging, payments received, time by user, unbilled time, and write-offs for the month, and click **Export CSV** on each.
6. Keep the CSV files. A payment that is reversed later drops out of the month it was in, and voided invoices put their time back to unbilled, so a report you run again can differ.

Overhead, payroll, and the profit and loss are in your accounting program. The QuickBooks Sync module sends it the invoices, payments, and trust entries.

## Which add-on does that job {#which-module}
<!-- where: Administrative > Modules and marketplace | roles: admin, attorney, staff, accountant | keywords: which module, do I need, recommended modules, small office, email a client, text, redact, bates, combine pdfs, templates, e-sign, intake form, quickbooks, mileage, checklist, click to call | summary: Everyday jobs that need an add-on module, and which one to ask an administrator for. -->
### Email, texts, and calls that need an add-on
Without an add-on, Togavsu sends only its own mail, such as invoices and reminders. An administrator installs these on [Modules and marketplace](/admin?tab=modules).

- Read your Outlook or Gmail mail here, write to a client from a matter, or save an email with its attachments to a matter: Email. Until then, save the email or its attachments to your computer and upload them to the matter's files.
- Text a client, or file a picture that a client texts to the firm: Texting, with Telnyx texting or Zoom to carry it. Texts go out from the firm's number, not from your cell phone. A picture that's on your own phone can go up through the matter's files, in the phone's browser.
- See calls on the matter, keep recordings, or click to call: Phone and meetings, with Zoom or Google Voice and Meet. It doesn't answer the phone for you.

### Intake, signing, and client portal jobs that need an add-on
An administrator installs these on [Modules and marketplace](/admin?tab=modules).

- Take a new client's call on one form, put a form on your website, or send a questionnaire: Intake. Saving a call makes the contact, the matter, and the appointment, so nobody types them twice. Its public form also lets a new client pick a consultation time.
- Send a fee agreement or another document to be signed electronically: DocuSeal signing. The client gets the link by email.
- Let clients see shared files, invoices, and messages, and pay online: Client Portal.

### Document jobs that need an add-on
An administrator installs these on [Modules and marketplace](/admin?tab=modules).

- Black out (redact) Social Security numbers, combine PDFs, number pages, stamp exhibits, or make a scan searchable: PDF.
- Fill a letter, a parenting plan, or any other Word template with the client's name and address: Documents and templates. It also downloads many of a matter's files as one zip.
- Answer interrogatories and requests, and put a production together: Discovery.
- Keep a page of facts for a matter, each with its source: Matter wiki.

### Task, money, and Home jobs that need an add-on
An administrator installs these on [Modules and marketplace](/admin?tab=modules).

- Give every matter of one kind the same tasks and deadlines, with their dates: Workflows. You apply the template to a matter, or set it to apply by itself.
- Send invoices, payments, and trust entries to QuickBooks Online: QuickBooks Sync. They go by themselves, within seconds, one way.
- Turn the miles you drove into an expense on the matter: Mileage Log.
- Sticky notes on Home: Quick Notes. Today's hearings and appointments on Home: Today's Docket.

### Which add-ons does a small office need?
None is required: contacts, matters, conflict checks, files, calendar, billing, LawPay, trust, tasks, and bots work without any. Add one when you have the job for it. An office of two or three people usually looks at these first:

1. Email, because most of a matter's papers arrive by mail.
2. Documents and templates, if you write the same documents again and again, such as estate plans.
3. Client Portal, if clients should see files or pay online. Fee agreements signed online need it too.
4. DocuSeal signing and Intake, for new clients.
5. QuickBooks Sync, if your books are in QuickBooks Online.

Install them one at a time and try each on a made-up matter. An administrator can [turn one off or remove it](/help/topics/admin-modules) and keep its data. What each one adds is on [Modules you can add](/help/topics/modules-list).

## Coming from another program {#other-programs}
<!-- where: Any screen | roles: admin, attorney, staff, accountant | keywords: clio, mycase, practicepanther, smokeball, switch, migrate, moving over, old software, old system, import, opening balance, starting trust balance, what is it called here | summary: What things are called here, what comes over from your old program, and how to start with the right balances. -->
### What Clio and MyCase words are called here
- Case or file: **Matter**. Client or company: a contact. A client is a contact with the role client on a matter.
- The plus sign or Create New: **New** in the header, for a matter, a person, or time.
- Activities: [Time Entries](/billing/time) and [Expenses](/billing/expenses).
- Bills: [Invoices](/billing/invoices), made on [Billing / Generate](/billing).
- Evergreen retainer: **Evergreen minimum**, on the matter.
- Trust request: a [replenishment request](/trust/replenishment).
- Tasks and task lists: the boards in Pasu. Lists that go on every matter of one kind take the Workflows module.
- Document templates: the Documents and templates module.
- Contact or matter tags: markers, on a matter.
- Matter stages: stages, set for each practice area.
- Clio Connect or the client portal: the Client Portal module.
- Firm feed: [Activities Feed](/practice/activity).

### What comes over from the old program
On [Migration import](/admin?tab=migration), an administrator brings in the invoices clients still owe, one at a time or as a CSV file. Contacts, matters, notes, time, and files have no import on the screens.

1. Enter the contacts and matters that are still open. Closed ones can stay in an export of the old program.
2. Upload each matter's files. [Doc Tender](/help/topics/doc-tender) reads and names them.
3. Put open deadlines and court dates on the calendar by hand, and have a second person check them.
4. Bring in unpaid invoices, then post the opening trust balances.

Before the old program is turned off, export everything it lets you export, trust ledgers and calendar first, and keep that somewhere safe.

### Enter each client's opening trust balance
There is no import for trust balances. An admin, attorney, or staff member posts one entry for each matter with money in trust; an accountant can't.

1. Reconcile the trust account in the old program as of one date. Get the list of each client's balance on that date.
2. An admin adds the account on [Bank statements](/trust/bank), if it isn't there yet.
3. On the [Trust Ledger](/trust/ledger), click **New entry**. Pick the account and the matter, and leave the type at **Deposit**.
4. Type the balance. Set **Check or slip date** to the date from step 1; it can be in the past. For the description, write "Opening balance from" and the old program's name.
5. Click **Post entry**, and do the next matter.
6. Compare the total on [Trust Balances](/trust/balances) with the bank's balance on that date.

The entry's Date column shows the day you typed it, and **Check or slip date** the day it counts for. An entry can't be edited, only reversed.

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

- **Payment**: money that came in, recorded on an invoice or charged through LawPay.
- **Credit**: Togavsu has no credit notes. To take something off a draft, add an adjustment below zero, with a reason. After sending, use **Write off**.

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
<!-- where: Any screen | roles: admin, attorney, staff, accountant | keywords: missing feature, not included, no such button, alternative, other program, integration, recurring task, checklist, subtasks, online booking, birthday, casenet, form 14, private matter, ethical wall, co-counsel, custom role, impersonate, two offices, retention, original wills, profit, offline | summary: Things people look for in Togavsu that it doesn't have, and what to use in their place. -->
### Payroll, bills the firm owes, and taxes
Togavsu keeps the money side of your matters: time, invoices, payments, and trust. It has no payroll, no 1099s, no bills from the firm's own vendors, no check printing, and no tax returns. Use your accounting program for those. The QuickBooks Sync module sends invoices, payments, and trust entries to QuickBooks Online. To record what you paid for one matter, such as a filing fee, use [Expenses](/billing/expenses).

### Filing with a court, legal research, and legal answers
Togavsu doesn't file anything with a court. It makes the pleading as a Word file, and you file it through your court's own system. It has no legal research and doesn't look up cases or statutes. It doesn't work out a deadline from a court rule either: you enter the due date on [Deadlines](/calendar/deadlines).

### Faxes, desk phones, and paper mail
Togavsu can't send or receive a fax. A contact can hold a fax number, for your records only. It doesn't control your desk phone: ring tones and voicemail greetings are set with your phone company. The Phone and meetings module can log calls from Zoom Phone or Google Voice. Togavsu doesn't mail paper; download the PDF and print it.

### Tasks that repeat, and checklists inside a task
A task has one person, one due date, and no steps under it. It can't repeat by itself. Make a task for each step, or write the steps in its details. For something that comes back, give a bot [a regular job](/help/topics/pasu-bot-jobs) that reminds you, or put a repeating reminder in your own calendar. The Workflows module puts the same list of tasks on every matter of one kind.

### Clients booking online, birthday cards, and mass mail
Clients can't pick a time on your calendar by themselves, unless the Intake module's public form is on, which offers consultation times to new clients. Togavsu sends no birthday or holiday cards, no newsletters, and nothing to many clients at once.

### Case.net, court dockets, and court forms
Togavsu doesn't read Case.net or any other court site, so new docket entries don't come in by themselves. Upload what the court sends, and it finds the dates. It has no child support calculator or Form 14, and no library of court forms. Fill those in where you do now, and upload the finished PDF to the matter.

### Hiding a matter, or sharing one outside the firm
Every admin, attorney, and staff member can open every matter, so a matter can't be hidden from one person. An outside lawyer, such as co-counsel, can't get an account for one matter. List them on the matter's People tab, and send them the files yourself.

### Your own roles, and signing in as someone else
The five roles are fixed. You can't make a new one or change what a role may do. Attorneys and staff can do all of the billing and trust work, so there is no role for an employee who may work on matters but not see invoices, payments, and trust. An accountant sees only the money and no matters. Somebody who must see neither gets no sign-in. Nobody can sign in as somebody else. An admin can look at a person's boards and Inbox in Pasu under **View a staff workspace**.

### Two offices with separate books
One Togavsu is for one firm, with one set of books. It holds several trust accounts, but it doesn't keep offices, companies, or operating accounts apart. A second firm needs a Togavsu of its own.

### Profit, income by attorney, and closing a month
The five [reports](/billing/reports/ar-aging) are unbilled time, time by user, AR aging, payments received, and write-offs. None shows profit, what a matter earned, or money received by attorney. **Time by user** shows each person's hours and their value. A billing month can't be closed or locked. Your accounting program has the profit and loss.

### Where original wills are kept, and when to destroy old files
Togavsu has no list of what is in your safe and no date for destroying a closed file. Write it in a note on the matter with the same words each time, such as "Original will in safe", and find them all with the search on [Notes](/practice/notes). Closed matters stay until someone archives them.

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
2. Type your account's email and click **Send reset link**.
3. Open the link in the email, type a new password of at least 12 characters twice, and click **Save new password**. If this server has no web address set, the email has a code instead, and says where to type it.
4. Sign in with the new password. Two-factor still asks for its code if it's on.

The link works once and lasts 15 minutes by default. Togavsu shows the same message whether or not the email has an account. If nothing arrives, check your spam folder and the spelling, then ask an admin whether the mail server is set up on [Administrative > Notifications and mail](/admin?tab=notifications_mail). If email isn't an option, an admin can give you [a temporary password](/help/topics/admin-user).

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

### Togavsu is slow
- Only a bot or AI Chat is slow: that's the model's provider. Try another model at the top of the chat.
- A file sits there and isn't read yet: photos wait 10 minutes for more of them, and a file waits while the AI provider is down. The file's page says what it waits for.
- One page is slow: reload it. Then try it on another computer, to see whether it's your connection.
- Everything is slow for everyone: tell an admin. No screen measures speed. The admin looks at the computer that runs Togavsu: a full disk, a backup under way, or another program that takes all of it.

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

### Email from Togavsu lands in spam
Togavsu can't change that by itself. An admin checks two things: that **System mail from address** on [Administrative > Notifications and mail](/admin?tab=notifications_mail) is an address at your own domain, on the same mail server that sends it, and that your mail provider has set up SPF, DKIM, and DMARC for that domain. Ask the provider for those three by name. Until then, ask clients to add your address to their contacts.

### An email from Togavsu didn't arrive
Check the spam folder and the address on the contact or user first. Then ask an admin to look at [Administrative > Notifications and mail](/admin?tab=notifications_mail). Until a mail server and **System mail from address** are filled in there, Togavsu can't send invoices, reminders, password resets, or portal sign-ins. The top of that tab says whether the last password reset mail went out.

### Tell someone about a problem
Click **Report a problem** near the bottom of the sidebar, say what you were doing and what happened, and click **Send report**. It goes to your firm's admins with the page you were on, and stays on [Administrative > System](/admin?tab=system). It doesn't go to Togavsu's makers. On a phone, tap the menu button at the left of the header first. If you can't sign in, call or email your admin instead. The [Sidebar](/help/topics/sidebar) topic has more.

### Where admins look when something is wrong
- [Administrative > System](/admin?tab=system): problem reports, and the audit log of who changed what. It lists changed settings too, with the old and the new value.
- [Administrative > Backups and logs](/admin?tab=backups): recent backups, restores, and work saved after a restore.
- [Administrative > Updates](/admin?tab=updates): **Update history**, with why an update failed.
- [Administrative > Modules and marketplace](/admin?tab=modules): each module's status, with **Try again** when one failed.
- [Administrative > Notifications and mail](/admin?tab=notifications_mail): the mail server.
- [Doc Tender](/doc-tender/review): files that couldn't be finished.

For the server's own log, run `docker compose logs core` in the Togavsu folder on the computer that runs it.
