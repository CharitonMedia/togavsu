# Administrative

The admin page lives at /admin (System > Administrative, admins only). It is organized in tabs. Every setting shows its current value, its default and a **Reset to default** button. A change applies on the next request with no restart and is written to the audit log with the old and new values.

## Firm profile {#admin-firm_profile}
<!-- tab: firm_profile | path: /admin?tab=firm_profile | where: Administrative > Firm profile | keywords: firm name, short name, logo, time zone, matter number format -->
Firm name, short name, address, phone, email, website, logo, time zone and the matter number format and prefix (default YYYY-NNNN).

## Users and roles {#admin-users_roles}
<!-- tab: users_roles | path: /admin?tab=users_roles | where: Administrative > Users and roles | keywords: add user, deactivate, roles, walls, hourly rate -->
The firm's users with their phone, roles and active flag, and the seat count. Add a user with a name, email, roles and a starting password; they set up two-factor at first sign-in only when Security requires it for one of their roles. Open Edit on a user to change them.

## Edit a user {#admin-user}
<!-- template: admin/admin_user.html | path: /admin/users/{user_id} | where: Administrative > Users and roles > Edit | keywords: roles, hourly rate, bar number, bar state, linked contact, matter wall, deactivate -->
Change a user's name, email, phone and roles, their default hourly rate, the bar number and state (attorneys only) and the linked contact (client users only). Every changed field is audited with its old and new value. Matter walls lists the walled matters you can see: add the user to a wall or take them off it (put a wall on a matter from the matter itself; the last person can't be removed here). Deactivate ends the user's sessions and stops their API tokens; you can't deactivate yourself or the firm's last admin. The three parts are panels you can arrange and keep as named setups, as on the admin page.

## Security {#admin-security}
<!-- tab: security | path: /admin?tab=security | where: Administrative > Security | keywords: two-factor, idle, lockout, rate limit -->
Two-factor by role (off for every role by default; turn it on for any role, admin included), the longest idle time before sign-out (default 12 hours), failed sign-ins before lockout (default 5), lockout length (default 15 minutes) and the API rate limit (default 600 a minute per token).

## Practice {#admin-practice}
<!-- tab: practice | path: /admin?tab=practice | where: Administrative > Practice | keywords: practice areas, stages, case number patterns, conflict score -->
Case number patterns (default Missouri docket numbers), the lowest conflict score shown (default 60) and the practice lists.

## Time and billing {#admin-time_billing}
<!-- tab: time_billing | path: /admin?tab=time_billing | where: Administrative > Time and billing | keywords: time increment, rates, payment terms, grace period, late interest, markup -->
Time increment (default 6 minutes; 1, 6, 10 or 15), default rates, expense markup (default 0), invoice numbering, payment terms (default 30 days), grace period (default 15 days), late interest (default off) and the default client message.

## Trust {#admin-trust}
<!-- tab: trust | path: /admin?tab=trust | where: Administrative > Trust | keywords: trust accounts, flag recipients, evergreen, reconciliation day -->
Extra recipients for trust flag emails (the admins and the responsible attorney always get them), the default evergreen minimum and the reconciliation reminder day (default the 5th).

## Calendar {#admin-calendar}
<!-- tab: calendar | path: /admin?tab=calendar | where: Administrative > Calendar | keywords: reminder offsets, ical, available dates -->
Default reminder offsets (deadlines 7 and 1 days before; events 1 day before), iCal feeds on or off, and the available dates defaults.

## Files and storage {#admin-files_storage}
<!-- tab: files_storage | path: /admin?tab=files_storage | where: Administrative > Files and storage | keywords: storage backend, encryption, largest upload, default folders, drop folder -->
The default backend (default local disk), encryption, largest upload (default 2 GB), default folders per practice area and the drop folder. Storage backends and Move files open from here.

