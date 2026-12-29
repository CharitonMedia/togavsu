# Getting started

Every staff screen has the sidebar on the left and the header across the top. Click the **?** next to a page's title to open that page's topic in this guide.

## Getting started as an admin {#tutorial-admin}
<!-- tutorial: admin | where: Help & Training > Getting started > Admin | path: /help/topics/tutorial-admin | roles: admin, attorney, staff, accountant | keywords: first run, setup, two-factor, admin tabs, install, new firm, setup link, setup code, first login, administrator, backup passphrase, onboarding, checklist | summary: The first things an administrator does, from the setup link to adding staff and checking the settings. -->
### First-run setup, step by step
1. Open the setup link the installer printed. Until setup is done, every page sends you to /setup, and the link fills in the setup code for you.
2. Fill in the firm name and time zone, then your name, email, and a password of at least 12 characters.
3. Type a **Backup passphrase**, also 12 characters or more. Write it down and keep it off this computer. No backup can be restored without it.
4. Click **Continue**. Setup then offers two-factor. To turn it on, scan the QR code with an authenticator app, type the six-digit code it shows, and click **Turn on two-factor**. Togavsu shows your recovery codes once and signs you in. Save the codes before you leave that page; each one gets you in once if you lose your phone.
5. To leave two-factor off for now, click **Skip two-factor and sign in**, then sign in at /login with your email and password. It stays optional for every role until an admin requires it under [Administrative > Security](/admin?tab=security).

You land on Home, which starts with the admin role's widgets.

### If you lost the setup link or the setup code is refused
Run these on the computer that runs Togavsu, in the Togavsu folder:

- `docker compose exec core /usr/local/bin/core setup-link` prints the setup link again.
- `docker compose exec core /usr/local/bin/core setup-code` makes a new code.
- `docker compose logs core` also shows the code.

A restart of the core or five wrong guesses replaces the code, so always use the newest one. Letter case, spaces, and hyphens don't matter. Once setup is finished, /setup sends you to the sign-in page.

### What an admin sets up after the first sign-in
1. Open [Administrative > Firm profile](/admin?tab=firm_profile). Check the firm name and time zone you typed at setup. Fill in **Short name**, which shows at the top of the sidebar, plus the address and phone.
2. Add each attorney, staff member, and accountant on [Administrative > Users and roles](/admin?tab=users_roles). Each one needs a starting password of 12 characters or more. [Who can do what](/help/topics/roles) says what each role gets.
3. Enter the mail server on [Administrative > Notifications and mail](/admin?tab=notifications_mail). Until you do, Togavsu can't email trust flags, reminders, invoices, password resets, or problem reports.
4. Add the firm's [practice areas](/practice/areas). Nobody can open a matter until there is at least one.
5. Set the layout each role starts with on [Administrative > Home screen](/admin?tab=home_screen).
6. Go through the rest of the tabs under Administrative. Change what you need on a tab, then click **Save changes** at the bottom. A change takes effect on the next request, with no restart.

### If staff computers show Not secure
When Togavsu runs on a private name such as desk, an IP address, or localhost, or is set to use its own certificate, each staff computer has to trust its local certificate once. [Trust the local certificate](/help/topics/trust-local-certificate) has the steps.

