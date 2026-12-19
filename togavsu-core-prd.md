# Togavsu core PRD

Nov 6, 2026 · @Patrick

Status: approved scope, ready to build. Every decision below is final for this build. Nothing in this document waits on Patrick.

## 1. What we're building

Togavsu is a ground-up practice management system for solo and small law firms. This PRD covers the core only: the minimum usable practice management, plus the module interface everything else plugs into.

The core ships as signed Docker images that a firm installs with Docker Desktop. It's free to download, self-install and modify. Togavsu is source-available, not open source.

Core scope, in one line: contacts, matters, time with invoicing, trust balances, calendar and deadlines, files and storage, the document editor, Doc Tender, the database, the starting dashboards, the admin dashboard, LawPay card payments (section 8.23), and the module runtime.

Out of core scope (modules, interface only): document templates and assembly, discovery/RFP, intake and questionnaires, email, Zoom, client portal, QuickBooks sync, record importers, the matter wiki, and a self-hosted mail server later. LawPay card payments moved into core by Patrick's decision of Dec 3, 2026 (section 8.23).

## 2. Fixed decisions

- **Stack:** Go on Postgres. Postgres is the standard database. The data layer is written so SQLite can be added later without touching domain code (section 6).
- **Install:** Docker Desktop. Images are signed with Cosign. A native installer can come later; nothing in this build blocks it.
- **No end-user restarts:** settings changes, module installs and core updates all apply while the system runs. Core updates apply themselves overnight.
- **Replaceable domains:** time/invoicing, trust and calendar can each be replaced by a module.
- **Roles:** admin, attorney, staff, accountant, client.
- **Trust below zero:** never blocked; always flagged; the flag emails the admin and the responsible attorney.
- **Marketplace:** modules must be signed. The operator does not review, test or vouch for modules; automated safety scans gate marketplace versions (section 10). The operator can flag a module and can pull it from the marketplace. Firms that already run it keep it; the firm admin decides what to do.
- **Every feature has an API endpoint agents can use.** The UI calls the same endpoints.
- **Everything adjustable is on the admin page.** No tunable value lives only in code or in env files (section 8.7).
- **One file store:** every file is a core file record; its bytes sit on the storage backend the admin picks. No module keeps a file store of its own (section 8.19).
- **Document editor:** the core edits documents with LawCraft, pinned to one commit (section 8.20).
- **Doc Tender:** every file is processed when it arrives, never in a nightly batch, and its Markdown copy is kept for good (section 8.21).
- **One database:** modules extend it in schemas of their own and link to core records; they never copy them (section 9.9).

## 3. License and distribution

- **Code license:** a source-available license modeled on the Business Source License 1.1. Additional Use Grant: any firm may download, install, run and modify Togavsu for its own practice at no charge. Anyone hosting Togavsu commercially, or serving it to other firms, needs a commercial license: $500 per year plus $2 per seat per month for every seat the host serves. No change-date conversion; the source stays under these terms. The build places this text in LICENSE and a plain-English summary in LICENSE-SUMMARY.md.
- **Paid modules:** allowed. Module authors set their own license and price.
- **No license enforcement in code.** The core has no license keys and no phone-home for licensing. The admin dashboard shows the active seat count so a host can bill from it.
- **One install per firm.** The core is single-tenant. A commercial host runs one stack per firm.
- **Ownership:** the software belongs to Chariton Media. Source lives in the GitHub repo CharitonMedia/togavsu. Images publish to GitHub Container Registry under the CharitonMedia organization.
- **Marketplace listing is separate from the code license.** The license governs the code. Listing, flagging and pulling a module are marketplace terms, set by the marketplace operator, and don't change anyone's rights to code they already have.

## 4. Users and roles

A user holds one or more roles. Patrick, for example, is admin and attorney. Access decides what data a user can see; the UI never decides it.

| Role | Can do |
| --- | --- |
| Admin | Everything, including firm settings, users, roles, matter walls, modules, updates, backups, API tokens, audit log |
| Attorney | All practice work; approve and send invoices; trust withdrawals and transfers; conflict decisions; see attorney-only fields. No firm settings, firm user accounts, roles or access changes |
| Staff | Everything an attorney does: all practice work, billing, trust, conflict decisions, approvals, and attorney-only fields and files. No firm settings, firm user accounts, roles or access changes (decision of Dec 18, 2026); client portal accounts are practice work, as section 9.3 keeps them |
| Accountant | Read-only: invoices, payments, trust ledgers, reconciliations, billing reports, exports. No notes, no files beyond receipts and invoice PDFs, no conflict reasons, no sensitive contact fields |
| Client | API access to their own matters' shared items only, plus the section 8.23 LawPay pay routes for their own matters; no other payment or trust writes. The client portal module supplies the client UI |

Rules:

- All staff, attorneys and admins see every matter unless a matter has a wall. An admin can wall a matter to named users; every other attorney, staff member, accountant and client loses it from lists, search, widgets and the API. No wall keeps an admin out: every admin keeps every walled matter, named on the wall or not, and any admin can change a wall (decision of Dec 11, 2026, docs/decisions/2026-12-11-admins-pass-walls.md).
- Attorney-only fields (conflict reasons, encrypted identifiers such as SSN and EIN) and attorney-only files are shown to attorneys, staff and admins and kept from clients, accountants and a module reading as itself. The contact page shows an SSN or EIN masked to its last four digits; Show brings up the full number and writes a history row for each view.
- Permissions are checked in the service layer on every read and write, so the API, the UI, widgets and modules get identical answers.

## 5. Core records

The record set follows Nolan PMS Unified closely, cleaned up. All tables carry id (UUIDv7), created\_at, updated\_at and created\_by. Money is stored as integer cents. Timestamps are UTC; display uses the firm's time zone. This is the base: the records every firm needs and every module links to, so no module defines them again (section 9.9). Unified fields not listed here, such as gender, marital status or employer, are custom fields (section 8.14).

**Contacts**

- contacts: kind (person or organization), name parts, full name, preferred name, also known as, date of birth, date of death, encrypted SSN or EIN, organization fields (entity type, formation state and date), archived flag, source.
- contact\_addresses, contact\_emails, contact\_phones: many per contact, each with a label, primary flag and effective-from/effective-to dates, so history is kept instead of overwritten. Phones are stored in E.164.
- contact\_tags: free tags, many per contact.

**Matters**

- matters: matter number (format YYYY-NNNN, firm-configurable prefix), name, practice area, status, stage, case number, court, county, client position, opened on, closed on, close reason, statute of limitations date, billing type (flat, hourly, mixed, contingency, pro bono), flat fee amount, matter rate, responsible attorney, assigned staff, referral source.
- Status is the matter lifecycle: prospect, open, on\_hold, closed, and the fixed, system-defined **Conflict No-Go** (conflict_no_go). Every core matter supports Conflict No-Go; core sets it through section 8.23. Stage remains a free list per practice area that the admin maintains; modules such as intake may add stages. The admin's stage list does not define or control Conflict No-Go.
- Every matter has four core-defined intake fields: intake_dob, opposing_party, situation_brief and intake_flags. Intake modules write these matter fields through core; they are separate from the admin custom fields in section 8.14. Section 8.23 clears the first three to null and intake_flags to an empty list. The matter also carries intake_conflicts_result, which section 8.23 sets to no_go.
- A matter can always close. An unpaid invoice balance or a nonzero trust balance raises a warning on the close screen; neither blocks the close.
- matter\_parties: matter, contact, role, primary flag, role attributes, service address, notes. Roles: client, opposing party, opposing counsel, prosecutor, judge, expert, witness, co-counsel, guardian ad litem, referrer, officer, authorized user.
- matter\_walls: matter and the users allowed in.

**Lists the admin keeps**

- practice\_areas: name, matter types, stages in order, active flag. Matters, stages, custom fields and default folders hang off it.
- counties: name and state, seeded at first run with the counties of the firm's state; the admin adds others.
- referral\_sources: name, kind (person, organization, advertising, web, other), linked contact, active flag.

**Staff, auth and permissions**

