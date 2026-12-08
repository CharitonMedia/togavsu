# Getting started

Every staff screen has the sidebar on the left and the header across the top. Click the **?** next to a page's title to open that page's topic in this guide.

## Getting started as an admin {#tutorial-admin}
<!-- tutorial: admin | where: Help & Training > Getting started > Admin | path: /help/topics/tutorial-admin | keywords: first run, setup, two-factor, admin tabs -->
1. Open the setup link the installer printed. Until setup is done, every page sends you to /setup, and the link fills in the setup code for you. If you lost the link, run `docker compose exec core /usr/local/bin/core setup-link` to print it again. The code also shows in `docker compose logs core`, and `docker compose exec core /usr/local/bin/core setup-code` makes a new one. A restart of the core or five wrong guesses replaces the code. Always use the newest one. Letter case, spaces, and hyphens don't matter.
2. Fill in the setup form: the firm name and time zone, then your name, email, and a password of at least 12 characters. The last box is the backup passphrase, also 12 characters or more. Write it down and keep it off this computer. No backup can be restored without it.
3. Click **Continue**. Setup then offers two-factor. To turn it on, scan the QR code with an authenticator app. Type the six-digit code it shows and click **Turn on two-factor**. Togavsu shows your recovery codes once and signs you in. Save the codes before you leave that page; each one gets you in once if you lose your phone. To skip it for now, click **Skip two-factor and sign in**. It stays optional for every role until an admin requires it under Administrative > Security.
4. If you skipped two-factor, sign in at /login with your email and password.
5. You land on Home, which shows the admin role's default widgets. Click a widget's title to open the full page behind it.
6. Open Administrative > Firm profile. Check the firm name and time zone you typed at setup. Fill in the short name that shows at the top of the sidebar, plus the address and phone.
7. Add each attorney, staff member, and accountant on Administrative > Users and roles. Each one needs a starting password of 12 characters or more. Two-factor is optional for them unless you require it for their role.
8. Enter the SMTP settings on Administrative > Notifications and mail. Until you do, Togavsu can't email trust flags, reminders, invoices, or problem reports.
9. Set the layout each role starts with on Administrative > Home screen.
10. Go through the rest of the tabs under Administrative, from Firm profile down to System. Change what you need on a tab, then click **Save changes** at the bottom. A change takes effect on the next request, with no restart.

## Getting started as an attorney {#tutorial-attorney}
<!-- tutorial: attorney | where: Help & Training > Getting started > Attorney | path: /help/topics/tutorial-attorney | keywords: first day, approve invoices, trust withdrawals, conflicts -->
1. Your admin creates your account. Sign in at /login. Two-factor is optional unless your admin requires it for your role. To turn it on yourself, open My profile from the user chip in the header.
2. Home starts with your time today and this week, the running timer, unbilled time, your open matters, upcoming deadlines, today's calendar, trust alerts, and pending conflict checks. To change that, click **Edit layout**; the [Home screen](/help/topics/home) topic covers each control. **Save as** keeps a layout under a name.
3. Find a matter with the header search box (Ctrl-K) or sidebar > Matters. The matter screen opens on its Overview tab; the other tabs hold the people, notes, documents, time and billing, trust, calendar, conflict checks, and timeline. **New document** at the top opens the matter's files.
4. Click **Timers** in the header to start a timer. When you finish, click **Stop and save** on it, then **Save time entry**. For time you didn't clock, use **New** > Log time.
5. On a new matter, open the Conflicts tab and click **Run conflict check**. For each hit, pick clear, escalate, or no-go and click **Record decision**. Only an attorney can record a decision or read the reasons.
6. No-go can't be undone. Togavsu emails the client a conflict notice and locks the client's portal account. If the client paid a consultation fee by card through LawPay, it's refunded. The intake details get wiped.
7. Money > Billing / Generate drafts invoices from unbilled time. Open a draft under Money > Invoices and click **Approve**. Then click **Send by email**, or **Mark sent (download)** to deliver it yourself.
8. Trust work is under Money > Trust. Staff can post deposits. Every other ledger entry, reversals included, takes an attorney or admin. To clear a trust flag, type a note on the flag's page and click **Resolve flag**.

## Getting started as staff {#tutorial-staff}
<!-- tutorial: staff | where: Help & Training > Getting started > Staff | path: /help/topics/tutorial-staff | keywords: first day, contacts, deadlines, time entry -->
1. Your admin creates your account. Sign in at /login. Two-factor is optional unless your admin requires it for your role.
2. Home starts with your time, the running timer, unbilled time, your open matters, upcoming deadlines, today's calendar, pending conflict checks, and recent activity.
3. **New** in the header opens New person and New matter. Search finds people by name, email, or phone, and matters by name, number, or case number.
4. Sidebar > Calendar has day, week, and month views. Deadline reminders reach you by email and in the bell in the header.
5. Record time and expenses on Money > Time Entries. You can draft invoices and record payments. Approving an invoice, or posting any trust entry other than a deposit, takes an attorney or admin. Only an attorney can record a conflict decision.

## Getting started as an accountant {#tutorial-accountant}
<!-- tutorial: accountant | where: Help & Training > Getting started > Accountant | path: /help/topics/tutorial-accountant | keywords: read only, reports, reconciliation -->
1. Your admin creates your account. Sign in at /login. Two-factor is optional unless your admin requires it for your role.
2. Home shows unbilled time, AR aging, trust alerts, and replenishment requests.
3. You can read Money > Invoices, Money > Payments, and the trust pages, but you can't change them.
4. Billing / Generate isn't in your sidebar. Open Money > Invoices and click the Reports tab above it for unbilled time, time by user, AR aging, payments received, and write-offs. Each report has **Export CSV**.
5. The Balances and Reconciliation tabs above the trust pages each have **Download CSV**. Reconciliation lists each statement balance next to the ledger total, the sum of client balances, and the difference.
