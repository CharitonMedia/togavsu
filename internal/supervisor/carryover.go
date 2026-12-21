package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// Carry-over: the work staff saved after a backup, kept when that backup is restored.
//
// Togavsu never decides on its own to drop work staff saved. A restore (one an admin
// starts, or the one a failed update runs) puts the database back to the backup, so
// before the core starts again the supervisor compares the safety backup it took just
// before the restore (the database as staff left it) with the database the restore
// loaded, and keeps every row that differs as a carry-over set. The admin then sees that
// work on the Backups tab, by record, and brings records back one at a time or all at
// once. Bringing a record back writes the row as staff saved it. A record the restored
// version has no table or column for waits in the set until an update adds them.
//
// The pieces:
//   - ParseDump (carryover_dump.go) reads the COPY data and primary keys out of a plain
//     pg_dump, the form every backup holds.
//   - CarryDiff (carryover_dump.go) compares the safety backup's data with the restored
//     data and returns one CarryItem per row that differs.
//   - CarryDB (carryover_pg.go, PsqlCarry) reads live tables and schema and writes the
//     rows an admin brings back, in one transaction.
//   - CarryStore (carryover_store.go) keeps each set encrypted with the backup passphrase,
//     next to the backups, and records what the admin did with each item.
//   - Carryover (carryover_ops.go) collects a set when a restore commits, before the core
//     starts again, and runs bring-back jobs with the core stopped.

// Carry-over item operations: what happened to the row after the backup.
const (
	// CarryAdded is a row staff created after the backup; the restore removed it.
	// Bringing it back inserts it.
	CarryAdded = "added"
	// CarryChanged is a row staff changed after the backup; the restore put the older
	// version back. Bringing it back writes the version staff saved.
	CarryChanged = "changed"
	// CarryDeleted is a row staff deleted after the backup; the restore put it back.
	// Bringing it back deletes it again.
	CarryDeleted = "deleted"
)

// Carry-over item statuses, worked out each time a set is read.
const (
	// CarryPending is ready to bring back.
	CarryPending = "pending"
	// CarryApplied was brought back.
	CarryApplied = "applied"
	// CarryWaiting has no place in the live database yet: its table, or a column that
	// holds a value, is missing. It waits until an update adds them.
	CarryWaiting = "waiting"
	// CarryConflict is a row someone changed after the restore. Bringing it back would
	// replace that newer work, so it needs force.
	CarryConflict = "conflict"
	// CarryLeftOut is an item the admin chose to leave out. It can still be brought back.
	CarryLeftOut = "left_out"
	// CarryRefused is a row the restored database keeps append-only (a sealed ledger or
	// the audit log): only an added row can come back, never a change or a delete.
	CarryRefused = "refused"
)

// CarryTable is one table's data in COPY text form.
type CarryTable struct {
	// Name is schema-qualified and unquoted, such as core.matters.
	Name string
	// Columns are the column names in the order Rows holds them.
	Columns []string
	// Key lists the primary key columns in key order. Empty when the table has no
	// primary key; then the whole row is its key.
	Key []string
	// ForeignKeys are the table's foreign keys, as the dump declares them. CarryDiff
	// follows them to find the matter a row belongs to when the row names none itself.
	// Empty for a table read live.
	ForeignKeys []CarryForeignKey
	// Defaults are the column defaults the dump's CREATE TABLE declares, for telling a
	// value staff saved in a column the restored table lacks from the one a migration
	// filled in. Nil for a table read live.
	Defaults CarryDefaults
	// Rows are COPY text rows split on tabs: each field is exactly as COPY writes it,
	// with its escapes, and \N is NULL. Kept raw so a row is compared byte for byte and
	// written back through COPY FROM STDIN unchanged.
	Rows [][]string
}

// CarryData is a database's tables by Name.
type CarryData map[string]*CarryTable

// CarryNull is how COPY text writes NULL.
const CarryNull = `\N`