## Document editor {#admin-document_editor}
<!-- tab: document_editor | path: /admin?tab=document_editor | where: Administrative > Document editor | keywords: lawcraft commit, edit lock timeout, runs, pdf previews -->
The LawCraft commit (read only), edit lock timeout (default 5 minutes), editor runs at once (default 2), each run's time and memory limits (60 seconds and 1 GB) and PDF previews (default on).

## Doc Tender {#admin-doc_tender}
<!-- tab: doc_tender | path: /admin?tab=doc_tender | where: Administrative > Doc Tender | keywords: naming pattern, categories, confidence, quiet time, daily summary -->
On or off (default on), the naming pattern, the review confidence (default 0.90), quiet time before photos group (default 10 minutes), retries, review recipients and the daily summary (default 7:00 a.m.). The naming pattern and categories are edited on the [Doc Tender settings page](/admin/doc-tender); a pattern with a status token is refused. Its models are on the AI tab. See [Doc Tender](/help/topics/doc-tender) for what it does with each file type, how names are made and how to clear the review queue.

## Home screen {#admin-home_screen}
<!-- tab: home_screen | path: /admin?tab=home_screen | where: Administrative > Home screen | keywords: role default layout, saved layouts per user -->
Each role's default layout and widgets, and how many layouts each user may save (default 10). Pick a role, arrange its widgets and save; users start from it and can always reset to it.

## Lists and search {#admin-lists_search}
<!-- tab: lists_search | path: /admin?tab=lists_search | where: Administrative > Lists and search | keywords: search start, delay, hits per scope, feed window, page size -->
Search start (default 2 characters) and delay (default 180 ms), hits per scope (5 in All, 8 in one scope), Activities Feed window (30 days) and page size (100), notes page size (25).

## Notifications and mail {#admin-notifications_mail}
<!-- tab: notifications_mail | path: /admin?tab=notifications_mail | where: Administrative > Notifications and mail | keywords: smtp, system mail, problem report recipients, default channels -->
SMTP settings for system mail, routing through the email module, the firm default channels for each notification kind and the problem report recipients (default the admins).

## Appearance {#admin-appearance}
<!-- tab: appearance | path: /admin?tab=appearance | where: Administrative > Appearance | keywords: colors, presets, fonts, text size, dark mode, staff portal label -->
Staff portal colors for the sidebar, header, page and accents, with the presets Navy and gold, Charcoal and copper, Forest and cream and Maximum contrast; client portal header color; heading and body fonts; text size; the staff and client portal labels; and the firm's default mode (default follow the device). Changes show on the next page load.

## AI and inference {#admin-ai}
<!-- tab: ai | path: /admin?tab=ai | where: Administrative > AI and inference | keywords: api keys, provider, model, fallback, timeout -->
The one place every AI call gets its provider, model and key: keys per provider, primary and secondary providers with fast and strong models, the timeout (default 30 seconds), per-task overrides and the Doc Tender task models. Modules never see the keys.

## Help {#admin-help}
<!-- tab: help | path: /admin?tab=help | where: Administrative > Help | keywords: help sections, help items, video, image -->
The firm's help sections and items shown under the guides on Help & Training. Add a section, then add text, video or image items with a title and sort order. An image is an uploaded file, given by its file id; a video is an uploaded file or an https link, which opens in a new tab.

## Modules and marketplace {#admin-modules}
<!-- tab: modules | path: /admin?tab=modules | where: Administrative > Modules and marketplace | keywords: install, enable, disable, signing keys, marketplace -->
Installed modules with install, configure, permissions, enable, disable and remove, which module replaces time, trust or calendar, trusted signing keys, the marketplace address and alert frequency.

## Updates {#admin-updates}
<!-- tab: updates | path: /admin?tab=updates | where: Administrative > Updates | keywords: update window, pause, update now, history -->
The update window (default 2:00 to 4:00 a.m.), pause updates, update now and the update history.

