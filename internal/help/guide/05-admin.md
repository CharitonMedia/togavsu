# Administrative

Admins open this page from System > Administrative, or at /admin. A list on the left groups the tabs under Firm, Practice, Documents, Look and screens, and System. On a phone, the list sits above the page. The topics below follow the tabs. Nobody but an admin can open them.

## Administrative page {#admin}
<!-- template: admin/admin.html | path: /admin | where: System > Administrative | roles: admin | keywords: settings, tabs, reset to default, panels, customize, page setups, admin panel, firm settings, configuration, preferences, change a setting, undo a setting, can't see administrative | summary: Where admins change the firm's settings, users, AI, modules, backups, and updates. -->
Only admins see **Administrative** in the sidebar, under System. Pick a tab from the list on the left. The tabs are grouped:
- Firm: Firm profile, Users and roles, and Security.
- Practice: Practice, Calendar, Trust, Time and billing, and Payments.
- Documents: Files and storage, Document editor, and Doc Tender.
- Look and screens: Home screen, Appearance, Lists and search, and Help.
- System: Notifications and mail, AI and inference, Connections, Modules and marketplace, Updates, Backups and logs, Agents and API, Migration import, and System.

### Change a setting
Each setting on an Administrative tab shows its name, its value, and a short line on what it does. For more on one setting, click **Advanced** under it. Raw values, such as patterns and JSON, sit under **Advanced** at the bottom of the tab.

1. Open [Administrative](/admin) and pick the tab.
2. Change as many settings on it as you like.
3. Click **Save changes** at the bottom. Only the settings you changed are saved.

A change works on the next request, with no restart. The audit log on the System tab records it with the old and new value. Passwords, API keys, and other secrets are left out.

### Put a setting back to its default
A setting that differs from its default is marked **changed** and shows the default beside a **Reset to default** button. Click the button to restore that one setting at once. You don't need **Save changes**.

### If a setting won't save
If one value on an Administrative tab isn't allowed, nothing on that tab is saved. The page keeps what you typed and shows the reason next to the setting. Fix it and click **Save changes** again.

If someone else changed the same setting after you opened the page, Togavsu refuses yours and shows the value it holds now. Check it, then save again. A password or key box is always empty; leave it empty to keep the one that's saved.

### Move or hide panels on an Administrative tab
Eleven tabs hold panels: Users and roles, Home screen, Appearance, AI and inference, Help, Modules and marketplace, Updates, Backups and logs, Agents and API, Migration import, and System. Click **Customize** and use the buttons on each panel to move or hide it. Each click saves right away. Only you see your arrangement, and one set of setups covers every tab. Settings on a tab never move. Setups work as on the [Matter screen](/help/topics/practice-matter).

## Set up your firm {#admin-first-setup}
<!-- template: admin/first_setup.html | path: /admin/setup | where: Right after first-run setup, and Administrative > Back to the setup page | roles: admin | keywords: onboarding, first-time setup, new firm, getting started, install modules, check all, firm details, kinds of cases, hourly rate, logo, left from setup, not for us, choose an AI, secure AI, old records | summary: The one page a new firm fills in: modules, firm details, outgoing email, the AI that Pasu uses, and the records from its old program. -->
A new firm lands here right after the first admin creates their sign-in. Every box is optional, and all of it can be changed later under [Administrative](/admin).

1. Check the modules you want and click **Install**. They install in the background, one after another, so keep filling in the page or leave it.
2. Fill in the firm's details, the kinds of cases you take, and the mail account Togavsu sends from.
3. Connect the AI that Pasu uses. The note there says what to look for before it sees client files. **See what each company says** lists each one's own claims, with a link to its policy. Togavsu doesn't vouch for any of them.
4. Coming from another program? Pick it and click **Start with my bot**. See [Bring in your old records](/help/topics/pasu-move-in).
5. Click **Save** at any time. **Save and go to admin** saves and takes you to Administrative.

If a box can't be saved, the page says why beside it. Everything else is saved.

### What was left for later
Administrative shows what is still open in a short list at the top of its first tab. Each line has a button that goes to the right place. Click **Not for us** or **Done** to take a line off. A firm that was already running before this page existed doesn't see the list.

## Firm profile {#admin-firm_profile}
<!-- tab: firm_profile | path: /admin?tab=firm_profile | where: Administrative > Firm profile | roles: admin | keywords: firm name, short name, logo, time zone, matter number format, letterhead, address, phone number, file number, office hours zone, wrong time | summary: Set the firm's name, contact details, logo, time zone, and matter number format. -->
Enter **Firm name** as it should print on documents and invoices; it can't be blank. **Short name** shows in the sidebar. The mailing address, phone, email, and website go here too. The phone needs a plus sign and the country code, such as +15735550100. **Firm logo** takes the file id of an uploaded image, which is the last part of that file's page address.

### Set the firm's time zone
**Help email for clients** is where clients are told to write: on the sign-in pages, in the sign-in and password emails, and in the client portal. Leave it empty to use **Firm email**, which invoices and filings always show.

Set **Time zone** on [Administrative > Firm profile](/admin?tab=firm_profile), such as America/Chicago. Dates, times, and logs use it, and so do the update window, the nightly backup, and the daily Doc Tender email. If times look wrong for one person only, check the time zone in that person's own [My settings](/me/settings).

### Change how matter numbers look
**Matter number format** on [Administrative > Firm profile](/admin?tab=firm_profile) sets how new matters are numbered. The default, YYYY-NNNN, gives 2026-0042. The format must hold both YYYY and NNNN. NNNN starts again at 0001 each year.

## Users and roles {#admin-users_roles}
<!-- tab: users_roles | path: /admin?tab=users_roles | where: Administrative > Users and roles | roles: admin | keywords: add user, deactivate, roles, hourly rate, new employee, new hire, invite, staff account, permissions, seats, license, delete a user, remove a person | summary: See every user, add a new one, and count the firm's seats. -->
The **Users** table on this Administrative tab lists every user with their email, phone, roles, and whether they're active. **Seats** counts active admin, attorney, staff, and accountant users. Client-portal users aren't seats.

### Add a user
1. Open [Administrative > Users and roles](/admin?tab=users_roles) and go to **Add a user**.
2. Enter a name and an email, tick at least one role, and type a starting password of at least 12 characters.
3. Fill in the rest if you have it: phone, default hourly rate, and bar number and state for an attorney.
4. Click **Add user**.

Togavsu doesn't email the new person. Give them the address, their email, and the starting password yourself, and ask them to change it on [My profile](/me/profile). They set up two-factor at first sign-in only when the Security tab requires it for one of their roles.

### What each role is for
A user can hold more than one role, ticked on [Administrative > Users and roles](/admin?tab=users_roles) or on the user's own page. **admin** opens Administrative and changes settings, users, modules, and backups. **attorney**, **staff**, and **accountant** are firm roles, and each sees the screens and records its work needs. **client** is for a client-portal user, linked to their contact. A screen that's missing from someone's sidebar is most often one that their role can't open.

### If a user can't be added
The page says why. The usual causes are an email that another user has, a password under 12 characters, no role ticked, a bar number on someone who isn't an attorney, or a linked contact on someone who isn't a client user. A bar state is two letters, such as MO.

## Edit a user {#admin-user}
<!-- template: admin/admin_user.html | path: /admin/users/{user_id} | where: Administrative > Users and roles > Edit | roles: admin | keywords: roles, hourly rate, bar number, bar state, linked contact, deactivate, reactivate, change role, delete a user, fire, left the firm, terminate, turn off account, reset someone's password, temporary password, unlock an account, locked out, turn off two-factor, lost phone, change email | summary: Change a user's details and roles, help them sign in, or turn their account off or on. -->
Open [Administrative > Users and roles](/admin?tab=users_roles) and click **Edit** on a row. You can change the name, email, phone, roles, and default hourly rate, plus the bar number and state for an attorney or the linked contact for a client user. Click **Save**. The audit log keeps each changed field with its old and new value.

You can move or hide this page's three panels with **Customize**. One set of setups covers the page for every user.

### Deactivate a user who has left
A user can't be deleted, only turned off.

1. Open [Administrative > Users and roles](/admin?tab=users_roles) and click **Edit** on the person.
2. In the **Deactivate** panel, click the button with their name.

Their sessions end at once, and their API tokens and connected devices stop working. They can't sign in after that. Their records and audit history stay. Matters and tasks aren't handed to anyone else, so reassign those yourself.

### Turn a deactivated user back on
On the user's page, reached from [Administrative > Users and roles](/admin?tab=users_roles), click the **Reactivate** button with their name. They sign in with their old password and two-factor. Old sessions, API tokens, and connected devices stay off.

### Have a second administrator
Yes, have one. Only an administrator can add or unlock people, change settings, restore a backup, and reopen a signed reconciliation. If the only one loses their phone and recovery codes, nobody else can let them back in, and the server has no command for it.

On [Administrative > Users and roles](/admin?tab=users_roles), give someone you trust the admin role as well as their own, or add an account that you keep for emergencies. Turn on two-factor for it, and keep its password and recovery codes in the safe with the backup passphrase.

### If you can't deactivate a user or change their role
You can't deactivate yourself; ask another admin. The firm needs at least one active admin, so the last one can't be deactivated or lose the admin role. Give someone else the admin role first.

### Help someone who can't sign in
If your system mail works, a person who forgot their password can click **Forgot your password?** on the [sign-in page](/help/topics/sign-in) themselves. For anything else:

Open [Administrative > Users and roles](/admin?tab=users_roles), click **Edit** on the person, and go to **Help them sign in**. It says whether they're locked out and whether two-factor is on. Make sure it's really them asking, by phone or in person. Then choose what to do, type your own password, and click **Do it**.

- **Unlock the account now**: shows while they're locked out. They sign in with the password they had.
- **Set a temporary password**: Togavsu shows a new password once, for you to give them. It works for one thing: when they sign in, Togavsu asks them to choose their own password before anything else opens. This also unlocks the account. Two-factor stays on.
- **Turn off two-factor**: for a lost phone with no recovery code left. They sign in with their password alone and turn two-factor on again on [My profile](/me/profile). If their role requires two-factor, they set it up at that sign-in. Their old recovery codes stop working.