// CarryItem is one row that differs between the database staff left (the safety
// backup) and the one the restore loaded.
type CarryItem struct {
	// Key is a stable opaque id for the item within its set: CarryKey(Table, key values).
	Key string `json:"key"`
	// Table is the schema-qualified table, such as core.practice_records.
	Table string `json:"table"`
	// Kind is the value of the row's kind column when the table has one (practice_records
	// and billing_records hold one document kind per row: matter, contact, time, ...).
	Kind string `json:"kind,omitempty"`
	// RecordID is the row's id: its single primary key value, the id column of a
	// (kind, id) key, or the key values joined with "|".
	RecordID string `json:"record_id"`
	// MatterID is the matter the row belongs to when one can be read from it: a matter_id
	// column, a matter document's own id, or a "matter_id" field of a JSON body column.
	MatterID string `json:"matter_id,omitempty"`
	// Op is CarryAdded, CarryChanged or CarryDeleted.
	Op string `json:"op"`
	// History marks an audit_log or events row. History rows are not listed as work; they
	// come back with the record they describe (their entity_id or record_id), or with a
	// bring-back of the whole set.
	History bool `json:"history,omitempty"`
	// Mirror marks a row of a table the core keeps as a copy of a practice or billing
	// record (core.matters, core.invoices, ...). A mirror row is History too: it is not
	// listed, and it comes back with the record it copies (see CarryMirrorOf). A replay
	// record (an Idempotency-Key's stored answer: core.trust_idempotency,
	// core.core_idempotency, core.calendar_idempotency, the stores' replay documents, or
	// a table shaped like one) is a mirror too: it comes back with the records that
	// write created or changed (carryover_idem.go).
	Mirror bool `json:"mirror,omitempty"`
	// MatterFrom is the matter the restored row had, when a change moved the record to
	// another matter, or the second matter a row reaches through its parents (a link
	// between files on two matters). The admin page shows it beside MatterID.
	MatterFrom string `json:"matter_from,omitempty"`
	// KeyColumns are the table's primary key columns (empty: the whole row is the key).
	KeyColumns []string `json:"key_columns,omitempty"`
	// SavedColumns and Saved are the row as staff left it (from the safety backup). Nil
	// for CarryDeleted.
	SavedColumns []string `json:"saved_columns,omitempty"`
	Saved        []string `json:"saved,omitempty"`
	// RestoredColumns and Restored are the row as the restore loaded it. Nil for
	// CarryAdded. Used to tell whether someone changed the row after the restore.
	RestoredColumns []string `json:"restored_columns,omitempty"`
	Restored        []string `json:"restored,omitempty"`
	// Fields names the columns whose value differs, for a CarryChanged item.
	Fields []string `json:"fields,omitempty"`
	// Copies counts identical rows for an item of a table with no primary key, where the
	// whole row is the key and the diff counts repeated rows (carryDiffWhole). Nil for a
	// keyed item, and for a set saved before it was kept; evaluate works the count out
	// from the set's items then (carryCountCopies).
	Copies *CarryCopies `json:"copies,omitempty"`
}

// CarryCopies counts the rows that read the same as a whole-row item. Such a row has no
// id, so a bring-back can't tell one copy from another: it is safe only while the live
// table holds as many copies as the job expects, and every check compares that count
// (carryover_copies.go).
type CarryCopies struct {
	// Restored is how many rows that read the same as the item the restore loaded, on
	// the columns the live table had then.
	Restored int `json:"restored"`
	// Live is how many such rows the live table holds when nobody changed them since
	// the restore: Restored, plus one for each identical added row brought back already,
	// less one for each identical deleted row. evaluate sets it from the set and its
	// marks, and the job's checks compare against it. It is never saved.
	Live int `json:"-"`
}