## Backups and logs {#admin-backups}
<!-- tab: backups | path: /admin?tab=backups | where: Administrative > Backups and logs | keywords: nightly backup, retention, destinations, restore, log retention -->
Nightly backup time (default 1:00 a.m.), local retention (default 30 days), destinations, the monthly test-restore day, backup now, download, restore and log retention (default 400 days).

## Agents and API {#admin-agents_api}
<!-- tab: agents_api | path: /admin?tab=agents_api | where: Administrative > Agents and API | keywords: api tokens, scopes, webhooks, llms.txt -->
API tokens and scopes: the list shows every token with the user it acts as, its scopes and whether it is revoked. Issue a token by naming it, choosing the user it acts as and ticking its scopes; the token is shown once, on the page right after you issue it, and never again. Scopes can't go beyond your role or the user's. Revoke stops a token on its next request. Also here: webhook retries (default 8 over 24 hours) and llms.txt (show or hide the firm name; the firm paragraph).

## Migration import {#admin-migration}
<!-- tab: migration | path: /admin?tab=migration | where: Administrative > Migration import | keywords: opening invoices, balance forward, CSV import, external_ref -->
Opening invoice import for firms moving onto Togavsu: enter one client's open balance as a sent invoice with a Balance forward line, or upload a CSV for preview and one-transaction write. Historical numbers stay out of the normal invoice sequence. Set billing.invoice_number_start on Time and billing so imports at or above that floor are refused. When that setting is still 0, the floor is the lowest normal invoice number already in the practice; with no normal invoices yet, set the value before importing.

## System {#admin-system}
<!-- tab: system | path: /admin?tab=system | where: Administrative > System | keywords: seat count, audit log, problem reports -->
The active seat count, the audit log viewer and the problem reports users sent with Report a problem.

# Help and Training

## Help & Training {#help-center}
<!-- template: dashboard/help.html | path: /help | where: System > Help & Training, or Header > Help | keywords: guide, pdf, getting started, firm help -->
The user guide in HTML (opens in a new tab) and as a PDF, the getting-started tutorial for each role, the guide's search, and the firm's own help sections and items.

## Guide topic {#help-topic}
<!-- template: dashboard/help_topic.html | path: /help/topics/{topic_id} | where: Any screen > ? icon | keywords: topic, help page -->
One topic of this guide, opened from a screen's ? icon. It says what the screen does, how to use it and where it lives, with a link that opens the screen and a link to the same topic in the full guide.

## Administrative page {#admin}
<!-- template: admin/admin.html | path: /admin | where: System > Administrative | keywords: settings, tabs, reset to default, panels, customize, page setups -->
The admin page itself: pick a tab across the top. Each tab's topic above says what it holds.

**Panels and setups.** Tabs with more than settings (Users and roles, Home screen, Appearance, AI and inference, Help, Modules and marketplace, Agents and API, Migration import and System) show their parts as panels, as the matter screen does. Choose **Customize** to hide a panel, move it up or down, or move it to the side column; each change is kept as you make it. **Save as** keeps the arrangement as a named setup; the setup picker, **Reset** and **Manage setups** (open, rename, delete, make default) sit above the panels. Setups are yours alone, one set for the whole admin page and one for the Edit a user page. The settings on a tab stay where they are.

## Sign in {#sign-in}
<!-- path: /login, /setup, /logout | where: Before sign-in | keywords: password, two-factor, first-run setup -->
Sign in with your email and password, then the six-digit two-factor code if two-factor is on for you. A new install opens first-run setup at /setup. Enter the setup code from `docker compose logs core` first. Run `docker compose exec core /usr/local/bin/core setup-code` for a fresh code. The code changes at each core start while setup is open and after five wrong guesses. Two-factor enrollment is optional by default.

## Payments {#admin-payments}
<!-- tab: payments | path: /admin?tab=payments | where: Administrative > Payments | keywords: LawPay, processor, card, refund, consultation, trust deposit -->

