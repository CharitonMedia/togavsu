# Administrative

Admins open this page from System > Administrative, or at /admin. A list on the left groups the tabs under Firm, Practice, Documents, Look and screens, and System. On a phone, the list sits above the page.

Each setting shows its name, its value, and a short line on what it does. Money settings take dollars and show a $ sign. Percent and day settings show % or days beside the box. Where a setting needs more explanation, click **Advanced** under it.

1. Change as many settings on a tab as you like.
2. Click **Save changes** at the bottom of the tab. Only the settings you changed are saved.

If a value isn't allowed, nothing on the tab is saved. The page keeps what you typed and shows the reason next to that setting. Once a setting differs from its default, it shows the default and a **Reset to default** button, which restores that one setting at once. A change takes effect on the next request, with no restart. The audit log records it with the old and new value; secrets such as API keys and passwords are left out.

## Firm profile {#admin-firm_profile}
<!-- tab: firm_profile | path: /admin?tab=firm_profile | where: Administrative > Firm profile | keywords: firm name, short name, logo, time zone, matter number format -->
Enter the firm name as it should print on documents and invoices, and a shorter one for the sidebar. Address, phone, email, website, and the logo's file id go here too. Every time in Togavsu shows in the time zone you pick. Matter numbers follow YYYY-NNNN by default, as in 2026-0042.

## Users and roles {#admin-users_roles}
<!-- tab: users_roles | path: /admin?tab=users_roles | where: Administrative > Users and roles | keywords: add user, deactivate, roles, hourly rate -->
The table lists every user with phone and roles. The Seats box counts active admin, attorney, staff, and accountant users. Client-portal users aren't seats.

To add someone, fill in **Add a user** with a name, an email, their roles, and a starting password of at least 12 characters, then click **Add user**. The other fields can wait. A new user sets up two-factor at first sign-in only when the Security tab requires it for one of their roles. Click **Edit** on a row to change a user.

## Edit a user {#admin-user}
<!-- template: admin/admin_user.html | path: /admin/users/{user_id} | where: Administrative > Users and roles > Edit | keywords: roles, hourly rate, bar number, bar state, linked contact, deactivate, reactivate -->
Change the user's name, email, phone, roles, and default hourly rate here, plus the bar number and state for an attorney or the linked contact for a client user. Click **Save**. Every changed field goes in the audit log with its old and new value.

**Deactivate** ends the user's sessions and stops their API tokens and connected devices. They can't sign in after that, and their records and audit history stay. You can't deactivate yourself or the firm's last active admin. **Reactivate** turns a deactivated user back on. They sign in with their old password; old sessions, API tokens, and connected devices stay off.

You can move or hide the Account and Deactivate panels with **Customize**, as on the [Administrative page](/help/topics/admin). One set of setups covers this page for every user you edit.

## Security {#admin-security}
<!-- tab: security | path: /admin?tab=security | where: Administrative > Security | keywords: two-factor, idle, lockout, rate limit -->
By default, two-factor sign-in is optional. Require it for any role, admin included, and everyone holding that role has to use it. The other defaults:
- Idle sign-out: 12 hours.
- Failed sign-ins before lockout: 5.
- Lockout length: 15 minutes.
- API rate limit: 600 requests a minute per token.

**Sign in without a password** lets anyone who knows an account's email sign in with no password. Leave it off, the default, unless the install is a test or a demo.

## Practice {#admin-practice}
<!-- tab: practice | path: /admin?tab=practice | where: Administrative > Practice | keywords: practice areas, stages, case number patterns, conflict score -->
Under **Case number formats**, type one real case number per line for each format your courts use. Togavsu learns the format from the example. The default example is a Missouri docket number, 23AR-CV00825. If you need a custom pattern, it's under Advanced.

Conflict checks show matches that score 60 out of 100 or higher. A check takes up to 20 extra names of up to 200 characters each. All three numbers are defaults you can change here. This tab also holds the party roles and matter markers offered on a matter. Practice areas are set through the API (`/api/v1/practice-areas`).

## Time and billing {#admin-time_billing}
<!-- tab: time_billing | path: /admin?tab=time_billing | where: Administrative > Time and billing | keywords: time increment, rates, payment terms, grace period, late interest, markup, activity types, expense types -->
The values below are the defaults.
- Time increment: 6 minutes. You can pick 1, 6, 10, or 15.
- Timers per person: 3 running or paused at once. You can set 1 to 20.
- Default hourly rate: $0. A time entry uses it only when neither the matter nor the user has a rate.
- Mark up expenses: off. Turn it on to add a markup percent to expenses. Turning it off later doesn't change expenses already recorded with a markup; they still bill with it.
- Expense markup: 0 percent. A new expense gets this markup while Mark up expenses is on, unless its expense type has its own.
- Show expense markup on invoices: off. Turn it on to show a marked-up expense's cost and markup percent on its invoice line.
- Invoice number format and the starting invoice number.
- Payment terms: 30 days.
- Grace period before late interest: 15 days.
- Late interest: off. Turn it on and set the yearly percent.
- The default message on invoices.