// CarrySet is one restore's carry-over: everything staff saved after the backup.
type CarrySet struct {
	// ID is "carry-" plus the restore's id without its "restore-" prefix.
	ID string `json:"id"`
	// RestoreID is the restore that put the backup back.
	RestoreID string `json:"restore_id"`
	// BackupID is the backup that restore loaded.
	BackupID string `json:"backup_id"`
	// SafetyID is the safety backup taken just before the restore. It holds every item
	// here too.
	SafetyID string `json:"safety_backup_id"`
	// Source is the restore's source: empty, "upload", "destination:<id>", or
	// RestoreSourceUpdate for the restore a failed update ran.
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Items are the rows that differ. A set saved by an earlier version can also hold
	// saved_walls, and items with matters, subject_found and wall_user; Togavsu no
	// longer has matter access lists, and reading a set ignores those fields.
	Items []CarryItem `json:"items"`
	// SafetyKeySum is the SHA-256, hex encoded, of the field key the safety backup
	// carries, read from that backup when the set was collected. The file check
	// (carryover_files.go) compares the key the core uses now against it, so file items
	// can still be checked after a supervisor restart when retention pruned the safety
	// backup or a passphrase change made it unreadable. Only the sum is kept, never the
	// key, and only in the encrypted rows. Empty for a set saved before it was kept, or
	// when the safety backup carried no field key; the check then reads the safety backup.
	SafetyKeySum string `json:"safety_key_sum,omitempty"`
}

// CarryMark is what the admin did with one item. Kept apart from the set's rows, in the
// set's state file, so marking an item never rewrites the encrypted rows.
type CarryMark struct {
	// State is CarryApplied or CarryLeftOut.
	State string    `json:"state"`
	At    time.Time `json:"at"`
	// By is the user id the core passed, or "system".
	By string `json:"by,omitempty"`
	// Job is the bring-back job that applied the item.
	Job string `json:"job,omitempty"`
}