Open **Administrative > Payments** to choose **LawPay (built in)** or an installed, enabled payment processor module with approved payment permissions. The choice applies to new payments.

Enter the secret key, Hosted Fields public key, operating account and trust account at runtime. They are stored sealed and shown as redacted. Choose the active Togavsu trust account for deposits. Enter your webhook token; Togavsu never generates it. Copy the full webhook URL shown on this tab into LawPay. The token stays sealed and redacted in settings, audit and API reads. Without a token, every webhook is refused. Missing or wrong tokens get 401 and store or change nothing. With the right token, only JSON requests of at most 1 MiB are accepted and logged. Only known pending LawPay payments change; completed, failed and reversed rows stay untouched. Webhooks never write the trust ledger or read a transaction from LawPay.

Set the minimum deposit (default $1), maximum deposit (default $50,000) and pay session length (default 30 minutes). The client portal collects trust deposits within those limits through Hosted Fields in a dialog. Enter card details manually; billing address, ZIP and expiry are plain fields. A successful charge records the trust deposit, payment and any named replenishment satisfaction together. A recording failure shows the transaction number, asks the client to contact the firm and sends one email through system mail to every admin, the responsible attorney and your extra missed-charge recipients from this tab. The email includes client, matter, amount, trust or operating account, transaction id and time. Separate extra addresses with commas, semicolons or whitespace. There is no retry or recovery queue.

[Take consultation payment](/billing/take-payment) provides staff Hosted Fields for operating-account consultation fees. Both fees come from this tab: standard defaults to $175 and emergency to $500. A failure to record an approved operating fee sends the same missed-charge email. Intake conversion and phone booking belong to their modules.

Staff handle refunds in the LawPay console. Only an attorney records a conflicts No-Go; every other role receives redacted conflict reasons. Before it starts, core requires a client email and configured system mail. A conflicts No-Go checks the matter’s most recent completed payment overall. It refunds that payment in full only if it is a standard or emergency consultation paid by card through LawPay to operating. Core commits a refund-started mark before calling LawPay. The refund runs first, outside the core transaction, and immediately records the payment as reversed with reason “Conflict No-Go refund” and the LawPay refund id. It then sends the client notice. One core transaction clears the core matter intake fields (`intake_dob`, `opposing_party` and `situation_brief` to null, `intake_flags` to an empty list), deactivates the core Client account, sets the fixed Conflict No-Go lifecycle status and intake conflicts result `no_go`, and writes and seals the dedicated conflict audit record. The admin stage list does not control this status. Contacts, matter parties and admin custom fields stay unchanged. With no core Client user, the audit records “not locked” without a lock timestamp. Other payments and refund failures are advisory problems recorded in the audit and shown to staff. An email failure stops the destructive work; a transaction or seal failure rolls all those core changes back. The refund and reversed payment with its reason and id stand, as does any sent email. Staff see the error and refund outcome on the decision. A repeated decision reuses an existing reversed No-Go refund’s id, amount and time without another refund. If LawPay refunds but the reversal write fails, staff see the refund id, a log entry and missed-charge email identify it as a No-Go refund, and the mark remains. A later No-Go with a mark but no reversal records “refund outcome unknown: check the LawPay console” and starts no refund. There is no retry or queue. The conflict audit seal is separate from trust ledger sealing; it validates the required timestamps, field lists and refund outcome before setting `sealed_at`. Database triggers allow only appended login attempts after sealing and forbid deleting any conflict audit record.

The full webhook URL, including its token, is displayed only on this admin Payments tab. The Hosted Fields public key is returned only from the payment configuration API with `payments:read`; it is not embedded in pay pages. Client sessions and client-context modules may use the core pay routes; payment and trust write scopes do not permit them to write generic payments or trust entries. With a processor module selected, pay initialization and operating pay name that processor and the existing processor initialization endpoint handles its authorization; built-in LawPay stops charging.