### What a sign-in reset does to the account
A temporary password and turning off two-factor sign the person out everywhere and end their connected devices. After a temporary password, API tokens they own stop until they choose their own password. Their calendar feed links keep working. If system mail is set up, the person gets an email that says what you did. The audit log keeps your name with it.

If you think someone else got into the account, deactivate it, reactivate it, and then set a temporary password. That also ends its API tokens and feed links for good.

Only an admin can do this, on this screen; API tokens and AI agents can't. You can't do it for yourself, so a firm with one admin should keep that person's recovery codes somewhere safe. If you type your own password wrong too often, your own account locks.

## Security {#admin-security}
<!-- tab: security | path: /admin?tab=security | where: Administrative > Security | roles: admin | keywords: two-factor, idle, lockout, rate limit, 2fa, mfa, authenticator, locked out, signed out too soon, timeout, password rules, client access, closed matter access | summary: Require two-factor, and set sign-out, lockout, and client access after closing. -->
This tab sets how people sign in and how long they stay signed in. The line at the top says which roles need two-factor now. Passwords always need at least 12 characters and can't be a repeated character, a common guess, or the account's email.

### Require two-factor for everyone in a role
Two-factor starts out optional for everyone. On [Administrative > Security](/admin?tab=security), turn on **Require two-factor for admins**, or the setting for attorneys, staff, accountants, or clients, and click **Save changes**. Someone with several roles needs it if any of their roles does. They set it up with an authenticator app at their next sign-in. To turn it on only for yourself, use **Set up two-factor** on [My profile](/me/profile).

### Change sign-out and lockout times
These are on [Administrative > Security](/admin?tab=security):
- **Idle sign-out time**: 12 hours by default. Users can pick a shorter time for themselves.
- **Failed sign-ins before lockout**: 5 by default.
- **Lockout length**: 15 minutes by default. No button unlocks an account early. It unlocks by itself.

### Keep a client's access after a matter closes
**Client access after closing** on [Administrative > Security](/admin?tab=security) is how many days a client can still see a closed matter with its shared files and invoices. The default is 14. Reopening the matter gives them access again.

**Note in the portal invitation** is your own words at the top of the email that gives a client their sign-in, such as news that the portal moved. It isn't in the email a new client gets while booking online. Empty it when it no longer applies.

### Sign in without a password
**Sign in without a password** on [Administrative > Security](/admin?tab=security) lets anyone who knows an account's email sign in with no password. Leave it off, the default, unless the install is a test or a demo.

## Practice {#admin-practice}
<!-- tab: practice | path: /admin?tab=practice | where: Administrative > Practice | roles: admin | keywords: practice areas, stages, case number patterns, conflict score, docket number format, party roles, markers, tags, conflict check settings | summary: Set case number formats, conflict check limits, party roles, and matter markers. -->
Under **Case number formats**, type one real case number per line for each format your courts use. Togavsu learns the format from the example. The default example is a Missouri docket number, 23AR-CV00825. If you need a custom pattern, it's under **Advanced** at the bottom of the tab.

### Change what a conflict check shows
On [Administrative > Practice](/admin?tab=practice), **Lowest conflict score shown** is 60 out of 100 by default. Raise it to see fewer weak matches, or lower it to see more. A check takes up to 20 extra names of up to 200 characters each; both limits are on this tab too.

### Change party roles, markers, or practice areas
**Party roles** and **Matter markers** on [Administrative > Practice](/admin?tab=practice) hold the choices offered on a matter, one per line. Practice areas aren't on this tab. Add one on [Practice areas](/practice/areas), under Sidebar > Matters. Renaming one, changing its stages, or turning it off takes the API (`/api/v1/practice-areas`).

## Time and billing {#admin-time_billing}
<!-- tab: time_billing | path: /admin?tab=time_billing | where: Administrative > Time and billing | roles: admin | keywords: time increment, rates, payment terms, grace period, late interest, markup, activity types, expense types, rounding, six minutes, tenth of an hour, due date, invoice number, late fee, default message | summary: Set the time increment, rates, invoice numbers, payment terms, late interest, and expense markup. -->
This tab holds the firm's defaults for time entries, expenses, and invoices. The settings that change how work is billed:
- **Time increment**: 6 minutes. You can pick 1, 6, 10, or 15. A stopped timer rounds up to the next increment.
- **Timers per person**: 3 running or paused at once. You can set 1 to 20.
- **Default hourly rate**: $0. A time entry uses it only when neither the matter nor the user has a rate.
- **Default invoice message**: the words new invoices start with.

### Set payment terms and late interest
On [Administrative > Time and billing](/admin?tab=time_billing), **Payment terms** is the days until an invoice is due, 30 by default. **Grace period** is the days after the due date before interest starts, 15 by default. **Charge late interest** is off. Turn it on and set **Late interest rate**, a yearly percent. It's simple interest. Togavsu doesn't add it by itself: people who can approve invoices click **Apply late interest** on an overdue invoice.

### Set invoice numbers
On [Administrative > Time and billing](/admin?tab=time_billing), **Invoice number format** sets how numbers look. INV-YYYY-NNNN gives INV-2026-0042. **Starting invoice number** is where new invoices count from. Invoices you bring in from an old system must have lower numbers, so set it before you use [Migration import](/help/topics/admin-migration).

### Mark up expenses
On [Administrative > Time and billing](/admin?tab=time_billing), turn on **Mark up expenses** and set **Expense markup** to a percent. New expenses get it unless their expense type has its own. **Show expense markup on invoices** puts the cost and percent on the invoice line; it's off by default. Turning markup off later doesn't change expenses already recorded with one.

### Change activity, expense, and fee types
Click **Activity, expense, and fee types** at the top of [Administrative > Time and billing](/admin?tab=time_billing) to open the lists that time entries, expenses, and invoice fee lines pick from. A new install starts with Call, Meeting, Research, Drafting, Court appearance, and Travel for time, and Filing fee, Copies, Postage, Mileage, and Service of process for expenses. Keep them, rename them, or add your own.

## Payments {#admin-payments}
<!-- tab: payments | path: /admin?tab=payments | where: Administrative > Payments | roles: admin | keywords: LawPay, processor, card, refund, consultation, trust deposit, credit card setup, online payments, webhook, merchant account, consult fee, autopay, payment plan, e-check, ACH | summary: Connect LawPay or a payment module, and set consultation fees, deposit limits, plans, and autopay. -->
Only admins open this tab. Pick the **Payment processor** first: **LawPay (built in)**, or a payment module you've installed, turned on, and approved to take payments. The choice applies to new payments. With a module picked, built-in LawPay stops charging. Each payment still starts in Togavsu, which authorizes that module for that one payment.

### Connect LawPay
1. Open [Administrative > Payments](/admin?tab=payments).
2. Enter **LawPay secret key**, **Hosted fields public key**, **LawPay operating account**, and **LawPay trust account**. They're stored encrypted and never shown again.
3. If clients will pay trust deposits online, pick the **Togavsu trust account** that records them. Otherwise leave both trust accounts empty.
4. Click **Save changes**. The top of the page says what was saved, and what LawPay still needs.
5. Click **Check connection**. LawPay answers whether it knows the key, and names the operating account. Nothing is charged.
6. Copy the **Webhook address** and paste it into LawPay. Togavsu makes it, and this tab is the only place it's shown.

If a box is refused, fix the one named at the top and save again. Keys you typed in the other boxes are already saved.

Payments can't start until both keys are set, and trust deposits are refused until a Togavsu trust account is set.

Before the first charge into operating, Togavsu asks LawPay about the account under **LawPay operating account**. If LawPay says it's a trust account, doesn't list it, or doesn't answer, nothing is charged and the message says why.

### If LawPay's webhook is refused
Togavsu refuses every LawPay webhook unless it comes to the webhook address on [Administrative > Payments](/admin?tab=payments). If the address got out, click **Make a new address** there and paste the new one into LawPay, because the old one stops working at once. One larger than 1 MB is refused too. A webhook only updates a payment that's still pending, or has Togavsu check a payment plan. It never writes to the trust ledger.

### Where LawPay takes its fees from
Togavsu doesn't know which bank account LawPay takes its fees from, and has no setting for it. You settle that with LawPay. Ask them to confirm in writing that no fee ever comes out of the trust account. Then check your first trust bank statement on [Bank statements](/trust/bank): a fee would show there as a line with no ledger entry.

### Set limits on client trust deposits
Clients make trust deposits in the portal through a LawPay card window. On [Administrative > Payments](/admin?tab=payments), **Minimum deposit** is $1 and **Maximum deposit** is $50,000 by default. **Pay session length** is 30 minutes; after that the client starts over. Turn on **Take cards only** to leave bank accounts (ACH) off the pages where clients pay. The card number and security code go in LawPay's own secure fields. A successful charge records the trust deposit and the payment together, with any replenishment it covers. Before it charges, Togavsu asks LawPay whether the account under **LawPay trust account** is a trust account, and refuses the deposit if it isn't.

### If a card is charged but the payment can't be recorded
The client sees the transaction number and is told to contact the firm. One email goes to every admin and the lead attorney, plus any **Extra missed-charge recipients** set on [Administrative > Payments](/admin?tab=payments). It names the client, the matter if there is one, the amount, the trust or operating account, the transaction id, and the time. Nothing retries it, and there's no recovery queue, so follow up from that email.

### Set consultation fees for intake
On [Administrative > Payments](/admin?tab=payments), **Charge a consultation fee at intake** starts on. **Consultation fee** starts at $175 and **Emergency consultation fee** at $500. Use whole dollars, at least $1. To stop collecting fees, turn the first setting off; a blank or zero fee is refused. Every intake channel reads these settings. Staff charge a fee on [Take consultation payment](/billing/take-payment), and it goes into the operating account. An approved fee that can't be recorded sends the missed-charge email.