## Trust the local certificate {#trust-local-certificate}
<!-- where: Every staff computer > browser address bar | roles: admin, attorney, staff, accountant | keywords: not secure, certificate, https warning, local certificate, private name, trusted root, caddy local authority, fingerprint, your connection is not private, ssl, privacy error, firefox | summary: How to stop the browser's Not secure warning when Togavsu runs on a private name, an IP address, or localhost. -->
### Why the browser says Not secure
When Togavsu runs on a public domain it gets a public certificate, and browsers trust it with no help. On a private name such as desk, an IP address, or localhost, Togavsu issues its certificate itself, and each computer has to trust it once. It does the same on a public domain when the admin set it to use its own certificate (`TOGAVSU_TLS=internal` in the install's .env file, or set in the shell that starts Togavsu). Until a computer trusts the certificate, its browser shows Not secure.

The certificate lasts ten years. Trust it again only if Togavsu is reinstalled with new data.

### Get the certificate's fingerprint
Do this first, on the computer that runs Togavsu. A staff computer downloads the certificate over plain HTTP, so the trust script accepts it only when its fingerprint matches the one you read here.

- On Linux or a Mac, run `sh deploy/trust/trust-local-certificate.sh` in the Togavsu folder, the way Togavsu was started: without sudo if it was started without it. The script asks for sudo itself when it adds the certificate. Copy the SHA-256 fingerprint it prints.
- On Windows, the admin follows step 6 of the install guide, which gives the same fingerprint.

### Trust the certificate on a Windows computer
1. Copy trust-local-certificate.ps1 from deploy\trust in the Togavsu folder to the staff computer.
2. Open PowerShell as administrator and run `powershell -ExecutionPolicy Bypass -File trust-local-certificate.ps1 -Address desk -Fingerprint <SHA-256 fingerprint>`, with the address staff type in place of desk.
3. If Togavsu publishes HTTP on a port other than 80, add `-HttpPort` and the port.
4. Close and reopen the browser.

If the fingerprint doesn't match, nothing changes. Read it again on the computer that runs Togavsu.

### Trust the certificate on a Mac or Linux computer
1. Copy trust-local-certificate.sh from deploy/trust in the Togavsu folder to the staff computer.
2. Open Terminal and run `sudo sh trust-local-certificate.sh desk <SHA-256 fingerprint>`, with the address staff type in place of desk. If Togavsu publishes HTTP on a port other than 80, add the port at the end.
3. On a Mac, macOS can ask for an administrator password in a window; allow it.
4. Close and reopen the browser.

If the fingerprint doesn't match, nothing changes.

### If Firefox or Chrome on Linux still says Not secure
Firefox on Windows and Mac uses the computer's list of certificates when Settings > Privacy & Security > Certificates > "Allow Firefox to automatically trust third-party root certificates you install" is ticked. Tick it if Firefox still warns.

Firefox on Linux, and sometimes Chrome on Linux, keep a list of their own. Ask the admin: Certificates in the install guide has the steps for adding the certificate by hand.

### If the Togavsu folder has no trust script
The nightly update replaces only the core, so an older install can show this topic before its own files have the script. If the Togavsu folder has no deploy\trust folder, the admin brings the install files up to date with the steps under Certificates in the install guide.

## Getting started as an attorney {#tutorial-attorney}
<!-- tutorial: attorney | where: Help & Training > Getting started > Attorney | path: /help/topics/tutorial-attorney | roles: admin, attorney, staff, accountant | keywords: first day, approve invoices, trust withdrawals, conflicts, new attorney, lawyer, basics, how do I start, orientation | summary: An attorney's first day in Togavsu, from signing in to matters, time, conflicts, invoices, and trust. -->
### An attorney's first sign-in and Home screen
1. Your admin creates your account and gives you a starting password. Sign in at /login.
2. Open [My profile](/me/profile) from the user chip in the header. Change the starting password there. Two-factor is optional unless your admin requires it for your role; turn it on yourself on the same page.
3. Home starts with your time today and this week, the running timer, unbilled time, your open matters, upcoming deadlines, today's calendar, trust alerts, and pending conflict checks. To change that, click **Edit layout**; the [Home screen](/help/topics/home) topic covers each control.
4. Set your reminder days, text size, and light or dark on [My settings](/me/settings).

### An attorney's everyday work
1. Find a matter with the header search box (Ctrl-K) or sidebar > Matters. The [matter screen](/help/topics/practice-matter) opens on its Overview tab; the other tabs hold the people, notes, documents, time and billing, trust, calendar, conflict checks, and timeline.
2. Click **Timers** in the header to start a timer. When you finish, click **Stop and save** on it, then **Save time entry**. For time you didn't clock, use **New** > **Log time**.
3. To bill, open [Money > Billing / Generate](/billing) and draft invoices from unbilled time. Open a draft under [Money > Invoices](/billing/invoices) and click **Approve**. Then click **Send by email**, or **Mark sent (download)** to deliver it yourself.
4. Trust work is under Money > Trust. Attorneys, staff, and admins post every kind of ledger entry, reversals included. To clear a trust flag, type a note on the flag's page and click **Resolve flag**.

[How do I...](/help/topics/common-jobs) has the steps for jobs that cross screens.

### Check a new matter for conflicts
1. On the matter screen, open the Conflicts tab and click **Run conflict check**.
2. For each hit, pick **Clear**, **Escalate**, or **No-go**, and click **Record decision**.

Be careful with **No-go**. It can't be undone. Togavsu emails the client a conflict notice and locks the client's portal account. If the client paid a consultation fee by card through LawPay, it's refunded. The intake details get wiped.

## Getting started as staff {#tutorial-staff}
<!-- tutorial: staff | where: Help & Training > Getting started > Staff | path: /help/topics/tutorial-staff | roles: admin, attorney, staff, accountant | keywords: first day, contacts, deadlines, time entry, paralegal, legal assistant, secretary, new hire, basics, orientation | summary: A staff member's first day in Togavsu, from signing in to contacts, deadlines, time, and billing. -->
### A staff member's first sign-in
1. Your admin creates your account and gives you a starting password. Sign in at /login, then change that password on [My profile](/me/profile). Two-factor is optional unless your admin requires it for your role.
2. Home starts with your time, the running timer, unbilled time, your open matters, upcoming deadlines, today's calendar, pending conflict checks, and recent activity. Click **Edit layout** to change it.

### What staff do day to day
1. **New** in the header opens **New matter**, **New person**, and **Log time**. The search box beside it finds people by name, email, or phone, and matters by name, number, or case number.
2. Sidebar > [Calendar](/calendar) has day, week, and month views. Reminders for deadlines you're responsible for reach you by email and in the bell in the header.
3. Record time and expenses on [Money > Time Entries](/billing/time).
4. Staff can do the same case, billing, and trust work as an attorney: draft, approve, and send invoices, record payments, post trust entries, and record conflict decisions. Only an admin changes settings and users. See [Who can do what](/help/topics/roles).
5. Files that Doc Tender couldn't name or place wait under Documents > [Doc Tender](/doc-tender/review).

## Getting started as an accountant {#tutorial-accountant}
<!-- tutorial: accountant | where: Help & Training > Getting started > Accountant | path: /help/topics/tutorial-accountant | roles: admin, attorney, staff, accountant | keywords: read only, reports, reconciliation, bookkeeper, cpa, books, export csv, first day, bank statement import | summary: What an accountant can open in Togavsu, where the reports and CSV files are, and the bank statement work they can do. -->
### An accountant's first sign-in
1. Your admin creates your account and gives you a starting password. Sign in at /login, then change that password on [My profile](/me/profile). Two-factor is optional unless your admin requires it for your role.
2. Home shows unbilled time, AR aging, trust alerts, and replenishment requests.
3. Your sidebar has Home, Invoices, Payments, the three Trust pages, and Help & Training. Matters, contacts, the calendar, notes, time entries, and Pasu aren't open to an accountant.

### Find invoices, payments, and billing reports as an accountant
You can read [Money > Invoices](/billing/invoices) and [Money > Payments](/billing/payments), but you can't change them.

**Billing / Generate** isn't in your sidebar. Open Money > Invoices and click the **Reports** tab above it for unbilled time, time by user, AR aging, payments received, and write-offs. Each report has **Export CSV**. The tabs for Time Entries, Expenses, and Billing / Generate also show there, but they refuse an accountant.

### Trust pages and bank statements for an accountant
You can read every trust page. You can't post, reverse, or reconcile. **Download CSV** is on the Balances and Reconciliation tabs.

You can do the bank statement work: on [Money > Trust > Bank statements](/trust/bank), import a statement and match its lines to ledger entries. A bank line with no ledger entry needs an attorney, staff member, or admin to post one.

Signing off a reconciliation is for attorneys, staff, and admins, unless an admin adds accountant to **Who can sign reconciliations** on [Administrative > Trust](/admin?tab=trust).