// CarryJob is one bring-back. It stops every core, writes the items in one transaction,
// and starts the cores again, so the core loads the rows it keeps in memory.
type CarryJob struct {
	// Request and RequestBody are hashes used to recover the accepted job
	// after a lost response. They are written with the job before it starts.
	Request     string `json:"request,omitempty"`
	RequestBody string `json:"request_body,omitempty"`
	ID          string `json:"id"`
	SetID       string `json:"carryover_id"`
	Status      string `json:"status"` // running, completed, failed, interrupted
	// Items are the keys asked for, history rows that come with them included.
	Items    []string  `json:"items"`
	Force    bool      `json:"force,omitempty"`
	By       string    `json:"by,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	// Applied counts the rows written.
	Applied int    `json:"applied"`
	Error   string `json:"error,omitempty"`
	// Stopped lists the core containers the job stopped, so a supervisor that restarts
	// mid-job starts them again.
	Stopped []string `json:"stopped,omitempty"`
	// Restart is set while a core the job stopped hasn't come back healthy. It is saved
	// with the outcome, before any core starts. The supervisor starts the cores in
	// Stopped only once the job's write is settled and its outcome recorded
	// (carryover_settle.go), at startup and on its schedule, and clears it once they are
	// healthy.
	Restart bool `json:"restart,omitempty"`
	// HeldNotice is set once the admin was told that the cores wait for the database to
	// settle the job's write, so that notice goes once for the job.
	HeldNotice bool `json:"held_notice,omitempty"`
	// Unconfirmed is set on a running job whose write returned an error before
	// Togavsu could read whether it committed (the connection dropped, for example).
	// The job stays running until the commit record settles it: at the next start, on the
	// supervisor's schedule, and before any bring-back, leave-out or delete on its list.
	// It stays in the state file and the core doesn't show it. Its cores stay stopped and
	// its logins off while it waits; both are taken on once its outcome is recorded, and
	// stay on the job until each is done.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
	// LockedRoles are the database logins the job turned off while the cores were
	// stopped (CarryDB.LoginRoles), saved before any is turned off. The list stays until
	// every one is back on: the job turns them back on before it starts the cores, and
	// when that fails the supervisor keeps trying at startup and on its schedule, as it
	// does for Restart.
	LockedRoles []string `json:"locked_roles,omitempty"`
	// Staged is set on a job written in steps: it writes a module's records, each in a
	// session signed in as the module, and each step commits with a record of its job
	// (carryover_waves.go). Saved before the first step starts.
	Staged bool `json:"staged,omitempty"`
	// Write is the step in progress: its number, its phase, the names of the
	// transactions its sessions prepare and the items it writes. It is saved before any
	// session starts and again once all have prepared, before any commits, so recovery
	// knows whether to commit or roll back what a cut off step prepared.
	Write *CarryWrite `json:"write,omitempty"`
	// Written are the items of the steps committed so far, and Waves how many steps
	// committed. A job that stops partway keeps them: those items are applied, the rest
	// are not.
	Written []string `json:"written,omitempty"`
	Waves   int      `json:"waves,omitempty"`
}

// CarryWrite is a step of a job written in steps (CarryJob.Write).
type CarryWrite struct {
	Wave  int      `json:"wave"`
	Phase string   `json:"phase"` // preparing, committing
	Gids  []string `json:"gids"`
	Items []string `json:"items"`
}

// CarryLiveTable is a live table's columns and primary key.
type CarryLiveTable struct {
	Columns []string
	Key     []string
	// AppendOnly is true for a table the core may only insert into: the audit log and
	// the sealed ledgers (internal/ledgerseal). Only CarryAdded items apply there.
	AppendOnly bool
	// Defaults are the live columns' defaults, read from the catalog. A column a
	// migration added holds its default in every row that was there before it, so a
	// changed item's column the restore had no place for is checked against it. A
	// column missing here has an unknown default.
	Defaults CarryDefaults
}

// CarryDB is the live database side of carry-over. PsqlCarry implements it with psql.
type CarryDB interface {
	// Schema returns every user table's columns and primary key, by schema-qualified name.
	Schema(ctx context.Context) (map[string]CarryLiveTable, error)
	// Read returns the live rows of each named table that exists, in COPY text form,
	// with the same session settings pg_dump uses, so a row that did not change reads
	// byte for byte as the dump wrote it. Columns are the live table's columns. A name
	// with no live table is left out of the result.
	Read(ctx context.Context, tables []string) (CarryData, error)
	// Rows returns the live row for each item's key, in carryLiveColumns order: the
	// item's RestoredColumns when it has them, else SavedColumns, then every saved
	// column the restored row lacks, so the conflict check sees each column a
	// bring-back writes. A column the live table lacks reads as \N; an item whose row is
	// not there is absent. An item with no KeyColumns is found by its whole row, and its
	// row has one more field after those columns: how many live rows read the same, in
	// decimal (carryCopiesOf), so the checks compare counts of identical rows and not
	// only whether one is there. When Togavsu can't sign in as the module that owns a
	// table (a disabled module's login is off), it reads every other item and returns
	// those rows with a *CarryUnreadError naming the items it couldn't read; evaluate
	// refuses those and the items that need them, and recheck fails the job.
	Rows(ctx context.Context, items []CarryItem) (map[string][]string, error)
	// Lookup returns every live table's foreign keys and, for each lookup, the live rows
	// of its table whose column holds one of its raw COPY values (the first row per
	// value, in the live table's column order). With no lookups it reads only the
	// foreign keys. evaluate reads the live location rows of carried file versions and
	// renditions through it (carryover_companions.go).
	Lookup(ctx context.Context, want []CarryLookup) (CarryLookupResult, error)
	// StorageVersions reads the revisions of the effective storage rows in object order.
	StorageVersions(ctx context.Context, objects []CarryObject) ([]string, error)
	// Apply writes the items in one transaction: an added or changed item inserts its
	// Saved row or replaces the live row with it (columns the item doesn't carry keep
	// their live value or default), and a deleted item deletes the live row. A sequence
	// behind a written column moves past the highest value written. Inside the write it
	// checks again that each item reads as expected: a forced item as the live row in
	// forced (by item key, as recheck holds it), any other as the restore left it, so a
	// module that wrote after recheck fails the job. It refuses a delete that a row it
	// keeps still points at. Any error rolls the whole transaction back; a refused item
	// is named, and an error Postgres raises names the table it failed on.
	Apply(ctx context.Context, job string, items []CarryItem, forced map[string]carryLive) error
	// A job that writes a module's records is written in steps, each in one session per
	// owner (a module's signed in as the module) committed together: Apply then records
	// each step through the hooks the job lends it in ctx (carryWithHooks), and a step
	// that fails leaves the steps before it written.
	//
	// Committed reports whether the Apply for job, or the step whose record job names
	// (carryWaveRecord), committed. It returns ErrCarryWriteOpen while a session of that
	// write is still open or a transaction it prepared is still prepared.
	Committed(ctx context.Context, job string) (bool, error)
	// WriteReady checks, before the job stops anything, that its write can run: for a
	// job that writes a module's records, that the database can hold the prepared
	// transactions of its sessions (ErrCarryRestartNeeded when it can't) and that
	// Togavsu can sign in as each module.
	WriteReady(ctx context.Context, items []CarryItem, forced map[string]carryLive) error
	// EndPrepared rolls back the write when commit is empty. Otherwise it commits the
	// recorded participants and refuses any unexpected ones. It first checks that no
	// session of the write is left (ErrCarryWriteOpen until then).
	EndPrepared(ctx context.Context, job string, commit []string) error
	// EndWrite ends every session of job's write still in the database (named for the
	// job, or for one of its steps: carryWriteName) and returns once none is left. It is
	// called only once the write's psql has returned, or after a supervisor restart, so
	// nothing more comes through such a session: ending it ends its transaction, which
	// rolls back unless it committed, and a transaction it prepared stays prepared for
	// EndPrepared.
	EndWrite(ctx context.Context, job string) error
	// LoginRoles lists the logins a bring-back turns off while the cores are stopped,
	// sorted: every role that can log in now, is not a superuser and owns a schema in
	// the core database (each module's role owns its schema), never the core's role (the
	// write logs in as it; the cores that use it are stopped then) and never the role the
	// supervisor connects as. A role that can't log in (a disabled module's) is not
	// listed.
	LoginRoles(ctx context.Context) ([]string, error)
	// CutLogins turns off the login of each role and ends every session those roles
	// hold on the core database, and returns once none is left. A module that keeps
	// running then can't write between the recheck and the write.
	CutLogins(ctx context.Context, roles []string) error
	// RestoreLogins turns the login of each role back on. A role that no longer exists
	// is skipped, and a role that can log in already is left as it is.
	RestoreLogins(ctx context.Context, roles []string) error
}

// CarryKey is the stable item key: the first 16 bytes of SHA-256 over the table and its
// key values, hex encoded.
func CarryKey(table string, key []string) string {
	h := sha256.New()
	h.Write([]byte(table))
	for _, v := range key {
		h.Write([]byte{0})
		h.Write([]byte(v))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// carrySkip are tables never carried over: bookkeeping, sign-in secrets and sessions,
// caches the core rebuilds, and outboxes whose rows would send mail or deliveries again.
// Replay records (core_idempotency, calendar_idempotency, trust_idempotency and the
// stores' replay documents) are carried, as mirror rows of the records their stored
// answers name (carryover_idem.go).
// Matched on the table name without its schema, so a module schema's table of the same
// name is skipped too only when listed with its schema.
var carrySkip = map[string]bool{
	"schema_migrations":           true,
	"togavsu_restore_op":          true,
	"togavsu_carry_commit":        true,
	"module_two_phase":            true,
	"sessions":                    true,
	"edit_locks":                  true,
	"core_setup_code":             true,
	"core_field_key":              true,
	"password_credentials":        true,
	"totp_secrets":                true,
	"recovery_codes":              true,
	"api_tokens":                  true,
	"trust_balance_cache":         true,
	"trust_balance_checks":        true,
	"billing_aging":               true,
	"billing_unbilled":            true,
	"billing_projection_versions": true,
	"billing_core_rows_backfill":  true,
	"file_search_text":            true,
	"mail_outbox":                 true,
	"module_egress_mail_batches":  true,
	"module_egress_notices":       true,
	"module_event_cursor":         true,
	"module_deliveries":           true,
	"calendar_reminders_sent":     true,
	"marketplace_checks":          true,

	// Portable import identity and recovered audit classification belong to the backup.
	"portable_installation_alias":    true,
	"portable_installation_identity": true,
	"portable_recovered_audit":       true,
}

// CarrySkipped reports whether a schema-qualified table is never carried over. Only core
// tables are matched by bare name; a module schema's tables are all carried.
func CarrySkipped(table string) bool {
	schema, name, ok := strings.Cut(table, ".")
	if !ok {
		return carrySkip[table]
	}
	return schema == "core" && carrySkip[name]
}

// CarryHistory reports whether a table's rows come back with the records they describe
// rather than being listed as work: the history tables (audit_log, events) and the
// mirror tables, the replay tables included. A replay table found by its shape, and the
// stores' replay documents, are marked by row (carryNewItem, carryReplayRow).
func CarryHistory(table string) bool {
	return table == "core.audit_log" || table == "core.events" || CarryMirror(table)
}

// carryMirrors are the core tables that copy practice and billing records, by table: the
// column that holds the id of the record each row copies. The practice store writes
// core.matters, contacts, notes, practice_areas, counties and referral_sources under
// the record's id; the billing store writes invoices, payments and expenses the same way,
// and invoice_lines under the invoice's id. Listed apart, each record would show twice,
// and bringing back one without the other would leave the copy behind (an added matter
// with no core.matters row has nothing for its trust entries to point at).
var carryMirrors = map[string]string{
	"core.matters":                              "id",
	"core.contacts":                             "id",
	"core.notes":                                "id",
	"core.practice_areas":                       "id",
	"core.counties":                             "id",
	"core.referral_sources":                     "id",
	"core.invoices":                             "id",
	"core.payments":                             "id",
	"core.expenses":                             "id",
	"core.invoice_lines":                        "invoice_id",
	"core.portable_contact_duplicate":           "contact_id",
	"core.portable_contact_provenance":          "contact_id",
	"core.portable_document_provenance":         "file_id",
	"core.portable_document_version_provenance": "version_id",
	"core.mycase_matter_mapping":                "matter_id",
	"core.mycase_contact_mapping":               "contact_id",
}

// CarryMirror reports whether a table copies practice or billing records, or is one of
// the core's replay tables (core.trust_idempotency, core.core_idempotency,
// core.calendar_idempotency; carryover_idem.go). A replay record holds a copy of the
// answer to the write it records, so like a copy of a record it is not listed and comes
// back only with that write.
func CarryMirror(table string) bool {
	_, ok := carryMirrors[table]
	return ok || carryReplayTables[table]
}

// Restore replay and selective carry-over preserve these rows as history
// without giving them authority in the restored database.
func carryPortableAudit(it CarryItem) bool {
	if it.Table != "core.audit_log" {
		return false
	}
	entity := carryRowVal(it.SavedColumns, it.Saved)("entity")
	return strings.HasPrefix(entity, "portable_import_") || entity == "portable_contact_approval" || entity == "portable_document_approval"
}

func carryHasPortableAuditClassification(schema map[string]CarryLiveTable) bool {
	_, ok := schema["core.portable_recovered_audit"]
	return ok
}