### How a conflict No-Go refunds a consultation
Staff handle other LawPay refunds in the LawPay console. The one refund Togavsu starts on its own comes with a conflict No-Go. Attorneys, staff, and admins can record a No-Go; clients and accountants never see the reasons. The client needs an email address, and system mail has to be set up. Then Togavsu:
1. Looks at the matter's latest completed payment. If it's a standard or emergency consultation paid by card through LawPay into operating, it's refunded in full and recorded as reversed. Any other payment isn't refunded, and the audit record says why.
2. Emails the client the conflict notice.
3. Clears the matter's intake answers (date of birth, opposing party, situation summary, and intake flags), locks the client's portal account, sets the matter to Conflict No-Go, and seals a conflict audit record that can't be deleted.

Contacts, matter parties, and custom fields stay.

### If a conflict No-Go doesn't finish
Togavsu doesn't retry a No-Go on its own. Staff see the error and the refund result on the decision.
- If the email fails, Togavsu stops before it clears intake answers or locks the portal.
- If that last step fails, all of it rolls back. The refund and any email already sent stand.
- If LawPay refunds but the reversal can't be recorded, the missed-charge email names it as a No-Go refund with its id.
- Recording the No-Go again reuses the earlier refund. It never refunds twice.
- "Refund outcome unknown" means an earlier try started a refund and its result was lost. Check the LawPay console yourself; Togavsu starts no new refund.

### Set up payment plans
The **Payment plans and autopay** group on [Administrative > Payments](/admin?tab=payments) holds these:
- **Plans can pay operating** lets a plan pay invoices through operating. It's off, so every plan is a trust deposit.
- **Staff can enroll by phone** lets staff take a client's authorization on a call. It's on.
- **Plan authorization text** is what the client agrees to. Each plan keeps the words its client saw.
- **Plan check interval** is how often Togavsu asks LawPay which installments it charged, 60 minutes by default.
- **Who hears about failed installments** picks the lead attorney, the admins, or both. The client always gets an email.

Changing the processor moves only new plans. Each plan stays with the module it was saved with, and if that module is off, the plan can't be changed or cancelled until it's back. See [Payment plans](/help/topics/billing-plans).

### Set up invoice autopay
Autopay settings are in the **Payment plans and autopay** group on [Administrative > Payments](/admin?tab=payments):
- **Offer invoice autopay** shows the autopay box on the client pay page. It's on. Turning it off stops scheduling newly sent invoices; charges already scheduled still run until someone turns that autopay off.
- **Default autopay limit** is the per-invoice limit the box fills in, $5,000 by default. The client can change it.
- **Autopay authorization text** is what the client agrees to. Changing it leaves existing autopay as it was.
- **Apply autopay to the invoice** is off, so a paid charge stays a trust deposit until staff apply it. Turn it on to have Togavsu apply each charge to its invoice.

Autopay needs built-in LawPay or a payment module that supports plans and autopay. See [Invoice autopay](/help/topics/billing-autopay).

### Read the LawPay public key from a module or agent
The hosted fields public key is available through `GET /api/v1/payments/hosted-fields`, with the `payments:read` scope, and in Togavsu's card window for approved modules. The LawPay secret key never leaves. A client, or a module acting for a client, can make that client's payments the way the portal does and nothing more.

## Trust {#admin-trust}
<!-- tab: trust | path: /admin?tab=trust | where: Administrative > Trust | roles: admin | keywords: trust accounts, flag recipients, evergreen, reconciliation day, iolta, retainer minimum, low balance alert, three-way reconciliation, bank matching | summary: Set trust flag emails, the evergreen minimum, and how reconciliations are matched and signed. -->
Trust flag emails always go to the admins and the matter's lead attorney. **Extra trust flag recipients** adds other addresses; they see the amounts too. **Default evergreen minimum** is the lowest trust balance for any matter that doesn't set its own. Leave it blank for none. A payment out of trust that drops a matter below it opens a replenishment request and tells the lead attorney.

Add and edit the trust accounts themselves on Money > Trust > Bank statements, not here.

### Set the reconciliation reminder
**Reconciliation reminder day** on [Administrative > Trust](/admin?tab=trust) is the 5th by default; you can pick 1 to 28. On or after that day, each account whose reconciliation for last month isn't signed gets one reminder. A reconciliation that's saved but not signed doesn't stop it.

### Choose who signs reconciliations
These settings are on [Administrative > Trust](/admin?tab=trust):
- **Who can sign reconciliations** lists roles: attorney, staff, and admin by default. Type them with commas and no spaces. Only an admin can reopen a signed one.
- **Allow signing when it doesn't balance** is on, and asks for a written explanation that prints on the report. Turn it off to refuse sign-off until the bank, the ledger, and the client balances agree.
- **Days apart for automatic matches** is how far apart a bank line and a ledger entry can be and still match, 5 days by default.

## Calendar {#admin-calendar}
<!-- tab: calendar | path: /admin?tab=calendar | where: Administrative > Calendar | roles: admin | keywords: reminder offsets, ical, available dates, reminders, google calendar, outlook calendar, microsoft 365, calendar sync, deadline reminder days, stop sync | summary: Set default reminders, iCal feeds, available dates, and how outside calendars sync. -->
By default, reminders go out 7 days and 1 day before a deadline and 1 day before an event. Change **Deadline reminders** and **Event reminder** here. A user who sets their own days in My settings gets theirs instead; a user's own deadline days apply to new deadlines they're responsible for.

**iCal feeds** lets users make read-only feeds of the calendar. Turn it off and existing feed links stop working. **Available dates range** is 3 months by default, and that page's default title and purpose are here too.

### Set how outside calendars sync
The Connected calendars group on [Administrative > Calendar](/admin?tab=calendar) covers Google and Microsoft calendars. Accounts, keys, and each person's calendar are set on [Connected calendars](/calendar/connected). The settings that matter most:
- **What outside calendars show**: `title_and_matter` by default. `busy_only` sends the time only, and `full` adds the notes. Those services sit outside the firm, and notes often hold work product.
- **Pause sending to outside calendars** holds changes in Togavsu until you turn it off, then sends them in order.
- **Kinds put back when deleted outside**: court dates and deadlines. Togavsu puts them back if someone deletes them in the outside calendar.
- **Check outside calendars every**: 5 minutes.
- **Read again before offering times**: 60 seconds. When someone books online and the last read is older than that, Togavsu reads the connected calendars again first. If one can't be read, online booking shows no times until it can, so nobody is booked over an event Togavsu hasn't seen.

## Files and storage {#admin-files_storage}
<!-- tab: files_storage | path: /admin?tab=files_storage | where: Administrative > Files and storage | roles: admin | keywords: storage backend, encryption, largest upload, default folders, drop folder, file too big, upload limit, s3, dropbox, nas, network drive, folders for new matters | summary: Set where files are stored, the upload limit, and the folders a new matter starts with. -->
A new install keeps files on the local disk, encrypted. Encryption can be turned off for a local disk or a network path. S3-compatible storage and Dropbox are always encrypted. Click **Storage backends** at the top of this tab to see each backend, test it, or move files between backends.

### Change the largest upload or the folders for new matters
On [Administrative > Files and storage](/admin?tab=files_storage), **Largest upload** is 2 GB by default. A bigger file is refused until you raise it. **Default matter folders** lists the folders a new matter gets: Correspondence, Pleadings, Discovery, Evidence, Client documents, Billing, and Notes. Changing the list doesn't change matters you already have.

### Set the drop folder wait and share link life
On [Administrative > Files and storage](/admin?tab=files_storage), **Drop folder wait** is how long a file in the drop folder has to sit unchanged before Togavsu takes it in, 30 seconds by default. **File share link life** is how long a file share link works, 60 minutes by default. A texting module asks for these links to send a picture or PDF, and each opens the file once.

### Choose which storage goes in backups
Backups copy every backend unless you narrow **Storage included in backups**, which is under **Advanced** at the bottom of [Administrative > Files and storage](/admin?tab=files_storage). A backend with backups turned off in its own settings is skipped either way.

## Document editor {#admin-document_editor}
<!-- tab: document_editor | path: /admin?tab=document_editor | where: Administrative > Document editor | roles: admin | keywords: lawcraft commit, edit lock timeout, runs, pdf previews, file is locked, word documents, docx editor, someone else is editing | summary: Set edit locks, editor limits, and PDF previews. -->
**LawCraft version** shows the editor in this build, read only. **Edit lock timeout** is how long a file left open in a closed tab stays locked, 5 minutes by default. After that, someone else can edit it.

**PDF previews** is on, so every new version of a file the editor can open gets a PDF preview. **Editor runs at once** is 2 by default, each capped at 60 seconds and 1 GB of memory by the other two settings.

## Doc Tender {#admin-doc_tender}
<!-- tab: doc_tender | path: /admin?tab=doc_tender | where: Administrative > Doc Tender | roles: admin | keywords: naming pattern, categories, confidence, category model, quiet time, daily email, needs attention, turn off document processing, court email, file naming, retries, auto naming | summary: Turn Doc Tender on or off, and set its schedule, court emails, and daily notice. -->
This Administrative tab controls Doc Tender, which reads, names, and sorts files. Click **Doc Tender rules and folders** at the top to open the [Doc Tender settings page](/admin/doc-tender) with the naming pattern, categories, document types, and training file. Which AI models it uses is set on [Administrative > AI and inference](/admin?tab=ai). See [Doc Tender](/help/topics/doc-tender) for how it works.

### Turn Doc Tender on or off
**Doc Tender on** is the first setting on [Administrative > Doc Tender](/admin?tab=doc_tender), and it starts on. While it's off, files are stored and listed but nothing reads them. Turn it back on and the waiting files run.

### File court emails without asking a model
Add your courts' email domains to **Court email domains** on [Administrative > Doc Tender](/admin?tab=doc_tender), separated by commas, such as courts.mo.gov for Missouri state courts. Email from those domains is filed as a court notice with no AI call. The list starts empty.