**Activity, expense, and fee types** at the top of this tab opens the lists that time entries, expenses, and invoice fee lines pick from. A new install starts with Call, Meeting, Research, Drafting, Court appearance, and Travel for time, and Filing fee, Copies, Postage, Mileage, and Service of process for expenses. Keep them, rename them, or add your own.

## Trust {#admin-trust}
<!-- tab: trust | path: /admin?tab=trust | where: Administrative > Trust | keywords: trust accounts, flag recipients, evergreen, reconciliation day -->
Trust flag emails always go to the admins and the matter's lead attorney. Add other addresses here. Set the default evergreen minimum for new matters; leave it blank for none. The reconciliation reminder goes out on the 5th of each month by default, and you can pick any day from 1 to 28. It goes to each account whose reconciliation for last month isn't signed, and stops once it is.

Add and edit the trust accounts themselves on Money > Trust > Bank statements.

## Calendar {#admin-calendar}
<!-- tab: calendar | path: /admin?tab=calendar | where: Administrative > Calendar | keywords: reminder offsets, ical, available dates -->
By default, reminders go out 7 days and 1 day before a deadline and 1 day before an event. A user who sets their own event reminder days in My settings gets theirs instead. A user who sets their own deadline days there gets them on new deadlines they're responsible for. Turn the read-only iCal feeds on or off here. Available dates looks 3 months ahead by default; change the range here, along with that page's default title and purpose.

## Files and storage {#admin-files_storage}
<!-- tab: files_storage | path: /admin?tab=files_storage | where: Administrative > Files and storage | keywords: storage backend, encryption, largest upload, default folders, drop folder -->
A new install starts with these:
- Default storage: local disk.
- Encryption: on for local disk and network paths. S3-compatible storage and Dropbox are always encrypted.
- Backups copy every backend unless you narrow it.
- Largest upload: 2 GB, sent in 8 MB pieces.
- New matters get these folders: Correspondence, Pleadings, Discovery, Evidence, Client documents, Billing, and Notes.
- A file in the drop folder has to sit unchanged for 30 seconds before it's taken in.
- A file share link, which a texting module asks for to send a picture or PDF, works for 60 minutes and opens the file once. **File share link life** changes the minutes.

Click **Storage backends** to see each backend, test it, or move files between backends.

## Document editor {#admin-document_editor}
<!-- tab: document_editor | path: /admin?tab=document_editor | where: Administrative > Document editor | keywords: lawcraft commit, edit lock timeout, runs, pdf previews -->
The LawCraft version in this build shows here, read only. A file left open in a closed tab stays locked for up to 5 minutes by default. Two editor runs can go at once by default, each capped at 60 seconds and 1 GB of memory. Unless you turn previews off, every saved version gets a PDF preview.

## Doc Tender {#admin-doc_tender}
<!-- tab: doc_tender | path: /admin?tab=doc_tender | where: Administrative > Doc Tender | keywords: naming pattern, categories, confidence, category model, quiet time, daily email, needs attention -->
Doc Tender is on by default. The defaults on this tab:
- Category model confidence: 0.955. Below it, the categorizing model on the AI tab picks the category.
- Category model address: empty on a new install. Choose **Categorizing model** on the AI tab. Enter a compatible internal decision service address only if your firm uses one.
- Court email domains: none. Email from a domain on this list is filed as a court notice without asking a model. Add your courts' domains, separated by commas, such as courts.mo.gov for Missouri state courts.
- Photos wait 10 quiet minutes before they're grouped.
- Retries: a failed step runs again after 1 minute and after 10 minutes, then one last time on the fallback model an hour later.
- The daily email of files that need attention goes to the admins at 7:00 a.m., only on days when something is open.
- Once an AI provider has been down for 1 hour, its waiting files go to review.

Click **Doc Tender rules and folders** at the top of this tab to open the [Doc Tender settings page](/admin/doc-tender), where you edit the naming pattern and the categories and download the training file. A pattern with a status token is refused. Doc Tender's models are on the AI tab. See [Doc Tender](/help/topics/doc-tender) for how it reads and names files and how to clear the review queue.

## Home screen {#admin-home_screen}
<!-- tab: home_screen | path: /admin?tab=home_screen | where: Administrative > Home screen | keywords: role default layout, saved layouts per user -->
Each role has a default layout. Users start from it and can always reset to it. Under a role, pick a widget and click **Add**, or click **Remove** beside one; widgets sit in the order listed. Each user can save up to 10 layouts of their own by default. To set how another page first looks for a role, open that page, click **Customize**, and use **Use as the starting layout for**.