- users: name, email, roles, active flag, default hourly rate, linked contact (for client users).
- sessions, password credentials (Argon2id), TOTP secrets, recovery codes, API tokens.
- TOTP two-factor is optional for every role by default; an admin can require it for any role, admin included. Any user can turn it on for their own account. (Changed 2026-11-13 at Patrick's direction; it was required for admin, attorney, staff and accountant.)
- Sign In Without a Password is an admin setting on the Security tab, off by default, for test and demo installs. While it is on, a known, active account signs in with its email alone, except where the next step would be enrolling two-factor: then the real password is still required. A user with two-factor set up still gives a code. Each sign-in that skips the password is recorded in the audit log, and turning the setting off does not sign out anyone already signed in. (Added 2026-11-17 at Patrick's direction for his test install: "remove the password requirement completely.")

**Firm settings**

Settings live in a settings table, one row per setting, and are set on the admin page (section 8.7). They include firm name, address, phone, logo, time zone, time increment, default rates, activity types, expense types, invoice numbering and terms, grace period, late interest (off by default), trust accounts, system mail (SMTP), update window and backup retention.

**Fee agreements**

fee\_agreements: matter, fee type, amount, services description, status (draft, sent, signed, void), signed date, void reason, the signed copy (a file record, section 8.19). One active agreement per matter. E-signature belongs to a module; the core stores the record and the signed file.

**Time and expenses**

- time\_entries: matter, user, date worked, increments, description, activity type, billable flag, rate, invoice (once billed), source (manual, timer, API, module id).
- Increment defaults to 6 minutes (0.1 hour). The admin can set 1, 6, 10 or 15 minutes.
- timers: one running timer per user per matter, up to the firm's timers-per-person setting (default 3, as in the staff portal); a timer may start before its matter is picked. A timer stopped without review saves as a draft time entry; a timer saved through the review form saves as a reviewed entry. (Changed 2026-12-08 at Patrick's direction; see docs/decisions/2026-12-08-timers-like-staff-portal.md.)
- expenses: matter, date incurred, description, amount, expense type, billable flag, markup percent, receipt (a file record), invoice once billed. Expense markup is the firm's option, not a rule the software imposes: it is off by default, and while it is off a new expense gets markup 0. When the admin turns it on, a new expense takes its expense type's own markup percent if the type has one, else the firm default percent; nothing bars any expense type from markup. An expense keeps the markup stored on it, so turning markup off later does not change what it bills. An invoice line shows only the billed amount for an expense unless the firm turns on showing the cost and markup percent. (Changed 2026-12-08 at Patrick's direction; see docs/decisions/2026-12-08-page-layouts-and-redesigns.md.)

**Invoices and payments**

- invoices: matter, number, date, status (draft, sent, viewed, paid, void), line items (time, expense, flat fee, adjustment), subtotal, adjustment and reason, interest, total, amount paid, balance due, write-off and reason, void reason, dispute status and notes, sent at, paid at, client message, internal notes.
- Billing flow: draft from unbilled time and expenses, attorney approves, the system sends the PDF by system mail or the user downloads it. Voiding an invoice releases its time and expenses back to unbilled.
- payments: contact, matter, amount, destination (operating or trust), method (cash, check, card, ACH, internal transfer, other), reference number, status (pending, completed, failed, reversed), applied invoice, related trust entry, source (manual, API, module id). The built-in LawPay processor (section 8.23) writes payments with source lawpay, which only it may set; other payment processor modules write payments through the API.

**Trust**

- trust\_accounts: the firm's trust bank accounts.
- trust\_ledger: append-only. Entry types: deposit, withdrawal, transfer to operating, refund, adjustment. Every entry names the client, the matter, the amount, the method, the description and the user. Corrections are reversal entries; no entry is ever edited or deleted.
- Balances: per client per matter, per client, and per trust account, computed from the ledger and cached for display.
- trust\_flags: raised automatically (section 8.4).
- trust\_replenishment\_requests: matter, client, amount requested, threshold that triggered it, message, status (active, satisfied, cancelled). A matter can carry an evergreen minimum; dropping below it creates a request.
- trust\_reconciliations: monthly; records the bank statement balance and date, compares it to the ledger total and the sum of client balances, and stores the result and any difference.

**Notes, conflicts, calendar, audit**

- notes: matter or contact, author, title, body, pinned, tags, status (active, archived).
- conflict\_records: name, aliases, date of birth, relationship (prior client, opposing party, other), scope (client or matter level), attorney-only reason, matter reference, date range, source.
- conflict\_reviews: matter, matched record, confidence score, decision (clear, escalate, no go), attorney-only reason, decided by and when.
- conflict_audit_records: core-owned Conflict No-Go records and seals, defined in section 8.23; separate from trust ledger sealing.
- calendar\_events: title, kind (court date, client meeting, deadline, block, other), start, end, all-day, matter, location, travel minutes, notes, attendees (users).
- deadlines: matter, title, due date, responsible user, status (open, done, waived), reminder offsets, done by and when.
- audit\_log: append-only; every create, update and delete across the core, with actor, role, source (UI, API token, module id), entity, field, old value, new value, reason and timestamp.
- events: the append-only stream behind the case timeline and the activity feed: actor kind (staff, client, agent, module or System), actor, action, record, matter, summary, client-visible flag and time. Every write and every file download adds one.

**Files, editor and Doc Tender**

- files: name (the file's one name, section 8.21), extension, matter, contact, folder, category, status (draft, final, executed, filed, received; none shows no tag), origin (firm or received), attorney-only flag, shared-with-client flag, source (upload, client upload, editor, email, Zoom, drop folder, importer or module id), the name it arrived with (kept for page order and audit, never shown as its name), fields a person locked (name, category, matter, grouping), current version, trashed at and by. Receipts, signed fee agreements and invoice PDFs are file records too.
- file\_versions: file, number, storage backend, storage key, size, SHA-256, media type, saved by and when, how (upload, editor, editor run, conversion, grouping, module), note, quarantined flag. A version never changes.
- file\_renditions: file version, kind (Markdown copy, PDF preview, grouped PDF), its own version number, storage backend and key, size, SHA-256, made by and when. Markdown copies are kept for good.
- file\_links: typed links between files: photos to the PDF made from them, a conversion to its source, an email to its attachments.
- storage\_backends: kind (local disk, network path, S3-compatible, Dropbox), name, settings (encrypted), encryption on or off, default flag, health, backed-up flag. storage\_moves: from, to, scope (all files or one matter), status, progress, confirmed by.
- edit\_locks: file, user, since, last renewal.
- court\_profiles: the firm's own LawCraft court profiles as JSON, verified flag, verified by and when.
- doc\_categories: name, description, tier (high or standard) and folder, both kept for the firm's own use (Doc Tender files nothing into the folder; section 8.21), active flag.
- doc\_tender\_jobs: file version, stage, status, attempts, next attempt, last error, lease.
- doc\_tender\_units: job, unit (page, photo, sheet or media window), method, model, text, check result.
- doc\_tender\_results: file version, name parts, summary, category and how it was set (fixed rule, category model, categorizing model or person), discovery tags, critical fields (names, dates, amounts, case numbers) each cited to its page or timestamp, confidence per field, matter match.
- doc\_tender\_exceptions: file, kind, opened at, detail, status, resolved by, when and how.

Model calls and their cost go to the AI call log (section 8.7).

## 6. Architecture

**Containers (one Docker Compose project):**

- **caddy:** TLS and reverse proxy; the single entry point on one domain.
- **core:** the Go application; web UI, REST API, MCP endpoint, background jobs.
- **postgres:** Postgres 17 with a named data volume.
- **laya:** the category model Doc Tender uses (section 8.21). It runs the signed togavsu-laya release image (section 11.1) on the processor. It has no network access beyond the core. The model folder is an install setting (TOGAVSU_LAYA_MODEL_DIR), so a firm can retrain the model and switch to its own. Patrick's Dec 8 ruling has Laya run on the processor when the computer has no graphics card, so a firm with an NVIDIA card may add deploy/laya/compose.gpu.yaml, which builds a local GPU image of the same service on its own machine; that firm-built image is outside the signed release and the release compose never uses it.
- **laya-train:** retrains the category model on the training file from the Doc Tender tab (section 8.21). It runs the same signed togavsu-laya image, starts only when an admin runs it by hand, has no network at all, and writes the new model and its comparison report into the firm's Laya models folder; nothing changes until the firm points TOGAVSU_LAYA_MODEL_DIR at the new folder.
- **supervisor:** a small Go service with Docker socket access. It runs updates, starts and stops module containers, and takes backups. The core never touches the Docker socket; it asks the supervisor over an authenticated local API.
- **modules:** one container per installed module.

**Core application:**

- Go, standard library HTTP with the chi router; pgx for Postgres; sqlc for typed queries; goose migrations embedded in the binary.
- UI: server-rendered Go templates with HTMX. The home screen grid uses gridstack.js. No SPA framework.
- Background jobs run in the core process from a Postgres-backed job queue (Doc Tender processing, file moves, reminders, flag emails, update checks, marketplace polling, cache rebuilds).
- Settings reload live; no setting requires a restart.

**Data layer rules (so SQLite can be added later):**

- Domain code talks to repository interfaces, never to SQL directly.
- Queries stay in portable SQL. No Postgres-only features in core queries: no jsonb operators, no arrays, no pg\_trgm, no stored procedures, no triggers carrying business logic.
- JSON columns are stored and read whole, parsed in Go.
- Money in integer cents; IDs as UUIDv7; timestamps UTC.
- Fuzzy name matching for conflicts runs in Go (normalized names, trigram and phonetic scoring), not in the database.
- sqlc query files sit in a per-dialect folder; only the Postgres folder ships in this build.
- Core tables live in the Postgres schema core; each module's tables live in a schema of its own (section 9.9). When SQLite is added, a schema maps to a table-name prefix.
- The base grows only by migrations. Core and module migrations are numbered SQL files with checksums, recorded in schema\_migrations (owner, version, checksum, applied at). Each runs once, in its own transaction, expand-then-contract, while the system runs. A changed checksum on a migration that already ran stops the update.

**Updates without restarts:**

- Each night in the firm's update window (default 2:00 to 4:00 a.m. firm time), the supervisor checks the registry for a newer signed core image.
- It verifies the Cosign signature against the Togavsu release key, backs up the database, runs migrations, starts the new core container, waits for its health check, switches caddy to it and stops the old one. Users see no interruption.
- Migrations follow expand-then-contract so the old and new core run against the same schema during the swap.
- A failed signature check, download, backup, migration or health check stops the update and keeps the running version. What happens to the database depends only on how far the update got, as the table below says (decision 2026-12-11-failed-update-after-start). After a restart the supervisor reads its update journal, the undo's own report and the restore journal, and applies the same table.
- The admin can change the window or pause updates. Updates never apply outside the window unless the admin starts one.

| Where the update stopped | The database | The admin |
| --- | --- | --- |
| 1. Before the pre-update backup (the snapshot) exists | Nothing was applied, so it stays as it is. An update never changes the database before its snapshot exists. | Emailed that the update stopped. |
| 2. Snapshot taken, new core never started: migrating, undoing, a fault writing the update journal, the new core not created, or created and never started | If no update database changes were made, leave the live database untouched. If the undo's report says it committed, the rolled-back database stays. Otherwise (a migration with no down section, an undo that failed, was cut off or can't be read, or a migration or undo whose outcome is unknown) the snapshot is restored, once. Nothing is left partial. | Emailed what failed and what was put back. |
| 3. New core started: Togavsu asked Docker to start it, unless Docker shows the container still created and never started | The database changes stay, since the new core may have saved data on them. | Emailed which snapshot to restore. Restoring it is the admin's call. |


**Backups and logs:**

- Backups run through the backup system below.
- Audit log is kept forever.
- Application and access logs are kept 400 days by default so year-over-year comparison works. Nothing shortens retention without the admin changing the setting.

**Backup system:**

- **Automatic:** a nightly full backup (the database with every module schema, file bytes from every storage backend, copied once per version since versions never change, and module data volumes) and one before every update. Kept 30 days on the local backup volume by default; the admin can raise it.
- **Download:** the admin can make a backup on demand from the admin dashboard and download it to their computer as one archive file.
- **Other destinations:** the admin can add destinations that receive a copy of every automatic backup: a local or network path (an SMB or NFS share mounted into the stack), S3-compatible storage, or SFTP. Each destination has its own retention. A failed copy emails the admins.
- **Encryption:** every archive is encrypted with AES-256 using a backup passphrase the admin sets at first run. Restore asks for it.
- **Restore:** the admin uploads a backup file, or picks one from the list or a destination. The supervisor checks the file, takes a safety backup of the current state, restores, and brings the core back with no manual steps. Restore is the one operation that interrupts users; the dashboard warns before it starts.
- **Checks:** every backup is checksummed when written and when copied. Once a month the supervisor test-restores the newest backup into a temporary database and compares record counts. Only failures email the admins.
- **API:** /api/v1/backups (list, create, download, delete), /api/v1/backup-destinations (add, edit, test, remove) and /api/v1/restores (start, status), admin scope only, and the same operations through /mcp.

**Security:**

- The source is public, so assume attackers read it. Every endpoint authenticates and authorizes in the service layer.
- Sensitive fields (SSN, EIN, TOTP secrets, module secrets) are encrypted with AES-256-GCM using a key the installer generates and stores in a Docker secret.
- Strict Content Security Policy; CSRF tokens on form posts; secure, HTTP-only, same-site cookies; login and API rate limits; lockout after repeated failed logins.
- Secrets never reach logs or the audit log.

## 7. API for agents

- REST JSON under /api/v1. Every core feature has endpoints; the UI uses the same handlers.
- OpenAPI 3.1 spec generated from the code and served at /api/v1/openapi.json.
- An MCP endpoint at /mcp exposes the same operations, generated from the OpenAPI spec, so agents can connect directly.
- Auth: session cookie for the browser; bearer tokens for agents and modules. Tokens are issued in the admin dashboard, tied to a user or module, scoped (for example time:write, trust:read), and revocable.
- Writes accept an Idempotency-Key header. Lists use cursor pagination and filters.
- A bulk endpoint per record type validates and writes batches in one transaction and rejects the whole batch when anything fails to validate or reconcile. Importer modules use it.
- Events: every write emits an event (for example matter.created, time\_entry.updated, trust.flag\_raised). Modules subscribe in their manifest; the core delivers events by signed webhook with retries.

## 8. Feature requirements

### 8.1 Contacts and matters

- Create, edit, archive and search contacts and matters; search covers names, aliases, emails, phones, matter numbers and case numbers.
- Matter screen: header (number, name, status, client, responsible attorney), tabs for parties, time, expenses, invoices, trust, calendar and deadlines, notes, and any tabs modules add.
- Every edit lands in the audit log.

### 8.2 Conflicts

- Running a conflict check on a matter searches contacts, matter parties and conflict records by name, alias and date of birth.
- Hits come back scored. An attorney, staff member or admin records a decision per hit: clear, escalate or no go. Reasons are attorney-only fields, shown to the firm and kept from accountants and clients.
- New matters show an unchecked-conflicts badge until every party has a check.

### 8.3 Time, expenses and invoicing

- Quick time entry from anywhere (global shortcut and home-screen widget), timers, and bulk entry.
- Invoice drafts pull unbilled time and expenses for a matter or a date range; flat-fee matters bill the fee.
- Payments apply to invoices; trust-to-operating transfers apply to invoices and post a matching trust ledger entry.
- Invoice PDF rendered in the core with the firm's logo and settings.
- Reports: unbilled time, time by user, AR aging, payments received, write-offs. CSV export on every report.

### 8.4 Trust

- Deposits, withdrawals, transfers to operating, refunds and adjustments, each written to the ledger.
- **Below-zero rule:** any entry that takes a client's balance (per matter or overall) below zero posts normally. It's never blocked; a firm may be making an adjustment on paper offline. The core raises a trust flag, emails the firm's admins and the matter's responsible attorney, and shows the flag on the trust alerts widget until an attorney or admin resolves it with a note.
- Replenishment requests trigger at the matter's evergreen minimum and appear on the dashboard.
- Monthly reconciliation: enter the statement balance; the core shows ledger total, sum of client balances, and the difference, and stores the result.
- Reports: trust balances by client, client ledger, account ledger, reconciliation history.

### 8.5 Calendar and deadlines

- Day, week and month views; per-user and firm-wide; filter by matter and kind.
- Deadlines with reminders by email and on the dashboard; overdue deadlines show on the home screen until marked done or waived.
- A read-only iCal feed per user and per firm, with a revocable secret URL, so events show in Google or Outlook calendars. Two-way calendar sync belongs to a module.

### 8.6 Home screen

- A 12-column widget grid, like an Android home page. Users show, hide, add, remove, move and resize widgets.
- Access decides which widgets and which data a user gets. A widget never shows data its viewer can't read through the API.
- Each user's layout is saved per user. A user can also save the current layout by name, up to 10 saved layouts per user on each page, and rename, overwrite or delete any of them. One saved layout can be marked as the user's default. Reset offers the user's default saved layout first, then their other saved layouts and the role default; picking one restores it exactly. A user with no saved layouts goes straight to the role default. The admin sets the default layout for each role. Saved layouts belong to the user and survive core updates and role changes; a widget the user can no longer see, or whose module was removed, drops out when the layout loads and the rest stay in place. Records: home\_layouts. API: /api/v1/me/layouts (list, create, rename, update, delete, set default, apply).
- **Other pages:** a page with panels, such as the matter page, uses the same layouts. Each user arranges, shows and hides that page's panels, kept per user and per page, and saves named setups for it with the same rename, overwrite, delete, default and Reset; the cap of saved layouts counts each page on its own, and a page's default setup opens when the user has no working arrangement there. Home keeps its own layouts, and a setup saved on another page never reaches it. Records: home\_layouts, keyed by page. API: the same routes with page=, and /api/v1/layout-pages lists each page's panels.
- Core widgets, with the page each opens: my time today and this week (time entries for that user and period), running timer (that timer's time entry), unbilled time (unbilled time and expenses), my open matters (matters list, the user's open matters), upcoming deadlines (deadlines page, same date range), today's calendar (calendar, today in day view), trust alerts (trust flags), replenishment requests (replenishment requests), AR aging (AR aging report), recent activity (Activities Feed), pending conflict checks (conflict checks), module alerts (admin; module alerts on the admin dashboard).
- **Click-through:** clicking a widget's title opens the full page that holds the information the widget shows, with the same filters, sort and date range; upcoming deadlines opens the deadlines page filtered to the same dates. Clicking one row in a widget, such as one deadline or one matter, opens that record. The page applies the same access the widget does, so a click never shows more than its viewer can read and walled matters stay hidden. Clicks don't open anything while the layout is being edited. Back returns to the home screen as it was. Every core widget names its target; a module widget opens the target its manifest declares, normally one of the module's own tabs, with the widget's filters passed along, and the core checks the viewer's access there too.
- Module widgets appear in the same picker once the firm approves them.

### 8.7 Admin page

Every value in Togavsu that a firm might want to change is set on the admin page (the admin dashboard, at /admin), never hard-coded. The page is organized in tabs, listed in a sidebar under five groups (Firm, Practice, Documents, Look and screens, System). Each setting shows its current value as a labeled field with a one-line explanation; once its value differs from the default, it also shows the default and a Reset to default button (docs/decisions/2026-12-07-admin-settings-layout.md). Labels are a few words in sentence case; the explanation line carries the detail. Every field on a tab lines up in one column at one width, and money fields show a $ sign. Each tab has one Save changes button at the bottom: it saves only the settings whose value changed, checks every changed value first and saves none if any is refused, showing the reason next to that field. Reset to default stays a per-setting action. A change applies on the next request with no restart and goes to the audit log with the old and new values.

**No hard-coded tunables:** every setting is declared once in the core's settings registry (key, type, default, allowed range, tab and help text) and stored in the settings table. Code reads settings only through the registry. Every default named anywhere in this PRD is the value its setting starts with, and the admin can change it. Env files and Docker secrets hold only what the core needs before it can read the database: the database connection, the encryption key, the domain caddy serves and the supervisor's local API secret. The Togavsu release signing key ships in the image and is not a setting, because changing it would switch off the update signature check. Fixed rules are not settings either: the trust ledger is append-only, the audit log is kept forever, a below-zero trust entry always flags, and permissions are checked in the service layer.

Tabs:

- **Firm profile:** firm name, short name, address, phone, email, website, logo, time zone, matter number format and prefix (default YYYY-NNNN).
- **Users and roles:** add, edit and deactivate users; roles; default hourly rate; bar number and state for attorneys; linked contact for client users; matter walls.
- **Security:** two-factor by role (default optional for every role, admin included; the admin can require it for any role), Sign In Without a Password (default off; test and demo installs only, section 5), longest idle time before sign-out (default 12 hours), failed sign-ins before lockout (default 5), lockout length (default 15 minutes), API rate limit (default 600 requests a minute per token).
- **Practice:** practice areas and their stages, matter markers, custom fields, party roles, case number patterns (default Missouri docket numbers), lowest conflict score shown (default 60 out of 100).
- **Time and billing:** time increment (default 6 minutes; 1, 6, 10 or 15), default rates, activity types, expense types, expense markup on or off (default off), default expense markup (default 0 percent) with an optional percent for each expense type, whether invoices show an expense's cost and markup (default off), timers per person (how many timers one person runs at once; default 3, as in the staff portal), invoice numbering, payment terms (default due in 30 days), grace period (default 15 days), late interest (default off; the rate when on), fee items catalog, default client message on invoices. (Changed 2026-12-08 at Patrick's direction; see docs/decisions/2026-12-08-page-layouts-and-redesigns.md and docs/decisions/2026-12-08-timers-like-staff-portal.md.)
- **Trust:** trust accounts (bank, account name, IOLTA flag, last four digits), extra recipients for trust flag emails (the admins and the responsible attorney always get them and can't be removed), default evergreen minimum for new matters (default none), monthly reconciliation reminder day (default the 5th).
- **Payments:** payment processor (default LawPay built in; or an enabled payment processor module); LawPay secret key, LawPay operating account id and LawPay trust account id (default unset; entered at runtime, sealed and redacted on every settings, audit and API read); Hosted Fields public key (default unset; entered at runtime; not secret: returned by GET /api/v1/payments/hosted-fields to callers with payments:read to set up the card iframe, and not shown elsewhere); the Togavsu trust account that receives LawPay deposits (default unset); LawPay API address (default https://api.8am.com/v1); Hosted Fields script address (default https://cdn.affinipay.com/hostedfields/1.5.3/fieldGen_1.5.3.js); charge a consultation fee at intake (default on); consultation fee (default $175); emergency consultation fee (default $500); both fees use whole dollars, at least $1; validation refuses a blank or zero fee with a plain message; to stop charging, the admin turns the switch off; the fees set the amount for consultation charges through core LawPay and for consultation processor payments when they start; other payments, including deposits, are unchanged; manual and bulk entries keep the entered amount; minimum deposit (default $1); maximum deposit (default $50,000); pay session length (default 30 minutes); webhook token (default unset; entered at runtime, sealed and redacted on every settings, audit and API read except the admin-only Payments tab, which shows the full webhook URL with the token to paste into LawPay; Togavsu does not generate it); extra missed-charge email recipients (default none; the admins and the responsible attorney always get it). (Changed 2026-12-08 at Patrick's direction; see docs/decisions/2026-12-08-consultation-fee-switch.md.)
- **Calendar:** default reminder offsets (deadlines 7 days and 1 day before; events 1 day before), iCal feeds (on or off, revoke links), available dates defaults (range three months, purpose "one day trial", title "AVAILABLE DATES FOR HEARING").
- **Files and storage:** storage backends (local disk, network path, S3-compatible, Dropbox) with a Test button each, the default backend (default local disk), encryption per backend (always on for S3-compatible and Dropbox; default on for local disk and network paths, where the admin can turn it off), which backends backups copy (default all; excluding one shows a warning), largest upload (default 2 GB), default folders per practice area (default Correspondence, Pleadings, Discovery, Evidence, Client documents, Billing, Notes), the drop folder on or off for each network path, Move files.
- **Document editor:** the LawCraft commit in use (read only), edit lock timeout (default 5 minutes without a renewal), editor runs at once (default 2) and each run's time and memory limits (default 60 seconds and 1 GB), PDF previews (default on), the firm's court profiles.
- **Doc Tender:** on or off (default on), the naming pattern, the categories with their descriptions, tiers and folders, the category model's confidence (default 0.955) and address (default http://laya:8000), the court email domains whose mail is filed as a court notice (default none), a training file to download for retraining the category model, quiet time before photos are grouped (default 10 minutes), the retry schedule, review queue recipients (default the admins), the needs-attention email (default 7:00 a.m. firm time), and spend by day, matter and file type. Its models are on the AI tab.
- **Home screen:** each role's default layout and widgets, saved layouts allowed per user (default 10).
- **Lists and search:** search start (default 2 characters) and delay (default 180 ms), hits per scope (default 5 in All, 8 in one scope), Activities Feed window (default 30 days) and page size (default 100), notes page size (default 25).
- **Notifications and mail:** SMTP settings, routing system mail through the email module, firm default channels for each notification kind (section 8.17), problem report recipients (default the admins).
- **Appearance:** colors, presets, typography, text size, names and labels, and the firm's default mode (section 8.17).
- **AI and inference:** below.
- **Help:** the firm's help sections and items (section 8.11).
- **Modules and marketplace:** installed modules with install, configure (each module's settings form from its manifest), permissions, enable, disable and remove; which module replaces time, trust or calendar; the Chariton Media module key (trusted by default; the firm admin can remove it and restore it) and trusted local signing keys ([alpha release decision](docs/decisions/2026-12-04-alpha-release-pipeline.md)); marketplace address (default the Togavsu marketplace); alert check frequency (default daily); marketplace alerts.
- **Updates:** update window (default 2:00 to 4:00 a.m. firm time), pause updates, update now, update history.
- **Backups and logs:** nightly backup time (default 1:00 a.m. firm time), local retention (default 30 days), destinations each with its own retention, monthly test-restore day (default the 1st), backup now, download, restore, application and access log retention (default 400 days).
- **Agents and API:** API tokens and scopes, webhook retries (default 8 over 24 hours), llms.txt (show or hide the firm name; the firm paragraph).
- **System:** seat count, audit log viewer, problem reports.

**AI and inference tab:** the one place every AI call made through Togavsu gets its provider, model and key.

- **API keys:** one per provider, encrypted like other secrets, with a Provider check button that tests each key. Providers: Anthropic, OpenAI, any OpenAI-compatible endpoint, and a local endpoint by URL.
- **Primary and secondary provider:** each with a fast model and a strong model. A call that fails, or gets no answer within the timeout (default 30 seconds), goes to the secondary provider. There's no secondary until the admin sets one.
- **Per-task overrides:** any task a module declares (for example search, drafting or summaries) can run on its own provider and model, with its own fallback.
- **Doc Tender tasks:** OCR, photo description and grouping, transcription, labeling and categorizing, each with a model and a check model. Each provider also names its speech-to-text model for transcription. Labeling and categorizing default to gpt-6.1-sol on OpenAI once an OpenAI key is set, and to the primary provider's strong model otherwise; the firm may pick any provider for them, a local endpoint included, and a local endpoint's address, with local picked as the primary provider, starts Doc Tender without a cloud key. Each check model defaults to the secondary provider's model for that task, or to the primary provider's other tier when there's no secondary. Doc Tender tries the check model last, when the task's model keeps failing.
- Modules ask the core to run AI calls through the API under the ai:use scope and never hold keys. Every call logs the task, provider, model, tokens, whether it fell back, and the user or module that asked. Doc Tender (section 8.21) is the core's only AI feature, and it runs on these settings like any module.

API: /api/v1/settings (list every setting with its tab, value and default; update and reset for admins), also through /mcp.

### 8.8 System mail

The core sends its own system mail (trust flags, deadline reminders, invoices, password resets, update failures, module alerts) through SMTP settings the admin enters. The firm's full mail system is the email module's job; when the email module is installed, the admin can route system mail through it.

### 8.9 App shell: sidebar and header

Every staff screen uses one shell, carried over from Nolan PMS Unified: a sidebar on the left, a header across the top, and the page beside them.

**Sidebar:**

- 240 pixels wide, full height. At the top, the firm's short name with a label under it (default "Staff portal"); the admin sets both.
- Top band, no heading: Home, Matters, Contacts, Calendar, each with an icon. Matters shows a count of active matters.
- Sections below, in this order: Communications, Documents, Litigation, Money, Intake, Activity, System. A section with nothing visible in it is hidden.
- Core entries: Notes (Communications); Time Entries, Billing / Generate, Invoices with a draft count, Payments, and a Trust subgroup holding Trust Ledger, Trust Balances and Trust Replenishment (Money); Activities Feed (Activity); Administrative, admin only, and Help & Training (System).
- Modules add entries through their manifest: section, subgroup, label, icon, order, and an optional count badge in a normal or warning tone. Unified's Messages with an unread count, Unfiled Emails with a warning count, Zoom, Templates, Discovery, Intake Admin and Veterans Evaluations all become module entries this way. A module can also place one panel in a slot under the top band, where Unified shows the Zoom softphone.
- Subgroups collapse and expand. Each user's choice is saved with the user, so it follows them to another computer.
- The active page is marked with an accent bar on the left edge and a bold label.
- Bottom: a "Report a problem" link that opens a short form; the report is saved and emailed to the firm's admins. Footer: the user's name and role, "signed in".
- The sidebar only hides links. The service layer still decides access on every route and API call.
- One call, GET /api/v1/nav/context, returns everything the sidebar needs: admin flag, installed modules, badge counts, firm short name and label.

**Header:**

- A bar across the top of every staff page holding, left to right: the sidebar button, the search box (section 8.10), Timers, Notifications, Help, Quick create and the user chip.
- Sidebar button: collapses the sidebar to icons and back; saved per user.
- Timers: opens the running-timers panel to start, pause and stop timers. Stop and save opens the review form; a timer saved there saves as a reviewed time entry. A timer stopped without review saves as a draft time entry. (Changed 2026-12-08 at Patrick's direction; see docs/decisions/2026-12-08-timers-like-staff-portal.md.)
- Notifications: a bell with the user's unread count. It opens the recent notifications; clicking one marks it read and opens its item; "Mark all read" clears the count. Each user sees only their own. Core events that notify: trust flags, deadline reminders, replenishment requests, matter assignment, and update failures and module alerts for admins. Modules send notifications through the API. Records: notifications (user, kind, title, link, read at).
- Help: opens /help (section 8.11).
- Quick create: New matter, New person, Log time. Modules add items; Unified's New message and New email come from the portal and email modules.
- User chip: the user's initials or profile picture; clicking it opens My profile and Sign out.
- Phone width: the sidebar hides and a bottom tab bar shows Home, Matters (opens the search set to Matters), Messages when a messaging module is installed or Calendar when not, and Time.
- API: /api/v1/notifications (list, mark read, mark all read), /api/v1/timers and /api/v1/nav/context, all also through /mcp.

### 8.10 Search

- One search box in the header, with a scope picker beside it: All, Matters, People, Invoices, Files. Modules add scopes.
- Ctrl-K or Cmd-K puts the cursor in the box from any screen. Placeholder text: "Search matters, people, invoices, files (Ctrl-K)".
- Search starts at 2 characters, 180 ms after typing stops. Matching ignores case and finds the text anywhere in a field.
- What each scope searches:
  - Matters: matter name, matter number, case number and state case number. Open matters first, then newest opened.
  - People: full name, first name, last name, also known as, email and phone. Active contacts before archived, then alphabetical.
  - Invoices: invoice number. Newest first; each hit names its matter.
  - Files: file name and the full text of its saved Markdown copy (section 8.21), with a 120-character excerpt around the first match. Open matters first, then newest.
- All shows up to 5 hits per scope, grouped under scope headings; one scope shows up to 8.
- Each hit shows a title and a short subtitle (status, kind, city or matter) and opens its record. Arrow keys move through the hits, Enter opens one, Escape closes the list. With no hits: "No matches for {query} in {scope}."
- Search honors roles and matter walls in every scope: matters behind a wall, and their invoices and documents, never appear for users outside it, and attorney-only fields are never searched for users without access. (Unified limits only documents this way.)
- Portable SQL: lower-cased LIKE on indexed lower-case columns; no full-text or trigram features in the core.
- API: GET /api/v1/search?q=&scope=, also through /mcp. Module scopes are answered by the module and merged by the core. Staff only; client users get no search.

### 8.11 Help and guides

- Help & Training lives at /help, reached from the sidebar and the header's Help button.
- At the top, two guide cards: the Togavsu user guide in HTML, opening in a new tab, and the same guide as a PDF with its own table of contents for printing or reading offline.
- The guide has one source: Markdown files in the repo's /docs/guide. The build renders it to HTML and PDF and ships both inside the core image, so every install carries the guide for its own version. The build agents write and update the guide in each phase, with screenshots taken on seed data.
- **What the guide covers:** every core feature, every screen and every admin page tab. Each topic says what it does, how to use it and exactly where to find it: the menu path (for example Administrative > Time and billing > Time increment) and a link that opens that screen.
- **Getting started:** a tutorial for each role (admin, attorney, staff, accountant) that walks through the role's first day: signing in and two-factor, the home screen, and the tasks the role does most. The admin tutorial also covers first-run setup and every admin tab.
- **Help from any screen:** every screen and every admin tab has a ? icon in its title bar that opens its guide topic. The guide's search finds topics by name and by the words on the screen.
- Both guide files sit behind staff sign-in, never in public files, because they describe the system that holds client data. Client users get a 404.
- Under the guides, the firm's help sections, each holding items. An item is text, a video or an image, with a title and a sort order. A section with no items shows "No items in this section yet."
- The admin adds, edits, orders and removes sections and items in the admin dashboard; no database work is needed. Records: help\_sections and help\_items.
- **Module guides:** a module declares its help guide in its manifest. On install, the core registers the module's guide pages through the help registration API and merges them into the help center under the module's own heading: they appear in the guide's search, and the module's widgets, tabs and matter-screen items open their pages from their ? icons. A running module can also call the API to add or change its pages. On a module update the core replaces its pages with the new version's; on disable they hide; on uninstall they're removed. None of this needs a restart. A module can write pages only under its own heading.
- API: /api/v1/help/sections and /api/v1/help/items (read for all staff, write for admins), /api/v1/help/modules/{module-id}/pages (list, register, replace, remove; open to that module's own token, which gets the help:write scope for its own heading at install), plus /help/guide and /help/guide.pdf.

### 8.12 Matter screen additions

- **At a Glance:** a card at the top of every matter showing Stage, Trust Balance, Time Logged (hours and entry count), Days Open and Invoices. It also shows Files: the count, and any open Doc Tender exceptions.
- **Case Timeline:** every event on the matter, newest first, from the core's event stream: who did it (staff, client, agent, module or System), what happened and when. Client actions, such as a client downloading documents through the portal, show highlighted. Modules add their events to the same timeline.
- **Markers:** small labels in the matter header. Core markers: Pro bono; Zero fee (no fee is charged, by law or by choice; kept apart from Pro bono so a zero-fee matter never counts as pro bono work in any report); Also asked about (another practice area the client raised, with that area named; set by staff or by an intake module). The admin adds firm markers with a label and a color; modules add markers through the API. Zero-fee matters drop out of AR aging and collections. Records: matter\_markers.
- **Reopen a closed matter:** an attorney, staff member or admin reopens a closed matter with a reason. It returns to the status it held before closing, the reason goes to the audit log and the timeline, and nothing about the close (dates, close reason) is erased.
- **Matters missing a case number:** a worklist at /matters/needs-case-number listing open matters with no case number that either have a court entered or carry something shaped like a docket number in the matter name. The default pattern matches Missouri docket numbers (for example 23AR-CV00825); the admin can add patterns. Each row opens the matter; filling the case number removes it from the list. The page changes no data.

### 8.13 Firm-wide pages

- **Activities Feed (/activity):** the last 30 days of activity across the firm, newest first, 100 rows a page with paging. Rows group under Today, Yesterday, Earlier this week and Earlier this month, using the firm's time zone. Tabs with counts: All, Clients, Staff and Agents (API tokens and modules). Under Staff, a chip for each person filters to that person. Each row names the actor, the action and the matter, with a link and the time. It reads the same event stream as the timeline and honors matter walls.
- **Notes (/notes):** every note the user can see across all matters and contacts. Search title or body; filter by matter, author, tag and a from and to date. Pinned notes first, then newest; 25 a page. Notes written by an agent or module may be rich text and are sanitized before display; staff notes are plain text that keeps its line breaks. Notes gain tags (free text, many per note).

### 8.14 Edit history and custom fields

- **Edit history:** a collapsible Edit history card on matter, contact, invoice, fee agreement, time entry and expense screens. Each row shows when, who and their role, the field, the old value, the new value, the kind (create, update, delete) and any note, newest first, read from the audit log. Attorney-only values show redacted to users without access. API: GET /api/v1/{record type}/{id}/history.
- **Custom fields:** the admin defines extra fields for matters, contacts, time entries and expenses. Types: text, long text, number, money, date, yes or no, pick list and contact link. Each field has a label, an order, an optional required flag and an optional limit to chosen practice areas, so a matter shows only the fields for its area. Fields show in a Custom Fields card on the record, can be filtered on in lists, appear in CSV exports and are read and written through the API. Adding a field never changes the schema: definitions and values live in custom\_field\_definitions and custom\_field\_values. Retiring a field hides it and keeps its values.

### 8.15 Billing additions

- **Billing / Generate worklist (/billing):** two tables. Flat-fee matters list matter, client, flat fee, trust balance and a status: Needs fee amount, Awaiting trust funds, Ready to apply or Collected. On a Ready row, Apply flat fee moves the fee from trust to operating at the earning milestone; the amount is prefilled from the matter's flat fee and the user confirms it, and an attorney, staff member or admin can post it, as with any trust withdrawal. Hourly and mixed matters with unbilled time or expenses list the unbilled total, with Generate draft invoice on each row and for all selected rows.
- **Collections panel:** on every sent invoice with a balance. Apply trust (pick the client holding funds; defaults to the only funded client), Record outside payment (a payment received outside the system, recorded, never issued), and Request replenishment for the balance, linked to the invoice. Amounts are prefilled; the server requires an explicit amount on every post. An overdue invoices list sorts by age.
- **Fee items catalog:** the admin keeps the firm's standard flat-fee items: name, description, default amount, practice area and an active flag. Picking one on an invoice line, or as a matter's flat fee, fills in the text and amount, which stay editable. A deactivated item stays on past invoices. Records: fee\_items.

### 8.16 Available dates

- A calendar tool at /calendar/available-dates that lists the days an attorney is free for a hearing, formatted to file or send.
- Inputs: start date (required), end date (default three months after the start), whether to include half days, and the matter, picked by search to fill the rest: court, caption, party labels (Petitioner and Respondent, or Plaintiff and Defendant), each party's name, case number, which side the firm represents, purpose (default "one day trial"), who to coordinate with, title (default "AVAILABLE DATES FOR HEARING") and a service date.
- A day is busy when the attorney has a court date, a block or an all-day event on it. With half days on, a day with only a morning or only an afternoon free is listed as that half.
- Output as a pleading (caption, title, the dates, certificate of service) or as a letter (recipient, address, Re line, salutation). The result shows in a panel with Copy and Download.
- Read only: it never creates, changes or deletes a calendar event. API: POST /api/v1/calendar/available-dates.

### 8.17 Settings additions

- **Notification preferences (each user):** a grid of notification kinds against channels, in-app and email. Defaults: every kind in-app; email also for trust flags, deadline reminders, update failures and module alerts. The trust below-zero email to the admins and the responsible attorney can't be turned off. Modules' notification kinds join the grid. Records: notification\_preferences.
- **Appearance (admin page, Appearance tab):** staff portal colors for each area (sidebar, header, page and accents) with presets (Navy and gold, Charcoal and copper, Forest and cream, Maximum contrast); client portal colors with a header preview; typography (a heading font and a body font from Lora, Merriweather, Libre Baskerville, Source Serif, Inter, IBM Plex Sans, Source Sans and Atkinson Hyperlegible) and a text size; names and labels (firm short name, staff portal label, client portal label); the firm's default mode: light, dark or follow the device (default follow the device). Each user can pick their own mode and text size in My settings; the colors stay the firm's. Changes show on the next page load with no restart. API: /api/v1/settings/appearance (read, update).
- **Profile (each user):** name, initials, email, phone, profile picture, password change, two-factor setup (turn it on with a QR code and a text key, or move it to a new app) and new recovery codes, and the API tokens the user owns.
- **My settings (each user):** default reminder lead times for events and deadlines, a personal display time zone, light or dark mode and text size (default the firm's), and automatic sign-out after idle time. The admin sets the firm's longest idle time on the Security tab (default 12 hours); a user can choose shorter.
- **AI settings:** on the admin page's AI and inference tab (section 8.7).

### 8.18 llms.txt for agents

- GET /llms.txt serves a short Markdown guide for AI agents with no sign-in: the product and version, the firm name (the admin can hide it), where the OpenAPI spec and the /mcp endpoint are, that every call needs a bearer token the admin issues, and a link to the API docs. The admin can add one paragraph of firm text.
- It never holds client data, matter data or anything from inside the firm's records.

### 8.19 Files and storage

Every file in Togavsu is a core record in the database; its bytes live on the storage backend the admin picks. It's one file store for everything: receipts, signed fee agreements and invoice PDFs, the editor, Doc Tender and every module use it.

- **Access:** a file belongs to a matter, a contact or both. A file on a walled matter is behind the wall; a file with only a contact follows that contact's access; attorney-only files are hidden from roles without attorney-only access. The same rules hold in lists, previews, downloads, search, widgets and the API.
- **One name:** the file's name is its only name. Doc Tender sets it (section 8.21), and there's no separate title. A user with write access can rename a file; the extension stays, and the rename goes to the edit history.
- **Status:** draft, final, executed, filed or received lives on the record and shows as a tag beside the name, never in it. It comes from what happened to the file: Mark draft, Mark final, Mark executed and Mark filed set it, and files from clients, mail and other parties arrive as received. A model's opinion never sets it.
- **Folders:** each matter has folders; the admin sets the defaults per practice area. Doc Tender leaves a file in the folder it arrived in, and users move files between folders. Folders are records only, so moving a file never moves its bytes.
- **Versions:** saving a changed file, from the editor, an upload or a module, adds a version. No version is ever overwritten or edited. Older versions download and restore; a restore copies the old version forward as a new one.
- **Upload:** drag and drop or pick files on a matter's or contact's Files tab, or through the API. Uploads go in 8 MB chunks and resume after a dropped connection. Largest file: 2 GB by default. A file that matches one already in the matter by SHA-256 gets a warning and still uploads. The client portal module writes client uploads as file records with the client as uploader.
- **Download:** one file, any version, or a folder or a selection as a zip. Every download goes to the audit log and the case timeline; client downloads show highlighted.
- **Preview:** PDFs and images open in the browser, audio and video play in it, and every format the editor reads gets a PDF preview when a version is saved.
- **Trash:** delete moves a file to the trash, where it stays listed and restorable. Only an admin can empty a file from the trash, after typing its name, and the audit log keeps the record. Nothing in Togavsu removes a client file on its own.
- **Storage backends:** local disk (a Docker volume on the firm's computer, the default), a network path (an SMB or NFS share mounted into the stack), S3-compatible storage, and Dropbox (the admin connects the firm's Dropbox account; files go to its Apps/Togavsu folder). Each is an adapter behind one Go interface (put, get with byte ranges, stat, delete, health check), so the core can add more backends later. Modules can't add backends, so module code never touches file bytes outside the API.
- **How bytes are kept:** under opaque keys (the version's id), never under the file's name, so renames and folder moves never touch storage. Bytes are encrypted with AES-256-GCM before they leave the core: always on S3-compatible storage and Dropbox, and by default on local disk and network paths, where the admin can turn it off per backend. Every read checks the SHA-256; a mismatch fails the read, raises a storage alert and emails the admins.
- **Moving between backends:** new files go to the default backend. The admin moves all files, or one matter's, to another backend from the Files and storage tab. The move runs in the background: it copies each version and rendition, checks its SHA-256 on the new backend, then points the record at the new copy. Files stay readable throughout, a stopped move resumes where it stopped, and progress shows on the tab. Old copies are deleted only after the whole move checks out and the admin confirms.
- **Drop folder:** a network path backend can have a drop folder, with one subfolder per open matter, named by matter number. A file dropped into a matter's subfolder joins that matter; one dropped at the top joins no matter, and Doc Tender matches it. A dropped file is taken once its size and SHA-256 hold steady for 30 seconds, then removed from the drop folder.
- **Malware scanning (firm files)** is a module's job: it subscribes to file.version\_created and can mark a version quarantined through the API. A quarantined version shows a warning and downloads only after the user confirms; it's never hidden.
- **Rule for modules:** a module that handles files stores every file as a core file record through this API. It keeps no file bytes in its schema or on its volume, apart from temporary working copies it deletes when done.
- API: /api/v1/files (list, upload, read, rename, move, mark status, trash, restore), /api/v1/files/{id}/versions (list, add, download, restore), /api/v1/files/{id}/renditions (Markdown copy, PDF preview), /api/v1/storage-backends and /api/v1/storage-moves (admin only), all also through /mcp. Scopes: files:read and files:write.

### 8.20 Document editor

The core's document editor is LawCraft, Patrick's legal edition of the WordCraft word processor: written in Rust, licensed MIT or Apache-2.0, in the repo CharitonMedia/LawCraft. Modules use it and never ship an editor of their own.

- **Pinned version:** commit 3b0d76e06eb780ea6c1b70fe42f8a818380a6f94 on LawCraft's togavsu-pin branch: the Oct 28, 2026 main commit 770a8fab (WordCraft 0.12.0 merged in, with LawCraft's court profiles, New Pleading, Edit Pleading and saved courts) plus the Dec 8, 2026 fixes from the upstream review (court export checks follow the active document, and seven smaller findings), built with Rust 1.99.1. The tag togavsu-core-pin-3b0d76e keeps the commit reachable if the branch moves. The build checks out exactly that commit. Moving to a newer one is an ordinary Togavsu change with its own tests and never happens on its own.
- **How it's built:** the core image's build has a Rust stage that compiles two things from that commit. First, the browser editor: a WebAssembly build of LawCraft's wordcraft-web app with the wordcraft-law and wordcraft-law-ui crates added as its add-in and LawCraft turned on, built with trunk. Togavsu keeps this small wrapper crate in its own repo at /editor, depending on LawCraft's crates at the pinned commit; LawCraft's repo isn't changed. Second, wordcraft-cli, the headless build, for server-side runs. Both ship in the core image. CI reads the LawCraft repo with a read-only deploy key. The core serves the browser editor at /editor/, with a Content Security Policy that allows WebAssembly, and runs wordcraft-cli inside the core container. If a LawCraft crate doesn't build for WebAssembly at the pinned commit, the Files agent fixes it in a LawCraft change, offers it to LawCraft's repo, and moves the pin to that commit.
- **Editing:** Edit on a file in a format the editor opens (DOCX, DOC, ODT, RTF, HTML, Markdown or text) opens /files/{id}/edit, a Togavsu page that frames /editor/?host=parent on the same origin. Through the editor's own bridge, the page sends the current version in (wordcraft:open) and takes each save back (wordcraft:save) as a new version. A file in another format saves as DOCX, and its name's extension changes to .docx. Unsaved changes show in the page header, and leaving with unsaved changes asks first.
- **LawCraft's tools come with it:** court profiles, New Pleading and Edit Pleading, table of authorities, legal symbols and legal proofing. When the editor opens, the page gives LawCraft the firm's details from firm settings, and the matter's court, county, case number and parties, through LawCraft's own commands, so a pleading's caption fills from the matter. The firm's court profiles are core records loaded into the editor on open; a profile saved in the editor is written back, and one an agent made stays unverified until a person approves it.
- **One editor at a time:** opening a file to edit takes its edit lock. Anyone else who opens it sees who is editing and since when, and can preview or download the current version. The lock renews while the editor is open and lapses after 5 minutes without a renewal. An admin can release a lock, and the release goes to the audit log.
- **Access:** editing needs write access to the file; walls and roles apply exactly as they do to the file. Client users get no editor in the core.
- **Track changes and comments** stay inside the DOCX, as LawCraft keeps them, so they open in Word.
- **Browsers:** the editor needs WebGPU or WebGL2. Where the browser has neither (wordcraft:failed), the page says so and offers the download.
- **Editor API for modules and agents:**
  - Open: a module's frame asks the core shell to open the editor on a file it can write (UI bridge action editor.open).
  - Run: POST /api/v1/files/{id}/editor-runs takes a list of LawCraft commands by id with their parameters (filling merge fields or applying a court profile, for example), runs them headless with wordcraft-cli on the current version, and saves the result as a new version or a new file. Commands that read or write the file system or the network are refused; GET /api/v1/editor/commands lists the allowed commands.
  - Convert: POST /api/v1/files/{id}/conversions makes a new file in another format (PDF, DOCX, ODT, RTF, HTML, Markdown or text), linked to its source.
  - Runs are sandboxed: no network, a temporary working folder deleted afterward, and the limits on the Document editor tab (default 2 at once, 60 seconds and 1 GB of memory each). Scope: editor:run. Every run goes to the audit log and the file's version history. All of it also through /mcp.
- **Version history:** each version records who saved it and how (editor, upload, editor run, conversion, module); the file's history card lists them beside its field edits.

### 8.21 Doc Tender

Doc Tender is the core's file processor. It receives every file that lands in a matter, from every source, and turns each into an accurately extracted, searchable, correctly named, categorized and filed record in the right client matter. It's a file management system and a lead into discovery, not the discovery system: its labels and cited fields are where the discovery module starts. It's written fresh on the core's file records, storage backends and AI settings, and it keeps the approach that works in the staff portal's doc-tender: accept a read that passes its own test, try again, fall back, and bring a person only what still fails.

**Rules:**

- **Each file as it arrives.** Every new file queues its own job at once; nothing waits for a nightly batch. A new version from an edit follows the edit rule below. A nightly sweep only checks that every file that arrived after install has a finished job or an open exception, and queues any that don't.
- **Files present at install wait for a person.** Files already in the system when Doc Tender is installed are inventoried and listed, and each runs only when someone presses Process with Doc Tender on it.
- **Closed matters cost nothing.** Before any model call, Doc Tender checks the matter's status. A file on a closed matter is stored and listed as Not processed (matter closed), and no tokens are spent. Reopening the matter queues its files.
- **Accuracy over cost.** It has to be right every time, because an error can cost a lawyer's license. Labeling runs on the strong model the firm sets on the AI tab (default gpt-6.1-sol), which may be a local model, and so does categorizing whenever the category model isn't sure. Every read has its own test; a read that fails it is tried again, then tried on the fallback model, then goes to Needs attention. Nothing that fails its test is published as correct.
- **Client documents are never written off.** A file Doc Tender can't process stays listed, viewable, downloadable and usable everywhere, carries a flag naming what failed, and goes to the review queue. Processing state never limits access.
- **Settled stays settled.** A name, category, matter or grouping a person sets is locked, and Doc Tender never changes it. A step that passed is never redone unless an admin, attorney or staff member asks, and each decision is made once.
- **Routine items need no person.** Only exceptions reach the review queue.
- **A category never acts.** No deadline, filing, notice or client message comes from a category.
- **Before AI is set up:** until the AI tab has a provider key, or a local endpoint's address with local picked as the primary provider, Doc Tender stores and lists every file and holds its jobs; it starts on its own once either is set. The first-run setup offers the AI tab for this.

**Sources:** staff uploads, client uploads, the editor, mail filed by the email module, recordings from the Zoom module, importers, the drop folder (section 8.19), and files any module writes.

**Steps for each file,** each recorded with its method, model, attempts and cost:

1. **Check:** the matter's status (closed stops here), whether the file opens, and whether it's password-protected or damaged.
2. **Extract,** by type:
   - Text, Markdown and HTML: read as they are.
   - Word and other documents (DOCX, DOC, ODT, RTF): converted by LawCraft's wordcraft-cli. A document that converts is kept, and its own word and page counts are recorded beside it.
   - Spreadsheets (XLSX, XLS and CSV): one Markdown table per sheet, with its row and column counts recorded. An XLS that is password-protected is flagged as such.
   - PDF: page by page. A page with a usable text layer (at least 100 characters, mostly letters, digits and punctuation) is kept as it is, with no model call. A scanned page goes to the OCR model; on its last try it goes to Tesseract, which ships in the core image, and then to the second vision model. A damaged PDF gets a repair pass before it's called damaged. Each page is saved as it finishes, so a failure resumes at that page, never at page 1.
   - Photos: described, with any text in them, by the vision model; each keeps its own EXIF date, camera and place. Photos of one multi-page document are grouped: once the matter has had no new photos for 10 minutes, the vision model looks at the full pages and decides which photos belong together and in what order. Each group becomes one PDF, with the photos as its pages in order, and one Markdown file; the photos stay linked to it as its sources. When grouping keeps failing, each photo is filed on its own. A grouping is decided once.
   - Audio: transcribed by the speech-to-text model with timestamps, and speakers where the model gives them. The transcript is accepted when its timestamps run the whole recording with no unexplained gap over 30 seconds.
   - Video: the sound transcribed as above, and its frames read by the vision model in 2-minute stretches. One write-up then gives an overview, a chronological account that puts what is seen and heard on one timeline, the key moments, and any gaps. The transcript and the write-up are saved as PDFs in the recording's matter and folder, linked to it. Zoom recordings get the transcript only.
   - Anything else: an unsupported-format exception; the file stays available.
3. **Label:** the labeling model reads the Markdown and gives the name parts (what it is, its own date), a summary, the critical fields (names, dates, amounts, case numbers), each cited to its page or timestamp, and the discovery tags, which are saved on the record. A well-formed answer is accepted; a citation that doesn't hold is kept as a note. The summary shows on every link to the document: on hover with a mouse, and on press and hold on a phone.
4. **Categorize:** one category from the admin's list. Two rules come first: a Zoom recording is `call_meeting`, and an email sent from one of the court email domains the firm lists on the Doc Tender tab (default none, so no state is built in) is `court_notice`. Everything else goes to the category model, which reads the file's name and first 6,000 characters. Its pick stands when it's at least as sure as the confidence setting (default 0.955) and names an active category; otherwise, or when the category model can't be reached, the categorizing model on the AI tab decides. A category Doc Tender settles is published without a stop in the review queue.
5. **Match the matter:** a file that arrived on a matter keeps it. A file with no matter, or whose parties and case number point to another matter, goes to the review queue with the best match; Doc Tender never moves a file between matters on its own.
6. **Name:** the file is renamed in place to the naming pattern, and that's its only name. A clash in the same matter adds -2, -3 and so on. The file stays in the folder it arrived in; the category is recorded on it.
7. **Publish,** in one transaction: the Markdown copy, the record, search and a timeline event.

**Edits:** after a person edits a file, Doc Tender waits 2 minutes, reads the file again, and writes a new summary only when the text changed by more than 10%. An edit never renames the file.

**Naming pattern:** default `<clientlast>-<matter#>-<what-it-is>-<doc-date>.<ext>`, lowercase with hyphens, for example smith-2026-0042-motion-to-withdraw-2026-10-15.docx. The doc date is the document's own date (YYYY-MM-DD), left off when it has none. The client last name is the primary client's last name, or an organization's name cut to 20 characters. The admin builds the pattern on the Doc Tender tab from tokens (client last name, client first name, matter number, matter name, what it is, document date, received date, category). A status token is refused, because status never goes in a name. Doc Tender sets the name once; after that only a person renames a file. The name a file arrived with stays on the record for page order and audit and is never shown as its name.

**Categories:** the default list below, each with its description, tier and folder. The admin edits, adds and retires categories; a retired category stays on the files that have it. The tier and folder are kept for the firm's own use; Doc Tender doesn't act on either. High-tier categories (default `court_filing`, `court_notice`, `discovery`, `agency_notice`, `police_criminal`, `estate_planning`, `contracts_agreements`) are the ones the firm marks as most important.

| Category | Covers | Folder |
| --- | --- | --- |
| `court_filing` | Pleading, motion, petition, order, judgment, exhibit, or a party's notice of hearing | Pleadings |
| `court_notice` | Clerk or e-filing notice: filing confirmation, online case record page, hearing notice or link | Pleadings |
| `discovery` | Interrogatories, requests for production or admission, responses, depositions | Discovery |
| `correspondence` | Letter or email to or from the client, counsel or a third party, including plea offers | Correspondence |
| `agency_notice` | Letter from a government agency, such as child support, IRS, DOR, Children's Division or MSPD | Correspondence |
| `estate_planning` | The will, trust, power of attorney, directive or beneficiary deed itself | Client documents |
| `property_title` | Deed, deed of trust, mortgage release, secured note, survey, title | Client documents |
| `financial_record` | Bank or tax record, pay stub, statement, invoice, income and expense or asset and debt form | Client documents |
| `personal_record` | ID, birth, death or dissolution certificate, driving record, completion certificate | Client documents |
| `medical_insurance` | Medical record or evaluation, health or vision insurance document | Client documents |
| `contracts_agreements` | Contract between parties, prenup, articles, bylaws or operating agreement | Client documents |
| `police_criminal` | Police report, probable cause statement, citation, bodycam report, restitution | Evidence |
| `evidence_media` | Photo, video, screenshot, text messages or call log, including phone message exports | Evidence |
| `call_meeting` | Recording, transcript or notes of a phone call, voicemail or meeting | Notes |
| `engagement_intake` | This firm's fee agreement, invoice, intake or consultation notes, MSPD forms | Billing |
| `firm_work_product` | This firm's memo, research, hearing or trial prep, case notes | Notes |
| `reference` | Article, statute, template, logo or blank form; not about a client matter | Notes |

**Markdown copy:** every processed file gets a Markdown copy, kept for good. It's stored on the same backend as the original, with the original's base name and the .md extension (smith-2026-0042-motion-to-withdraw-2026-10-15.md), linked to the same file record and matter, and covered by the same access, walls, backups and retention as the original. If the file is renamed, the copy's name follows. A grouped photo set has one Markdown copy for the group; a Markdown original is its own copy. Its header names the source file and version, the pages, and the models and check results, and any unresolved spot is marked in place (for example \[unresolved: page 4\]). Search, AI features and modules read the Markdown, through the API. Reprocessing adds a new Markdown version and never overwrites the old one. The planned matter wiki will build from these copies (section 9.8).

**Category model:** Togavsu ships a trained category model (Laya) for the 17 default categories. It picks a category and says how sure it is; it writes no text. The Doc Tender tab offers admins a training file of every categorized document with the category it carries now (its name and first 6,000 characters). The file follows attorney-only access: it leaves out every file the admin downloading it couldn't open. No wall keeps out a signed-in admin, so walled matters' files are in it. The user guide explains how an admin retrains the model on that file, gives a prompt and a short guide for having the firm's AI agent pick the training set, reads the report that compares the new model with the current one, switches to the new one and rolls back. A category a person set counts three times in training. The model folder is an install setting (TOGAVSU_LAYA_MODEL_DIR), not an admin tab setting.

**Exceptions and the review queue:** a matter it can't match, or a file that looks like it belongs to another; a label, category or extraction that still failed after its retries and the fallback; a password-protected, damaged or unsupported file; a provider that stays down for an hour. Each item shows the file, what's wrong and Doc Tender's best answer, with Accept, Correct, Assign matter, Retry and Keep as is (the file stays available with its flag). A new exception raises a notification at once. The queue is the Doc Tender entry in the sidebar's Documents section, with a live count, for admins and attorneys.

**Needs attention:** a file with an open item carries a Needs attention badge in file lists and on its page, naming what failed. On that page, admins, attorneys and staff get Process with Doc Tender for a file it never ran on, and Re-run naming and category for a finished one; Re-run keeps the file's reads and runs only the label and category steps. Neither runs on a closed matter. One email at 7:00 a.m. firm time lists every file that needs attention, every day until it clears; nothing goes out on a day with nothing open, and a failed send is tried again every hour. Walled and attorney-only files are named by kind only. When the 7:00 a.m. run hasn't finished, or its email has failed to send, for 26 hours, admins see a banner on the home page.

**Retries:** each unit gets 4 tries, at once and then after 1 minute, 10 minutes and 1 hour, the last one on the fallback model; then it goes to Needs attention. A provider health check runs before calls; while a provider is down, no attempts are spent and jobs wait. A worker that stops loses its lease after 15 minutes, and the next one resumes at the first unfinished unit.

**Cost:** every model call is in the AI call log with tokens and cost. The Doc Tender tab shows spend by day, matter and file type.

**Guide:** the user guide has a Doc Tender topic: what it does with each file type, how names are made, what the review queue holds and how to clear it, and where its settings live. It opens from the ? icons on the Files tab, the review queue and the Doc Tender admin tab.

API: /api/v1/doc-tender/jobs (list, status, retry), /api/v1/doc-tender/exceptions (list, resolve), /api/v1/doc-tender/categories and /api/v1/doc-tender/naming (admins write), all also through /mcp. Events: doc\_tender.published and doc\_tender.exception\_opened.

### 8.22 Migration import

Opening invoice import. The approved requirement and its acceptance criteria (IMP-01 to IMP-08) are docs/modules/CORE-CHANGES-2.md section 6, copied unchanged from the batch 2 modules PRD Patrick approved on 2026-11-16.

### 8.23 LawPay card payments

By Patrick's decision of Dec 3, 2026 (docs/decisions/2026-12-03-lawpay-in-core.md), LawPay is the core's default card processor; an enabled payment processor module the admin picks overrides it (Admin > Payments). It works exactly the way the firm's current PMS (Nolan PMS Unified) handles LawPay, with the webhook URL token and missed-charge email Patrick approved on Dec 3, 2026 at 7:29 PM CT. The processor, accounts, keys, addresses, fees, deposit limits, pay session length, webhook token and extra email recipients are the Payments-tab settings in section 8.7.

- **Card entry:** LawPay's own Hosted Fields iframe takes the card and returns a token; Togavsu never sees the card number. The iframe is never pre-filled. Billing ZIP and expiry are plain fields the person types.
- **Client trust deposit:** the portal pay flow takes only trust deposits, including replenishment requests. Direct invoice payment is refused with 422; a trust deposit leaves the invoice balance unchanged until staff apply trust to the invoice. The client portal opens a pay dialog with a signed pay session valid for the configured pay session length. The server verifies the session and the client, enforces the minimum and maximum deposit settings, charges the token to the configured LawPay trust account, and on success writes the trust ledger deposit into the configured Togavsu trust account and the payment, and marks a named replenishment request satisfied, once in one transaction. An expired or tampered session or a wrong client is refused. A decline writes no payment or ledger entry, shows the client LawPay's message and is logged. If the database write fails after a charge, the client is told to contact the firm with the transaction id, it is logged, and the missed-charge email below is sent. Browser-side errors are logged too.
- **Consult fee and phone intake:** the online intake fee and the staff phone-intake card are charged to the configured operating account at the consultation or emergency consultation fee setting, ignoring a client-supplied amount; then the intake module continues its own conversion. When charging is off, consultation charges are refused with consult_fee_off and a plain message; staff can still record manual payments at the amount they enter. Only firm staff (admin, attorney or staff) may mark a payment pro bono; a client cannot use that flag to skip the fee. Failure to record an approved operating fee is logged, shows the client the contact-the-firm message with the transaction id, and sends the missed-charge email below.
- **Webhook:** the URL carries the secret token the admin enters on the Payments tab; it is sealed like the keys, and Togavsu does not generate it. The admin-only Payments tab shows the full URL, token included, to paste into LawPay; it is the one place the token is shown. A request with a missing or wrong token gets 401 and nothing is stored or changed. While no token is set, the webhook refuses every request. With the right token, it accepts only a JSON POST, caps the body at 1 MiB, answers 200 for accepted requests, logs every payload first, and acts only on a known pending LawPay payment: pending to completed, or pending to failed. Unknown transactions, including refunds made in LawPay, are logged only. It never writes the trust ledger and never changes a completed, failed or reversed payment. Card charges finish while the person waits, so the built-in flow writes no pending LawPay payments; the pending rule exists only to match the PMS. LawPay doesn't sign its gateway webhooks, so the endpoint takes no signature. It makes no live transaction read from LawPay.
- **Missed-charge email:** when LawPay approves a charge (trust deposit or operating fee) but Togavsu fails to record it, Togavsu emails the admins and the matter's responsible attorney through system mail (section 8.8) with the client, matter, amount, account (trust or operating), LawPay transaction id and time, in addition to the existing log entry and the client's contact-the-firm message. The admin can add recipients on the Payments tab; the admins and the responsible attorney always get it. There is no retry, recovery or exceptions queue.
- **No-Go refund:** it runs when an attorney, staff member or admin records a No-Go decision on a conflict hit for a matter. It looks at that matter's most recent completed payment: if it is a card-paid consultation fee (standard or emergency) charged through LawPay to the operating account, it is refunded in full. The LawPay refund happens first, outside the core transaction below; immediately on success the payment becomes reversed (section 5's existing payment status list), with the reason "Conflict No-Go refund" and the LawPay refund id. A non-card, pro bono or missing payment is not refunded and the reason is recorded as the refund error in the conflict audit. The client email follows the refund attempt. Then, in one core transaction, core clears the matter's four core-defined intake fields (section 5): intake_dob, opposing_party and situation_brief to null, and intake_flags to an empty list; keeps name, email, phone, the conflict flag and the audit timestamps; deactivates the client's core user account (role Client) if there is one, recording "not locked" when there is none; sets the matter's lifecycle status to Conflict No-Go (conflict_no_go) and intake_conflicts_result to no_go; and writes and seals the conflict audit record below. Contact records and matter parties are not changed. Advisory problems (no card payment, refund failed, no user account) are listed in the audit and shown to staff; they allow the decision to commit when the email sends and the transaction and seal succeed. The committed decision is recorded on the matter's timeline as conflict.no_go; intake answers a module keeps in its own schema are that module's to purge. This is the only refund Togavsu starts. An attorney, staff member or admin may record the No-Go decision (section 4); the conflict reason in the conflict audit record is shown to attorneys, staff and admins and redacted for accountants, clients and a module reading as itself on every read, including the timeline, API and MCP. Before any refund, core checks that the client has an email address and system mail is set up; if either is missing the No-Go does not start, nothing is refunded or changed, and staff see why (as the PMS refuses a No-Go with no client email). Core also commits a refund-started mark on the selected payment before it calls LawPay. If LawPay refunds but the reversal write fails, core logs the refund id, shows it to staff and sends the missed-charge email (naming it a No-Go refund) to the same recipients. A later No-Go that finds a refund-started mark on the matter's consultation payment without a reversal starts no new refund; it records "refund outcome unknown: check the LawPay console" as the refund error.
- **Conflict No-Go audit and seal:** conflict_audit_records belong to core, separately from trust ledger sealing. Each record keeps the matter, client name and email, conflict type (client_level or matter_level), conflict reason, conflict flag and decided by; timestamps for intake submitted, check run, flag surfaced, No-Go decision, refund issued, data purge, account locked and email sent; LawPay refund id, amount in cents and refund error; fields deleted and fields retained; the account lock outcome (including "not locked" when there is no core user), email delivery confirmation, login attempts and sealed_at. The submitted timestamp is the matter's creation time; check run is the earliest conflict review's timestamp, falling back to matter creation, and flag surfaced uses that same check-run time, as in the PMS. The deleted list names intake_dob, opposing_party, situation_brief and intake_flags; the retained list names full_name, email, phone, conflict_flag and audit_timestamps. Sealing requires the intake-submitted, check-run, flag-surfaced, No-Go-decision, data-purge and email-sent timestamps and both field lists to be present; it also requires the account-locked timestamp when a core user exists, accepting the recorded "not locked" outcome and no lock timestamp when none exists. The refund must have an outcome: issued (refund-issued timestamp) or a recorded refund error, including why no refund could be issued. Only after those checks does core set sealed_at. A sealed record cannot change except to append login attempts; no conflict audit record, sealed or unsealed, can be deleted.
- **No-Go failure after refund:** if the client email does not send, or any part of the core transaction fails (including the seal), the whole core transaction rolls back: intake fields, account lock, matter status and intake conflicts result, and conflict audit record and seal. A refund already issued at LawPay and the payment already recorded as reversed with its reason and refund id stand; a client email already sent also stands. Staff see the email or transaction error on the decision, with the refund outcome. If staff record the No-Go again after such a rollback, core reuses the matter's existing reversed payment with reason "Conflict No-Go refund": its LawPay refund id, amount and time go into the conflict audit as the refund outcome, and no new refund is started. There is no retry or queue.
- **Refunds and corrections:** staff do every other refund in the LawPay console. Source lawpay is reserved to the built-in charge path; generic payment create refuses it. Generic status, reverse and refund endpoints refuse LawPay rows; manual cash and check payments work as before. There is no retry, recovery or exceptions queue.
- **Routes and authorization:** core serves the client pay page GET /portal/pay (with /portal/pay/hostedfields.css, /portal/pay/hostedfields.js and /portal/pay/help) and the staff card page GET /billing/take-payment. The API routes are POST /api/v1/portal/pay/init and POST /api/v1/portal/pay (scopes payments:write and trust:write), POST /api/v1/portal/pay/client-error and POST /api/v1/operating/pay (scope payments:write), GET /api/v1/payments/hosted-fields (scope payments:read) and POST /hooks/lawpay (webhook URL token only, no session). The pay page needs matters:read. A caller is either the client's own core session (role Client) on core's /portal/pay page, or a module such as the client portal or intake calling with its module token plus the client's signed context token (section 8.6 of the modules PRD lists the scopes); either way the server checks the client against the pay session and matter. When the admin picks an enabled payment processor module, POST /api/v1/portal/pay/init and POST /api/v1/operating/pay name that processor and the existing processor.payment.v1 contract (POST /api/v1/payments/processor-initializations) carries the charge; built-in LawPay charges only while the processor setting is LawPay. payments:write and trust:write held by a Client session or a module carrying a client context token allow only these pay routes; the generic payment and trust write endpoints refuse Client sessions and client context tokens.
- **Credentials:** the LawPay secret key, account ids and webhook token are sealed runtime settings, redacted on every settings, audit and API read. The Hosted Fields public key is not secret: GET /api/v1/payments/hosted-fields returns it, with the script address, to a caller with payments:read (the client's own session or a module with the client's context token) to set up the card iframe; settings, audit and other API reads do not show it.
- **API:** pay init, pay, client-error, operating pay, hosted-fields config and the webhook have API endpoints like every other feature.

**LawPay acceptance criteria**

```text
LAW-01 LawPay's Hosted Fields iframe takes the card and returns a token; Togavsu never sees the card number and never pre-fills the iframe.
LAW-02 A successful client trust deposit writes the ledger deposit, payment and named replenishment satisfaction once in one core transaction.
LAW-03 A deposit outside the minimum and maximum deposit settings on Admin > Payments is refused.
LAW-04 An expired or tampered pay session, or a pay session used by the wrong client, is refused.
LAW-05 A declined charge writes no payment or ledger entry, shows LawPay's message and is logged.
LAW-06 If Togavsu fails to record an approved trust deposit or operating fee, it logs the failure, shows the client the contact-the-firm message with the LawPay transaction id, and emails the admins, the matter's responsible attorney and any extra Payments-tab recipients through system mail (section 8.8) with the client, matter, amount, account (trust or operating), LawPay transaction id and time.
LAW-07 Standard and emergency consultation fees are charged to the operating account at their Admin > Payments settings amounts; a client-supplied amount is ignored. When charging is off, consultation charges are refused with consult_fee_off and a plain message; staff can still record manual payments at the amount they enter. Only firm staff (admin, attorney or staff) may mark a payment pro bono; a client cannot use that flag to skip the fee.
LAW-08 A webhook request with a missing or wrong URL token gets 401 and nothing is stored or changed.
LAW-09 While no webhook token is set on Admin > Payments, the webhook refuses every request.
LAW-10 With the right URL token, the webhook logs every payload, moves only known pending LawPay payments to completed or failed, logs unknown transaction ids only, never writes the ledger and never changes completed, failed or reversed payments; it makes no live transaction read from LawPay.
LAW-11 A webhook body over 1 MiB is refused.
LAW-12 Generic payment create refuses source lawpay; only the built-in charge path may set it.
LAW-13 Generic payment status, reverse and refund endpoints refuse LawPay rows while manual cash and check payments keep working.
LAW-14 When an attorney, staff member or admin records a No-Go decision on a conflict hit for a matter, core looks at that matter's most recent completed payment: a card-paid standard or emergency consultation fee charged through LawPay to operating is refunded in full, outside the core transaction, and immediately recorded as reversed with reason "Conflict No-Go refund" and the LawPay refund id; a non-card, pro bono or missing payment is not refunded and its reason is recorded in the conflict audit. The client email follows the refund attempt. In one core transaction, core clears the four core-defined matter intake fields (section 5): intake_dob, opposing_party and situation_brief to null and intake_flags to an empty list; keeps name, email, phone, conflict flag and audit timestamps; deactivates the client's core user account (role Client) or records "not locked" when none exists; sets the matter lifecycle status to the fixed Conflict No-Go (conflict_no_go) and intake_conflicts_result to no_go; and writes and seals core's conflict audit record. Contact records and matter parties are unchanged. Advisory problems (no card payment, refund failed, no user account) are recorded in the audit and shown to staff and allow the decision to commit when the email sends and the transaction and seal succeed. If the email does not send or the core transaction fails, the whole transaction rolls back (intake fields, lock, status, intake conflicts result, audit and seal); the issued refund and reversed payment with its reason and refund id stand, as does an email already sent. Staff see the error on the decision with the refund outcome. If staff record the No-Go again after such a rollback, core reuses the matter's existing reversed payment with reason "Conflict No-Go refund": its LawPay refund id, amount and time go into the conflict audit as the refund outcome, and no new refund is started. There is no retry or queue. An attorney, staff member or admin may record the No-Go decision (section 4); the conflict reason in the conflict audit record is shown to attorneys, staff and admins and redacted for accountants, clients and a module reading as itself on every read, including the timeline, API and MCP. Before any refund, core checks that the client has an email address and system mail is set up; if either is missing the No-Go does not start, nothing is refunded or changed, and staff see why (as the PMS refuses a No-Go with no client email). Core also commits a refund-started mark on the selected payment before it calls LawPay. If LawPay refunds but the reversal write fails, core logs the refund id, shows it to staff and sends the missed-charge email (naming it a No-Go refund) to the same recipients. A later No-Go that finds a refund-started mark on the matter's consultation payment without a reversal starts no new refund; it records "refund outcome unknown: check the LawPay console" as the refund error.
LAW-15 The LawPay secret key, account ids and webhook token are entered at runtime, sealed and redacted on every settings, audit and API read; the one exception is the admin-only Payments tab, which shows the full webhook URL with the token. The non-secret public key is returned only by GET /api/v1/payments/hosted-fields to callers with payments:read, to set up the Hosted Fields iframe.
LAW-16 Admin > Payments processor choice switches from built-in LawPay to an enabled payment processor module; then pay init and operating pay name that processor and processor.payment.v1 carries the charge.
LAW-17 Every LawPay route has an API endpoint at the section 8.23 path with the section 8.23 scopes: POST /api/v1/portal/pay/init, POST /api/v1/portal/pay, POST /api/v1/portal/pay/client-error, POST /api/v1/operating/pay, GET /api/v1/payments/hosted-fields and POST /hooks/lawpay; the client's own session on /portal/pay and a module with its module token plus the client's context token can both call the portal routes.
LAW-18 Core's conflict audit record is separate from trust ledger sealing and keeps the matter, client name and email, conflict type (client_level or matter_level), reason, conflict flag, decided by, intake-submitted/check-run/flag-surfaced/No-Go-decision/refund-issued/data-purge/account-locked/email-sent timestamps, refund id and amount in cents and error, deleted and retained field lists, account lock outcome, email delivery confirmation, login attempts and sealed_at. The seal requires the intake-submitted, check-run, flag-surfaced, No-Go-decision, data-purge and email-sent timestamps and both field lists, plus the account-locked timestamp when a core user exists; it accepts recorded "not locked" with no lock timestamp when none exists. The refund outcome must have a refund-issued timestamp or a recorded error. Only then is sealed_at set. A sealed record allows only appended login attempts; no audit record can be deleted. The conflict reason is shown to attorneys, staff and admins and redacted for accountants, clients and a module reading as itself on every read. A No-Go that cannot email the client does not start, so no unsealable record is left.
LAW-19 The generic payment and trust write endpoints refuse a Client session and a module call carrying a client context token; those callers can write only through the section 8.23 pay routes.
```

## 9. Module interface

### 9.1 What a module is

Modules are self-contained. Each runs as its own container and reaches core records only through the API. Its own records live in its own schema in the firm's Postgres (section 9.9), and its files are core file records (section 8.19). A module never reads or writes core tables.

### 9.2 Manifest

Each module ships a signed togavsu-module.yaml:

- id, name, version, author, homepage, license, price note
- container image reference and digest
- permissions requested (API scopes, for example matters:read, time:write)
- declared network access (optional): destination domains and ports, a mail server or HTTPS server entry that takes its host from a module setting the admin fills in, `*` for any public internet address, or an explicit empty list for no internet access; a manifest without it counts as `*`
- widgets (id, title, default size, sizes allowed, click-through target: one of the module's own tabs or a core page, with the filter parameters it passes); install refuses a widget with no target
- help guide (the heading its pages file under, default the module's name; each page's title, Markdown body, search keywords and the widget, tab or screen it covers)
- tabs (home-screen tabs and matter-screen tabs)
- matter-screen items (panels and actions); sidebar entries, quick-create items, search scopes and help sections (sections 8.9 to 8.11)
- event subscriptions
- data: numbered schema migrations, the core records it extends (custom fields or extension tables) and the read views it publishes (section 9.9)
- replaces (optional): time, trust or calendar
- settings schema (rendered by the core as the module's settings form)

### 9.3 Install and permissions

- Install from the marketplace or from a local file.
- The core verifies the module's signature before anything runs. Accepted signers: keys published through the marketplace, the Chariton Media module key built into the core (trusted by default; the firm admin can remove it and restore it), plus any keys the firm admin adds as trusted local keys. A firm that patches a module signs its build with its own local key. See the [alpha release decision](docs/decisions/2026-12-04-alpha-release-pipeline.md).
- The admin sees every requested permission and approves or declines them at install. A declined required permission cancels the install. A new version asking for new permissions waits for the admin's approval; it keeps running on the old version meanwhile.
- Declared network access is shown at install and enforced by the core: a module reaches outside hosts only through the core egress proxy, and only the hosts its manifest declares and the admin approved at install. Private, loopback and link-local addresses are refused, firm LAN hosts included, with one exception: a mail server entry names one of the module's settings instead of a host, and lets the module reach the server the admin types into that setting, on mail ports 25, 465, 587, 143 and 993, through the same proxy, even when that server is on the firm's LAN. The same kind of entry on port 443 reaches the server at the address the admin types into a setting, such as a firm's self-hosted DocuSeal, on the public internet or the firm's LAN. A manifest without the network field, which includes every module signed before this rule, counts as `*`, any public internet address: it installs and keeps working unchanged, and the install screen says the module does not list the addresses it uses. The modules Togavsu ships list their addresses through releases of their own repositories, outside the core's acceptance cases. A module's own calls to the core on the modules network do not go through the proxy. New network access on update waits for the admin's approval, and the module keeps running on its old version meanwhile. See CORE-CHANGES-2 section 17.6 (MKT-08).
- The core issues the module a scoped token. Every module call is checked against its approved permissions and written to the audit log under the module's id.
- A module with approved `settings:read` may call `listPracticeArea` and `getPracticeArea` with its own service token or, when each called operation is listed in its `public_operations`, through a core-signed public step, returning only `id`, `name` and `active` for a public intake picker while practice-area writes and other settings reads keep their current permissions and delegation. (Changed 2026-12-09 at Patrick's direction; see docs/decisions/2026-12-09-module-practice-area-directory.md.)
- A module with approved `client_access:write` may call `grantClientAccess` with its own service token or, when it lists the operation in `public_operations`, through a core-signed public step, only for a contact with no portal account that the same module's intake created within that step's workflow, with core creating the account and sending the invitation to the email on file without exposing or accepting a password or sign-in link from the module, refusing existing accounts without changes, and preserving today's staff behavior. (Changed 2026-12-09 at Patrick's direction; see docs/decisions/2026-12-09-module-client-portal-invite.md.)
- Install, update, disable and remove happen without restarting the core.

### 9.4 UI

- A module's widgets, tabs and matter-screen items are pages the module serves. The core shows them in sandboxed iframes at /m/{module-id}/ through caddy.
- The core hands each frame a short-lived signed context token (user, roles, matter in view). The module never sees the core session cookie.
- A module's dashboard panel can show on the home screen as a widget or on its own tab.

### 9.5 Replacing a core domain

- A module that declares replaces: trust (or time, or calendar) implements the core's OpenAPI contract for that domain.
- When the admin switches the domain to the module, the core sends that domain's API calls and screens to the module and keeps its own data read-only. Switching back restores the core's version.
- The trust below-zero rule and flag emails are part of the trust contract; a replacing module must raise the same flag event.

### 9.6 Email module notes

One module runs the firm's whole mail system, sending and receiving, and files mail to matters. It connects to the mail the firm already uses (Gmail, Outlook and standard IMAP/SMTP). It uses the same interface as every other module: matter-screen mail tab, home-screen inbox widget, matters:read and notes:write scopes for filing, and an outbound send endpoint the core can route system mail through. Running its own mail server is a later module.

### 9.7 Modules named for later

Document templates and assembly, discovery/RFP, intake and questionnaires, email, Zoom, client portal, QuickBooks sync, record importers (MyCase, Clio and others), the matter wiki, self-hosted mail server. The core ships with none of them; this build proves the interface with one sample module (section 11).

### 9.8 Planned modules

These come from Nolan PMS Unified and Doc Tender and are built later as modules, each on the core's records, files and editor. This build doesn't spec or build them.

1. Documents and templates: templates, document assembly and generation, bulk download and extra versioning tools. It builds on the core's file records, editor and Doc Tender labels, and keeps no file store or editor of its own.
2. Discovery: discovery sets, received RFPs and interrogatories, objections, exhibits.
3. Intake: phone intake, intake forms, questionnaires with uploads, veterans evaluations.
4. Meeting prep and design sheet.
5. Email filing: unfiled email queue, IMAP filing, Outlook add-in, quick email.
6. Client portal and messages.
7. Zoom: softphone, click-to-call, call triage, call log.
8. DocuSeal signing for fee agreements. LawPay card payments are in core (section 8.23); refunds are done in the LawPay console.
9. Opening invoice import.
10. Workflows.
11. Google account banner and NotebookLM panel.
12. Matter wiki: an individualized wiki for each matter, built from Doc Tender's saved Markdown copies. Named here only; this PRD doesn't spec it.

Items 1, 5, 6 and 8, with QuickBooks sync from section 9.7, are the initial modules in section 9.10.

### 9.9 Module data and database extension

There's one database. Core records live in the Postgres schema core and each module's records in a schema of its own, so modules extend the base and never rebuild it.

- **Own schema:** at install the core creates the module's schema (mod\_ plus the module id) and a database login that can read and write only that schema, handed to the module as a Docker secret. The login can't see core tables or any other module's schema.
- **Versioned migrations:** a module ships its tables as numbered SQL migrations inside its signed package. The core applies them, not the module: at install, and at each update before the new version starts. Each runs once in its own transaction and is recorded in schema\_migrations with its checksum. A failed migration rolls back and the module stays on its old version. A changed migration that already ran is refused. Migrations follow expand-then-contract, so the old version keeps running during an update.
- **What a migration may do:** create, alter and drop tables, indexes and views in the module's own schema, and add foreign keys to core records' ids. Nothing else: no statements outside its schema, and no functions, triggers, extensions, roles or grants. The install check parses every migration and refuses a package that breaks this.
- **Link, don't copy:** module tables point to core records (contacts, matters, users, invoices, time entries, files and the rest) by id, through foreign keys Postgres enforces. A module never stores its own copy of a core record. The manifest declares which core records the module extends. The install check refuses a migration whose table duplicates a core record type: one named for a section 5 record or a plain synonym (contacts, people, clients, matters, cases, users, invoices, payments, files, documents, events), or one holding a core record's identifying fields (a name with an email, phone or address, for example) without a foreign key to that record.
- **Extension points:** a module adds fields to a core record without a parallel table, in one of two ways: custom fields (section 8.14) declared in its manifest, shown in the record's Custom Fields card under the module's name; or an extension table in its schema whose primary key is the core record's id, one row per record, declared in the manifest as that record's extension.
- **Deletes and merges:** foreign keys to core records are ON DELETE RESTRICT. A core record that module rows point to can't be hard-deleted, and the core names the module that holds it. When the core merges two records, it moves the module rows' links in the same transaction.
- **Reads across tables:** core read and list endpoints take include=, naming a module's extension tables and views (for example GET /api/v1/matters/{id}?include=matter-clock.targets). The core runs the join itself, in one query, inside the viewer's access: walls, roles and attorney-only fields apply to module rows through the core record they point to. So any screen, a module tab or a matter list column included, can pull from core and module tables at once. A module table not keyed to a core record is private to its module and can't be included.
- **Published views:** a module can publish read views in its manifest (name, the core record it's keyed to, columns). Another module reads them through the core API under the scope views:{module-id}.{view}:read, which the admin approves at install like any other scope. Modules never connect to each other's schemas.
- **A module's own reads:** a module reads and writes its own schema directly and reaches core records only through the API. When it shows rows to a user, it shows only rows for core records the API returns to that user; reading through include= does that by itself.
- **Disable and uninstall:** disabling keeps the schema. Uninstall asks whether to keep the module's data (the schema stays, locked, and a reinstall picks it up) or delete it. Delete runs only after a backup that includes the schema and the admin's typed confirmation; then the core drops the schema and its login.
- **Backups** include every module schema with the database.
- **Core migrations** follow the same process (section 6), so the base grows over time during overnight updates, with no restart.
- **Files** are never stored in a module schema (section 8.19).

### 9.10 Initial modules

The first five modules are documents and templates, email, client portal and messages, LawPay and DocuSeal, and QuickBooks Online sync. Since Patrick's decision of Dec 3, 2026, LawPay card payments are in core (section 8.23); the lawpay-docuseal module keeps DocuSeal, and the intake and client portal modules call the core LawPay charge. They are marketplace modules, specified in togavsu-initial-modules-prd.md, which Patrick approved on Nov 12, 2026. They build in their own repositories (CharitonMedia/togavsu-<id>) beside the core release, by Patrick's decision of Nov 14, 2026, and are listed after the module API update releases, under every rule of sections 9 and 10, as signed packages listed free in the marketplace with author Chariton Media. The core release doesn't wait on them, and the core installs and runs with none of them.

## 10. Marketplace

### 10.1 Operator stance

The operator does not review, test or vouch for modules. No person reviews submissions. An automated scan for malware and known-vulnerable dependencies gates new versions and periodically rescans listed versions. Passing the scan is not a warranty. The scanner's malware and vulnerability databases refresh every six hours from the ClamAV mirror and Trivy's database download. Signing proves who published a module, not that it works. See the [marketplace safety decision](docs/decisions/2026-12-06-marketplace-safety.md).

### 10.2 Listings

Each listing shows the author, the author's verified signing key, the permissions and network access the module requests, the version history, the price if any, and this notice: "Modules are published by their authors. The Togavsu marketplace does not review, test or warrant any module. Install at your own risk. An automated malware scan is not a review or a warranty."

Authors verify their email before publishing and pay a one-time $20 registration fee when fee collection is enabled; the fee amount is a marketplace setting, and its period setting accepts only once, so the fee never renews. Existing authors are migrated as email verified. Email verification needs SMTP. Repeated failed author logins trigger account lockout. Module sales remain between authors and firms.

### 10.3 Flagging

- The operator can flag a module, or one version, with a short note.
- Anyone can report a listed version, signed in or not, from the listing's report form or the marketplace API. Each address may file one report per module every 30 days and 10 reports a day, and report requests are limited to 20 a minute per address; these limits are marketplace settings.
- A report hides a listing until a rescan comes back clean, regardless of report count, then closes those reports and restores the listing. Failed report rescans retry with backoff and keep the listing hidden. For 30 days after a clean report rescan, new reports on the same image don't hide it again; once reports from 3 different addresses arrive in that time, the operator gets one email.
- A flagged listing shows a warning: "We've been alerted that this item has problems." plus the note.
- Installs stay possible; the warning shows again at install.

### 10.4 Pulling a module

- A malware hit, meaning the scanner's malware check (ClamAV) finds malware in a version's image on its first scan or a rescan, automatically pulls that module. The marketplace then verifies the hit on its own, with no person in the loop: it rescans the version after the scanner's next malware database update. If the rescan clears it, the module is restored and nothing else happens. If the same malware comes back, the malware is verified: the author is banned automatically, their marketplace signing keys are revoked so nothing more signed with them lists, their marketplace sessions end, and their other listings are pulled. Installed copies keep running; each firm's admins get the malware warning and decide, as in 10.5. The operator can lift a ban, which lets the author sign in again; modules pulled for verified malware stay pulled and revoked keys stay revoked. The operator is emailed on flags and reports, including malware hits and verified malware, without submission approval requests.
- The operator can pull a module off the marketplace. A pulled module disappears from search and can't be installed from the marketplace.
- Firms can still install it from a local file. The marketplace doesn't control code a firm already has.

### 10.5 Firms already running it

- Each core checks the marketplace daily, and when an admin opens the modules screen, for flags and pulls on installed modules.
- On a new flag or pull: a module alert on the admin dashboard and an email to every admin, carrying the warning text and the operator's note.
- Nothing is switched off remotely. The firm admin decides: keep running it, disable it, update it, remove it, or patch it and run their own signed build.

### 10.6 Marketplace service

A small Go service in the same repo (/marketplace), deployed separately: author accounts with signing-key registration, module upload with signature check, listing pages, search, flag and pull controls for the operator, and a read API the core uses for browsing, installs and alert polling.

## 11. Build plan

The build runs in Cursor Cloud Agents from start to finish, with GitHub as the canonical source and Codex as the independent checkpoint reviewer. No phase waits for approval. Each phase ends at an automated checkpoint: executable tests and UI QC pass, Codex reviews the integrated revision, the reporter files its report, and ready work in the next phase starts. A failed checkpoint gets fixed inside the phase. The operational workflow is docs/build/WORKFLOW.md; assignments and ownership are in docs/build/tasks.json.

**Where it runs:** the build, its tests and its test installs run in isolated Cursor-hosted cloud VMs and GitHub-hosted CI runners, not on Patrick's machines. Each implementation agent has its own branch and workspace. The build server holds the control checkout and launches cloud jobs; no product build or test install runs there. No client data is used anywhere; all tests use generated seed data.

**Agents:**

- **Lead (orchestrator):** owns the repo, shared contracts, dependency and migration allocation, phase plan, integration and merges. Starts with at most four concurrent Cursor implementation agents; increases concurrency only when assignments have independent ownership and prerequisites. Writes no feature code itself when a worker can.
- **Codex checkpoint reviewer:** independently reviews each PR at its exact base/head SHAs, and each integrated phase. It does not author the implementation it approves. Missing, failed, stale or incomplete reviews block merges; every new commit requires another review.
- **Platform:** Compose stack, caddy, supervisor, updater, backups, Cosign signing, CI and release.
- **Data:** schema, migrations and the module migration checks, repository layer, settings registry, seed data generator.
- **Identity:** auth, two-factor, roles, matter walls, API tokens, audit log.
- **Practice:** contacts, matters, parties, notes, conflicts, markers, reopen, timeline, activity feed, notes page, missing case number list, custom fields, edit history.
- **Billing:** time, timers, expenses, invoices, payments, PDFs, billing reports, billing worklist, collections panel, fee items catalog.
- **Trust:** trust accounts, ledger, flags, replenishment, reconciliation, trust reports.
- **Calendar:** events, deadlines, reminders, iCal feeds, available dates.
- **Files:** file records, storage backends and their adapters, uploads, downloads, previews, moves, the drop folder, the LawCraft editor build and page, and the editor API.
- **Doc Tender:** extraction for every file type, checks, photo grouping, labeling, categories, naming, Markdown copies, the review queue and cost reporting. It builds a generated test corpus with no client data: documents, scanned-looking PDFs made from them, photographed pages, synthetic recordings and video, and a stand-in for each way the old doc-tender failed (an old .doc file, a 120-page scanned PDF that fails partway, a page set that was merged and then split, a password-protected PDF).
- **UI:** shell (sidebar, header, mobile tab bar), search, notifications, help center, user guide and role tutorials, matter screen, home-screen grid and widgets, admin page and all its tabs, appearance, profile, my settings, notification preferences.
- **Modules:** manifest, signature checks, runtime via supervisor, iframe UI bridge, domain replacement, module schemas with extension tables, include reads and published views, sample module, marketplace client and marketplace service, AI settings.
- **API:** OpenAPI generation, MCP endpoint, webhooks, bulk endpoints, API docs, llms.txt.
- **QA:** writes and runs unit, integration and end-to-end tests for every phase; runs the security checks.
- **Reporter:** after every phase, posts a report as a comment on a tracking issue in the repo that mentions Patrick, so GitHub emails him: what shipped, test results, anything that failed and how it was fixed. A final report closes the build.

Sub-agents run in parallel wherever their work doesn't depend on each other, so the lead's context stays clear.

**Parallel work and GitHub checkpoints:**

- Start four bounded assignments in parallel: Data/contracts, Platform scaffolding, API contracts and QA acceptance mapping. They have disjoint ownership; the Data agent owns the first shared contract PR. Integration resolves their contracts before any product phase passes.
- Every task identifies its PRD sections, acceptance IDs, owned files and dependencies. Workers open small PRs; they never push directly to main or merge their own changes. The lead owns shared package changes and migration numbering.
- CI runs meaningful positive and failure-path tests. Codex compares the actual diff and test evidence to the assigned requirements and emits a pass/fail report tied to both base and head. Strict branch protection requires checks again when main changes. A passing metadata check or a scaffold never establishes product acceptance.
- The lead merges only after checks pass and findings are resolved. Each phase also runs the combined acceptance cases against its integrated revision, files its report and gets a recovery tag. All seven phases and all section 12 acceptance criteria remain required.

**Simplification review (Ponytail discipline under Cursor):**

- Claude Code-specific Ponytail installation commands, hooks and slash commands are replaced by an explicit equivalent review under Cursor; the build must not pretend those commands ran.
- Every agent builds only what is needed, reuses repo code, then the Go standard library, then native platform features, then installed dependencies, and only then writes the minimum additional code. A deliberate shortcut carries a `// ponytail: <ceiling>, <upgrade path>, trigger: <condition>` comment.
- This PRD remains the explicit request. Simplification never cuts requested settings, endpoints, interfaces, guide topics, security behavior or tests, and never stops to ask Patrick about an already settled decision.
- At each phase checkpoint, independently review the phase diff for unnecessary complexity, apply only cuts preserving requirements, rerun QA and update PONYTAIL-DEBT.md. Every marker needs a concrete upgrade trigger. The reporter gives the review's net line count and ledger count.
- Before the phase 7 release tag, audit the whole repository, apply only requirement-preserving cuts, rerun all tests and finalize the debt ledger. Correctness/security go through QA and Codex independently of simplification.
- The reporter continues to post phase reports on the GitHub tracking issue mentioning Patrick. No routine checkpoint waits for approval.

**Phases:**

1. Foundation: repo, Compose stack, Go skeleton, migrations, repository layer, settings registry with its CI check, auth, roles, audit log, API skeleton with OpenAPI, MCP and llms.txt, CI with signed images.
2. Practice records: contacts, matters, parties, walls, notes, conflicts, markers, reopen, timeline, activity feed, notes page, missing case number list, custom fields, edit history.
3. Billing and trust: time, timers, expenses, invoices, payments, trust ledger, flags with email, replenishment, reconciliation, reports, billing worklist, collections panel, fee items catalog. (Billing and Trust agents in parallel.)
4. Calendar and deadlines, reminders, iCal feeds, available dates; in parallel, files and storage, the LawCraft editor and Doc Tender (Files and Doc Tender agents).
5. UI: matter screen, home-screen grid with all core widgets and role defaults, admin page and all its tabs, appearance, profile, my settings, notification preferences. (Runs in parallel with phase 4 once phase 3's APIs exist.)
6. Modules and marketplace: manifest, install flow, permissions, iframe bridge, domain replacement, module schemas and migrations, sample module, marketplace service, flag and pull alerts, AI settings.
7. Updates and release: zero-downtime updater, backups, restore, user guide rebuilt in HTML and PDF, fresh-install test on a clean Docker Desktop, release tag.

The initial modules build in their own repositories beside the release, under the plan in togavsu-initial-modules-prd.md section 12 (section 9.10).

**Sample module:** "Matter Clock," a small module that adds a home-screen widget, a matter-screen tab and a help guide page; the widget and tab show hours worked per matter this month. It also keeps a monthly target of hours per matter in its own schema: its migration creates matter\_targets linked to matters, its manifest declares that it extends matters and publishes a read view, and the matter screen shows the target through an include read. It exercises signing, install, permission approval, the iframe bridge, events, module data and uninstall. It's test scaffolding and doesn't ship in the release.

### 11.1 Alpha release pipeline

The [alpha release decision](docs/decisions/2026-12-04-alpha-release-pipeline.md) records the release plan Patrick approved on Dec 3, 2026 and the release details he approved on Dec 4 (REL-05 connections, REL-06, REL-07 candidate channel and ordering, REL-12 and REL-14 tag formats); it governs pull request 104 and its admin-key and Release checks follow-ups. GitHub Actions builds and pushes; the release and module private keys stay off GitHub on Render-1. Pipeline pull request 104 merges first, setup skill pull request 106 right after, both before any release tag. This replaces the initial modules PRD section 11.1 and CORE-CHANGES-2.md section 17.5 per-repository secret signing. Candidates stay draft releases with private images; publishing v1.0.0-alpha.1 waits for Patrick's yes, and on publish day the 18 images, the nine batch 2 module repositories and the Quick Notes, Today's Docket and Mileage Log repositories go public. Patrick's Dec 8, 2026 Doc Tender ruling (docs/decisions/2026-12-08-doc-tender-rebuild.md) adds the category model image, togavsu-laya, so the release has 15 images. Patrick's Dec 8 decision to add Quick Notes, Today's Docket and Mileage Log brings it to 18. The release requirements are indexed in docs/build/acceptance-release.json:

REL-01 GitHub Actions builds and pushes linux/amd64 images to ghcr.io/charitonmedia for core, supervisor, the category model togavsu-laya and exactly these 15 modules: documents, email, client-portal, quickbooks, lawpay-docuseal, intake, discovery, phone, phone-zoom, phone-google, workflows, matter-wiki, quick-notes, todays-docket and mileage-log. togavsu-laya is built from deploy/laya for the processor with the shipped Laya model files (the weights, the encoder and tokenizer settings and the two model settings files), downloaded from the laya-model-v4 draft release on CharitonMedia/togavsu and checked against the SHA-256 hashes committed in deploy/release/laya-model.sha256; a missing or changed file stops the build, and training data, the training checkpoint and client documents never go in the image. Each release records its image digests in digests.json and refuses to overwrite an existing digest record.

REL-02 No workflow signs or holds a private signing key. The Cosign release key stays off GitHub on Render-1; the signing script signs all 18 image digests there without a transparency-log upload. The attach-signature job refuses an unrecorded digest, wrong payload digest, disallowed image or invalid signature before attachment, and verifies the attached signature.

REL-03 One Chariton Media Ed25519 module key signs all 15 module packages off GitHub on Render-1, with an encrypted backup on the NLF925. Each package pins the published image digest before signing and is attached as <id>.signed.json to the core release and to its own module repository release; no per-repository GitHub Actions secret signs it.

REL-04 The core release carries modules.json with exactly the 15 module ids, repositories, tags, manifest versions, pinned image references and digests, package filenames, package URLs and signed-file SHA-256 hashes. Verification refuses a missing package, wrong hash, invalid Ed25519 signature or package image digest that differs from the recorded digest.

REL-05 Core embeds the Chariton Media module public key and trusts it by default on fresh installs and upgrades. A correctly signed package installs without a key step from a local file and from the marketplace only over a secure or local connection: HTTPS, or plain HTTP only to a loopback host or the install's own togavsu-marketplace compose service; unsigned or tampered packages remain refused.

REL-06 A firm admin can remove and restore the built-in module key through Admin > Modules and the API. Removal disables its built-in trust, persists across restarts and upgrades, and is reversed only by restore; both actions are audited and non-admin callers are refused. The built-in name and public key cannot be edited. An ordinary local row with the same public key remains visible and removable. The admin key view exposes BuiltIn and Removed flags, shows Restore only while removed, and the template uses the flags rather than a hard-coded key id.

REL-07 The release-index branch holds release-index.json for public updates and candidate-index.json for rc builds, each containing the core image digest reference and version. Index publication requires a valid core image Cosign signature; an older or equal version with a different digest is refused, while an unchanged-digest rerun is allowed. Candidate builds use the candidate channel and the public channel advances forward only.

REL-08 The core release compose.yaml pins core, migrate, supervisor, laya and laya-train to the release tag and recorded image digest, has no build sections or local image tags, refuses a digest record without togavsu-laya, and sets TOGAVSU_RELEASE_INDEX to the public index URL or the candidate URL for rc tags. It passes the applicable compose checks and the supervisor still verifies the core image signature before every update.

REL-09 Every core release carries togavsu-setup-skill.zip archived from skills/togavsu-setup at the release tag, with the togavsu-setup/ prefix and togavsu-setup/SKILL.md inside. Publishing refuses a tag missing SKILL.md, and verification refuses a missing or invalid skill asset. Pipeline pull request 104 merges first and setup skill pull request 106 right after, both before any release tag.

REL-10 The off-GitHub sign-release script downloads recorded digests, signs and attaches image signatures through the owning repository workflow, watches those runs, signs and uploads module packages, uploads modules.json and verifies the release. A rerun skips images already verifying and byte-identical package assets, and refuses conflicting existing asset bytes.

REL-11 Release verification checks all 18 image signatures with the committed Cosign public key, all 15 package signatures and hashes with the committed module public key, package image digests against modules.json, and the supervisor image carrying the same release public key. An invalid image signature fails verification; the supervisor update signature check remains required.

REL-12 The Release checks workflow runs on pull requests and pushes to batch2 and main, installs pinned actionlint and cosign v2.4.1 with SHA-256 checks, builds cmd/togavsu-module and runs test-release-workflows.sh, test-render-compose.sh, test-package-skill.sh, test-sign-release.sh and test-release-attach.sh. With MODULES_DIR unset, the tests use committed synthetic fixtures under scripts/ci/testdata/ for all 15 modules without skipping fixture cases; MODULES_DIR still overrides. Signature attachment runs against Docker in CI, skipping only on machines without a Docker engine. The workflow passes actionlint and adds no timeouts.

REL-13 On Patrick's yes to publish, the public alpha tag v1.0.0-alpha.1 is published as a prerelease with verified image signatures, digests, the 15 signed module packages attached as <id>.signed.json, modules.json listing them, the pinned compose.yaml, togavsu-setup-skill.zip and release notes.

REL-14 Core tags use v<semver>, with candidates such as v1.0.0-alpha.1.rc.N. Module tags use v<manifest version> or v<manifest version>-rc.N; a tag whose version prefix differs from the manifest is refused and the signed package retains the manifest version.

## 12. Acceptance criteria

The build is done when a tagged release with signed images installs on a clean Docker Desktop and every item below passes in automated tests.

- A fresh install reaches the first-run setup (firm name, first admin, optional two-factor) in one Compose up with no manual edits.
- Every core feature is reachable through /api/v1 and through /mcp, and the OpenAPI spec validates.
- A staff user can't see a walled matter anywhere: list, search, widget, report or API.
- An accountant can read billing and trust and can't write anything.
- A trust withdrawal that takes a client below zero posts, raises a flag, and sends email to the admins and the responsible attorney.
- Trust ledger entries can't be edited or deleted through any path; reversals work.
- Reconciliation shows a zero difference on seeded data and the right difference when the statement balance is off.
- Invoices draft from unbilled time, approve, send by system mail, accept payment, and void back to unbilled.
- A matter with an unpaid invoice or a leftover trust balance closes after a warning.
- Home-screen layouts save per user; a user saves a named layout and marks it default, and after a reset that layout is offered first and restores exactly; the role default the admin set stays available; an 11th saved layout is refused.
- Clicking the upcoming deadlines widget opens the deadlines page with the same date range, and clicking one deadline opens it; a staff user's click never reaches a walled matter; the sample module's widget opens the tab its manifest names; a manifest with a widget that has no click-through target is refused at install.
- The sample module installs from a local file, asks for its permissions, shows its widget and tab, receives events, and uninstalls, all without a core restart.
- An unsigned or tampered module is refused.
- A module switched in for calendar takes over calendar screens and API; switching back restores the core's.
- A flagged module shows the warning on its listing and alerts installed firms by dashboard and email; a pulled module can't be installed from the marketplace and can still be installed from a local file.
- An overnight update swaps the core with no failed requests during a load test; a bad image (failed signature or health check) is refused and the old version keeps running.
- p95 page and API response under 300 ms on seed data of 50 users, 20,000 matters and 1,000,000 time entries.
- Audit log records every write with actor and source. A backup downloads to the admin's computer, copies to an S3-compatible destination and a network path, and restores to a working system with matching record counts.
- The sidebar shows only the entries a user's role and installed modules allow, with live counts; a collapsed subgroup or sidebar stays collapsed for that user on another computer.
- Search finds a matter by number, a person by phone and an invoice by number in each scope and in All, and returns nothing from a walled matter to a user outside the wall.
- A new trust flag raises the responsible attorney's notification count; Mark all read clears it.
- /help shows the user guide in HTML and PDF for the running version and the firm's sections; an admin adds a help item from the dashboard; a client user gets a 404 on /help/guide.
- Reopening a closed matter requires a reason, restores its earlier status and shows in the case timeline; a zero-fee matter carries its marker and stays out of AR aging.
- The edit history card shows every change to a matter with old and new values; attorney-only values show to attorneys, staff and admins and redacted to a module reading as itself.
- A custom field limited to one practice area shows only on that area's matters, saves through the UI and the API, and appears in CSV export.
- A flat-fee matter with the fee in trust shows Ready to apply; applying it posts the trust transfer and marks it Collected.
- Available dates lists only days with no court date, block or all-day event between the dates given, in pleading and letter form, and never changes the calendar.
- An Appearance change shows on the next page load with no restart; a module's AI call runs on the key in AI settings and the module never sees the key; /llms.txt loads without sign-in and holds no firm records.
- Every default named in this PRD is a setting on its admin page tab with that default; changing one there takes effect on the next request with no restart and logs the old and new values; Reset to default restores it.
- A CI check fails the build when core code reads an environment variable outside the bootstrap package or uses a tunable value that isn't in the settings registry; the release build passes it.
- With the primary AI provider unreachable, a module's AI call falls back to the secondary provider and the call log shows both.
- Every screen and every admin tab has a guide topic, opened from its ? icon, that says what it does and where it lives; a CI check fails the build when a screen or tab has none; each role's getting-started tutorial opens from /help.
- The sample module's guide appears in the help center under its own heading and in search after install, opens from its widget's ? icon, refreshes on update and disappears after uninstall, all without a restart.
- Every phase report gives the explicit simplification review result and the debt ledger count; the released repo holds PONYTAIL-DEBT.md, and every `ponytail:` marker in it names an upgrade trigger.
- Every record in section 5 exists after a fresh install, and the seed data fills each one.
- The sample module's migration creates matter\_targets in its own schema, linked to matters; the matter screen shows its target through include=; its login can't read core contacts; a staff user outside a wall gets none of its rows for a walled matter; a second module reads its published view only after the admin approves the scope.
- A module package whose migration creates its own contacts table, writes outside its schema or adds a trigger is refused at install; a changed migration that already ran is refused on update; a failing migration rolls back and the old version keeps running.
- Uninstall with Delete data drops the schema only after a backup and the typed confirmation; a core record that module rows point to can't be hard-deleted.
- A 1 GB upload over a connection that drops resumes and its SHA-256 matches; a file on a walled matter can't be listed, previewed, downloaded or searched from outside the wall; every save adds a version and no version changes.
- Moving all files from local disk to S3-compatible storage and then to Dropbox keeps every file readable during the move, checks every SHA-256 and deletes old copies only after the admin confirms; a changed byte on a backend fails the read and emails the admins; a restored backup brings back files from every backend with matching SHA-256s.
- A DOCX opens in the editor, saves as a new version and opens in Word with no repair prompt; a second user sees the edit lock, which frees 5 minutes after the editor closes without saving; New Pleading fills its caption from the matter; the Document editor tab shows commit 3b0d76e06eb780ea6c1b70fe42f8a818380a6f94.
- An editor run fills a document's merge fields and saves a new version; a run that tries to read a local file is refused; a conversion to PDF makes a new file linked to its source.
- A staff upload, a client upload, a file written by the sample module and a drop-folder file are each processed within 10 minutes of arrival with no nightly run, and each comes out with the pattern name as its only name, a category, a summary and a saved Markdown copy, in the folder it arrived in.
- A 120-page PDF with scanned pages processes page by page, and a failure injected at page 49 resumes at page 49.
- Eight photos of a three-page letter and a five-page lease, uploaded together, come out as two PDFs and two Markdown copies with the pages in order.
- An audio file and a video come out with Markdown transcripts with timestamps, and the video's report adds what's on screen.
- A file on a closed matter makes no model call, and reopening the matter processes it.
- A password-protected PDF, a damaged file and a file whose matter can't be matched each land in the review queue, are on the next morning's needs-attention email, and stay listed, viewable and downloadable with a flag.
- A name, category or matter a person set is never changed by a later reprocess; reprocessing adds a Markdown version and keeps the old one.
- The Markdown copy has the original's base name with .md, follows the original's walls, is in backups and is what Files search matches.
- A naming pattern edited on the Doc Tender tab names the next file, and a pattern with a status token is refused; a category added there is used for the next file.
- With test keys set, the AI call log shows gpt-6.1-sol for labeling, and the AI tab offers a local endpoint for labeling and categorizing as it does for every other task.