### Change the daily email of files that need attention
On [Administrative > Doc Tender](/admin?tab=doc_tender), **Daily notice time** is 7:00 a.m. firm time, and **Review queue recipients** is the admins. Enter admins, email addresses, or both. No email goes out on a day when nothing is open.

### Change waits, retries, and the decision model's confidence
On [Administrative > Doc Tender](/admin?tab=doc_tender):
- **Photo grouping wait**: photos wait until a matter has had no new ones for 10 minutes.
- **Retry schedule**: a failed step runs again after 1 minute and after 10 minutes, then one last time an hour later with the second model.
- **Provider outage threshold**: once an AI provider has been down for 1 hour, its waiting files go to review.
- **Category model confidence**: 0.955. Below it, the model for sorting documents picks the category. It's the same number as **How sure** on the AI tab.
- **Category model address**: only for a decision service of your own. It's empty on a new install.

## Home screen {#admin-home_screen}
<!-- tab: home_screen | path: /admin?tab=home_screen | where: Administrative > Home screen | roles: admin | keywords: role default layout, saved layouts per user, dashboard, widgets, default home page, starting layout, homepage for staff | summary: Choose the widgets each role starts with on Home. -->
Each role has a default Home layout. Users start from it and can reset to it at any time. A change here doesn't move widgets for someone who has already arranged their own Home until they reset. **Saved layouts per user** is how many named layouts each person can keep on each page, 10 by default.

### Change a role's starting widgets
1. Open [Administrative > Home screen](/admin?tab=home_screen).
2. Click a role under **Role default layouts** to open it.
3. Pick a widget and click **Add**, or click **Remove** beside one. Each click saves right away. Widgets sit in the order listed.

### Set how another page first looks for a role
Open that page, click **Customize**, arrange its panels, pick the role under **Use as the starting layout for**, and click **Set starting layout**. Only admins see that choice. People with that role who haven't arranged the page now see it your way.

## Lists and search {#admin-lists_search}
<!-- tab: lists_search | path: /admin?tab=lists_search | where: Administrative > Lists and search | roles: admin | keywords: search start, delay, hits per scope, feed window, page size, more results, rows per page, activity feed days, search shows too few | summary: Set how search behaves and how much lists and the Activities feed show. -->
These settings change how much Togavsu shows, not what anyone may see:
- **Search start**: 2 characters. **Search delay**: 180 ms after typing stops.
- **Results per scope on all**: 5 of each kind of record. **Results in one scope**: 8.
- **File excerpt length**: 120 characters around a match in a file.
- **Activities feed window**: 30 days back. **Activities feed page size**: 100.
- **Notes page size**: 25.

## Notifications and mail {#admin-notifications_mail}
<!-- tab: notifications_mail | path: /admin?tab=notifications_mail | where: Administrative > Notifications and mail | roles: admin | keywords: smtp, system mail, starttls, implicit tls, port 465, mail encryption, problem report recipients, default channels, email not sending, emails not going out, mail server, password reset mail, email setup | summary: Set the mail server Togavsu sends from, and which notices go out by default. -->
System mail is what Togavsu sends by itself: password resets, reminders, trust flags, and payment notices. The line at the top of this tab says whether password reset mail can be sent and how the last one went.

### Set up system mail
1. Open [Administrative > Notifications and mail](/admin?tab=notifications_mail).
2. Enter **Mail server**, **Mail server port**, **Mail username**, **Mail password**, and **System mail from address**.
3. Leave **Mail encryption** on **auto** unless your mail provider says otherwise.
4. Click **Save changes**.

Once an email module is installed, enabled, and approved to send system mail, **Send through email module** sends it that way instead.

### Choose the mail encryption
**Mail encryption** on [Administrative > Notifications and mail](/admin?tab=notifications_mail) has three choices:
- **auto**, the default: port 465 uses implicit TLS, and any other port uses STARTTLS.
- **implicit_tls**: TLS from the first byte, on any port. It never falls back to plain text.
- **starttls**: a plain connection that switches to TLS, even on port 465.

**Require STARTTLS** is on, and applies only to STARTTLS connections. With it on, mail to a server that doesn't offer STARTTLS waits instead of going out unencrypted. Togavsu sends a username and password only over an encrypted connection.

### If system mail isn't going out
Check these on [Administrative > Notifications and mail](/admin?tab=notifications_mail):
- The mail server and from address are filled in. The line at the top of the tab says if they aren't.
- The port and **Mail encryption** match what your provider asks for.
- The server offers STARTTLS, or **Require STARTTLS** is off.
- The username and password are right.

Mail that can't go out waits in the queue with an error and is tried again. A send still running after 60 seconds is cut off and tried again later. If **Mail encryption** shows **Not set, pick one**, mail waits and a conflict No-Go refund doesn't start until you pick a mode.

### Choose which notices everyone gets by default
**Default notifications** on [Administrative > Notifications and mail](/admin?tab=notifications_mail) sets email and in-app for each kind of notice, for users who haven't picked their own in My settings. Trust flag email always stays on. Pasu tasks show in the app only. **Problem report recipients** is the admins unless you name others.

## Appearance {#admin-appearance}
<!-- tab: appearance | path: /admin?tab=appearance | where: Administrative > Appearance | roles: admin | keywords: colors, presets, fonts, text size, dark mode, staff portal label, theme, branding, font too small, logo color, client portal color | summary: Set the firm's colors, fonts, text size, and light or dark mode. -->
Pick a **Preset** (Navy and gold, Charcoal and copper, Forest and cream, or Maximum contrast), or pick **Custom colors** and set the sidebar, header, page, and accents yourself. The client portal header has its own color. This tab also sets the heading font, body font, and text size. Click **Save appearance**. Changes show on the next page load, for everyone.

**Firm default mode** follows each user's device unless you pick light or dark. A user can choose their own mode and text size in My settings.

### Change the words under the firm's name
**Staff portal label** on [Administrative > Appearance](/admin?tab=appearance) sits under the firm's short name in the sidebar and reads Staff portal by default. **Client portal label** names the client portal. Both are in the settings under the colors; click **Save changes** for them.

## AI and inference {#admin-ai}
<!-- tab: ai | template: admin/ai_setup.html, admin/bots.html | path: /admin?tab=ai | where: Administrative > AI and inference | roles: admin | keywords: api keys, gemini, claude, chatgpt, openai, anthropic, grok, opencode, openrouter, nvidia, copilot, local model, sign in, fallback, timeout, change the ai model, client files, ai privacy, ai cost, llm, voice typing, microphone, speech to text, transcription model, picture, image, video, nano banana, omni flash | summary: Connect AI providers, and choose which model does each job. -->
Only admins open this tab. Connect a provider once, under **AI connections**. Then choose which of its models does each job, under **Which model does what**. Below those, **Other AI settings** holds the wait, the model prices, and the Pasu switches, and the **AI call log** lists the calls for documents, meetings, add-ons, and pictures. Until a provider is connected and **Everyday work** has a model, Doc Tender stores files and waits.

### Connect Gemini, Claude, ChatGPT, or Grok by signing in
Gemini, Claude, ChatGPT, Grok, OpenCode, OpenRouter, and GitHub Copilot can use an account you already have.
1. Open [Administrative > AI and inference](/admin?tab=ai) and click **Add a connection**.
2. On the provider's card, click **Sign in**. The first time, Togavsu may download the provider's own program, which can take a minute or two.
3. Click the button that opens the provider's sign-in page, and sign in there.
4. If the window shows a code, enter it on the provider's page. If the provider's last page shows a code instead, paste it back into the window and click **Continue**.
5. Choose whether the connection may read client files, then click **Done**.

A sign-in left open for 15 minutes ends; click **Start again**. If the provider's page opens with the wrong account, copy the link and open it in a private window.

### Connect a provider with an API key
Gemini, Claude, ChatGPT (an OpenAI key), Grok (an xAI key), OpenCode, OpenRouter, and NVIDIA take a key.
1. Open [Administrative > AI and inference](/admin?tab=ai) and click **Add a connection**.
2. On the provider's card, click **Use a key**. The window has a link to the page where that provider makes keys.
3. Paste the key and click **Connect**. Togavsu tests the key before it saves it.

For any other OpenAI-compatible service, use the card **Another provider** and give its https address with the key. If you signed in to a provider first, **Add an API key** on that connection's row adds the key beside it as a connection of its own. Use it for models a sign-in doesn't offer.

### Connect a model server on your own network
On [Administrative > AI and inference](/admin?tab=ai), open **Add a connection** and click **Add** on the card **Your own server**. Enter the address, such as `http://192.168.1.20:8000/v1`, and a key if the server asks for one, then click **Connect**. The server has to speak the OpenAI format and be on when you add it. Your own servers may read client files from the start.

### Bring in local models from OpenCode
1. On [Administrative > AI and inference](/admin?tab=ai), open **Add a connection** and click **Bring in my setup** on the OpenCode card.
2. Choose OpenCode's settings file, `opencode.jsonc` or `opencode.json`, from the `.config/opencode` folder of the computer that runs it. Or paste what's in it.
3. Click **Bring it in**. Every model server in the file comes in, local ones too. The window says which were added and why any wasn't.

Signing in to OpenCode brings only the models OpenCode sells. A server that's off comes in too and works once it's on. A server whose address is localhost can't come in: put that computer's network address in the file first. A key written as a variable, not in the file itself, has to be added by hand.

### Let a connection read client files, or stop it
Each connection on [Administrative > AI and inference](/admin?tab=ai) has one checkbox that ends in "may read client files". Your own servers start with it ticked, and every other connection starts without. Doc Tender's jobs, recordings, and work for modules all read client files, so choosing a model for one of them asks you first: click **Allow and use it**, or **Cancel**.

You can't untick the box while the connection does a job that reads client files. Choose another model for that job first. Google says it uses what its free plan is sent to improve its products. Togavsu doesn't vouch for any AI company, so read its terms before you tick the box.