## Lists and search {#admin-lists_search}
<!-- tab: lists_search | path: /admin?tab=lists_search | where: Administrative > Lists and search | keywords: search start, delay, hits per scope, feed window, page size -->
Every number here is a default.
- Search starts at 2 characters, 180 ms after typing stops.
- In All, search shows 5 hits per scope, and 8 in a single scope.
- File-search excerpts run 120 characters.
- The Activities Feed covers 30 days and shows 100 entries to a page, and notes list 25 to a page.

## Notifications and mail {#admin-notifications_mail}
<!-- tab: notifications_mail | path: /admin?tab=notifications_mail | where: Administrative > Notifications and mail | keywords: smtp, system mail, starttls, implicit tls, port 465, mail encryption, problem report recipients, default channels -->
Enter the SMTP server for system mail: host, port, username, password, and From address. **Mail encryption** sets how Togavsu encrypts the connection:
- **auto**, the default: port 465 uses implicit TLS, and any other port uses STARTTLS.
- **implicit_tls**: TLS from the first byte, on any port. If the server doesn't answer in TLS or its certificate isn't trusted, mail waits in the queue with an error. It never falls back to plain text.
- **starttls**: a plain connection that switches to TLS with STARTTLS, even on port 465.

An install that sent mail on port 465 before this setting came in is set to **starttls** on upgrade, so its mail keeps going out as it did.

The settings page can't save **Mail encryption** blank. If a direct database edit leaves it blank, Togavsu doesn't read that as auto: system mail waits in the queue and a No-Go refund doesn't start, each with an error naming mail.smtp_security, until you pick a value here. The page shows that blank as **Not set, pick one**, and saving other settings on this tab leaves it blank; picking a mode or **Reset to default** fixes it. With no value saved at all, it uses auto.

**Require STARTTLS** is on by default and applies only when the connection uses STARTTLS. With it on, mail to a server that doesn't offer STARTTLS waits in the queue with an error instead of going out. Implicit TLS is always encrypted, so the checkbox doesn't apply there. Togavsu sends the username and password only over an encrypted connection, so a server with no encryption works only as a relay with no username, and only with the checkbox off.

A send still running after 60 seconds, the default, is cut off and tried again later. Once the email module is installed, you can send system mail through it.

This tab also sets the firm's default channels for each kind of notification. Trust-flag email always stays on. Problem reports go to the admins unless you name other recipients.

## Appearance {#admin-appearance}
<!-- tab: appearance | path: /admin?tab=appearance | where: Administrative > Appearance | keywords: colors, presets, fonts, text size, dark mode, staff portal label -->
Pick a preset (Navy and gold, Charcoal and copper, Forest and cream, or Maximum contrast) or set your own staff portal colors for the sidebar, header, page, and accents. This tab also sets the fonts, the text size, the client portal header color, and the labels for both portals. The staff portal label sits under the firm's short name and reads Staff portal by default. The firm's default mode follows each user's device unless you pick light or dark. Click **Save appearance**. Changes show on the next page load.

## AI and inference {#admin-ai}
<!-- tab: ai | template: admin/ai_setup.html, admin/bots.html | path: /admin?tab=ai | where: Administrative > AI and inference | keywords: api keys, provider, model, sign in, gemini, claude, chatgpt, grok, opencode, openrouter, nvidia, local model, fallback, timeout -->
Connect a provider once. Then choose which of its models does each job.

**Connect.** Under **Add a connection**, pick a provider and use one of these:
- **Sign in** opens the provider's own sign-in page: Gemini, Claude, ChatGPT, Grok, OpenCode, OpenRouter, and GitHub Copilot. The first sign-in downloads the provider's own program, which can take a minute or two.
- **Use a key** takes an API key from Gemini, Claude, OpenAI, Grok, OpenCode, OpenRouter, NVIDIA, or any OpenAI-compatible service. Togavsu tests the key before it saves it.
- **Bring in my setup**, on the OpenCode card, reads your OpenCode settings file and connects every model server in it, local ones too. A sign-in to OpenCode brings only the models that OpenCode sells. A server that is off comes in too, says so on its row, and works once it is on.
- **Your own server** takes the address of a model server on your network.

Keys and sign-ins are stored encrypted or in Togavsu's private storage, and never shown. Modules never see them. After a restore onto a new computer, sign in to Gemini and Claude again.

**Client files.** Each connection has one checkbox that decides whether it may read client files. Your own servers may from the start. A job that reads client files asks you first when its connection may not.

**Which model does what.** Pick a model for **Everyday work**, and it does every job that has no model of its own. A second opinion checks its reading, and a backup takes over when it doesn't answer. AI Chat, assistants, and recordings have their own choice. Any connection can do any job, except that recordings need a model that transcribes. **More jobs** holds the rest, with a second listen for recordings and a second opinion for one job alone.

