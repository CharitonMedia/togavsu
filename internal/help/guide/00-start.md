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
8. If Togavsu runs on a private name such as desk, an IP address, or localhost, or is set to use its own certificate, have each computer staff use trust its local certificate, or the browser keeps showing Not secure. [Trust the local certificate](/help/topics/trust-local-certificate) has the steps.
9. Enter the SMTP settings on Administrative > Notifications and mail. Until you do, Togavsu can't email trust flags, reminders, invoices, or problem reports.
10. Set the layout each role starts with on Administrative > Home screen.
11. Go through the rest of the tabs under Administrative, from Firm profile down to System. Change what you need on a tab, then click **Save changes** at the bottom. A change takes effect on the next request, with no restart.

## Trust the local certificate {#trust-local-certificate}
<!-- where: Every staff computer > browser address bar | keywords: not secure, certificate, https warning, local certificate, private name, trusted root, caddy local authority, fingerprint -->
When Togavsu runs on a public domain it gets a public certificate, and browsers trust it with no help. On a private name such as desk, an IP address, or localhost, Togavsu issues its certificate itself, and each computer has to trust it once. It does the same on a public domain when the admin set it to use its own certificate (`TOGAVSU_TLS=internal` in the install's .env file, or set in the shell that starts Togavsu). Until it does, the browser shows Not secure.

The certificate lasts ten years. Trust it again only if Togavsu is reinstalled with new data.

### With the script

The install folder has a script for Windows and one for Mac and Linux in deploy\trust. A staff computer downloads the certificate over plain HTTP, so the script trusts it only when it is exactly one certificate and its fingerprint matches the one printed on the computer that runs Togavsu.

1. On the computer that runs Togavsu, open PowerShell as administrator in the Togavsu folder and run `powershell -ExecutionPolicy Bypass -File deploy\trust\trust-local-certificate.ps1`. On Linux, run `sh deploy/trust/trust-local-certificate.sh` in the Togavsu folder, the way Togavsu was started: without sudo if it was started without it. The script asks for sudo itself when it adds the certificate. Copy the SHA-256 fingerprint and the SHA-1 thumbprint it prints.
2. Copy the script to each staff computer. On Windows, open PowerShell as administrator and run `powershell -ExecutionPolicy Bypass -File trust-local-certificate.ps1 -Address desk -Fingerprint <SHA-256 fingerprint>`, with the address staff type in place of desk. On a Mac or Linux, open Terminal and run `sudo sh trust-local-certificate.sh desk <SHA-256 fingerprint>`. On a Mac, macOS can ask for an administrator password in a window; allow it. If the fingerprint doesn't match, nothing changes.
3. Close and reopen the browser.

Firefox on Windows and Mac uses the computer's list when Settings > Privacy & Security > Certificates > **Allow Firefox to automatically trust third-party root certificates you install** is ticked; tick it if Firefox still warns. Firefox on Linux, and sometimes Chrome on Linux, keep a list of their own; see By hand.

### Copying the certificate out

By hand and an older install need the certificate as a file. On the computer that runs Togavsu, in the Togavsu folder, the admin deletes any togavsu-local-root.crt left there from before, then copies it out in two steps. The first prints the mode Togavsu uses and, only when that is internal, sets the root aside inside the running Caddy: `docker compose exec -T caddy sh -c 'rm -f /tmp/togavsu-local-root.crt && . /etc/caddy/tls-mode.sh && echo $TOGAVSU_TLS && test $TOGAVSU_TLS = internal && cp /data/caddy/pki/authorities/local/root.crt /tmp/togavsu-local-root.crt'`. The second is `docker compose cp caddy:/tmp/togavsu-local-root.crt ./togavsu-local-root.crt`. If the first prints public, stop: the old certificate left behind must not be handed out. If either command fails, stop and don't use any file. Read both of the file's values there: on Windows, `certutil -dump togavsu-local-root.crt` prints the thumbprint as Cert Hash(sha1) and the fingerprint as Cert Hash(sha256); on a Mac or Linux, `openssl x509 -in togavsu-local-root.crt -noout -fingerprint -sha1` prints the thumbprint, and the same with `-sha256` prints the fingerprint.

The nightly update replaces only the core, so an older install can show this topic before its own files have the script. If the Togavsu folder has no deploy\trust folder, the admin brings the install files up to date with the steps under Certificates in the install guide. Until then, copy the certificate out as above and follow By hand on each staff computer.

### By hand

Only for a computer that can't run the script, an older install, or a browser with its own list. Use only a file the admin copied out as above and carried over on a USB drive or a shared folder only the admin can write to, or the checked file the Linux script saved on this computer when it had no tool for the computer's list (it prints where). Never trust a file downloaded over the network this way: only the script checks a download safely. Get the SHA-1 thumbprint and SHA-256 fingerprint from the admin first.

1. On Windows, double-click the file, open **Details**, and check that **Thumbprint** matches the SHA-1 thumbprint. If it doesn't, stop. Otherwise go back to **General** and click **Install Certificate**. Pick **Local Machine**, then **Place all certificates in the following store**, then **Browse**, and pick **Trusted Root Certification Authorities**. Click **Next**, then **Finish**.
2. On a Mac, double-click the file and add it to the System keychain. In Keychain Access, double-click Caddy Local Authority and check that the SHA-256 fingerprint matches. If it doesn't, delete it. Otherwise open **Trust** and set **When using this certificate** to **Always Trust**.
3. In Firefox on Linux, and in Chrome on Linux if it still warns, check the SHA-256 fingerprint, then import the file as an authority trusted for websites: in Firefox under Settings > Privacy & Security > Certificates > **View Certificates** > Authorities > **Import**, and in Chrome under Settings > Privacy and security > Security > **Manage certificates**.
4. Close and reopen the browser.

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