### Choose which model does each job
On [Administrative > AI and inference](/admin?tab=ai), go to **Which model does what** and pick a model beside a job. The choice saves right away. If the model has thinking levels, an **Effort** list shows beside it.
- **Everyday work** reads and files documents, and does every job below that has no model of its own. Choose it first.
- **Second opinion** takes a document step's last try, when the everyday model's answers couldn't be used. A different model catches more.
- **Backup** takes over when a call to the everyday model fails.
- **AI Chat** is the model a new chat starts with. Each person can pick another.
- **Assistants and workers** is the model a new assistant starts with.
- **Pictures** and **Videos** make what someone asks for in AI Chat.
- **Voice typing** types what people say into the microphone in AI Chat.
- **Recordings** needs a model that transcribes with times.
- **Decision model** picks a document's category first. Any text model can do it, and the ones made for it lead the list.

**More jobs** holds one row each for reading scans, describing photos, grouping photos, naming documents, sorting documents, a second listen for recordings, staff meetings, and modules. It also holds **Second opinions, job by job**, to pick one for a single job.

### Set up transcription for recordings
**Recordings** on [Administrative > AI and inference](/admin?tab=ai) needs a model that transcribes with times. It uses nothing else, so audio and video wait until you pick one. Grok is listed first: it hears a whole recording at once and tells the speakers apart. If xAI doesn't let your Grok sign-in transcribe, click **Add an xAI key** in that row. OpenRouter, an OpenAI key, and your own speech server work too. Gemini, Claude, and ChatGPT sign-ins, and NVIDIA, can't take recordings. **Connections that can't take recordings** in the same row says why for each of yours.

The backup model never transcribes. **Recordings, second listen**, under **More jobs**, hears a recording again when the first transcript has a gap. If it can't answer, recordings don't wait for it: the first model hears the recording once more, and a transcript that still has a gap goes to Doc Tender's review queue.

### Set up voice typing for the microphone in AI Chat
In the **Voice typing** row on [Administrative > AI and inference](/admin?tab=ai), pick a model that turns speech into words. With an OpenAI API key, **gpt-transcribe** is listed first. A ChatGPT sign-in can't do it. Any model that can take recordings works too, such as Grok's. Until you pick one, the microphone in AI Chat says that it has no model.

What people say in a chat about a matter, or in a chat with a file, counts as a client file. If the connection may not read client files, the microphone works in office chats only, and the row says so. To use it everywhere, tick client files for that connection.

### Set up pictures and videos for AI Chat
In the **Pictures** and **Videos** rows on [Administrative > AI and inference](/admin?tab=ai), pick a model for each: Nano Banana for pictures and Gemini Omni Flash for videos. Both take a Gemini API key from a paid plan. A Google sign-in doesn't include them.

Google charges the key's account for each one, and the chat shows about how much before anyone asks. The **AI call log** lists them as **pasu_picture** and **pasu_video**. In a chat about a matter or with a file, they work only if the key's connection may read client files.

To turn one off, click **Clear** in its row. The chat then can't make any more; the ones it made stay.

### Use a decision model such as Gemini Decision 2
A decision model picks a document's category before any language model is asked, and says how sure it is. In the **Decision model** row on [Administrative > AI and inference](/admin?tab=ai), pick one from your connections. The list starts with **Made for decisions**. Under **Other text models** are all the others you've connected. Those work too, but such a model estimates its own certainty, so its score is less reliable. Gemini Decision 2 comes with an OpenCode account, an OpenRouter key, or a Gemini key from a paid plan; a Gemini sign-in doesn't have it.
- **Try it** sends a made-up letter, so you see whether the account covers the model.
- **How sure** is how sure it must be, 0.955 by default. Below that, the model for sorting documents decides.
- **Use my own service** takes a decision service inside your install instead. Only one of the two decides.
- **Clear** turns it off.

[Train a decision model](/help/topics/doc-tender-category-model) covers making your own.

### Switch an account, replace a key, or rename a connection
Each connection has a row on [Administrative > AI and inference](/admin?tab=ai) that says whose account it is, when the provider tells Togavsu, and which jobs it does.
- **Switch account** signs in with another account. The one you have stays in use until the new one is in, and the connection keeps its name and jobs.
- **Replace key** and **Replace file** do the same for an API key and an OpenCode settings file.
- **More** holds **Refresh models**, for a model that's missing from the list, and **Rename**.

To use two accounts of one provider side by side, click **Add another account** or **Add another key** under **Add a connection**.

### Remove an AI connection
On [Administrative > AI and inference](/admin?tab=ai), click **Remove** on the connection's row, then **Remove** again. Togavsu deletes the saved sign-in or key here. Your account with the provider stays as it is.

The window names the jobs that used it. Those say **Waits for a model** and do nothing until you choose another. Work never moves to another provider by itself. A job that can follow another one shows a button to use that one's model instead.

### If a provider won't connect or a connection stops working
The reason shows in the window or in red on the connection's row on [Administrative > AI and inference](/admin?tab=ai).
- **Signed out**: click **Switch account** and sign in again. After a restore onto a new computer, Gemini and Claude need this.
- The provider refused the key: copy all of it again, or click **Replace key**.
- The limit is used up, or the account is out of credit: fix it with the provider, or use a key from a paid plan.
- Google counts the key as free plan: turn on billing for the key's project in Google AI Studio.
- The server is off or can't be reached: turn it on. It works again as soon as it answers.
- The sign-in program couldn't be downloaded: check the Togavsu server's internet connection.
- **No longer offers this model**: pick another model for that job.

### What happens when a model doesn't answer
If a call fails, or runs past **AI wait before fallback** (30 seconds by default, under **Other AI settings** on [Administrative > AI and inference](/admin?tab=ai)), the **Backup** model takes that call. A provider you signed in to gets at least 3 minutes. The log marks the call **Used the secondary provider**.

If a whole connection is down or signed out, Doc Tender doesn't use the backup. Files wait, show **Waiting for the AI provider**, and are tried again. After 1 hour they go to the review queue. The same happens when only the connection behind **Second opinion** is down. Fix the connection or pick another model, and the files go on.

### Turn off AI Chat, assistants, or the Kanban board
Open **Other AI settings** on [Administrative > AI and inference](/admin?tab=ai) and find the Pasu group. **AI Chat**, **AI Assistants & Workers**, and **Kanban & Inbox** are each on by default. Pick **Off** and click **Save changes**. Turning one off keeps its chats, bots, history, and boards. Turning on assistants doesn't start any work.

### Set how many jobs bots do, and what they learn
**Bots** on [Administrative > AI and inference](/admin?tab=ai) says how many bots and jobs there are now. Set **Jobs at the same time**, **Longest job, in seconds**, and **Longest answer, in tokens**, then click **Save**. **Learning** says whether bots learn from corrections by themselves, ask first, or don't. Learning takes extra model calls.

To let bots work on a schedule, tick **Bots may do regular jobs, such as every morning** and click **Save**. Each bot is then allowed by itself, on Pasu's Bots page. See [Jobs for bots](/help/topics/pasu-bot-jobs).

### Give bots the firm's steps for a kind of work
1. On [Administrative > AI and inference](/admin?tab=ai), find **Steps that bots follow**.
2. Give the steps a **Name**, and type them under **The steps**, or pick a file at **Bring in a SKILL.md file**.
3. Under **Who follows them**, tick the bots. Click **Save**.

Keep client information out of them: every bot you tick reads them in every job. A change counts from the next answer on. With no bot ticked, nobody follows them.

### Older AI settings and model prices
**Other AI settings** on [Administrative > AI and inference](/admin?tab=ai) still holds the older provider keys and models, such as **Primary AI provider**. They choose models only until **Everyday work** has one. **AI wait before fallback** and **Model prices** always apply. Enter prices under **Advanced**, per million tokens in and out. A model with no price shows as unpriced, not as zero. A price of zero shows as free. **Effective Doc Tender models** lists the model each step uses now.

### See what AI calls were made and what they cost
The **AI call log** at the bottom of [Administrative > AI and inference](/admin?tab=ai) lists the calls for documents, staff meetings, add-ons, pictures, and videos, each with its task, provider, model, tokens, cost, whether the backup was used, and who asked. Chat replies, bot jobs, and voice typing aren't in it. Filter it by task. The provider filter covers only calls made through the older settings, so use **All providers** to see calls by your connections. Cost by day, matter, and file type is on the [Doc Tender settings page](/admin/doc-tender).

### Where keys and sign-ins are kept
AI keys and sign-ins from [Administrative > AI and inference](/admin?tab=ai) are stored encrypted or in Togavsu's private storage, and never shown again. Modules can ask for AI work but never see a key. Togavsu runs a provider's sign-in program without tools: it answers one request and can't read files or run commands.

## Connections {#admin-connections}
<!-- tab: connections | template: admin/connections.html | path: /admin?tab=connections | where: Administrative > Connections | roles: admin | keywords: mcp, mcp server, integration, connector, courtlistener, opencase, pacer, case law, court records, docket, openapi, api, westlaw, lexis, case.net, tools, privacy policy, what was sent | summary: Let Pasu look things up in CourtListener, OpenCase, PACER or a server of your own, and choose what it may do there and for whom. -->
Only admins open this tab. Each connection is a service outside Togavsu that Pasu can use in AI Chat. You choose its tools and who may use it. Nothing here is needed: AI Chat works without any.

### Connect CourtListener, OpenCase, or PACER
1. Open [Administrative > Connections](/admin?tab=connections) and click **Connect** on the service's card.
2. Read what its privacy policy says about what you send. The policy's own page is one click away.
3. Paste the key from your account there, type your PACER sign-in, or sign in on the service's own site.
4. Choose what Pasu may do, and click **Save**.

You need an account at each service, and its own limits and prices apply. Togavsu keeps keys and passwords locked and never shows them again.

### Connect a server of your own
1. Under **Your own**, click **Add**.
2. Give it a name and paste the address of its MCP server, or of its OpenAPI description. An address on your own network works too.
3. Say how Togavsu gets in: it's open, with a key, or by signing in on its site.
4. Paste the address of its privacy policy, if it has one, so that the firm can look it up later. Click **Check it**.
5. Tick the tools that Pasu may use, and click **Save**. None is on until you do.