**Recordings.** Grok is the first choice: it hears a whole recording at once and tells the speakers apart, with times. If xAI doesn't let your Grok sign-in transcribe, press **Add an xAI key** in that row. OpenRouter, OpenAI, and your own speech server work too. The row lists the connections that can't take recordings, and why.

**Decision model.** A decision model picks a document's folder before any language model is asked, and says how sure it is. Pick one from your connections, such as Gemini Decision 2, which comes with an OpenCode account, an OpenRouter key, or a Gemini key. For client files, use a Gemini key from a paid plan: Google uses what the free plan sends to improve its products. **Try it** sends a made-up letter. **How sure** sets when its pick counts; below that, the model for sorting documents decides. **Use my own service** takes a model inside your install instead. [Train a decision model](/help/topics/doc-tender-category-model) has the steps.

**Change or remove a connection.** Each connection has its buttons on its own row, and says whose account it is when the provider tells Togavsu:
- **Switch account** signs in with another account. The one you have stays in use until the new one is in. The connection keeps its name and its jobs. If the provider's page opens with the wrong account, copy the link and open it in a private window.
- **Add an API key**, on a connection you signed in to, adds a key for the same provider as a connection of its own. The sign-in stays as it is. Use it for models that a sign-in doesn't offer, such as Gemini Decision 2.
- **Replace key** and **Replace file** do the same for an API key and for an OpenCode settings file.
- **Remove** asks once, then deletes the saved sign-in or key. It names the jobs that used it. Those wait until you choose another model. They never move to another provider by themselves.
- **More** refreshes its models or renames it.

To use two accounts of one provider, press **Add another account** under **Add a connection**.

**Bots** says how many bots and jobs there are now, and sets how many jobs run at the same time, how long one may take, and whether bots learn from corrections. **Steps that bots follow** keeps your firm's way of doing things: write the steps once, or bring in a SKILL.md file, and tick the bots that follow them. Keep client information out of them.

**Other AI settings** holds the older provider settings. They choose models only until Everyday work has one. The wait before the backup takes over (30 seconds by default) and the model prices always apply. A model with no price is unpriced. A listed price of zero is free. Unpriced work is not shown as zero spend. The **AI call log** at the bottom filters by task and provider.

## Help {#admin-help}
<!-- tab: help | path: /admin?tab=help | where: Administrative > Help | keywords: help sections, help items, video, image -->
Your firm's own help shows under the guides on Help & Training. Add a section first, with a title and a sort order. Then add items to it; each item gets its own title and sort order. An item can be plain text, or an uploaded image entered by its file id. A video can be an uploaded file too, entered the same way, and it plays right on the help page. Paste an https link instead and the video opens in a new tab.

## Modules and marketplace {#admin-modules}
<!-- tab: modules | path: /admin?tab=modules | where: Administrative > Modules and marketplace | keywords: install, enable, disable, signing keys, marketplace -->
Search the marketplace and click **Install**, or upload a signed package under **Install from a file**. Approve or decline each permission the module asks for, then click **Save decisions**. Declining a required permission cancels the install. Each installed module lists its settings. **Disable** switches a module off and leaves it installed until you click **Enable**. To update, pick a marketplace version or a signed file and click **Update**.

To remove a module, pick **Keep data** or **Delete data** under **Remove**, type the module id, and click **Remove**. Kept data stays locked in place in case you reinstall. Before **Delete data** erases anything, Togavsu takes a fresh backup. A module that has taken over time and billing, trust, or calendar can't be removed until you switch that domain back to Core.

Togavsu checks for marketplace alerts daily by default; hourly and weekly are the other choices. It asks about every module installed from the marketplace and every module signed by Chariton Media's key, and skips [private modules](/help/topics/admin-module-private). An alert never switches a module off. You decide what to do about it.

Under **Replaced domains**, a module can take over time and billing, trust, or calendar from the core. Pick the module beside the domain and click **Switch**; pick Core to hand it back.

**Trusted signing keys** starts with Chariton Media's key, trusted by default. You can remove it and restore it, and add other Ed25519 public keys by name. When the marketplace address starts with https, or uses a loopback address such as localhost or 127.0.0.1, keys the marketplace publishes are trusted without being listed. In a Docker install, localhost is the core's own container, not the computer it runs on. The marketplace address is on this tab. So is the order of module banners on staff pages.

Some modules work only when they are linked to another one, such as Phone with Phone Zoom. The links are on this tab, grouped by the module that needs the service. Click **Link** when a pair can be linked; otherwise the row says what to do first. Click **Unlink** to stop one module from using the other. A module's card says **Not linked** when a service it uses has no link. Togavsu never links modules by itself, because a link lets one module send data to another.

## Install a private module {#admin-module-private}
<!-- where: Administrative > Modules and marketplace | keywords: private module, own module, custom module, build a module, sign a module, signing key, private registry, install from a file -->
A private module is one your firm builds and signs for itself. It needs no marketplace account, no fee, and no approval from Chariton Media.

