# Build and test a Togavsu module against the core your go.mod pins

A Togavsu module builds in its own repository (`github.com/CharitonMedia/togavsu-<id>`)
and can't import the core's `internal/` packages. The kit gives it the code the core itself
runs, in four public packages:

- `pkg/modulekit`: manifest and migration checks, package build, signing, verification,
  marketplace publishing, and the public-page and webhook helpers (`IssueStepToken`,
  `VerifyStepToken`, `IssueSignedPublicCSRF`, `CheckSignedPublicCSRF`,
  `PublicCSRFPassHeader` for `X-Togavsu-Public-CSRF`, `SignWebhook`, `VerifyWebhook`).
  Contract calls are signed with the same HMAC as events.
- `cmd/togavsu-module`: the same work as a command-line tool.
- `pkg/modulekit/forms`: form definitions, validation, HTMX rendering, autosave, and
  masked-field encryption.
- `pkg/modulekit/coretest`: a test harness that runs the real core inside your test
  process.

The kit's install checks (`Check`, `Build`, `VerifyFile`) run the core's own install code.
A package that passes them installs on the core version your `go.mod` pins.
`CONTRIBUTOR-GAPS.md` lists known gaps for outside authors.

To install a module you built on your own Togavsu without the marketplace, follow
[Install a private module](../../internal/help/guide/05-admin.md#install-a-private-module-admin-module-private). It's also in
Togavsu's own help, at `/help/topics/admin-module-private`.

You need Go 1.27 or later, the version the core's `go.mod` names. `coretest` also needs a
Postgres superuser URL in `TOGAVSU_TEST_DATABASE_URL`, and a test marketplace needs Docker.

## Depending on the core

```sh
go get github.com/CharitonMedia/togavsu@<core commit or tag>
```

Pin the core release the module targets. Move the pin when the module starts using a newer
core API. Use only dependencies the core's `go.mod` already pins. Import `pkg/modulekit`
wherever the module packages or checks itself (its library and its `package`
subcommand); `examples/matter-clock` shows both. Import `pkg/modulekit/coretest` from
`_test.go` files only.

## pkg/modulekit

| Need | Call |
| --- | --- |
| Read a package directory's own files (`togavsu-module.yaml`, `pending.yaml`, `migrations/`; see [What a package holds](#what-a-package-holds)) | `ReadDir(dir)`, `Files(fsys)` |
| Manifest checks | `ParseManifest(src)` |
| Install checks: unpacking, manifest, scopes, migration files, and migration rules | `Check(files)`, `CheckPackage(raw)`, `CheckMigrations(m, ms)` |
| Every refusal at once, structured | `CheckAll(files)` (a `Refusals` list of `Refusal`) |
| What this core accepts | `Accepts()`, `Scopes()`, `KnownScope(scope)`, `RuntimeSupported(name)` |
| A package without the parts that wait on a core change | `Installable(files)` and `BuildInstallable(priv, files)` (an `InstallablePackage`: `Files`, `Held` in manifest order, `Pending`, `Unused`, and `UnusedRefusals()`), `ParsePending(src)`, `Unused(entries, held)`; `Pending.Core` is a `CoreItems` list with `Has(item)` |
| Write the pending list | `WritePending(entries)` (a whole list), `AddPending(src, entry)` (one entry appended in place, comments kept); both read the result back with `ParsePending` |
| Update checksum rule (no migration that ran may change or go missing) | `CheckUpdate(shipped, next)` against the previous release's shipped package, `CheckUpgrade(prev, next)`, `CheckChecksums(applied, ms)`, `Applied(ms)` |
| The package inside a signed package file | `ReadSignedFile(file)` |
| Installable package (gzip tar) | `Archive(files)` |
| Marketplace package (gzip tar) and its listing manifest | `BuildPackage(manifest, extra)`, `ReadManifest(pkg)` |
| Signed package file | `Build(priv, files)` (checks first), `SignFile(priv, pkg)` (signs bytes unchecked) |
| Keys | `ParseSeed(text)`, `KeyID(pub)`, `PublicKeyPEM(pub)`, `ParsePublicKeyPEM(text)`, `Trust(pub)`; `ProveKey(priv, proofMessage)` signs the marketplace's key proof (see [Submitting to the marketplace](#submitting-to-the-marketplace)) |
| Verification | `Digest(pkg)`, `Verify(pkg, digest, sig, keyID, trusted)`, `VerifyFile(file, trusted)` |
| Network declarations and an outbound client | `Network(manifest)`, `HTTPClient()`, `DialProxy(ctx, dialer, address)` (see [Network access](#network-access)) |
| The core's settings source check: no environment read outside a directory named `internal/bootstrap`, and no numeric or duration configuration literal outside settings. Name your fixed numbers as constants, as Matter Clock does; the check's built-in allowances cover only core functions | `CheckSource(root)` |
| The code the install API would answer with | `Code(err)`: `migration_refused`, `tampered_module`, `unsigned_module`, `validation` |
| Serve module API routes and `/api/openapi.json` from one table, so MCP discovery and invocation stay aligned | `NewAPI(moduleID)`, `SetInfo(title, version)`, `Handle(method, path, operationID, summary, handler)`, `HandleJSON(method, path, operationID, summary, schema, handler)`, `Handler()`; see [the module MCP route contract](../api/mcp-module-routes.md) |

`Check` refuses a scope the core's scope list doesn't hold (`Scopes()`, the list the core
checks approved scopes against). The install API reads scopes only when the admin
approves; the kit tells you at package time what the core would refuse then.
`ParseManifest` and `Check` also refuse a provided contract operation named `events` or
`providers`; those names collide with the core's `POST …/contracts/{contract}/events` and
`GET …/providers` routes.

`Build` runs `Check` and won't sign a package `Check` refuses, or one that still holds its
`pending.yaml` (`pending_unbuilt`). `SignFile` signs whatever bytes it gets. Use it only
when a test needs a refused package on purpose: sign `Archive(files)` with it.

## What a package holds

A package holds exactly the files the core reads: `togavsu-module.yaml` at its root and
numbered migrations, `migrations/NNNN_name.sql`. The core refuses any other file at install
(`unknown_file`). `Check`, `CheckAll`, and `Build` refuse it the same way.
`pending.yaml` sits beside the manifest in the package directory (`package/pending.yaml`).
It never ships; a package holding it is refused like any other extra file, with a hint to
build with `Installable`.

`ReadDir` and `Files` read only those files from a package directory, plus `pending.yaml`.
They skip everything else there (a `files.go` that embeds the directory, a README) and
names starting with `.` or `_`, the way `go:embed` does. A map you build yourself goes
through `Check` like any other, and an extra file in it is refused with `unknown_file`.

A `go:embed` of the package directory holds `pending.yaml` too. A directory pattern also
picks up the `.go` file. Read the embedded files with
`Files(fsys)`, never by listing the embed FS yourself, and build what ships with
`Installable` or `BuildInstallable`. Code that ships the embedded files on its own ships
the pending list and the parts it holds back.

`VerifyFile` is the whole local-install check: the file's form and digest, signature and
signer, the signed manifest, then the install checks. `Archive` and `BuildPackage` write
the gzip tar format the core and the marketplace accept.

## cmd/togavsu-module

```sh
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -json package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -installable package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -installable -strict -json package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -previous ../v1/package package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module check -installable -previous-file <id>-1.0.0.signed.json -previous-pub signing.pub package
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module package -dir package -key signing.key -out <id>.signed.json
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module package -installable -dir package -key signing.key -out <id>.signed.json
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module package -installable -unsigned -dir package -out <new dir>
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module verify -file <id>.signed.json -pub signing.pub
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module key -key signing.key > signing.pub
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module key -key signing.key -prove "<proof_message>"
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module publish -market https://marketplace.togavsu.com -key signing.key -name "Your Name" -email you@example.com -password-file password.txt <id>.signed.json
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module pending -dir package -field 'sidebar[*].section' -core CORE-08 -reason "File the entry under Money."
go run github.com/CharitonMedia/togavsu/cmd/togavsu-module accepts
```

The key file holds a base64 Ed25519 seed, any 32 random bytes. Make a throwaway one with
`openssl rand -base64 32 > signing.key`. The command never makes or stores a key; keep your
release key out of the repository and generate throwaway keys at test time.

- A passing `check` prints `ok: <id> <version>, <n> migration(s), digest <digest>`.
  `verify` prints the same line with `signed by <key id>` after the version.
- `check` and `package` print every refusal on stderr, one line each:

  ```text
  togavsu-module check: togavsu-module.yaml sidebar[0].section: unknown_field: …
  togavsu-module check: migrations/0003_x.sql statement 2: core_reference: …
  ```

  `package` won't sign a package `check` refuses. `check -json` prints
  `{ok, id, version, migrations, digest, refusals}` on stdout instead; a directory it
  can't read comes back in that shape with code `unreadable`. A usage error (an unknown
  flag, no package directory, `-strict` without `-installable`) prints one plain stderr
  line, no JSON, and exits 2.
- With `-installable`, `check` and `package` work on `Installable`'s files. They print one
  stderr line per held-back part, in manifest order, naming the core item it waits on, and
  one line per pending entry that held nothing back. `check -json` adds `held` and `unused`
  to its result.
- `-strict` goes with `-installable`. It turns an entry that holds nothing back into a
  `pending_unused` refusal (exit 1, and the refusal in `-json`). CI then fails when a core
  item has landed and the entry can go.
- `package` prints `wrote <file>, signed by key <key id>`, then the PEM public key the
  admin adds as a trusted signing key.
  `package -unsigned -out <dir>` writes the checked files (with `-installable`,
  `Installable`'s files) to a new or empty directory instead of signing, so you can read
  exactly what would ship. It takes no `-key`.
- `key -key signing.key` prints only the PEM public key; `> signing.pub` gives you the file
  `verify -pub` and `-previous-pub` take. `key -prove` signs the marketplace's key proof
  and nothing else.
- `publish` submits signed package files to a marketplace (`modulekit.Publish`); see
  [Submitting to the marketplace](#submitting-to-the-marketplace).
- `pending` adds one entry to `package/pending.yaml` (`AddPending`) and creates the file if
  it's missing. Name the part with one of `-field`, `-scope`, `-migration`, or `-runtime`.
  `-core` takes one item, or several separated by commas.
- `accepts` prints `Accepts()` as JSON.

Exit codes: 0 passed, 1 refused, 2 usage.

The update check compares the new version with what the previous release shipped. Pass
the previous signed package file as `-previous-file` and its signing key as
`-previous-pub`; the command verifies the signature and reads that package's module id and
migrations (`CheckUpdate`) without judging it again by today's core. `-previous <dir>`
takes a source directory only if it has no `pending.yaml`, since `Installable` would apply
today's core to it and count a held-back migration as shipped; such a directory is refused
with `upgrade_baseline`. A failed update check is `upgrade_refused`.

## Structured refusals

`Check` returns a `Refusals` error that holds every refusal it found. Use
`errors.As` to get the list (`var refs modulekit.Refusals`) or the first one
(`var r modulekit.Refusal`). `Code(err)` is the install API's code for the first, and each
refusal's `Error()` is the core's own error text for it. `CheckAll(files)` returns the list
directly, empty when `Check` passes.

Each `Refusal` has:

| Field | Meaning |
| --- | --- |
| `Kind` | `package`, `manifest`, `scope`, `migration`, or `pending` (the pending list) |
| `Code` | the stable code below; match on it, never on message text |
| `File` | `togavsu-module.yaml`, `migrations/NNNN_name.sql`, or `pending.yaml` |
| `Path` | the manifest field path, such as `sidebar[0].section` or `permissions[3]` |
| `Statement` | the 1-based statement number in a migration |
| `Value` | the unknown key, the unknown scope, or the refused core relation (`core.trust_accounts`) |
| `Message`, `APICode` | the core's message, and the code the install API answers with |

| Code | What it reports | All reported? |
| --- | --- | --- |
| `unknown_file` | a package file the core doesn't read (anything but the manifest and `migrations/`) | every one |
| `unknown_field` | a manifest key, at any depth, this core doesn't read | every one |
| `unknown_scope` | a scope not in `Scopes()` | every one |
| `core_reference` | a migration reference to a core relation a module can't link to | every one |
| `core_relation_missing` | a migration reference to a linkable core relation this core's schema doesn't have | every one |
| `migration_statement` | any other refused migration statement | every one |
| `migration_crosscheck` | `data.extends` or `data.views` that the migrations don't create | every one |
| `manifest_invalid` | a manifest value the core refuses | every one, with two limits: the widget checks report their first, and a value of the wrong type (a list where a string goes, say) stops the manifest checks, since nothing past it decodes |
| `manifest_yaml`, `package_unreadable`, `migration_file` | the manifest, the archive, or a migration file name can't be read | the first; nothing past it can be checked |
| `pending_invalid`, `pending_edit`, `pending_order`, `pending_unbuilt`, `pending_unused` | the pending list (next sections); `pending_unused` only with `-strict` or `UnusedRefusals()` | each one |
| `upgrade_refused`, `upgrade_baseline` | the update check, and a previous version given as a source directory that held parts back | the first |
| `unreadable` | a file or directory the command was given can't be read (command only) | the first |

A package with no refusals passes the core's install check; `Check` confirms it by running
`CheckPackage` on the same bytes. When `Installable` returns a refusal because no pending
entry covers it, the message and error text end with `(not covered by pending.yaml)`. If
an entry names the place but can't hold that kind of refusal, the text says why.

## What a core accepts

`Accepts()` (and `togavsu-module accepts`) answers from the tables the install checks use:

- `manifest_schema`: a digest of the accepted manifest fields. It changes exactly when the
  core adds or drops a field. Compare it to learn whether a core reads your manifest the
  way the one you built against does.
- `manifest_fields`: every field path the manifest decoder reads (`[*]` is any index).
- `scopes`, `scope_patterns`, `forbidden_scopes`: the scope list, the shape accepted for
  another module's published view (`views:<module>.<view>:read`), and the scopes a module
  may never request.
- `core_records`, `core_relations`: the record names `data` declarations take, and the core
  tables a migration may reference.
- `core_items`: the core item ids this binary has built. `CORE-01` to `CORE-29` are
  headings in `CORE-CHANGES.md`; `CORE-30` to `CORE-37` are rows in the table in
  `CORE-CHANGES-2.md`.
- `runtime_criteria`: named runtime behaviors this core has built, finer-grained than
  `core_items`. `RuntimeSupported(name)` checks one name.

## Building and signing before your core items land

When a module needs a manifest field, scope, or core table that a core item hasn't
delivered yet (an id in `CORE-CHANGES.md` or `CORE-CHANGES-2.md`), keep the part in the
package and list it in `package/pending.yaml`. Build with `BuildInstallable` or
`togavsu-module package -installable`; `Build` and the core refuse a package that still
holds `pending.yaml`. Each held part ships again, with no edit to it, once the core accepts
it.

```yaml
# pending.yaml: parts of this package that wait on a core change.
pending:
  - field: notifications
    core: CORE-03
    reason: Tell admins when an item fails to sync.
  - field: sidebar[*].section
    core: CORE-08
    reason: File the entry under Money.
  - scope: books:read
    core: CORE-02
    reason: Read the books without a viewer for the nightly sync.
  - field: tabs[placement=client]
    core: CORE-10
    reason: The client portal's tabs.
  - migration: migrations/0004_trust_bank_map.sql
    core: CORE-22
    reason: Map each trust account to its own bank account.
  - migration: migrations/0005_refund_link.sql
    core: [CORE-22, CORE-24]
    reason: Link a refund to the core's payment refund.
```

Each entry names exactly one part, the core item it waits on (`core`: one item, or a list
such as `[CORE-22, CORE-24]`), and one line on what the part does (`reason`). An entry
holds back only the refusals its kind can cover. Any other refusal is an error, even
inside a held part.

- `field`: a manifest path. Keys join with dots, list indexes go in brackets, `[*]` (or
  `[]`) is any index, and `[key=value]` is every list item whose `key` holds `value`
  (`tabs[id=pay]`, `tabs[placement=client]`; quote a value with spaces:
  `tabs[title="Pay now"]`). Paths name the manifest as written, before anything is held
  back: `tabs[2]` and `tabs[3]` are the third and fourth tabs you wrote, however many other
  parts go. Prefer `[key=value]`, which survives reordering. The entry covers a refusal at
  that path or inside it: `sidebar[*].icon` covers `sidebar[2].icon`, and `tabs[id=pay]`
  covers that tab's `placement` and holds back the whole tab. It covers unknown fields
  (`unknown_field`), refused values (`manifest_invalid`), and data cross-checks
  (`migration_crosscheck`). It never covers a scope; use a `scope` entry for that.
- `scope`: a permission scope. It covers that scope's `unknown_scope`, and the whole
  permission entry is held back.
- `migration`: a whole migration file. It covers only the file's references to core
  relations (`core_reference`, `core_relation_missing`). Any other refusal in the file is an
  error now.
- `runtime`: a runtime behavior the core hasn't built, described under
  [Runtime entries](#runtime-entries).

`Installable(files)` checks the package, removes each part a pending entry covers, and
checks again until nothing is refused. One call catches a refusal that only shows once
another part is gone. Its `InstallablePackage` holds `Files` (without `pending.yaml` and the
held parts), `Held` (each part with its entry, file, concrete manifest path, and
refusals), `Pending` (the parsed list), and `Unused` (entries that held nothing back).

A part the core accepts is never removed. When a core item lands you edit nothing but the
pending list: delete the unused entries, which `-strict` refuses. `Installable` returns a
`Refusals` error for every refusal no entry covers, and when removing a part breaks what's
left. If a held migration creates a table a `data.extends` entry needs, hold that entry
back too.

Fields and scopes come out of the manifest text in place. Comments and layout stay.
The edit is read back. It must parse as exactly the manifest without those parts, or
`Installable` refuses with `pending_edit`. A held part takes the comment lines directly
above it at its indent (no blank line between); a comment block that starts the file
stays. Removing the first key of a `- key: value` list item moves the dash to the next key.
You can't hold back an item's only key, or a value the core requires (a tab's `placement`
or `path`, `version`, `container.port`); `Installable` stops with `pending_edit`. Hold back
the whole item (`tabs[id=pay]`) instead.

### Holding back migrations

Migrations are held back by whole file, never by statement. A migration a firm has run can
never change (`CheckUpgrade`), so a statement removed now and restored later would make the
module impossible to update. A whole file at the end of the list arrives later as a new
migration, which an update allows.

Put each statement that waits on a core change in its own migration file, numbered after
every migration that installs today. For a foreign key to a table you already create, that
file holds an `ALTER TABLE ... ADD CONSTRAINT ... FOREIGN KEY ... REFERENCES core.<table>
(id) ON DELETE RESTRICT`. A held-back migration numbered before one that installs is
refused with `pending_order`.

A held-back migration comes back once the core lets modules link to each core relation it
references (`core_relations` in `Accepts()`) and has the relation in its schema
(`core_relation_missing` until then). The kit learns the schema from the core's own
migration list, reading the Goose Up sections the core applies; it needs no database. The
held file is also checked now as if those relations existed, so another problem in it (an
`ON DELETE CASCADE` on the same reference, say) is refused today with
`(not covered by pending.yaml: held back for ...)`.

While a foreign key to a core table is held back, nothing in the database stops your module
from storing an id that names no core row. Keep the data valid yourself until the
constraint lands: check each id through the core API when you store it, and clear or fix
rows whose record was deleted. Otherwise the later `ALTER TABLE ... ADD CONSTRAINT` fails
on the rows that break it, and the update fails when it runs that migration.

### Runtime entries

A manifest can install while a runtime behavior still waits on the core. Name that behavior
in a `runtime` entry; don't hold back a field or scope the core already accepts.

```yaml
pending:
  - runtime: processor.payment_principal
    core: CORE-23
    reason: The core doesn't accept this background payment workflow yet.
```

`Pending.Runtime`, `WritePending`, `AddPending`, and `togavsu-module pending -runtime` take
this kind. It removes no code, permissions, or migrations. `Installable` reports it in
`Held` with `runtime_pending`. Skip or mark pending the test that needs the behavior, and
run everything else.
Once the name appears in `Accepts().runtime_criteria` (`RuntimeSupported(name)`), the entry
holds nothing back and `-strict` refuses it with `pending_unused`. Delete the entry and run
the test. An unknown dotted name stays pending; the kit can't tell a misspelling from a
behavior the core hasn't built. `processor.payment_principal`, an unrestricted background
payment write, isn't built; keep it as a runtime entry.

The names in `runtime_criteria`, and where this guide describes each behavior:

| Names | Section |
| --- | --- |
| `module.service_reads`, `module.named_activity`, `module.contact_mail` | [Background calls](#background-calls-have-no-viewer) |
| `module.own_settings` | [Module settings](#module-settings) |
| `contract.forwarded_context`, `contract.targeted_events`, `contract.too_large` | [Contract calls](#contract-calls) |
| `webhook.timestamp`, `webhook.forward_authorization` | [Timestamped core webhooks](#timestamped-core-webhooks-and-provider-callbacks) |
| `contact.phone_row_item` | [Contact phone-row actions](#contact-phone-row-actions) |
| `file.purge_restrict` | [File purge](#file-purge) |
| `migration.up_only` | [Holding back migrations](#holding-back-migrations) (the kit reads only Goose Up sections) |
| `coretest.converter` | [Testing with coretest](#testing-with-coretest) |
| `module.permission_reasons`, `module.form_proxy` | [Intake forms](#intake-forms-conflict-names-file-authors-and-generated-documents) |
| `calendar.busy` | [Busy times](#busy-times) |
| `conflict.named_people`, `module.county_read` | [Conflict checks and counties](#conflict-checks-and-counties) |
| `file.publication_author`, `file.service_status`, `file.trashed_delivery` | [File publication and file events](#file-publication-and-file-events) |
| `coretest.doc_tender` | [Running Doc Tender jobs](#running-doc-tender-jobs) |
| `contract.document_generated`, `contract.processor_payment` | [Document and payment contracts](#document-and-payment-contracts) |
| `contract.binding_events` | [Binding contract events](#binding-contract-events) |
| `module.frame_session_csrf` | [Frame session CSRF](#frame-session-csrf) |
| `calendar.firm_occupancy` | [Firm occupancy](#firm-occupancy) |
| `processor.receipt_recording` | [Recorded receipts](#recorded-receipts) |

Build your test package with `BuildInstallable` as well. Tests built that way keep passing
while core items land:

```go
signed, ip, err := modulekit.BuildInstallable(priv, files)
// ip.Held lists what waits and ip.Unused the entries that can go; err is nil only if
// every refusal is covered
c.Install(signed)
```

## Keeping files on disk

A module's container loses anything it writes when the supervisor replaces it, as an
update does. Keep records in your schema. Firm files (anything a person at the firm or
a client would open, such as a document, a scan, an attachment or a recording) go
through the core's Files API (`publishFile`, `files:write`), never into a module folder.
The core applies role, scope and attorney-only rules to those files, keeps their
versions and audits who opened them; a module folder has none of that. The data folder
is for the module's private working state: a cache, an index, a queue, a sync cursor,
something the module can rebuild or that no one reads directly. Name one folder in the
manifest:

```yaml
container:
  data_dir: /var/lib/my-module
  quiesce: /quiesce
```

The supervisor mounts a Docker volume there, owned by the module's user (65532), and keeps
it across updates and restarts. Every backup copies it, and a restore puts it back after
the database, so your files and your rows match. The path must be absolute and clean, at
most 200 characters, and outside the system folders (`/proc`, `/sys`, `/dev`, `/run`,
`/etc`, `/bin`, `/sbin`, `/lib*`, `/usr`, `/boot`, `/var/run`). Uninstalling with
`data=delete` removes the volume; `data=keep` leaves it for a reinstall.

During a backup the core first asks the module to go quiet (below), then the supervisor
pauses the container, takes the database snapshot the dump reads from, copies the
folder, and lets the container run again before the dump starts; the core then tells the
module to resume. A restore stops it before its safety backup and writes the folder after the
database swap, so your files and your rows always come from the same moment. Your
module resumes after file import when its copy, version and logins match; otherwise it stays stopped until an admin reconnects it.

Keep links inside the folder. A link that points outside it, or a file written through a
link, is left out of the backup. A restore keeps your module stopped when the installed
version differs from the backup's, so new code never runs against old files; the admin
installs the backup's version to run it. A module that was stopped when the backup was
taken, because an earlier restore couldn't match its files to its rows, stays stopped
after a restore of that backup too.

### Quiet before a backup

A module that commits a row and then writes the matching file can be paused between the
two, and a backup taken then holds the row without the file. The quiesce call closes
that gap. `container.quiesce` is a path on your module, starting with `/`, and every
module that sets `data_dir` must set it.

Before it pauses the container, the core posts to that path with
`Content-Type: application/json`, signed like a core event delivery (check it with
`VerifyWebhookSender` and your webhook secret; the sender is `core`):

```json
{"action": "quiesce", "backup": "<backup id>"}
```

On `quiesce`, stop starting new writes to your schema or your data folder. New writes
wait; they do not fail. Wait until every write already started has finished, then answer
200 with `{"quiet":true,"backup":"<backup id>"}`. If the request ends first, because the
core gave up or the connection dropped, go back to normal and answer 503. A `quiesce`
while already quiet waits for writes in flight again and answers 200.

After the copy the core posts `{"action": "resume", "backup": "<backup id>"}`. Let writes
run again and answer 200 with `{"quiet":false}`. A `resume` when not quiet also answers
200. The resume can come late, after the next backup's `quiesce`, so check its backup:
a `resume` naming a backup other than the one your last `quiesce` named leaves the
module quiet and answers 200 with `{"quiet":true}`. A `resume` with an empty backup
always resumes. A supervisor that stops before it resumes a module asks again at its next
start, naming the same backup, and keeps asking until the module answers. A
bad signature gets 401; an unknown action or a body that is not JSON gets 400.

The core reads the answer, not only the status. A `quiesce` answered `{"quiet":false}`
counts as failed. A `resume` answered `{"quiet":true}` counts as failed too, unless it
names a backup other than the one resumed: that backup quieted the module and resumes it.
An answer that isn't this JSON counts as failed. An empty 2xx answer counts as done.

Set no time limit on any of this. The supervisor waits up to 3 minutes for a module to
answer `quiesce`, then ends the request and copies the module's folder as it is. That copy
is marked not quiet, the admins get one email, and uninstalling with Delete data never
relies on it. The next backup asks again. A restore, an update, another backup, or an admin
changing a module ends the request at once.

`modulekit.Quiescer` does all of it:

```go
q := modulekit.NewQuiescer(webhookSecret)
q.Path = "/quiesce" // the manifest's container.quiesce
mux.Handle("POST /quiesce", q.Handler())
handler := q.Hold(mux) // serve this
```

`Hold` makes every request other than GET, HEAD and OPTIONS wait while the module is
quiet, then counts it as a write in flight until its handler returns. Requests to
`q.Path` pass through. Background work (a worker, a timer, a goroutine a request starts
that outlives it) wraps each unit of writing in `Begin`:

```go
done, err := q.Begin(ctx) // waits while quiet; err is ctx.Err() if ctx ends first
if err != nil {
	return err
}
defer done()
// write the row, then the file
```

A write must hold its slot until both the row and the file are written. A request that
`Hold` already counts must not call `Begin`; it would wait on the quiesce that is waiting
on it. If your module writes from GET requests, wrap those handlers in `Begin` too.

With this in place, a backup holds a row only with its file: the quiet answer comes only
after every started write finished, and nothing new starts until the core resumes the
module. `examples/matter-clock` shows the wiring.

## Network access

Declare the internet addresses the module uses in `togavsu-module.yaml`:

```yaml
network:
  - host: api.example.com
    port: 443
    reason: Sync invoices.
  - host: "*.example.net"
    reason: Sign in to the provider.
    required: false
```

Use lower-case DNS names with at least two labels. IP literals, schemes, paths, and ports
inside `host` are refused. One leading wildcard matches subdomains, never the apex. The
port defaults to 443 and must be from 1 to 65535. Each entry needs a reason of at most 500
characters. List at most 32 entries, with no host and port pair repeated. `required`
defaults to true. If the admin declines a required entry, the install is cancelled or the
pending update is dropped.

Use `network: []` when the module makes no internet calls. A manifest without the key is
treated as `host: "*"` with the reason "This module does not list the internet addresses
it uses." Marketplace uploads must include the key. `host: "*"` means any public internet
address; its port is ignored, and the admin must approve an explicit warning. Ordinary
host entries refuse private and LAN addresses. Name the specific host whenever you know it.

### Admin-entered servers

For a mail server the admin types in, use `host_setting` instead of `host`. It must name a
string setting in the same manifest and give port 25, 465, 587, 143, or 993. An IMAP/SMTP
module declares:

```yaml
settings:
  - key: imap_host
    label: IMAP server
    type: string
  - key: smtp_host
    label: SMTP server
    type: string
network:
  - host_setting: imap_host
    port: 993
    reason: Read the firm's mail.
  - host_setting: smtp_host
    port: 587
    reason: Send the firm's mail.
```

An HTTPS `host_setting` uses port 443 and takes a bare host or an `https` URL whose port is
absent or 443:

```yaml
settings:
  - key: signature_server_url
    label: E-signature server
    type: string
network:
  - host_setting: signature_server_url
    port: 443
    reason: Send agreements to the firm's self-hosted e-signature server.
```

Rules for `host_setting` entries:

- An entry has exactly one of `host` or `host_setting`. Its approval scope is
  `network-setting:<key>:<port>`, separate from fixed host approvals, and the approval
  screen names the setting and port.
- Only a direct firm admin can save the named setting, through Administrative > Modules
  and marketplace or the admin settings API. A module's own-settings write to it is
  refused and audited, and a request mixing it with other keys saves nothing. Manifest
  defaults grant no network access.
- A mail entry's saved value is a DNS name or IP literal, optionally with the entry's port
  (`host:port` or `[IPv6]:port`). URLs and other ports are refused.
- Only the saved host (trimmed, case ignored) is allowed, on the approved port. An empty
  value refuses connections. A changed value applies on the next connection; no reinstall.
- These entries may reach firm LAN addresses, IPv6 ULA, and CGNAT. Loopback, link-local,
  metadata, unspecified, multicast, and broadcast addresses stay refused, as does every
  subnet on the core's own interfaces.

### Approval and the proxy

Admins approve network entries beside API scopes, per installation. An update that adds
entries waits for approval while the previous version keeps running.

Modules run on the internal `modules` Docker network with the core and Postgres. Every
module, one approved for `*` included, reaches the internet through the core's proxy at
`http://core:3128`. The supervisor sets `HTTP_PROXY`, `HTTPS_PROXY`, and
`NO_PROXY=core,postgres,localhost,127.0.0.1`, each in upper and lower case. The proxy
listens only on the core's modules-network address; its port isn't an admin setting.

`modulekit.Network(manifest)` returns the effective declarations. `modulekit.HTTPClient()`
returns a client that honors the proxy variables; use it for outbound requests, never a
transport that bypasses the environment. Calls to the core and Postgres stay on the
internal network.

For SMTP or IMAP, open a raw TCP tunnel with `modulekit.DialProxy`:

```go
conn, err := modulekit.DialProxy(ctx, &net.Dialer{}, net.JoinHostPort(imapHost, "993"))
if err != nil {
    return err
}
defer conn.Close()
// Wrap conn in TLS for IMAP on 993, or let your mail library perform STARTTLS
// for the appropriate SMTP/IMAP port.
```

`DialProxy` reads `HTTPS_PROXY` and always goes through the proxy, LAN hosts too. It
returns a `net.Conn` with no TLS and no time limit; your context and dialer control the
connection setup, and you own the connection.

The proxy takes HTTP forwarding and HTTPS CONNECT tunnels. It checks the module's source
IP against Docker DNS and passes only enabled modules and approved host and port pairs. It
resolves the destination itself and checks each address before it dials that exact IP, so
a public name that resolves to a private address is still refused (outside an approved
`host_setting`). A refused connection gets 403 and is audited once per module, host, and
UTC day. Admins get one daily `module_egress_denied` digest per module, subject to their
notification preferences.

## Submitting to the marketplace

The public Togavsu marketplace is `https://marketplace.togavsu.com`. A new Togavsu install
looks for modules there with no setup, and <https://marketplace.togavsu.com/publish> lists
the steps below in short. Send real submissions to that address.

The marketplace (`marketplace/`, API in `marketplace/README.md`) lists signed packages
after an automatic scan. No person reviews or approves a submission. Before publishing,
verify your author email through the emailed link and, when the marketplace has fees
turned on, pay the $20 one-time author registration fee. Togavsu never sells or bills a
module.

The marketplace runs the core's package checks and requires an explicit `network` list.
Submit only what `package` built. An upload answers 202 with a pending scan. Malware,
rejected vulnerabilities, leaked secrets, and invalid image configuration keep a version
unlisted. A clean or flagged result is listed; a flagged one shows a warning.

The scanner pulls `container.image` at `container.digest` from its registry, whose host
must be a public DNS name. Push the image and put its real digest in the manifest before
you submit. The scan rejects an image it can't pull or whose digest doesn't match.

The manifest's `id` names the listing. The first author to list an id owns it. A listed
version never changes, so ship a fix as a new version. The first listing takes the
manifest's `price` (a string or structured) as provider information; the legacy
`price_note` is used only when the manifest has no price. Later packages keep the author's
listed price, which the author changes through the price endpoint.

A real submission is one command, run from your module's repository with your release
key. `togavsu-module` is `go run github.com/CharitonMedia/togavsu/cmd/togavsu-module`:

```sh
togavsu-module package -installable -dir package -key signing.key -out <id>.signed.json
togavsu-module publish -market https://marketplace.togavsu.com -key signing.key -name "Your Name" \
  -email you@example.com -password-file password.txt <id>.signed.json
```

Open the link the marketplace emails you, then run `publish` again if it was refused with
`email_unverified`. What the dry run below says about `publish`, the scan, and the
listing holds for the public marketplace too.

### A local dry run

For a dry run, use the Compose `marketplace` profile beside the firm stack. It starts the
marketplace and the scanner that clears uploads; `deploy/marketplace/README.md` covers it.
First set `smtp_host` and `mail_from` in `deploy/marketplace/config.json` and check
`operator_email`. The marketplace won't start without mail, because author email
verification is always on. The emailed verification link starts with `public_url`. Set it
to `http://togavsu-marketplace:8090` and fetch the link with `curl` from a container, as
below; a browser on your computer can't reach it. Then:

```sh
docker compose --profile marketplace up -d --build
```

Don't run the marketplace binary alone for a test. With no scanner, every upload stays
pending and never downloads.

Neither container publishes a port on the host. Run the commands below in a container on
the stack's `togavsu_default` network, where the marketplace answers at
`http://togavsu-marketplace:8090`. Use the build stage of your module's own image: Ubuntu
26.04 with the official Go release, as in `examples/matter-clock/Dockerfile`, where the
stage is named `build`. From your module's repository, tag that stage and open a shell there:

```sh
docker build --target build -t my-module-build .
docker run --rm -it --network togavsu_default -v "$PWD":/work -w /work my-module-build bash
```

`publish` is the one-command path. It signs in, creating the author account if needed. Then
it registers and proves the key before uploading each signed package file. A version already
listed with the same digest prints `already listed`; different bytes for that version is
an error. If publishing is refused with `email_unverified` or `fee_unpaid`, finish email
verification or open the checkout URL from `POST /v1/authors/me/fee`, then publish again.
`POST /v1/authors/me/verify-email` resends the verification link. A new upload prints
`<id> <version> pending scan`; the package downloads only after its scan reads `passed` or
`flagged`.

Below, `togavsu-module` is `go run github.com/CharitonMedia/togavsu/cmd/togavsu-module`:

```sh
M=http://togavsu-marketplace:8090
openssl rand -base64 32 > signing.key         # throwaway key; your release key in a real submission
printf 'a long enough password\n' > password.txt
togavsu-module package -installable -dir package -key signing.key -out documents.signed.json
togavsu-module key -key signing.key > signing.pub

togavsu-module publish -market $M -key signing.key -name "Your Name" \
  -email you@example.com -password-file password.txt documents.signed.json

# Sign in, then repeat the status call until scan_status reads passed or flagged.
# A rejected version never downloads; an unpushed image (an all-zero digest) is rejected.
TOKEN=$(curl -s -X POST $M/v1/sessions \
  -d '{"email": "you@example.com", "password": "a long enough password"}' |
  sed 's/.*"token":"\([^"]*\)".*/\1/')
curl -s -H "Authorization: Bearer $TOKEN" $M/v1/authors/me/listings/documents/versions/1.0.0

# The listing, and the package exactly as a firm's core will fetch it.
curl -s $M/v1/listings/documents
curl -s $M/v1/listings/documents/versions/1.0.0/package > served.json
togavsu-module verify -file served.json -pub signing.pub
```

A firm's admin then installs it from the marketplace (`POST /api/v1/modules` with
`{"source": "marketplace", "listing_id": "documents"}`). Over https, as on the public
marketplace, or loopback, the firm trusts the keys the marketplace publishes, so the admin
adds no key. Over `http://togavsu-marketplace:8090`, it fetches none of them; set
Marketplace address to that address and add `signing.pub` under Trusted signing keys on
Administrative > Modules and marketplace. Permissions are approved as for a file install.

A `coretest` suite can install from any marketplace its test process reaches, except the
public one. A test never calls `https://marketplace.togavsu.com`: in a test process the
core treats that address, its default, as not configured. As `c.Admin`, send
`PATCH /api/v1/settings/modules.marketplace_address` with
`{"value": "<marketplace address>"}`, then post the install. Plain http works only for a
loopback address or `togavsu-marketplace`.

### Reports and pulls

Anyone can report a listing; firm admins use "Report this module" on Administrative >
Modules and marketplace, which sends `POST /v1/reports` with source `firm`. A report hides
the listing and queues a rescan, except during the 30 days after a clean report rescan of
the same image. A rescan that clears the findings lifts the hold; a new upload doesn't.

A malware hit pulls the listing and warns installed firms. If a newer ClamAV database
confirms it, the author is banned; their keys are revoked and their other listings pulled
for good. Installed copies keep running until the firm's admin disables them.
`marketplace/README.md` has the full report, rescan, and pull rules.

## pkg/modulekit/forms

Import `github.com/CharitonMedia/togavsu/pkg/modulekit/forms`. The package is types and
helpers only, with no core tables and no module schema. A module stores the answers in its
own schema.

| Need | Call |
| --- | --- |
| Definition model (tracks, screens, fields) | `Form`, `Track`, `Screen`, `Field`, `FieldType` (`AllFieldTypes`: 16 types) |
| Audiences | `AudienceStaff`, `AudienceClient`, `AudiencePublic`; `Field.VisibleTo`, `VisibleFields` |
| Answers and "I don't know" | `Answers`, `Answer` (`Unknown`), `Address`, `Merge`, `MergeFormSubmit`, `ParseFormAnswers(form, values)`, `UnknownToggleJS` |
| Repeating groups | `RepeatingJS`, `RowIDKey` (`__row`), `MaxRepeatingIndex` |
| Conditions (`eq`, `neq`, `in`, `exists`, `notExists`, `gt`/`lt`/`gte`/`lte`, count ops on repeating groups) | `Condition`, `Op*`, `Eval` |
| Validation | `Validate`, `ValidateScreen`, `Issues` |
| HTMX renderer | `RenderScreen(w, screen, answers, audience, RenderOptions)` |
| Autosave and offline queue | `AutosaveHandler`, `AutosaveHandlerForm`, `PostgresAutosaveHandlerForm`, `AutosavePatch.Apply`, `DecodeAutosave`, `OfflineQueueJS` |
| Masked fields | `SecretStore` (`PutSecret`/`GetSecret`), optional `CreateIfAbsentStore`, `HTTPSecretStore`, `EncryptMasked`, `DecryptMasked`, `SealAnswers`, `EnsureKey`, `LoadKey` |

How the pieces behave:

- Repeating rows match by `RowIDKey` (`__row`), never by index, in nested groups too.
  `RepeatingJS` mints or keeps `__row` and reindexes only its own group's `data-name`
  `[N]`. `ParseFormAnswers` ignores row indexes above `MaxRepeatingIndex`.
- `ParseFormAnswers` types every field from the schema. It projects `__present` into each
  repeating row so nested clears work, and an explicit `name.__unknown=0` clears Unknown.
- A post that leaves a masked field empty keeps the stored value (`MergeFormSubmit`,
  `AutosaveHandlerForm`); post `ClearMaskedValue` to clear it.
- When `AutosaveURL` is set, `RenderScreen` marks the form with `data-autosave="1"`
  and puts one `hx-post` on it with `hx-include="this"`. Booleans emit a hidden
  `false`. For custom forms, a URL-encoded form with `hx-post` and
  `hx-include="this"` also gets autosave, including CSRF and control filtering.
  The handlers also accept `data-autosave="1"` or `data-autosave-id` on
  URL-encoded HTMX post forms. Autosave handles only POST requests to the form's
  `hx-post` URL. Other HTMX requests, including multipart uploads, use their
  regular submission. `AutosaveHandlerForm` answers CORS for `Origin: null`.
- Set `RenderOptions.AutosaveResponseID` to opt into draft receipts on a route
  that supports them. The renderer writes `data-autosave-response`, which custom
  forms can set directly. Use the same response ID across its screens and route
  aliases. For direct `enqueue` calls, pass the response ID as the sixth
  argument. Omitting it keeps ordinary autosave with untagged POSTs. A 2xx
  with `X-Togavsu-Autosave: saved` or a bare 204 confirms a save; another
  unacknowledged 2xx is held for reconciliation.
- Each storage key has one queue. Saves go out one at a time across tabs,
  oldest first. Each debounced edit captures its form body even while a request
  is pending. A custom `htmx:confirm` handler can resume an edit once with
  `issueRequest(true)`. A live HTMX save sends when the queue is empty. The
  queue stores the sanitized draft and marks its POST as pending before sending.
  It removes a successful draft after confirmation. An online edit that waits
  for its turn sends through fetch and can use credential headers kept in memory
  for its first queued send. Failed, offline, and waiting saves are queued in `localStorage`.
  This includes each JSON patch and each masked clear, including
  a checked “I don't know” in a repeating row. A draft containing a masked
  answer stays in memory, including during retries or after rejection. Keep
  the tab open until the save is confirmed. In an opaque sandbox without storage,
  an online save that succeeds does not emit a storage error; an unsaved
  memory-only draft still warns the user. Mark masked controls in custom
  forms with `data-autosave-masked="1"`. For direct `enqueue` calls that
  contain masked answers, pass `true` as the seventh argument. Loading the
  queue drops drafts stored in the old format and logs how many it dropped.
- A queued HTMX request, including a retryable fetch timeout, emits
  `togavsu:autosaveQueued` with `event.detail.queued` set to `true`. Its
  `htmx.ajax()` promise resolves. Use the event to show that the draft is waiting
  to be saved. An explicit HTMX abort of a live or queued autosave fetch emits
  `htmx:sendAbort`. The queue retires
  the draft if it was tagged or its POST had yet to start. An untagged POST
  interrupted after it starts is held for recovery.
- Replay always sets `X-Togavsu-Forms-Offline: 1` and keeps headers set on the
  XHR, including preconditions set in `htmx:beforeRequest`. The queue strips
  `X-CSRF-Token`, `Authorization`, `Cookie`, `Proxy-Authorization`, and Togavsu credential headers
  such as `X-Togavsu-Public-Step` and `X-Togavsu-Context-Token` from the stored
  copy and blanks the `csrf` field in URL-encoded bodies. Set `window.TOGAVSU_FORMS_CREDENTIALS(url, formId, form)` to a function
  that returns fresh headers for preparations, receipt checks, and replay.
  The function receives the save URL, the form hint, and the matching form
  element or `null`. Return credentials only for destinations and forms the
  page serves. Returned headers and originating request CSRF values stay in memory,
  never in persistent storage.
  Mark additional credential headers with `data-autosave-credential-headers`
  on the form or a parent, using commas or spaces between names. For direct
  `enqueue(url, body, headers, formId, credentialHeaders, responseID)` calls, pass additional
  names as an array in the fifth argument. Header names are case-insensitive. The
  `/p/` and core-served `/m/` proxies allow the conditional and autosave draft,
  form, prepare, check, and revision headers on opaque-origin preflights. They
  expose `X-Togavsu-Autosave`, `X-Togavsu-Autosave-Revision`, `Retry-After`, and
  the HTMX navigation and trigger headers.
  Replay uses `same-origin` credentials when the original XHR had
  `withCredentials` off and `include` when it was on. Drafts queued directly
  with `enqueue` use `include`. The browser supplies headers such as `Cookie`
  and `Origin`, and the destination's CORS policy applies.
- Every live and queued autosave request uses fetch with manual redirect handling so its body
  and headers stay at the save URL. With draft receipts,
  live saves and replays complete when the save URL returns a 2xx with
  `X-Togavsu-Autosave: saved` or the status check confirms the save. A 2xx
  without that acknowledgment starts the check right away. The queue also checks
  the original save URL if the browser hides a redirect response.
  Replay cancels unused response bodies.
  HTMX fires `HX-Trigger` on an acknowledged live save. If the response body
  fails after the acknowledgment, HTMX completes the request successfully
  and skips processing the response. The queue defers
  `HX-Redirect`, `HX-Refresh`, and `HX-Location` until all pending drafts are
  saved or durably stored. Those headers apply only in the page that queued
  the save and only while its request context is still current.
- Before the first tagged POST, the queue sends a GET to the save URL with
  `X-Togavsu-Autosave-Prepare` set to the draft ID. The server authorizes the
  form and returns its reservation in `X-Togavsu-Autosave-Revision`. Repeat
  preparations keep an existing revision. A 204 with
  `X-Togavsu-Autosave: not-saved` and a valid revision lets the POST proceed
  with the ID in `X-Togavsu-Autosave-Draft` and that exact revision. A 204 with
  `X-Togavsu-Autosave: saved` completes the draft and skips the POST. Receipt
  checks and retries use the original revision, including after reload.
- After 60 seconds without a save response, ordinary autosave holds the draft
  for recovery and shows a save failure. This also happens when an ordinary
  POST loses its connection, hits a redirect, or is found interrupted on reload.
  Later edits to that form wait while other forms can save. Offer a recovery
  action that lets the user read the held draft from
  `await TogavsuFormsOffline.heldDrafts()`, check the saved copy, and reconcile
  the two before calling `await TogavsuFormsOffline.recoverDraft(draft.id)`.
  The call returns `true` when it removes an unconfirmed ordinary draft and
  releases its hold. Later drafts can then resume. The held POST is never
  sent again by the queue. The call returns `false` for other drafts or
  unknown IDs.
- Tagged saves check the receipt after the same wait, after an unacknowledged success, and before
  resending a POST with an unknown outcome. The queue sends a GET to the original save URL with the draft ID in
  `X-Togavsu-Autosave-Check`. Preparations, saves, and checks send the response ID
  as a URL-encoded JSON string in `X-Togavsu-Autosave-Form`. A confirmed receipt completes
  the draft. A permanent check rejection such as 403 or 404 puts it on the
  held list with the HTTP status. A `not-saved` reply after a stalled POST, an
  invalid reply, a retryable error, or 60 seconds without a check response
  uses the usual retry backoff. The queue cancels requests it stops waiting
  for. It checks again before resending an uncertain POST, and resends only
  after a `not-saved` reply. Other identified responses can save during backoff
  after a receipt check. Later edits for the same response wait behind the
  earlier draft, including across screens and route aliases. Each public request consumes a separate rate slot, including
  preparations, saves, receipt checks and failed manifest lookups. Only browser
  preflights from an opaque origin with a requested method and requested
  headers use no slot.
- Supply an `AutosaveAuthorize` function to resolve a stable server key for
  the answers and check edit access on each request. The same form must
  resolve to the same key across GET and POST, viewers, and route aliases.
  A form hint can select a record after the module verifies edit access.
  Preparation returns 403 for a missing record or a record the caller cannot
  edit. Receipt checks return the same `not-saved` for either case as for a
  missing receipt. The save callback can read the resolved key with
  `forms.AuthorizedAutosaveForm(r)`.
- The handler serializes all authorized writes for the same server key. A
  successful untagged POST, PUT, or PATCH advances the revision and invalidates
  older drafts. Each response holds up to 32 pending reservations. Preparation
  replaces the oldest unused reservation if the response is full. A committed
  revision prunes older receipts, and a repeated ID with the latest committed
  receipt returns `saved` without calling the save callback. A missing or
  mismatched revision gets 409 and the draft stays on the held list. Deploy the queue
  script and the save route together. A custom route must implement preparation,
  authorization, and receipt lookup before it acknowledges a save. Return an
  error when the receipt lookup fails.
- When exactly one form in the current document matches the save URL, response and screen, replay uses
  the first available CSRF token from the form's `hx-headers`, its hidden
  `csrf` field, `TOGAVSU_PUBLIC_CSRF`, or the fresh credential callback. The
  originating tab may also use its in-memory request token. A reloaded draft
  that requires CSRF and cannot obtain a fresh matching credential is held
  with status 403, preserving its answers without transmitting it. The queue can
  read `hx-headers` through HTMX even when the queue script loads first. Set
  `AutosaveID` to a stable response and screen value. The renderer writes it as
  `data-autosave-id`. Custom forms can use that attribute or identify the response
  through `data-response-id` or a posted `response_id` and the screen through
  `data-form-id` or the DOM `id`. When matching a form for CSRF refresh, the
  queue uses the current HTMX values for `response_id`, including form controls,
  `hx-include`, and inherited `hx-vals`. If the response ID depends on the original
  event, use a stable response and screen ID for reliable matching.
- When the browser goes offline, the active save stays in flight and later saves
  wait. When a gateway returns 502 or 504, the queue holds ordinary drafts and
  checks the receipt before resending tagged drafts. Tagged saves that lose
  the connection also check the receipt before resending. Other 5xx responses
  and HTTP 408, 425, and 429 trigger a retry. The retry delay starts at one
  second and doubles up to 60 seconds. A longer `Retry-After` delay takes
  precedence. If storage still refuses the retry record when the delay ends,
  the same tab keeps the send turn and retries the draft from memory. Other
  4xx responses and final 3xx responses move the draft to the held-drafts list and fire `htmx:responseError`
  on the matching form when present. The queue reports live HTTP errors if
  HTMX has yet to report them. Held drafts include expired CSRF tokens, requests
  rejected with 413, and 404 responses for removed `/p/` routes and disabled or
  removed core-served `/m/` frames. A module lookup failure returns a retryable 503.
  Read them with `await TogavsuFormsOffline.heldDrafts()`. They keep their
  original data and the HTTP status as `heldStatus`. The autosave handler
  returns 413 for a body over 1 MiB before it calls the save callback. It returns
  400 for an invalid body or a plain save callback error. A JSON body must
  contain one object followed only by whitespace. This applies to
  `application/json` and media types ending in `+json`, in any letter case. Return or wrap
  `forms.ErrAutosaveTransient` for a retryable 503 or `forms.ErrAutosaveRejected`
  for a permanent 422.
- Web Locks coordinate the replay turn across tabs, with IndexedDB available
  as a fallback. When both are unavailable, each tab still sends one at a time
  and different tabs can overlap. A draft can reserve a position even when
  storage values are unreadable. If storage cannot hold the body, the tab keeps
  it in memory and tries to share a small placeholder that later saves wait
  behind. Other tabs can clear that placeholder when the tab closes. A draft
  with neither a stored body nor a shared placeholder shows a save failure and
  fires `htmx:responseError` with status 507, including on opaque-origin pages.
  Later edits from the same tab wait before being published, and memory drafts
  stay available while the tab is open.
- After a successful save, the queue keeps the send turn until it can remove
  the draft or mark the draft as complete in shared storage. If storage prevents
  both writes, the tab holds the turn and retries cleanup. Other tabs skip
  completed drafts even if the old body is still stored.
- Set `window.TOGAVSU_FORMS_QUEUE_KEY` before loading `OfflineQueueJS` to scope the
  queue by module or response. For example, use `intake:response:<response-id>` on
  every page that queues or replays saves for that response. The default is
  `togavsu-forms-offline-queue`.
- Masked values are stored in the answers as ciphertext (`CipherPrefix`) under an AES-256
  key kept in the module's secret store. `EnsureKey` creates that key only on
  `ErrSecretNotFound`; `HTTPSecretStore` creates it with `If-None-Match: *`, so a second
  creator can't overwrite an existing key. `SealAnswers` skips values already sealed.

```go
import (
    "net/url"

    "github.com/CharitonMedia/togavsu/pkg/modulekit/forms"
)

issues := forms.Validate(def, answers, forms.AudienceClient)
_ = forms.RenderScreen(w, screen, answers, forms.AudiencePublic, forms.RenderOptions{
    AutosaveURL:        "/m/intake/api/responses/" + url.PathEscape(responseID) + "/autosave",
    AutosaveID:         responseID + ":" + screen.ID,
    AutosaveResponseID: responseID,
})
mux.Handle("/api/responses/{id}/autosave", forms.AutosaveHandlerFormWithAuthorization(def, func(r *http.Request, p forms.AutosavePatch) (forms.Answers, error) {
    key := forms.AuthorizedAutosaveForm(r)
    cur, err := load(r.Context(), key)
    if err != nil {
        return nil, err
    }
    p.Apply(&cur)
    return cur, save(r.Context(), key, cur)
}, authorizeResponseEdit))
```

In this example, `authorizeResponseEdit` gets the response ID from
`r.PathValue("id")`, verifies the viewer's edit access, and returns the response's
canonical key. Wrap `forms.ErrAutosaveTransient` if the access check cannot
complete and should be retried.

### Autosave receipts across restarts

`AutosaveHandlerWithAuthorization` and `AutosaveHandlerFormWithAuthorization`
keep revisions and receipts in memory for the lifetime of the handler. Use one
handler instance across aliases that write the same record. After a restart a
prepared draft loses its reservation and goes to the held list on retry.
Use `PostgresAutosaveHandlerForm(form, db, save, authorize)` to make both the receipt and
the answers survive restarts across module instances. A confirmed commit rollback
returns a retryable 503. An unknown commit outcome returns 504, which sends a
tagged draft through receipt recovery and holds an ordinary draft for review.
Add this table and index
to a module migration and use the same module schema for the handler's database
connection and the answers.

```sql
CREATE TABLE autosave_drafts (
    scope text NOT NULL,
    draft_id text NOT NULL,
    sequence bigint NOT NULL,
    saved boolean NOT NULL,
    PRIMARY KEY (scope, draft_id)
);
CREATE INDEX autosave_drafts_latest ON autosave_drafts (scope, sequence DESC);
```

For a table from the earlier handler, add `saved boolean NOT NULL DEFAULT true`
and set the old `sequence` values to zero before serving with the new handler.
Keep the same scope for existing receipts. The handler hashes the key returned
by `authorize` with SHA-256 and stores the hex digest. To retain a scope from the
earlier handler, return the JSON encoding of the trusted tuple
`[savePath, canonicalQuery, canonicalFormHint]`. The earlier handler used an
empty query for a form hint and omitted `echo` from queries for URL-scoped forms.

The save callback takes `func(*http.Request, *sql.Tx, forms.AutosavePatch) (forms.Answers, error)`.
It must load and write answers through the supplied transaction. The handler
commits the transaction after the callback succeeds. Mount GET, POST, and
OPTIONS at the autosave URL and supply the edit authorization callback. Route
ordinary writes that update the same answers through the same handler and key
so they advance the committed revision. A repeat save with the latest committed
receipt returns a 204 acknowledgment. An untagged request can still use a
handler without an authorization callback, with the module's access check in
its save function.

## Screen layouts

A module screen that lists its panels under `layout_pages` in the manifest gets the
same setup bar, saved setups, and Customize buttons as core screens, kept per person by
the core. `modulekit.LayoutClient`, `LayoutViewFor`, and `LayoutFormHandler` draw and
handle them in the frame. See [LAYOUTS.md](LAYOUTS.md).

## Testing with coretest

`coretest.New(t)` opens the core the release image runs (`core.Open`, every domain, the
admin page, the module runtime, and the trust root) on a fresh database, reached through a
non-superuser core role the way Compose sets it up. The database comes from
`TOGAVSU_TEST_DATABASE_URL`, a Postgres superuser URL. `New` skips the test when it's unset
and fails it in CI. Cleanup removes the database, the core role, the module logins, and
the servers.

```go
func TestModule(t *testing.T) {
	c := coretest.New(t)
	c.Serve("my-module", func(m coretest.Module) http.Handler {
		return mymodule.New(mymodule.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB}).Handler()
	})
	pub, priv, _ := ed25519.GenerateKey(nil)
	files, _ := modulekit.ReadDir("package")
	signed, _, _ := modulekit.BuildInstallable(priv, files) // Build, if nothing waits on the core
	c.TrustKey("My module key", pub)
	c.Install(signed)
	c.ApproveAll("my-module")
	page := c.Tab("staff", "my-module", "home", "")
	// ...assert on page.Code and page.Body, then c.Uninstall("my-module", true)
}
```

People are real signed-in users (session cookie and CSRF), one of every role. `c.Open` is
a matter everyone can see, whose client party the client user is. `pkg/modulekit/coretest/coretest_pg_test.go` runs the sample
module, Matter Clock, through the harness.

Some outside pieces are stand-ins:

- The supervisor: deploy starts the registered handler in process.
- SMTP mail: `c.Mail`.
- Doc Tender Markdown renditions: `c.SeedMarkdownRendition` and `c.OpenMarkdownRendition`,
  returning the public `coretest.Rendition` and `coretest.Download` types (no
  `internal/files` import needed).
- Document conversion: `c.Converter`, which never touches `/usr/local/bin`.
  `SetResult(extension, syntheticBytes)` supplies an output, `Fail(error)` injects a
  failure (`nil` restores it), and `Calls()` returns copies of the inputs and formats. Its
  default PDF is a fixed three-line stub that ignores the input. File access, output
  checks, immutable versions, audit, and typed `conversion_of` links are real.
- Doc Tender jobs: `c.DocTender`. See [Running Doc Tender jobs](#running-doc-tender-jobs).
- A payment processor: `coretest.NewProcessor()`. See
  [Document and payment contracts](#document-and-payment-contracts).

### coretest names for a test ported from the core

If you're porting a test from the core's own `internal/modules/harness_pg_test.go`, the
left column is the name there and the right column is the `coretest` name.

| Harness name | coretest |
| --- | --- |
| `newEnv(t)` | `coretest.New(t)` |
| `e.rt.handlers["<id>"] = h` | `c.Handle("<id>", h)`, or `c.Serve("<id>", build)` to build from the deployment's token, webhook secret, and database login |
| `e.rt.last("<id>")` | `c.Last("<id>")` (a `Deployment`: `Version`, `Secrets`) |
| `e.rt.headers["<id>"]` | `c.Runtime.Headers("<id>")`; also `Paths`, `Requests`, `Deployments` |
| `e.trustKey(name, pub)` | `c.TrustKey(name, pub)` |
| install: `e.do("POST", "/api/v1/modules", pkg, e.as("admin")...)` | `c.Install(signed)`, or `c.TryInstall(signed)` for the response; `c.TryUpdate(id, signed)` |
| `e.approveAll(id)` | `c.ApproveAll(id)` (the admin's Modules and marketplace tab) |
| `e.contextFor(who, id, matter)` | `c.ContextFor(who, id, matter)` (matter `""` for none) |
| `e.moduleDB(role, password)` | `c.ModuleDB(id)` from the latest deployment, or `c.OpenModuleDB(role, password)` |
| `e.users`, `e.admin`, `e.staff`, `e.attorney` | `c.Users`, `c.Admin`, `c.Staff`, `c.Attorney`, plus `c.Client`, `c.Accountant` |
| `X-Test-User: <who>`, `e.as(who)` | `c.As(who)`: the same person through the real session and CSRF, no test header |
| `e.do(method, path, body, e.as(who)...)` | `c.As(who).Do(method, path, body)`; `Must`, `Raw`, `Upload` |
| module bearer plus context token | `c.ModuleClient(id).Do(method, path, body, coretest.ContextHeader, token)` |
| agent bearer token | `c.AgentToken(who, scopes...)` |
| `e.srv.URL` | `c.URL` |
| `e.open` | `c.Open` (id); `c.Matter(...)` for more |
| `e.activity`, `e.logTime(p, matter, n)` | `c.Activity`, `c.LogTime(who, matter, n)` |
| event pump and delivery | `c.DeliverEvents()` |
| `e.count(q)`, `e.schemaExists(id)` | `c.Count(q)`, `c.SchemaExists(id)` |
| `e.backups` | `c.Backups` (`Made`, `Fail`, `During`) |
| `e.principal` | none needed: the core resolves the caller from the session or bearer and the context header |

`who` is a role name: `admin`, `attorney`, `staff`, `client`, or `accountant`
(`coretest.Admin` and the like).

<a id="core-update-2d-background-reads-and-callback-work"></a>
## Background calls have no viewer

Request permissions in the signed manifest; the admin approves them at install. The
module's bearer stays bound by those approvals on REST and MCP. A background call is
audited under the module id with source `service`.

| Background read | Approved scope |
| --- | --- |
| Calendar event get/list | `calendar:read` |
| Note get/list | `notes:read` |
| File list | `files:read` |
| Deadline get/list | `deadlines:read` |
| Matter-party get/list, including `?contact_id=` to find a contact's matters | `matters:read` |
| Contact-address get/list | `contacts:read` |
| Firm profile, including `time_zone` | `firm:read` |
| Practice-area, party-role and custom-field-definition get/list | `settings:read` |
| User directory | `users:directory` |

These reads use the ordinary `/api/v1` endpoints and their MCP tools. Each operation has a
live setting, `modules.service_call_limit.<operationId>`, that limits calls per minute per
module; the default is 120. User directory rows include `work_email` for staff and modules. A
client caller gets only `id` and `name`. With `?matter_id=`, the directory first checks the
caller's matter access, then returns only active users whose current roles allow that
matter.

Delivered events grant no extra record access.

How the core records module calls:

- Every module call, delegated or background, is audited under the module id with its
  operation and the record it asked for.
- On a delegated action the user stays the `actor_id` and `module_id` records the module.
  Timeline and Activities Feed rows show the person via the module.
- On a background call the module is the actor.

Under `mail:send`, a service principal can send to `to_contact_ids` with `matter_id`. The
core resolves only the current primary addresses of parties on that matter, if the module
can reach it. Nonparties and contacts without an address are skipped. Addresses never appear in responses. The audit and outbox
record the matter, and each successful send adds `mail.sent` to its timeline.

A public page can answer the person using it before the firm has a contact for them, such as
"we have your case". Call `sendModuleMail` with that visit's own public step, `to_visitor` set
to the one address they typed, a subject and text. List `sendModuleMail` in `public_operations`.
Anyone can type anyone's address on a public page, so the core sends at most three a visit and
refuses a link, a path, a matter or any other recipient beside it.

Staff can then answer that person, for example to say the firm can't take the case. Make the
same call with the viewer's context and the same `to_visitor`. The core sends it only to an
address your public page already wrote to, at most three times a visit. This text may hold a
link, because a person decided to send it.

### Module settings

Read your own settings at `GET /api/v1/modules/{id}/settings`. With `settings:read` and an
approved `contracts:call` or `contracts:provide`, `GET /api/v1/settings` and
`GET /api/v1/settings/modules.contract_call_max_bytes` show the contract runtime limit
that applies to you, without other firm settings or secrets. To save setup values, request
`module_settings:write` and call `PUT /api/v1/modules/{id}/own-settings` with an admin
viewer context. The write is checked against the manifest schema and audited. Another
module's id, a staff caller, and a background caller are refused. The administrative
`/settings` write still needs `modules:write`, which a module may never request.

### Contract calls

When a consumer calls a contract, the core checks again that the consumer is linked to it,
then signs a fresh forwarded context addressed to the provider it picked. The provider
checks that context with `POST /api/v1/modules/{module_id}/context-tokens/verify`, using
its own module id, and sends it with its own bearer token on core calls. The consumer's
original token won't work for the provider. Unlinking ends forwarded calls at once.

Provider events use the targeted envelope in
[the module API](../api/modules.md#core-brokered-contract-events). The core keeps its id
and data and delivers it only to the named consumer, which must be enabled and linked. A
repeated id isn't queued twice. A provider response over the limit returns HTTP 413 with
code `too_large`.

### Timestamped core webhooks and provider callbacks

The core signs every event, contract call, and routed system mail in the timestamped
format: `X-Togavsu-Signature: t=<unix>,v1=<hex>`. The lowercase hex digest is
HMAC-SHA256 of the decimal timestamp, a dot, and the exact raw body bytes. The core also sends
`X-Togavsu-Timestamp` with the same Unix seconds.

A receiver compares the HMAC in constant time and rejects a timestamp more than five
minutes from its clock either way. Deduplicate event ids durably before you act on them: a
valid request can repeat inside the window, and a retry gets a new timestamp but keeps the
event id. An empty secret refuses signing, verification, and delivery.

| Call | What it does |
| --- | --- |
| `modulekit.SignTimestampedWebhook(secret, now, body)` | returns the timestamped signature |
| `modulekit.SignWebhookHeaders(secret, now, body)` | returns both headers as an `http.Header` (nil for an empty secret); copy them onto the request |
| `modulekit.VerifyWebhook(secret, signature, body, now, 0)` | accepts `t=,v1=` (its timestamp is checked and authenticated) and the older `sha256=<hex>` raw-body HMAC |
| `modulekit.VerifyWebhookHeaders(secret, request.Header, body, now, 0)` | also checks `X-Togavsu-Timestamp` when present; for `t=,v1=` it must match the signed timestamp |

In every verifier, a zero tolerance means five minutes and a positive tolerance can only
shorten it.

`SignWebhook` still returns the older `sha256=<hex>` form, and `VerifyWebhook` and
`VerifyWebhookHeaders` still accept it. That form signs no time, so anyone who changes its
separate timestamp header gets past the freshness check. Use the timestamped form for new
senders.

Provider webhooks use the provider's own scheme:

- `ProviderHMAC(secret, body)` and `VerifyProviderHMAC(secret, body, decodedSignature)`
  compute and check HMAC-SHA256.
- `ProviderCRC(secret, challenge)` returns Zoom's hex HMAC for its `encryptedToken` field.
- `ProviderCRCBase64(secret, challenge)` returns a `sha256=<base64>` value for providers
  that use that convention.

All refuse an empty secret. Provider-specific issuer, audience, and token checks are yours.

A Google Pub/Sub push can opt in, per hook, to receive the provider's Authorization header:

```yaml
permissions:
  - scope: webhooks:authorization
    reason: Validate the provider's signed push identity.
inbound_webhooks:
  - id: pubsub
    path: /push
    forward_authorization: true
```

Only that declared hook, with the approved scope, forwards the header. It's never core
authentication; the module verifies the provider identity itself. Cookies and the core's
context, event, task, and public-step credentials are still stripped. Other hooks strip
Authorization, and a disabled module's hooks get no requests at all.

### Contact phone-row actions

Declare a contact phone-row item under the approved `contacts:read` permission:

```yaml
contact_phone_items:
  - id: call
    title: Call
    path: /call
```

The contact screen shows the item beside each phone the viewer can read. The core frames
the module page with the normal sandbox and viewer context and passes only `phone_id` and
`contact_id`. The module reads the phone through the API, and opening the frame checks
contact access again. For agents, use `GET /api/v1/modules/contact-phone-items?phone_id=`
(`listContactPhoneItems` on MCP), with cursor pagination. A disabled or unapproved item
disappears at once.

### File purge

A purge keeps the immutable record and version metadata. It won't erase the bytes while a
module's RESTRICT link holds the file, and it names each module holding one. Remove those
links before you retry.

<a id="core-update-2e-authenticated-delivery-sender"></a>
## Every delivery names its sender in a signed header

Every core-to-module event, contract call, and routed system mail carries the header
`X-Togavsu-Sender`. It holds the pushing provider's module id for contract events, the
calling consumer's module id for contract calls, and `core` for events the core emits
(grants included) and for system mail. The header is separate from the payload: `module`
in a core event still names the recipient, and payload `sender` or `provider_id` values are
untrusted claims.

These core source and identity labels are reserved and can't be module ids: `core`,
`upload`, `client_upload`, `editor`, `billing`, `drop_folder`, `ui`, `api_token`,
`module`, `service`, `system`, `api`, `manual`, `timer`, and `import`. Manifest validation,
local and marketplace installs, catalog publication, and contract linking refuse them.
Ids such as `email`, `zoom`, and `importer` stay valid even though the same labels appear
in file provenance; an explicit `owner_module_id` decides who owns a file.

The sender of a queued delivery is recorded when the push is accepted
(`core.module_deliveries.created_by`; empty means `core`). Retries keep that sender and
body even after provider links change. An unlink stops new pushes and calls but doesn't
move a queued delivery to another provider.

The headers on a delivery:

```text
X-Togavsu-Timestamp: <unix>
X-Togavsu-Signature: t=<unix>,v1=<hex>
X-Togavsu-Sender: <sender>
X-Togavsu-Sender-Signature: t=<unix>,v2=<hex>
```

Both digests are lowercase hex HMAC-SHA256, keyed by the recipient module's nonempty
webhook secret. The input bytes are a UTF-8/ASCII prefix followed by the exact raw body,
with no trailing newline:

- v1: `<unix>.<raw body>`.
- v2: `v2.<unix>.<sender>.<raw body>` (the literal `v2.` keeps the signature versions
  apart).

`<unix>` is canonical decimal Unix seconds, the same in all three timestamp positions.
`<sender>` is `core` or a module id matching `^[a-z0-9][a-z0-9-]{0,63}$`, which has no
dot. The v2 signature has its own header, so `X-Togavsu-Signature` still carries exactly
`t=…,v1=…` and a receiver that checks only that header keeps working.

New receivers call
`sender, err := modulekit.VerifyWebhookSender(secret, request.Header, body, now, 0)`. It
requires valid timestamped v1 and v2 signatures, compares MACs in constant time, and
returns an identity only on success. It fails on a missing or duplicate sender or
signature header, a legacy signature without the sender binding, a changed identity, body,
or timestamp, an empty secret, and an expired signature. `VerifyWebhookHeaders` doesn't
authenticate the sender.

Choose a provider, matter, or record only from a verified sender, and even a verified
sender gets your module no access to core records.

For tests:

- `modulekit.SignWebhookSenderHeaders(secret, now, sender, body)` builds a synthetic
  sender-aware request. It returns all four headers, or nil for an empty secret or an
  invalid or reserved module id (`core` included).
- `modulekit.SignCoreWebhookHeaders(secret, now, body)` builds a synthetic core emission.
  In production only a queued row with an empty `created_by` uses the core signer; a
  module sender of `core` is refused, on retry too.
- In a `coretest.Serve` handler, `sender, body, err := coretest.ReadDelivery(m, request)`
  reads and verifies the delivery with the real deployment secret.
- `c.DeliverEvents()` uses the production queue and sender signer for contract events,
  core events, and retries.

<a id="core-update-2f-intake-and-document-generation"></a>
## Intake forms, conflict names, file authors, and generated documents

The Modules and marketplace tab shows each permission's signed reason, escaped, beside its
pending, approved, or declined decision. Module API permission rows include `reason`.
During update approval, the candidate manifest supplies its declared reasons.

Urlencoded forms sent through `/m/` keep their exact bytes after session CSRF parsing,
repeated keys and empty fields included. The parser's size ceiling and CSRF checks still
apply, and a refused cookie write never reaches the module.

### Busy times

For one user's busy times, read
`GET /api/v1/calendar-events?view=busy&user_id=…&from_time=…&to_time=…` with
`calendar:read` (or MCP `listCalendarEvent` with the same query). Both timestamps are
RFC3339; the interval must run forward, stay within the available-dates maximum range, and
name an active user. Standard pagination applies. Rows hold **only** `starts_at`,
`ends_at`, and `all_day`. Don't use matter or kind filters in this view.
It exposes no event ids, titles, matter data, or attendee identifiers. Ordinary calendar
reads keep their role and scope rules.

### Conflict checks and counties

`runConflictCheck` accepts optional `{names: ["Synthetic Person", "Another Person"]}`
beside the matter's parties. It returns those names with the check. Two live Practice
settings limit this input: `practice.conflict_additional_names_max` (default 20) and
`practice.conflict_name_max_chars` (default 200 Unicode characters per name). Going over
either returns `validation` on `names` before anything is scored or stored, through REST,
MCP, and direct service calls. Register each additional person with `createConflictRecord`
under `conflicts:write`; a service call records the module as author with source
`service`. Checks need `conflicts:read`. Attorney-only redaction applies to both.

`getCounty` accepts a `settings:read` service call. Each of these calls has its own
`modules.service_call_limit.<operationId>` setting, like the background reads.

### File publication and file events

`FileBulkItem`, and single upload publication, accept optional `status` and
`on_behalf_of_user_id`. The named user is recorded as the file or version's human author;
the calling module's source, audit identity, and access don't change. That user must be an
active staff member, attorney, or admin with write access to the target matter or contact
and its `attorney_only` placement (contact-only and library publications included). The
caller's own placement check runs first, and a hidden target returns `not_found` with or
without a named author. After that, every invalid author returns the same `validation`
error on `on_behalf_of_user_id`.

A service with `files:write` can update the status of files its module published, and
still can't reach an attorney-only file. A file's owner is the explicit
`owner_module_id` of its first-version upload, whatever its `source`; a later version
grants no ownership. A status write refused for ownership answers `scope_denied`, for a
missing id and another module's file alike.

`file.trashed` is a signed core event. A non-targeted `file.*` event that identifies a file
(`file.updated`, `file.downloaded`, `file.trashed`, and `file.purged` among them) reaches a
module only when both of these hold:

- The module has approved `events:read`, a matching subscription, and approved
  `files:read`.
- Its service principal can read the file's current placement when the event is queued.

A subscriber without approved `files:read` gets no `file.updated` or `file.downloaded`.
Nor does it get events for a file its service principal can't read (attorney-only,
contact-only, or library), even when a viewer could read the file. After a
purge, the check uses the retained row and ignores only its purge marker; ordinary reads
of a purged file still return `not_found`. If the check can't run, the event isn't queued.
Targeted publication grants and books-reader filtering keep their own rules.

#### Files kept as records

A file published with `"record": true` (`modulekit.FileRecordField`) in the `publishFile`
or `files:bulk` item body is kept as a record. Only that publish can set the flag, and no
write clears it: `PATCH /api/v1/files/{file_id}` doesn't take `record`. The File answer
always carries `record`. A record's content never changes. These are refused with
`conflict` and the message "This file is kept as a record and can't be changed or
deleted." for every caller, admins included:

- a new version from any route (`addFileVersion`, the editor, Doc Tender, a sync folder,
  a module), and `restoreFileVersion`
- `trashFile` and `purgeFile`
- a move to another matter. A record published with no matter can be filed on one once.

Its name, folder, status, category and sharing still change, and role, scope and attorney-only
rules still apply to reading it. Closing and reopening its matter work as before. A
database trigger (migration 2320 in `internal/files/migrations`) refuses the same changes,
and any delete or `TRUNCATE`, even from raw SQL.

Use it for a message the module receives and must keep, such as a text filed in full with
its transmission details. `modulekit.PublishFile(ctx, client, coreURL, token,
contextToken, modulekit.PublishFileRequest{Name, MatterID, MediaType, Origin, Record: true,
Data})` stages the bytes in the chunks the core asks for, completes the upload and
publishes it with `"record": true`. It needs `files:write`; a service call without a
context token needs a publication grant for the matter. It returns an error when the core
answers without `record` true.

<a id="batch-1-file-event-subscriptions"></a>
### Which first-party modules subscribe to file events

The five first-party modules subscribe to file events as shown below; the table matches
each module repository's `package/togavsu-module.yaml`. Each required permission still
needs admin approval.

| Module | Subscriptions to `file.*` events | Requests `files:read`? |
| --- | --- | --- |
| [documents](documents/SPEC.md#3-manifest) | `file.updated`, `file.trashed` | Yes, required |
| [email](email/SPEC.md#3-manifest) | None; subscribes to `matter.*`, `contact.*` | Yes, required |
| [client-portal](client-portal/SPEC.md) | None; no subscriptions | Yes, required |
| [lawpay-docuseal](lawpay-docuseal/SPEC.md) | `file.background_authorized`, a targeted authorization grant; the ordinary-file check doesn't apply | Yes, required |
| [quickbooks](quickbooks/SPEC.md#event-subscriptions) | None; subscribes to invoice, payment, and expense events, `trust.entry_posted`, `contact.updated` | No |

Documents has the required read scope, but update and trash events for files its service
principal can't read are withheld, library templates and components included.

### Running Doc Tender jobs

`coretest.New` supplies `c.DocTender`. Upload or publish a synthetic file through the real
API, set its category through the metadata API the way the module would, then call
`c.RunDocTender()` (or `c.DocTender.Run()`) to drain the production jobs that are due. Both
return the count processed. The real queue, extraction, labeling, person locks, immutable
Markdown renditions, and failure persistence all run, and a closed matter makes no model
call. Models, OCR and document reading, and conversion are in-process stand-ins; they
never call an outside provider or install a host program. Media extraction refuses
unsupported synthetic media instead of running the host's ffmpeg.

- `SetCategory(key)` sets the model's proposed existing category; hints a person locked
  stay as they are.
- `SetText(text)` supplies synthetic OCR or document-reader output. Native text, PDF, and
  spreadsheet extraction still read the uploaded bytes.
- `Fail(err)` injects an outside-service failure (`nil` restores success).
- `Calls()` returns a copy of the model requests (`Task`, `Check`, `FileID`, `MatterID`).
- `RunOnce(ctx) (bool, error)` runs one due job and returns its result. Retries keep the
  real queue schedule.

### Document and payment contracts

The core accepts the [targeted contract-event envelope](../contracts/README.md): `id`,
`contract`, `consumer_id`, `occurred_at`, `action`, `payload`. Every action starts with the
contract name (`<contract>.…`); `documents.generate.v1` may also send `document.generated`.
The core keeps that envelope and event id and deduplicates per recipient. The delivery to
the linked consumer is signed with the real provider as sender. Verify with `ReadDelivery`
or `VerifyWebhookSender`. Payload data never grants core record access. Don't swap in a
top-level `type`/`data` or a core-event envelope.

`modulekit.ProcessorPaymentContract`, `ProcessorPaymentWrite`, and
`ProcessorPaymentResult` expose `processor.payment.v1`. Convert integer-cent settings with
`modulekit.Cents(amountInt64)` when you build typed requests; you don't need a core
internal import.

The processor is a separate module. Both modules need the declared contract, an approved
link, and the payment scope. The contract's
[definition and processor requirements](../contracts/README.md#processorpaymentv1) bind
both sides:

- The processor provides both `authorize` and `recover`.
- The consumer writes no paid-intake matter until the payment reads `approved`. A pending
  or declined payment stops it.
- An intent's data can't change. A changed authorize body for the same `intent_id` is
  `idempotency_conflict`.
- A retry recovers the intent and never authorizes a second time.

`intent_id` is the durable idempotency key. `Idempotency-Key` keeps its normal length limit
but doesn't cache this contract's response. Every retry checks current scopes and links
again and returns the current recovered intent result. A pre-matter approval isn't an
unrestricted payment-write grant; its consumer records the payment through the scoped
`record` call in [Recorded receipts](#recorded-receipts).

To test against a synthetic processor, call `p := coretest.NewProcessor()` and
`c.Serve(providerID, p.Handler)` before you install its signed manifest. Declare
`payment_processor` operating and both contract operations, and link the consumer as admin.
`p.DeclineNext("card_declined")` scripts a decline. `p.LoseNextApprovalResponse()` records
the approval, then answers 503, so the core's real recovery runs. `p.Calls()` records the
verified consumer, operation, and intent without tokens, and `p.Charges()` counts new
approvals.

## Binding events, frame forms, firm occupancy, and recorded receipts

### Binding contract events

The binding contract event shape is
`{"contract":"<name>","event":"<type>","event_id":"<uuid>","occurred_at":"<RFC3339>","data":{…}}`,
exposed as `modulekit.BindingContractEvent`. Post it as the provider to
`/api/v1/modules/contracts/{contract}/events`. It reaches every enabled consumer that
declares the contract with an approved `contracts:call` and an admin-approved link to this
provider. The core keeps the original fields and values. `event` may not use any
core event namespace, `event_id` must be a UUID, and `data` must be an object. Verify the
[sender-bound delivery](#every-delivery-names-its-sender-in-a-signed-header), then dedupe
`event_id` durably and permanently.

The targeted format (`id`, `consumer_id`, `action`, `payload`) works too, with its
single-recipient and action-prefix rules. Both formats use the same durable signed
retry queue. See [contracts](../contracts/README.md). In tests,
`c.PushContractEvent(providerID, event)` uses the real core, and `coretest.ReadDelivery`
reads and verifies the consumer's original envelope.

### Frame session CSRF

An authenticated frame GET receives a module-bound HMAC token, derived from the session,
in `modulekit.FrameSessionCSRFHeader` (`X-Togavsu-Session-CSRF`). Pass it to
`forms.RenderOptions.CSRFToken`, or render an HTML-escaped hidden input named `csrf` in a
urlencoded form. The browser's cookie jar covers the POST.

The core refuses a POST whose token is missing or comes from another module or session,
and core API writes refuse frame tokens. Modules never receive the core-wide CSRF token.
Caller headers can't choose the token; unauthenticated and bearer-only requests get none.

Keep the token out of URLs and shared caches. Frame responses are
`Cache-Control: no-store`.

### Firm occupancy

`calendar-events?view=occupancy&from_time=…&to_time=…` is a service-only read under
approved `calendar:read`. It includes the firm's events. Rows hold **only** `starts_at`, `ends_at`, and
`all_day`, the same shape as `view=busy`. The usual range, filter, and paging checks
apply. `modulekit.CalendarOccupancyBlock` is the row type, and
`c.CalendarOccupancy(moduleID, from, to)` reads it in coretest.

`view=busy` keeps its filter to the requested user as attendee. See
[calendar video](../api/modules.md#calendar-events-take-an-optional-video-object) for
`modulekit.CalendarVideo` and location join links, and
[linked navigation](../api/modules.md#linked-navigation) for staff handoffs between
modules.

### Writing calendar video fields

`modulekit.CalendarVideoPatch` is a partial video write:

- An omitted field keeps its value; a pointer to nil clears a nullable field.
- `requested` is required on create. On PATCH it's optional, and null resets it to false.
- A video PATCH merges concurrent field updates under the event's transaction lock.
- Provider ids follow the manifest's slug rule: 2 to 42 lowercase characters.
- A new or changed host must be active. An unchanged host may stay after it's
  deactivated.

Linked matter tabs keep `matter_id` after checking the viewer's access, even when
`tabs[].params` doesn't list it; other undeclared params are dropped.

### Recorded receipts

After the processor approves, create the matter or contact, then call
`/api/v1/modules/contracts/processor.payment.v1/record` with
`modulekit.ProcessorPaymentRecord{IntentID: intent, MatterID: modulekit.ID(matter), ContactID: modulekit.ID(contact)}`.
Leave out `MatterID` for a payment on a newly created contact with no matter.

The consumer needs its current `contracts:call` and `payments:write`, both modules'
approvals, and the link. The call takes no viewer context and no money fields. The core
binds the target once and records one completed card payment from the stored approval's
operating amount, provider, and reference. A repeat, lost-response recovery included,
returns HTTP 200 with that same payment and makes no processor call and no second charge.

The core refuses:

- another module's receipt, or one it doesn't know;
- a pending, declined, or trust receipt;
- a changed target.

Matter and contact access is checked on replay too. The full binding and refusal rules are
in the [record contract](../contracts/README.md#record-the-approved-receipt).
`c.RecordProcessorPayment(consumerID, request)` runs the same call in coretest.

### Built-in LawPay intake operating fees

Use the [LawPay integration contract](../payments/lawpay.md) for
`POST /api/v1/operating/pay`. A pre-matter call uses the module token with
`payments:write` and supplies `contact_id` or the module's `intake_reference`, `fee_type`,
and the Hosted Fields `token_id`. The core stores and logs the approved operating fee and
returns a durable `payment_id`; converting the intake stays in the module. Read the receipt
with `GET /api/v1/operating/payments/{payment_id}` (`payments:read`).

If the module's conversion write fails after that, call
`POST /api/v1/operating/payments/{payment_id}/write-failure` (`payments:write`) with
`error_message`. The core checks that the call comes from the module that took the payment
and logs the failure. It sends the missed-charge email from its stored transaction, amount,
and reference, then answers HTTP 500 with the contact-the-firm message and the transaction
id. Show that message and don't charge again. These receipt routes also accept a module's
signed staff viewer context; client context is refused. When an admin has selected a
processor module instead of built-in LawPay (Administrative > Payments), operating pay
returns that processor's id and the server-priced fee and doesn't charge LawPay.

### Invite a new intake client to the portal

Request `client_access:write` and have the firm admin approve it. A module's own
service token can call `grantClientAccess` without a staff viewer. For a public
page, also list the operation in the manifest:

```yaml
public_operations:
  - createContact
  - grantClientAccess
```

Core must have created the contact through this module's verified public step.
A public step can invite only a contact created in that same workflow. A service
token still needs the stored creation module and workflow. A contact id, email,
request body workflow id or module claim does not establish that link. Staff
contacts and contacts created by a service token alone do not qualify. Core keeps
its signed workflow credential across public page requests in the same browser.

Call `POST /api/v1/client-access` with `{"contact_id":"<contact id>"}`, or call
`grantClientAccess` through MCP with the same body. Core uses the contact's primary
email on file and ignores an `email` override from a module without a viewer.
Core creates a client-only account, generates a temporary password, requires the
client to choose a new password at first sign-in, and sends the invitation through
system mail. The email names the firm and gives the client sign-in instructions.

The result has `user_id`, `created`, `email` and `mail_status`. Mail status is
`sent`, `failed` or `skipped`, based on the delivery outcome. No password or sign-in
link is returned through API or MCP, events or audit data. A failed mail delivery
does not undo the new account. A retry is refused; staff can help the client with
the existing password reset action.

These module grants only create accounts. An active or inactive account is a
refusal, including a repeated or concurrent grant. A refusal does not change a
password, revoke a session, relink or reactivate an account, or send another
invitation. Existing staff and delegated staff grant and refresh behavior stays
available, including staff email overrides. Read, reset, deactivate and reactivate
still require a staff viewer.

On a delegated staff call, `choose_password_until` asks for a link that stays open, at most 60
days ahead. When the grant creates the account, the result carries `choose_password_path`, the
one-use address where the client chooses their own password. Use it for someone staff let in from
a review who comes back later to book. Anyone holding the address can take the account until the
client uses it: seal it at rest, show it only to the client, and never log or email it.

| Code | Status | Meaning |
| --- | --- | --- |
| `scope_denied` | 403 | The required approved scope or public operation is missing. |
| `not_found` | 404 | The contact is missing, out of the caller's reach, or has the wrong creation module or workflow. |
| `conflict` | 409 | The contact already has an account, including an inactive one, or the email is in use. |
| `validation` | 400 | Required input is missing or invalid, or the contact has no valid primary email. |

Credential failures keep the existing authentication errors. Staff errors keep
the existing behavior.

## Consultation payments

Use the [core card capture helper](CARD-CAPTURE.md) on staff and public intake
pages. Read `getConsultFees` with `settings:read` for the firm's one fee source.
`getPaymentHostedFields` supports delegated viewers and module service principals
with `payments:read`; it returns public configuration only. Attach an approved
pre-matter receipt with `attachOperatingIntakePayment` and `payments:write` after
creating the matter and client party.

`quick_create` entries appear in the shell's New menu and open their declared
module page in the usual sandboxed frame. Optional `roles: [admin, attorney,
staff, accountant]` restricts an entry to those roles; omitting it allows all
staff roles. Core checks the role again on the frame route. Disabling a module
removes its entries on the next page request.

### Public practice-area choices

Request approved `settings:read` and list each public read in the manifest:

```yaml
permissions:
  - scope: public_pages:serve
    reason: Show the intake page.
  - scope: settings:read
    reason: Read practice-area choices and consultation fees.
public_pages:
  - path: /start
public_operations:
  - listPracticeArea
  - getPracticeArea
  - getConsultFees
```

Call `listPracticeArea` with `active=true` and use the selected core id as
`practice_area_id` for `createMatter`. Both reads accept the module's service
token or a core-signed public step. A public step needs the called operation
listed above as well as the approved scope. Each row returns only `id`, `name`
and `active`, including when `include` is requested. Viewer reads keep their
usual fields and extension access. Practice-area writes stay refused to service
and public-step callers, even with `settings:write` and a listed write. Other
settings reads keep their existing rules.

## Core update 3: events, portal links, phone lookup and file share links

[CORE-UPDATE-3.md](CORE-UPDATE-3.md) lists every change. This is what a module uses.

### Invoice, calendar and payment plan events

Subscribe in the manifest's `events` list and hold `events:read` plus the record's read
scope. The kit names each event:

| Event | Scope | When |
| --- | --- | --- |
| `modulekit.EventInvoicesSent` (`invoices.sent`) | `invoices:read` | The core sends an invoice, by email or marked sent |
| `modulekit.EventInvoicesDueSoon` (`invoices.due_soon`) | `invoices:read` | Once a day for each open invoice due today or in the next `modulekit.InvoicesDueSoonDays` (14) days |
| `modulekit.EventCalendarCreated`, `EventCalendarUpdated`, `EventCalendarDeleted` (`calendar.event_*`) | `calendar:read` | The calendar service writes an event |
| `modulekit.PaymentsEvents()` (`payments.plan_offered` and the rest) | `payments:read` | Payment plan and autopay changes |

Read a delivery with `coretest.ReadDelivery` in tests, or `modulekit.VerifyWebhookSender`
in the module, then `modulekit.ParseEvent(body)`. `modulekit.Event` has the usual
`record_id` and `matter_id`, and `invoices.*` and `payments.*` add `invoice_id`,
`plan_id`, `occurrence_id`, `autopay_id`, `payment_id` and `amount_cents` where they
apply. An invoice event's `amount_cents` is the balance due when it was queued; read the
invoice for its due date. No event carries card or bank details.

`invoices.sent` and `calendar.event_*` go out beside the older `invoice.sent` and
`calendar_event.*`, with ids of their own, so subscribe to one set or the other.
`invoices.due_soon` keeps the same id all day, so a repeat is dropped like any repeated
event id.

In coretest, `c.PublishInvoicesDueSoon()` runs the daily pass now, and
`c.EmitPaymentsEvent(action, recordType, recordID, matter)` writes a `payments.*` event
the way the core's payment plan work does, so a suite can follow plan events before that
work ships. `c.DeliverEvents()` posts them.

### Client portal links

`GET modulekit.PortalLinkPath(kind, id)` with the module's token (`invoices:read`)
returns a `modulekit.PortalLink`. Kinds are `modulekit.PortalLinkInvoice`,
`PortalLinkPlan` and `PortalLinkPaymentMethod`. The invoice address is the one the
invoice email carries, `https://{firm host}/portal/client-portal/invoices?invoice_id={id}`,
and needs the client portal module turned on. Send the address as it comes back and
never build one. Every address needs the client to sign in; a signed-out browser lands on
the sign-in page. In coretest, `c.PortalLink(module, kind, id)` makes the call.

### Phone lookup

`modulekit.PhoneLookupPath(e164)` is `GET /api/v1/contacts/lookup-phone?e164=` with the
plus encoded. With `contacts:read` it returns `[]modulekit.PhoneLookupContact`: every
contact whose current phone is that E.164 number, each with its open and on-hold matters
(`modulekit.PhoneLookupMatter`: id, number, name, status). Stored numbers typed with
spaces, dashes or brackets match. A contact whose matters are all closed comes back with no
matter. In coretest, `c.LookupPhone(module, e164)`.

### Payment plan reads

With `payments:read`, a module's own token can read one plan:
`GET /api/v1/payment-plans/{plan_id}`. Use it on `payments.plan_offered` and
`payments.plan_occurrence_failed` to find the payer (`payer_contact_id`, any contact on
the matter) and to check the status is still `offered`, `active` or `past_due` before
sending a notice. The answer holds only `id`, `matter_id`, `payer_contact_id` and
`status`; amounts, dates, invoices and the authorization record need a viewer. Listing plans still needs a viewer. In coretest,
`c.ModulePaymentPlan(module, id)` returns a `coretest.PaymentPlan` with those four fields.

### File share links

Ask for `files:share` next to `files:read`. `modulekit.GetFileShareLink(ctx, client,
coreURL, token, contextToken, fileID)` returns a `modulekit.FileShareLink` (`url`,
`expires_at`). The address serves the file's current version once, with no sign-in,
until `files.share_link_minutes` runs out (60 by default); after that, or after the one
use, it answers 410. Hand it straight to the provider that fetches the file. Never store
it, log it, put it in an event, or show it on a page: the core keeps only a hash, and
your module must keep nothing.