Togavsu reads OpenAPI 3 descriptions in JSON. It won't connect to an address of its own or to one that moves to another network later.

### What Pasu asks first
A tool that only looks things up runs by itself. These wait for a yes from whoever is chatting, who sees the exact words that would go out:
- Anything that can change something at the service. A tool whose service doesn't say that it only looks things up counts as one of these, until you tick that it does.
- Anything that costs money, such as each PACER search. The button shows the price.
- Any look-up from a client's chat, unless you tick **Pasu may send words from a client's chat without showing them first** under **Edit**.

### Choose who may use a connection
Click **Edit**, then **Only these people**, and tick them. Everyone else's chats don't offer it.

### See what was sent, and what PACER billed
Click **See what was sent, by whom and when** on the connection. It lists the words that went out in the newest 300 uses. What came back stays in the chat that asked. PACER's row shows what it billed through Togavsu this quarter.

### Look up what a service does with your words
Click **Privacy** on the connection. For CourtListener, OpenCase, and PACER it says what the policy says and where it is silent, with the day it was read. For your own, it shows the policy you gave, or says that there is none. Togavsu can't tell you whether a service fits your duties to a client.

### If a connection says "Needs you"
The line under its name says what is wrong, such as a key that was refused or a sign-in that has ended. Put in a new key under **Edit**, or click **Sign in**. If the service added tools, click **Look again**; the new ones are off.

### Why Westlaw, Lexis, and Case.net aren't on the list
Westlaw's and Lexis's terms don't let another company's AI search them on a plain subscription, and Missouri's court rules don't let software search Case.net. If you have an agreement and an address for it, add it under **Your own**.

## Help {#admin-help}
<!-- tab: help | path: /admin?tab=help | where: Administrative > Help | roles: admin | keywords: help sections, help items, video, image, firm help, internal procedures, office manual, how-to for staff, training video | summary: Add your firm's own help pages, images, and videos. -->
Your firm's own help shows under the guides on [Help & Training](/help), where every firm user can read it. Clients can't.

### What to write in your firm's own help
This guide says how Togavsu works. Your own help says how your office works, which nobody else can write: who opens the mail, what goes into a matter's name, which fee agreement you use, how a file is closed. Staff read it on [Help & Training](/help), and their bots answer from it.

- Make one section for each subject, and one item for each question. Put the question in the title, the way staff ask it.
- Write short text. Bots can't see what's in a picture or a video.
- Leave out client names, passwords, and door codes. All staff and accountants can read it, and a bot sends it to its model.

A bot reads it only over a connection that may read client files. Over any other, it sends people to the Help page. A chat in which it was read stays with such connections from then on, as if a client's file were in it. In a bot's job, it's read only when the job is about a matter.

### Add a firm help section or item
1. Open [Administrative > Help](/admin?tab=help). Under **Add a section**, enter a title and a sort order, then click **Add section**.
2. Under **Add an item**, pick the section, enter a title, and pick a kind: **Text**, **Video**, or **Image**.
3. For text, type it in the box. For an image or an uploaded video, enter its file id. For a video on the web, paste its https link in the text box.
4. Click **Add item**.

An uploaded video plays right on the help page. A linked one opens in a new tab. Someone who can't open the file sees a line saying it isn't available to them.

### Change or remove firm help
On [Administrative > Help](/admin?tab=help), click **Remove** beside an item. **Remove section** deletes the section and every item in it. Togavsu asks you to confirm either one, and there's no undo. There's no edit button; remove an item and add it again.

## Modules and marketplace {#admin-modules}
<!-- tab: modules | path: /admin?tab=modules | where: Administrative > Modules and marketplace | roles: admin | keywords: install, install all, approve, turn on, turn off, disable, signing keys, marketplace, add-on, plugin, app, extension, integration, zoom, phone, email module, uninstall, permissions, failed, stuck | summary: See every module's status, and add one or several with one approval. -->
Modules add features such as email, phone, or intake. This tab has a card for each one, which says what it does and whether it's **Running**, **Installing**, **Off**, **Failed**, or waiting for your approval. Click a card to open that module's own page and its settings. To install one your firm built, see [Install a private module](/help/topics/admin-module-private).

### Install a module
1. Open [Administrative > Modules and marketplace](/admin?tab=modules) and click a module under **Add to Togavsu**.
2. Read what it can see, change, and connect to. **Every permission and why** lists each one; untick an optional one to refuse it.
3. Click **Approve and install**.

You can leave the page or reload it. The install keeps going, and the card shows how far it is. Then open the module's page and fill in its settings.

A module that shows its work in another one brings that one along, and the page says so. Under **Optional extras** are modules that would add something. Everything works without them.

### Install several at once
Click **Install several at once**, untick any you don't want, and approve once. Togavsu installs them one after another. Modules for an outside phone or texting service start unticked.

### If a module won't install or start
- The marketplace isn't reachable: click **Check its address** on the tab. You can still install from a file.
- The card says **Failed**: open it and click **Try again**. **Technical details** has the error itself. For a module your firm built, check the private registry settings.
- The card says **Install not finished**: open it and click **Finish installing**.
- The package isn't signed by a trusted key: see **Trusted signing keys** under **Advanced**.