The commands below run on the computer where you build the module. They need Go 1.27 or later. To get the `togavsu-module` tool, run `go install github.com/CharitonMedia/togavsu/cmd/togavsu-module@main`. Go puts it in the `bin` folder that `go env GOPATH` names; add that folder to your PATH.

1. Build the module. Follow the [module kit guide](https://github.com/CharitonMedia/togavsu/blob/main/docs/modules/MODULE-KIT.md), or start from a copy of the [Matter Clock sample](https://github.com/CharitonMedia/togavsu/tree/main/examples/matter-clock).
2. Make a signing key with `openssl rand -base64 32 > signing.key`. Keep that file off the Togavsu server and out of the module's repository, and keep a safe copy. Anyone who has it can sign modules your Togavsu trusts.
3. Push the module's program, a container image, to a registry your server can reach. Put the image's address and its `sha256:` digest in `package/togavsu-module.yaml`. If the registry is private, fill in **Private registry address**, **Private registry username**, and **Private registry password or token** on the Modules and marketplace tab. The address must match the one the image's address starts with; for Docker Hub, enter `docker.io`. Togavsu holds one registry's login and sends it only to that registry.
4. Sign the package with `togavsu-module package -installable -dir package -key signing.key -out my-module.signed.json`.
5. Print the public key with `togavsu-module key -key signing.key`. Paste all of what it prints under **Trusted signing keys**, give it a name, and click **Add key**.
6. Under **Install from a file**, choose `my-module.signed.json` and click **Install**. Then approve the permissions the module asks for and click **Save decisions**.
7. To update the module, raise `version` in `package/togavsu-module.yaml`, sign it with the same key, choose the new file under **Update** on the module's card, and click **Update**.

If the module's card says Togavsu couldn't download the program, check that the three registry settings are right and that the login can read the image. Then click **Reconnect** on the card.

Togavsu doesn't send a private module's id to the marketplace, so a private module gets no marketplace alerts. That includes someone else's module you install from a file under a key you added here. Install it from the marketplace instead to keep the alerts.

A module can reach only the data and internet addresses you approve. Even so, install only modules from people you trust.

## Reconnect a module {#admin-module-reconnect}
<!-- where: Administrative > Modules and marketplace | keywords: module paused, paused after a backup, reconnect, can't save, restart module -->
While a backup runs, Togavsu asks each module that keeps files to pause its saving, and asks it to start again when the backup ends. If a module doesn't answer that second ask, its card under **Installed modules** shows **Paused after a backup** in red, and the module can't save anything. Togavsu keeps asking it, every 30 seconds at most, and emails the admins after five tries.

To reconnect it:

1. Open **Administrative > Modules and marketplace**.
2. Find the enabled module under **Installed modules** and click **Reconnect**.
3. The module starts using its saved configuration and can save again.
4. Reload the page within a minute. The red line goes away once Togavsu reaches the module.

If the line comes back after the next backup, the email to the admins names the reason the module gave. Send that to the module's author.

A module that doesn't answer the first ask within 3 minutes gets no red line. The backup copies its files as they are, the admins get one email, and the next backup asks it again. That copy still restores, but uninstalling the module with its data deleted never relies on it, so take a new backup first.

If the pause warnings keep coming and you can take the module out of service, click **Disable** under **Installed modules**, then click **Enable** after the stop succeeds. **Disable** keeps the module's data and waits for its writes to finish. If Togavsu can't confirm that the module has finished writing, it leaves the module enabled. Try **Reconnect** and share the warning with the module's author if it continues.

After a restore, a module that was disabled and enabled since the backup was taken has new logins, and the restored records name its old ones. The restore email says so for each such module. Use Reconnect after checking the restored files and version.

## Updates {#admin-updates}
<!-- tab: updates | path: /admin?tab=updates | where: Administrative > Updates | keywords: update window, pause, update now, history -->
A release install updates its core each night between 2 and 4 a.m. by default, in the firm's time zone from the Firm tab; a source build never updates itself. If the Firm tab has no time zone, the times are UTC. **Update window start** and **Update window end** move the window, and **Pause automatic updates** stops nightly updates. Togavsu reads these before each scheduled update, so a change needs no restart.

Before an update runs, Togavsu checks its signature against the Togavsu release key and backs up the database. An update that isn't signed with that key is refused. If the signature check, a migration, or the health check fails, the update stops and the old version keeps running. A failed migration isn't undone for you. Restore the pre-update backup yourself; see [Backups and logs](/help/topics/admin-backups).

**Update now** installs the newest signed release right away, even outside the window or while updates are paused. Togavsu backs up the database first and is down for a minute or two while the new version starts. **Update history** lists every attempt with the version it came from, the one it went to, and why a failed one stopped. Tokens with the `updates:admin` scope do the same through `POST /api/v1/updates` and `GET /api/v1/updates`.

## Backups and logs {#admin-backups}
<!-- tab: backups | path: /admin?tab=backups | where: Administrative > Backups and logs | keywords: nightly backup, retention, destinations, restore, log retention, carry-over, bring back -->
A backup runs every night at 1:00 a.m. by default, in the firm's time zone from the Firm tab, and before every update. It holds the database, every module's tables included, and the files from every storage backend with backups on. It also holds each module's data folder, and a restore puts those back along with the database. On the 1st of each month by default, Togavsu test-restores the newest backup into a temporary database and compares record counts. Local backups are kept 30 days by default. **Nightly backup time**, **Test restore day**, and **Local backup retention** change those, and Togavsu reads them before each run, so a change needs no restart. **Log retention** removes old files from the supervisor's log folder, 400 days by default. Before the supervisor removes a core or module container, as when an update replaces the core, it saves that container's logs there in a dated file, so they last as long as this setting says. If the save fails or takes more than 10 seconds, no file is kept and the removal goes ahead. Logs of containers still running stay in Docker, under the server's own logging settings.

The backup passphrase you set at first run is stored here, encrypted. A restore needs it. Each backup also carries the field encryption key, sealed with the backup passphrase. Togavsu uses that key to encrypt saved secrets such as the mail server password, AI keys, storage logins, module secrets, two-factor secrets, and client identifiers, so a restore on another computer opens them. Anyone holding a backup and its passphrase can read them. A backup made before Togavsu carried the key still restores, but the restore notice lists the secrets to enter again, and users it lists under two-factor set it up again.

**Back up now** makes a backup while you wait. Each row in **Backups** has a **Download** link for that backup as one file locked with the backup passphrase, and every download goes in the audit log.

**Backup destinations** lists the places that get a copy of every automatic backup: a folder on the server, a network folder mounted on it, S3 storage, or an SFTP server. Each keeps copies for its own number of days. Togavsu tests a new destination as soon as you add it, and **Test** checks one again later.

**Restore a backup** replaces everything in Togavsu with a backup on this server or a downloaded backup file. It asks for the backup passphrase and a ticked box, and how long to warn everyone signed in: they see a countdown and your reason so they can save their work. **Restore warning** sets the minutes filled in, 10 unless you change it. Togavsu makes a safety backup of the current state first. Tokens with the `backups:admin` scope do all of this through `/api/v1/backups`, `/api/v1/backup-destinations`, `/api/v1/backup-uploads` and `/api/v1/restores`.

After a core-only update, an older supervisor can still restore immediately. Set the warning to 0 for a new emergency restore. Update the supervisor before scheduling a countdown or using an API idempotency key. If a restore loses its connection, check its outcome before trying again.

**Work saved after a restore** lists the records staff saved after the backup a restore, or an update undo, went back to. Togavsu collects them while the restore runs and groups them by matter, such as "2 time entries, 1 trust sign-off". **Bring back** puts one record back and **Bring back all** puts back every record that's ready. Togavsu stops for a moment while records go in, so tell staff first. **Leave out** marks a record you don't want; it stays on the list and you can bring it back later. A record that changed again after the restore needs **Bring back anyway**. A record this version has no place for waits until an update can hold it. Some records need others brought back with them, such as a file and its new version; Togavsu names them, the record's button brings them back together, and **Bring back all** skips a record until what it needs comes too. A saved password or key that was sealed with an older key than the one in use now can't come back; enter it again in Settings. A restore puts back every matter, so the list shows the work on every matter, and you can bring it back or leave it out. The list stays until you delete it. **Delete this list** removes it, and the safety backup from before the restore still holds that work until local retention removes it. Tokens do the same through `/api/v1/carryovers`.

Keep at least one destination off this computer.

## Agents and API {#admin-agents_api}
<!-- tab: agents_api | path: /admin?tab=agents_api | where: Administrative > Agents and API | keywords: api tokens, scopes, webhooks, llms.txt -->
Each token in the list shows the user it acts as and its scopes. Revoked tokens are marked. To issue one:
1. Give it a name.
2. Pick the user it acts as.
3. Tick its scopes.
4. Click **Issue token**.

The token shows once, on the page right after you issue it. A token works inside that user's role, with only its scopes, and its scopes can't reach past your role or the user's. **Revoke** stops a token on its next request. Module tokens are issued when a module is installed.

Webhook deliveries get 8 tries over 24 hours by default. For llms.txt, choose whether to show the firm name and add a firm paragraph if you want one. Keep client and matter details out of it.

## Migration import {#admin-migration}
<!-- tab: migration | path: /admin?tab=migration | where: Administrative > Migration import | keywords: opening invoices, balance forward, CSV import, external_ref -->
Use this to bring open balances over from your old system. Enter one client's open balance as a sent invoice with a Balance forward line, or upload a CSV. The first upload shows every row in a preview and writes nothing. To write it, tick **Commit after preview** and upload the same file again. The whole file goes in at once or not at all.

Imported invoices keep their old numbers, outside the normal invoice sequence. Set **Starting invoice number** on the Time and billing tab before you import; an imported number at or above it is refused. While that setting is 0, the cutoff is the lowest normal invoice number already in Togavsu. With no normal invoices yet, every import is refused until you set it.

## System {#admin-system}
<!-- tab: system | path: /admin?tab=system | where: Administrative > System | keywords: seat count, audit log, problem reports -->
The audit log is here, with the active seat count. Problem reports users send with **Report a problem** land here too.

The audit log lists every change, newest first, a page at a time. Click **Older** or **Newer** to move through it. Filter by person or module, record type, record id, or dates, then click **Filter**. Dates are days in the firm's time zone, and the **To** day is included. The filters stay in the address, so you can bookmark a view. The log hides modules' API calls unless you tick **Show module calls**. Agents and scripts read the same log at `/api/v1/audit-log`.

# Help and Training

## Help & Training {#help-center}
<!-- template: dashboard/help.html | path: /help | where: System > Help & Training, or Header > Help | keywords: guide, pdf, getting started, firm help -->
Open the user guide as a web page in a new tab, or as a PDF. Each role has its own getting-started tutorial here, and you can search the guide. Your firm's own help sections and items show below the guides. **Customize** moves or hides the panels on this page; see the [Matter screen](/help/topics/practice-matter) topic for setups.

## Guide topic {#help-topic}
<!-- template: dashboard/help_topic.html | path: /help/topics/{topic_id} | where: Any screen > ? icon | keywords: topic, help page -->
One topic of this guide, opened from a screen's **?** icon. It explains the screen and where to find it, with links to **Open this screen** and to the same topic **In the full guide**. **Customize** moves or hides the topic and its links.

## Administrative page {#admin}
<!-- template: admin/admin.html | path: /admin | where: System > Administrative | keywords: settings, tabs, reset to default, panels, customize, page setups -->
Pick a tab across the top. Each tab's topic above says what it holds.

Nine tabs hold panels: Users and roles, Home screen, Appearance, AI and inference, Help, Modules and marketplace, Agents and API, Migration import, and System. Click **Customize** and use the buttons on each panel to move it or hide it; each click saves right away. The setup controls sit above the panels and work as on the [Matter screen](/help/topics/practice-matter). One set of setups covers the whole Administrative page, and only you see yours. Settings on a tab never move.

## Sign in {#sign-in}
<!-- path: /login, /setup, /logout | where: Before sign-in | keywords: password, two-factor, first-run setup -->
Enter your email and password. If two-factor is on for you, enter the six-digit code next. Two-factor is optional unless an admin requires it for one of your roles.

A new install opens first-run setup at /setup, which asks for a setup code. Run `docker compose exec core /usr/local/bin/core setup-link` to print the setup link with the code already filled in. The code also shows in `docker compose logs core`. For a fresh code, run `docker compose exec core /usr/local/bin/core setup-code`. The code changes each time the core starts while setup is open, and after five wrong guesses.

## Payments {#admin-payments}
<!-- tab: payments | path: /admin?tab=payments | where: Administrative > Payments | keywords: LawPay, processor, card, refund, consultation, trust deposit -->

Open **Administrative > Payments** and pick the processor: **LawPay (built in)**, or a payment processor module you've installed and enabled with its payment permissions approved. The choice applies to new payments. With a module picked, built-in LawPay stops charging. Each payment starts in Togavsu, which authorizes that module for that one payment. Invoice autopay is offered with a module only while that module supports plans and autopay and its setup is complete; otherwise the pay page shows no autopay box.

### Connect LawPay
1. Enter the LawPay secret key, the Hosted Fields public key, and the LawPay operating and trust accounts. They're stored sealed and always show redacted.
2. Pick the Togavsu trust account that receives deposits.
3. Enter your webhook token. Togavsu never makes one for you. Until a token is set, every webhook is refused.
4. Copy the full webhook URL shown on this tab and paste it into LawPay. The URL carries the token, and this tab is the only place it's shown.

The token stays sealed; settings, the audit log, and API reads all show it redacted. Togavsu refuses a webhook with a missing or wrong token, and one larger than 1 MB. It logs every delivery it accepts and uses it only to update a LawPay payment that's still pending. A webhook never writes to the trust ledger.

### Client trust deposits run $1 to $50,000 by default
Clients make trust deposits in the portal through a LawPay Hosted Fields dialog. A pay session lasts 30 minutes by default. The card number and security code go in LawPay's secure fields; name, email, billing address, ZIP, and expiry go in plain fields. A successful charge records the trust deposit and the payment together, with any replenishment it covers.

If a card is charged but the deposit can't be recorded, the client sees the transaction number and is told to contact the firm. One email goes out through system mail. It goes to every admin and the lead attorney, plus any extra missed-charge addresses on this tab. It names the client, the matter if there is one, the amount, the trust or operating account, the transaction id, and the time. Separate extra addresses with commas or semicolons; spaces work too. Nothing retries it, and there's no recovery queue.

### Set consultation fees for intake
Use [Take consultation payment](/billing/take-payment); the fee goes into the operating account. You can arrange that screen with **Customize**. Charge a consultation fee at intake starts on. Standard fees start at $175 and emergency fees at $500. Change either amount or turn charging off here. Use whole dollars, at least $1. Every intake channel reads these settings. Blank and zero fees are refused and saved values stay in place. Turn charging off to stop collecting consultation fees. An approved fee that can't be recorded sends the same missed-charge email. Intake conversion and phone booking belong to their modules.

### A conflict No-Go refunds a card-paid consultation
Staff handle refunds in the LawPay console. The one refund Togavsu starts on its own comes with a conflict No-Go.

Attorneys, staff and admins record a No-Go and read the conflict reasons. Clients and accountants never see them. Before it starts, the client needs an email address on the matter and system mail has to be set up. Then Togavsu:
1. Looks at the matter's most recent completed payment. If it's a standard or emergency consultation paid by card through LawPay into operating, Togavsu marks that a refund has started and refunds it in full. The payment is recorded as reversed right away, with the reason "Conflict No-Go refund" and the LawPay refund id. Any other payment isn't refunded, and the audit record says why.
2. Emails the client the conflict notice.
3. In one step, clears the matter's intake answers (date of birth, opposing party, situation summary, and intake flags) and locks the client's portal account. The same step sets the matter to the Conflict No-Go status and writes a sealed conflict audit record.

The No-Go leaves contacts, matter parties, and custom fields alone, and the admin stage list can't change the Conflict No-Go status. If the client has no portal account, the audit record says "not locked."

Togavsu doesn't retry a No-Go on its own. When something goes wrong:
- If the email fails, Togavsu stops before step 3.
- If step 3 fails, every step-3 change rolls back. The refund and the reversed payment stand, as does any email already sent. Staff see the error and the refund result on the decision.
- If LawPay refunds but the reversal can't be recorded, staff see the refund id. A log entry and the missed-charge email name it as a No-Go refund.
- Recording the No-Go again reuses the earlier refund and its record. It never refunds twice. If an earlier try left the refund-started mark with no reversal, it records "refund outcome unknown: check the LawPay console" and starts no refund.

The conflict audit seal is separate from the trust ledger seal. Once sealed, a conflict audit record can only gain new login attempts, and no conflict audit record can be deleted.

### Payment plans
The Payment plans and autopay group on this tab holds the plan settings:
- **Plans can pay operating** lets a plan pay invoices through operating. It's off by default, so every plan is a trust deposit.
- **Staff can enroll by phone** lets staff take a client's authorization on a call. It's on by default.
- **Plan authorization text** is what the client agrees to. Each plan keeps a copy of the words the client saw.
- **Plan check interval** is how often Togavsu asks LawPay which installments it charged. The default is 60 minutes.
- **Who hears about failed installments** picks the lead attorney, the admins, or both. The client always gets an email. The same people hear when a client's card change can't be confirmed.

With a payment module as the **Payment processor**, plans show only if the module supports plans and you approved its contract and payment permissions. Changing the **Payment processor** moves only new plans: each plan stays with the module it was saved with. If you turn that module off or remove it, its plans say the module can't be reached, and they can't be changed or cancelled here until the module is back. A trust plan on a module deposits to the **Togavsu trust account**.

See [Payment plans](/help/topics/billing-plans) for the flow.

### Modules and agents read the LawPay public key from the API
The Hosted Fields public key is available through `GET /api/v1/payments/hosted-fields`, with `payments:read`, and in the core's card window for approved modules. The window checks the module and its staff context or public step. The other pay pages don't carry the key. The LawPay secret key stays sealed. A client, or a module acting for a client, can make that client's payments the way the portal does and nothing more. While a token acts for a client, payment or trust write access still won't let it record any other payment or trust entry.

### Payment plans and autopay
**Offer invoice autopay** shows the autopay box on the client pay page. It's on by default. Turning it off stops scheduling newly sent invoices; charges already scheduled still run until the client or staff turn that autopay off. **Default autopay limit** is the per-invoice limit the box fills in, $5,000 by default. **Autopay authorization text** is what the client agrees to; {firm_name} becomes your firm's name, and changing it leaves existing autopay as it was. **Apply autopay to the invoice** is off by default, so a paid autopay charge stays a trust deposit until staff apply it. Turn it on to have Togavsu apply each charge to its invoice, with the autopay named in the audit log. Autopay needs built-in LawPay or a payment module that supports plans and autopay. See [Invoice autopay](/help/topics/billing-autopay).