To update, connect, turn off, or remove a module, see [A module's own page](/help/topics/admin-module-page).

### Warnings, keys, and other advanced settings
Click **Advanced** at the bottom of the tab. The panels below are there.

### Let a module take over billing, trust, or the calendar
Under **Replaced domains** on [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced), pick the module beside the domain and click **Switch**. Pick **Core** and click **Switch** to hand it back. Only an enabled module that offers the whole domain can be picked.

### Marketplace alerts and reporting a module
Togavsu checks installed modules for alerts daily by default; **Module check frequency** on [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced) also offers hourly and weekly. New alerts go to the admins. An alert never switches a module off; you decide what to do. The check skips [private modules](/help/topics/admin-module-private). To report a marketplace module, open **Advanced** on its page, say what's wrong, and click **Send report**.

### Install and update modules from the API
An admin's API token with the scope `modules:write` can do what you can do on this tab. That includes approving anything a module asks for, even access the token itself doesn't have, and adding a signing key. The audit log names the token on each approval. Give that scope only to programs you trust as much as an admin, and revoke the token on [Administrative > Agents and API](/admin?tab=agents_api) if you lose track of it.

### Trust a signing key
**Trusted signing keys** on [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced) starts with Chariton Media's key. You can remove and restore it, and add other Ed25519 public keys by name. Keys the marketplace publishes are trusted without being listed when its address starts with https, or is a loopback address such as localhost. In a Docker install, localhost is the core's own container, not the computer it runs on.

### Change the order of module banners
Some modules show a banner above staff pages. Under **Staff banner order** on [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced), type the module ids in order and click **Save banner order**. Leave it empty to keep install order.

## A module's own page {#admin-module-page}
<!-- template: admin/modules.html | path: /admin/modules/{module_id}, /admin/modules/add | where: Administrative > Modules and marketplace > a module's card | roles: admin | keywords: module settings, module options, update a module, turn off, disable, enable, uninstall, remove, connect, disconnect, link modules, works with, permissions, technical details | summary: Change a module's settings, update it, connect it to another one, turn it off, or remove it. -->
Click a module's card on [Administrative > Modules and marketplace](/admin?tab=modules) to open its page.

### Change a module's settings
1. Change what you need. **Fine-tuning** has settings most firms never change.
2. Click **Save settings**.

A setting marked **Fill this in** has to have a value before that part of the module works. A saved password shows as saved, never the password itself; leave the box empty to keep it.

### Update a module
When a newer version is out, the tab says so. Click **Update it**, or **Update all**, read what's new in its permissions, and approve. If the update fails, the running version stays. To update from a file, use **Advanced** on the module's page.

### Turn a module off or remove it
On the module's page, **Turn off** switches it off and keeps its data until you click **Turn on**.

To remove it:
1. Open **Advanced** on the module's page.
2. Pick whether to keep or delete its records.
3. Type the word it shows, and click **Remove**.

Kept records stay locked in place in case you add the module again. Before Togavsu deletes any, it takes a fresh backup; if that fails, nothing is deleted. A module that has taken over time and billing, trust, or calendar can't be turned off or removed until you switch that domain back to Core.

### Connect two modules
When you approve modules that can work together, Togavsu connects them, and the approval page lists each pair first. **Works with** on a module's page shows its connections. **Disconnect** stops one, and **Connect** starts it again. A connection lets one module send data to the other.

## Install a private module {#admin-module-private}
<!-- where: Administrative > Modules and marketplace | roles: admin | keywords: private module, own module, custom module, build a module, sign a module, signing key, private registry, install from a file, developer, ghcr, docker image, sideload | summary: Build, sign, and install a module your own firm makes. -->
A private module is one your firm builds and signs for itself. It needs no marketplace account, no fee, and no approval from Chariton Media. A module can reach only the data and internet addresses you approve. Even so, install only modules from people you trust.

Togavsu doesn't send a private module's id to the marketplace, so it gets no marketplace alerts. That includes someone else's module you install from a file under a key you added. Install it from the marketplace instead to keep the alerts.

### Build and sign a private module
Do this on the computer where you build the module. You need Go 1.27 or later.
1. Run `go install github.com/CharitonMedia/togavsu/cmd/togavsu-module@main`. Go puts the tool in the `bin` folder that `go env GOPATH` names; add that folder to your PATH.
2. Build the module. Follow the [module kit guide](https://github.com/CharitonMedia/togavsu/blob/main/docs/modules/MODULE-KIT.md), or start from the [Matter Clock sample](https://github.com/CharitonMedia/togavsu/tree/main/examples/matter-clock).
3. Make a signing key with `openssl rand -base64 32 > signing.key`. Keep it off the Togavsu server and out of the module's repository, and keep a safe copy. Anyone who has it can sign modules your Togavsu trusts.
4. Push the module's program, a container image, to a registry your server can reach. Put its address and `sha256:` digest in `package/togavsu-module.yaml`.
5. Sign the package with `togavsu-module package -installable -dir package -key signing.key -out my-module.signed.json`.
6. Print the public key with `togavsu-module key -key signing.key`.

### Install or update a private module
1. Open [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced). Under **Trusted signing keys**, give the public key a name, paste all of it, and click **Add key**.
2. Under **Install from a file**, choose `my-module.signed.json` and click **Install**.
3. On the module's page, click **Approve and install**.

To update it, raise `version` in `package/togavsu-module.yaml` and sign it with the same key. Then open **Advanced** on the module's page, choose the new file, and click **Update**.

### If a private module's program won't download
Fill in **Private registry address**, **Private registry username**, and **Private registry password or token** on [Administrative > Modules and marketplace > Advanced](/admin?tab=modules&view=advanced). The address must match the one the image's address starts with; for Docker Hub, enter `docker.io`. Check that the login can read the image, then click **Try again** on the module's page. Togavsu holds one registry's login and sends it only to that registry.

## Reconnect a module {#admin-module-reconnect}
<!-- where: Administrative > Modules and marketplace | roles: admin | keywords: module paused, paused after a backup, reconnect, can't save, restart module, module not working, module stuck, read only module | summary: Get a module saving again after a backup or a restore left it paused. -->
While a backup runs, Togavsu asks each module that keeps files to pause its saving, and asks it to start again when the backup ends. If a module doesn't answer that second ask, its card shows **Failed** and says it stopped saving after a backup. Togavsu keeps asking it, and emails the admins after five tries.

### Reconnect a paused module
1. Open [Administrative > Modules and marketplace](/admin?tab=modules).
2. Open the module's card and click **Try again**. If it shows **Running**, open **Advanced** on its page and click **Reconnect**. It starts with its saved configuration and can save again.
3. Reload the page within a minute. The card shows **Running** once Togavsu reaches the module.

If it happens again after the next backup, the email to the admins names the reason the module gave. Send that to the module's author.

### If a module's pause warnings keep coming
If the pause warnings keep coming and you can take the module out of service, click **Turn off** on the module's page, then click **Turn on** after the stop succeeds. **Turn off** keeps the module's data and waits for its writes to finish. If Togavsu can't confirm that they finished, it leaves the module enabled. Try **Reconnect** and share the warning with the module's author.

A module that doesn't answer the first ask within 3 minutes doesn't show as failed. The backup copies its files as they are, and the admins get one email. That copy still restores, but Togavsu won't rely on it to delete the module's data.

### Reconnect a module after a restore
After a restore, a module that was disabled and enabled since the backup was taken has new logins, and the restored records name its old ones. The restore email says so for each such module. Check the restored files and version, then open its card on [Administrative > Modules and marketplace](/admin?tab=modules) and click **Try again**, or **Reconnect** under **Advanced**.

## Updates {#admin-updates}
<!-- tab: updates | path: /admin?tab=updates | where: Administrative > Updates | roles: admin | keywords: update window, pause, update now, history, upgrade, new version, install latest release, version, patch, update failed, roll back, downgrade | summary: See, start, schedule, or pause Togavsu's own updates. -->
A release install updates its core each night between 2 and 4 a.m. by default, in the firm's time zone from the Firm profile tab, or in UTC if that's blank. A source build never updates itself. Before an update runs, Togavsu checks its signature against the Togavsu release key and backs up the database. An update that isn't signed with that key is refused.

### Update Togavsu now
Click **Update now** on [Administrative > Updates](/admin?tab=updates). It installs the newest signed release right away, even outside the window or while updates are paused. Togavsu backs up first and is down for a minute or two while the new version starts, so tell staff. If you already have the newest release, nothing changes. Reload the page to see the result.

### Does an update disturb people?
Yes, for a minute or two. Pages say **Togavsu isn't answering right now**, and what you typed stays on the page until Togavsu is back. A normal update signs nobody out. Nobody gets a warning first, so do it when the office is quiet, or leave it to the nightly update.

### See which version you have and what changed
[Help & Training](/help) names the version on the **User guide** card. **Update history** on [Administrative > Updates](/admin?tab=updates) lists each update with the version before and after. What is new in a version isn't shown inside Togavsu; the release notes are with the release on GitHub.

### Change or pause the nightly update
On [Administrative > Updates](/admin?tab=updates), **Update window start** and **Update window end** move the window, and **Pause automatic updates** stops nightly updates until you turn it off. Click **Save changes**. An update that started inside the window finishes even if it runs past the end.

### If an update fails
**Update history** on [Administrative > Updates](/admin?tab=updates) lists every attempt with the version it came from, the one it went to, and why it stopped. The old version keeps running, and the admins get an email that says what happened to the database:
- If the new version never started, Togavsu undoes the update's database changes by itself. If it can't, it restores the backup from just before the update. Work saved after that backup is then on the Backups and logs tab, ready to [bring back](/help/topics/admin-backups).
- If the new version started and then failed, Togavsu leaves the database changes in place, because someone may have saved work in them. The email names the backup to restore if you decide to go back.

An older supervisor doesn't undo anything by itself. The email is the word on what was done.

### Start or read updates from the API
Tokens with the `updates:admin` scope start an update through `POST /api/v1/updates` and read the history through `GET /api/v1/updates`. People do the same on [Administrative > Updates](/admin?tab=updates).

## Backups and logs {#admin-backups}
<!-- tab: backups | path: /admin?tab=backups | where: Administrative > Backups and logs | roles: admin | keywords: nightly backup, retention, destinations, restore, log retention, carry-over, bring back, recover lost data, disaster recovery, move to a new server, passphrase, nas, offsite, undo a restore, download backup, lost work | summary: Make, copy, download, and restore backups, and bring back work saved after a restore. -->
A backup runs every night at 1:00 a.m. by default, in the firm's time zone from the Firm profile tab, and before every update. It holds the database, every module's data, and the files from every storage backend with backups on. Backups on this server are kept 30 days by default. Keep at least one destination off this computer; a dead disk takes every local backup with it.

### Make or download a backup
On [Administrative > Backups and logs](/admin?tab=backups), click **Back up now** and wait; it can take a few minutes for a big firm. Each row under **Backups** says how it was made, its size, and whether every copy was made. Click **Download** to get that backup as one file locked with the backup passphrase. Every download goes in the audit log.

### Change when backups run and how long they're kept
These are on [Administrative > Backups and logs](/admin?tab=backups), and a change needs no restart:
- **Nightly backup time**: 1:00 a.m.
- **Local backup retention**: 30 days. Copies at a destination follow that destination's own number.
- **Test restore day**: the 1st. Once a month Togavsu opens the newest backup in a temporary database and compares record counts. It doesn't touch live data.
- **Log retention**: 400 days for the supervisor's log folder, which also keeps the logs of containers an update replaced. Logs of running containers stay in Docker, under the server's own settings.

### Send copies of backups somewhere else
Every automatic backup is copied to each place under **Backup destinations** on [Administrative > Backups and logs](/admin?tab=backups).
1. Under **Add a destination**, pick a kind: **Network folder**, **Folder on this server**, **S3 storage**, or **SFTP server**.
2. Give it a name and how many days to keep copies.
3. Fill in the boxes for that kind and leave the rest blank. A folder path is one the server can reach, such as a network share mounted on it.
4. Click **Add destination**. Togavsu tests it right away. **Test** checks it again later.

If a copy fails, the backup's row says **Not every copy was made** and why.

### Take all of your data with you
Togavsu has no button that exports everything. This is what an admin can take out:

- A backup from **Back up now**, then **Download**, on [Administrative > Backups and logs](/admin?tab=backups). It holds everything, but only Togavsu can read it, with your backup passphrase.
- CSV files of the [billing reports](/billing/reports/ar-aging), [trust balances](/trust/balances), and each matter's trust ledger, for Excel.
- Each invoice as a PDF, and each file from its matter. The Documents and templates module downloads a matter's files as a zip.
- Everything else, such as contacts, matters, notes, and time, through the [API](/help/topics/admin-agents_api). Someone who writes scripts can do that with a token.

Do it while Togavsu still runs, and check that the files open.

### Get one file back from a backup
A restore puts everything back to that night. It can't bring back one file. Look for the file first: **Trash** in the matter's files keeps what was deleted, and a file's own page keeps its older versions. If it's in neither, restore the backup on a second computer, never over the live one, and copy the file from there.

### The backup passphrase
You set the backup passphrase at first run. A restore needs it, on this server or a new one, so keep it somewhere outside Togavsu. **Backup passphrase** on [Administrative > Backups and logs](/admin?tab=backups) is stored encrypted and never shown. Each backup also carries, sealed with the passphrase, the key that opens saved secrets such as mail passwords, AI keys, storage logins, and two-factor secrets. Anyone holding a backup and its passphrase can read everything in it.

### Restore a backup
A restore replaces everything in Togavsu with the backup.
1. Open [Administrative > Backups and logs](/admin?tab=backups) and go to **Restore a backup**.
2. Pick a backup on this server, or choose a downloaded `.tgbk` file, not both.
3. Enter the backup passphrase.
4. Set the minutes to warn people. Everyone signed in sees a countdown and staff see your reason. It starts at 10; use 0 only in an emergency.
5. Tick the box and click **Restore**.

Togavsu makes a safety backup of the current state first, then shows a maintenance screen until it's done. **Call off the restore** stops one that's still counting down. **Past restores** shows how each went and any secrets to enter again, which happens with backups made before Togavsu carried its key. Work saved after the backup is kept in a list; see "Bring back work saved after a restore."

### Bring back work saved after a restore
**Work saved after a restore** on [Administrative > Backups and logs](/admin?tab=backups) lists records staff saved after the backup that a restore, or an undone update, went back to. They're grouped by matter.
- **Bring back** puts one record back, with any others it needs. **Bring back all** puts back every record that's ready.
- **Leave out** marks one you don't want. **Undo leave out** reverses that.
- **Bring back anyway** is for a record that changed again after the restore. It writes over the newer change.
- **Waiting for an update** means this version has no place for the record yet.

Togavsu stops for a moment while records go in and everyone is cut off briefly, so tell staff first. A saved password sealed with an older key can't come back; enter it again. The list stays until you click **Delete this list**. After that, the safety backup still holds the work until it's old enough to be removed.

### If backups or restores don't work
[Administrative > Backups and logs](/admin?tab=backups) needs Togavsu's supervisor. If the page says the supervisor didn't answer, try again in a minute, then check on the server that the supervisor container is running. If a restore loses its connection, check **Past restores** before you try again, because it may have gone through. After a core-only update, an older supervisor can restore only at once: set the warning to 0, or update the supervisor first.

### Run backups from the API
Tokens with the `backups:admin` scope do everything on [Administrative > Backups and logs](/admin?tab=backups) through `/api/v1/backups`, `/api/v1/backup-destinations`, `/api/v1/backup-uploads`, `/api/v1/restores`, and `/api/v1/carryovers`.

## Agents and API {#admin-agents_api}
<!-- tab: agents_api | path: /admin?tab=agents_api | where: Administrative > Agents and API | roles: admin | keywords: api tokens, scopes, webhooks, llms.txt, api key, access token, mcp, integration, zapier, connect an agent, automation, bearer token, scope denied | summary: Issue and revoke API tokens, and set limits for agents and webhooks. -->
Programs and AI agents reach Togavsu with an API token. The **API tokens** table shows each token's name, the user it acts as, its scopes, and whether it's active or revoked. A module gets its own token when it's installed.

### Issue an API token
1. Open [Administrative > Agents and API](/admin?tab=agents_api) and go to **Issue a token**.
2. Give it a name and pick the user it acts as. The list shows only the scopes that user's token can have.
3. Tick only the scopes the work needs. **Select all** ticks everything on the list, and **Clear all** starts over.
4. Click **Issue token**.
5. Copy the token now. It shows once, at the top of the page, and Togavsu can't show it again.

If something is missing, the form says what and keeps what you entered.

A token works inside its user's role, with only its scopes. A scope that goes past your role or the user's is refused, and so is a token for a deactivated user. A token with every scope can do nearly everything its user can, so keep it as safe as their password.

### Revoke an API token
Click **Revoke** beside the token on [Administrative > Agents and API](/admin?tab=agents_api). It stops on its next request and can't be turned back on; issue a new one if you need it. Deactivating a user stops that user's tokens too.

### Let an AI program outside Togavsu read this guide
Your bots in Pasu read it already. An outside agent has two ways:

- Over the API: issue a token with the scope `help:read`, and point the agent to `/api/v1/help/topics/start` on your address. That page leads to all the others, one Markdown page each. `/api/v1/help/answers?q=` finds the sections for a question in plain words.
- As files: on [Help & Training](/help), download **User guide for AI agents (OKF)** and give the agent the folder. It begins with `index.md`. Download it again after an update, because the guide changes with Togavsu.

Both have your modules' pages and your firm's own help in them, but nothing about a client or a matter.

### Webhook tries and llms.txt
On [Administrative > Agents and API](/admin?tab=agents_api), **Webhook attempts** is 8 tries, spread over the 24 hours in **Webhook retry window**. `/llms.txt` tells AI agents what this Togavsu is. **Show firm name on llms.txt** is on, and you can add a paragraph about the firm. Keep client and matter details out of it, because anyone can read it.

## Migration import {#admin-migration}
<!-- tab: migration | path: /admin?tab=migration | where: Administrative > Migration import | roles: admin | keywords: opening invoices, balance forward, CSV import, external_ref, switch from clio, switch from mycase, import old balances, outstanding balance, starting balance, data import, move from another system | summary: Bring open client balances over from your old system. -->
Use this tab to bring open invoice balances over from your old system. Each comes in as a sent invoice with one Balance forward line, and keeps its old number, outside the normal sequence. It doesn't import matters, contacts, time, or files.

### Before you import opening balances
Set **Starting invoice number** on [Administrative > Time and billing](/admin?tab=time_billing) first. An imported number at or above it is refused. While it's 0, the cutoff is the lowest normal invoice number already in Togavsu. With no normal invoices yet, every import is refused until you set it. The matter has to be in Togavsu already, with a client on it.

### Enter one opening invoice
1. Open [Administrative > Migration import](/admin?tab=migration) and go to **Opening invoices**.
2. Pick the matter, and enter the old invoice number, the invoice date, and the amount due.
3. Add the rest if you have it: due date, amount already paid, a message, the old invoice's file, and a reference from your old system.
4. Click **Import opening invoice**.

If you attach the old invoice's file, the client sees it in the portal. A contact email has to belong to a client on the matter.

### Import opening balances from a CSV file
1. On [Administrative > Migration import](/admin?tab=migration), go to **CSV upload**. The panel lists the column names.
2. Choose the file and click **Upload CSV**. The **Preview** shows every row as OK or with the reason it's refused. Nothing is written yet.
3. Fix refused rows and upload again until every row is OK.
4. Tick **Commit after preview**, choose the same file, and click **Upload CSV**.

The whole file goes in at once or not at all. A row whose `external_ref` was imported before is skipped, so the same file doesn't import twice.

## System {#admin-system}
<!-- tab: system | path: /admin?tab=system | where: Administrative > System | roles: admin | keywords: seat count, audit log, problem reports, who changed this, history, activity log, track changes, bug report, who deleted, compliance | summary: Read the audit log, problem reports, and the seat count. -->
This tab holds the active seat count, the problem reports users sent with **Report a problem**, and the audit log. Each problem report shows when it was sent, the page, and the message. It's also emailed to the recipients set on the Notifications and mail tab.

### Find out who changed something
The **Audit log** on [Administrative > System](/admin?tab=system) lists every change, newest first, with who made it, the record, the field, and its old and new value.
1. Pick a **Person or module**, or enter a **Record type**, a **Record id**, or dates. The id is the last part of a record's page address.
2. Click **Filter**. Click **Older** or **Newer** to move through the pages.

Dates are days in the firm's time zone, and the **To** day is included. Modules' API calls are hidden unless you tick **Show module calls**. The filters stay in the address, so you can bookmark a view. Agents and scripts read it at `/api/v1/audit-log`.

# Help and Training

## Help & Training {#help-center}
<!-- template: dashboard/help.html | path: /help | where: System > Help & Training, or Header > Help | roles: admin, attorney, staff, accountant | keywords: guide, pdf, getting started, firm help, manual, instructions, tutorial, how do i, documentation, learn togavsu, search help | summary: Open the user guide, the getting-started tutorials, and your firm's own help. -->
Open this page from System > Help & Training. **User guide** opens the guide in a new tab, and **User guide (PDF)** gives the same guide to print. **Start here** is one page that leads to all the others. **User guide for AI agents (OKF)** is the same guide with your modules' pages and your firm's own help, as a zip for an AI program outside Togavsu. Its first file tells the program where to start. Each role has its own getting-started tutorial.

Type a screen name or words on the screen in the search box to find a topic. Your firm's own help shows below the guides, then help from modules, then every topic in the guide. Clients can't open this page.

You can also ask your Personal Assistant in Pasu, or [AI Chat](/help/topics/pasu-chat). Both answer from this guide.

**Customize** moves or hides the panels; see the [Matter screen](/help/topics/practice-matter) topic for setups. An admin adds the firm's own help on [Administrative > Help](/admin?tab=help).

## Guide topic {#help-topic}
<!-- template: dashboard/help_topic.html | path: /help/topics/{topic_id} | where: Any screen > ? icon | roles: admin, attorney, staff, accountant | keywords: topic, help page, question mark, explain this screen, what is this page | summary: Read the guide's page about the screen you're on. -->
Click the **?** icon on any screen to open the guide's topic for it. The topic explains the screen and says where to find it. **Open this screen** goes to the screen, and **In the full guide** shows the same topic in the whole guide. **Back to Help & Training** goes to the list of topics. **Customize** moves or hides the topic and its links.

## Sign in {#sign-in}
<!-- path: /login, /setup, /logout | where: Before sign-in | roles: admin, attorney, staff, accountant | keywords: password, two-factor, first-run setup, forgot password, can't log in, login, log out, locked out, account is locked, reset password, recovery code, lost phone, authenticator, new phone, 2fa code | summary: Sign in, reset a forgotten password, use two-factor, or set up a new install. -->
Enter your email and password and click **Sign in**. If two-factor is on for you, enter the six-digit code from your authenticator app next. Two-factor is optional unless an admin requires it for one of your roles. To sign out, open the menu with your name or initials at the top right and click **Sign out**.

### Reset a forgotten password
1. On the sign-in page, click **Forgot your password?**
2. Enter your email and click **Send reset link**.
3. Open the link in the email and choose a new password of at least 12 characters.

The page says the same thing whether or not the email has an account. If no mail comes, ask an admin: system mail may not be set up. The link works once and only for a short time, 15 minutes by default. Setting a new password signs you out everywhere else.

### If your account is locked
After 5 failed sign-ins, the sign-in page says the account is locked. It unlocks by itself after 15 minutes. An admin can change both numbers on [Administrative > Security](/admin?tab=security), or [unlock your account](/help/topics/admin-user) right away. If your account was deactivated, sign-in says the email or password is wrong; ask an admin.

### If you lost your phone or authenticator app
At the code step of sign-in, tick **This is a recovery code** and enter one of the recovery codes you saved when you turned two-factor on. Each works once. Then set up two-factor again on [My profile](/me/profile). With no code left, ask an admin to [turn two-factor off for you](/help/topics/admin-user).

### Set up a new install
A new install opens first-run setup at /setup, which asks for a setup code. Run `docker compose exec core /usr/local/bin/core setup-link` on the install computer to print the setup link with the code filled in. The code also shows in `docker compose logs core`. For a fresh code, run `docker compose exec core /usr/local/bin/core setup-code`. The code changes each time the core starts while setup is open, and after five wrong guesses.

Then name the firm, pick its time zone, and create the first admin. Write down the backup passphrase you choose here. No backup can be restored without it.
