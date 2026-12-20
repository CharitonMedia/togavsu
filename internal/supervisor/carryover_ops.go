package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Carryover collects the work staff saved after a restored backup and brings it back
// when the admin asks. See carryover.go for the whole design.
type Carryover struct {
	Store   *CarryStore
	Backups *Store
	DB      CarryDB
	Runtime Runtime
	// FieldKey returns the field key the running core opens sealed values with
	// (DatabaseFieldKey). An item whose saved secrets don't open with it is refused.
	// Nil means no key: every sealed value is refused.
	FieldKey func(ctx context.Context) ([]byte, error)
	// SafetyFieldKey returns the field key a safety backup carries: the key the core
	// sealed file bytes with before the restore. Nil reads it from the archive in
	// Backups. A carried file version, rendition or location is refused unless that key
	// is the one FieldKey returns (carryover_files.go).
	SafetyFieldKey func(ctx context.Context, safetyID string) ([]byte, error)
	// Objects asks the running core whether the stored bytes of a carried file version
	// or rendition are there and read back whole, and puts them back from a backup that
	// holds them (carryover_bytes.go). Nil checks nothing.
	Objects CarryObjects
	Outbox  *Outbox
	// Gate is the supervisor's operation gate. A bring-back holds it from the moment
	// the core stops until the core is healthy again. A restore or an update holds the
	// same gate while it runs, so a bring-back never starts during one.
	Gate *Gate
	// Unresolved, when set, reports a restore or an update that a supervisor restart
	// left open in its journal (Operations.Unresolved). Such an operation no longer
	// holds the gate, so a bring-back reads it after taking the gate and doesn't start
	// until recovery closes it.
	Unresolved func() error
	Now        func() time.Time
	// Parse and Diff default to ParseDump and CarryDiff. Tests replace them.
	Parse func(r io.Reader, keep func(table string) bool) (CarryData, error)
	Diff  func(saved, restored CarryData) []CarryItem
	Log   *slog.Logger

	active   sync.WaitGroup
	shutting atomic.Bool
	// restarts is set while a job's cores may still be down, so the scheduled retry
	// reads the job states only then.
	restarts atomic.Bool
	// safetyKeys holds the SHA-256 of each safety backup's field key once read.
	safetyKeys sync.Map
	// lostBytes records which backup exports were searched for a missing object.
	lostBytes sync.Map
	// pause waits between tries of a write whose tables were in use; tests replace it.
	pause func(time.Duration)
}

// CarryCounts counts a set's items (history rows aside) by status.
type CarryCounts struct {
	Pending  int `json:"pending"`
	Applied  int `json:"applied"`
	Waiting  int `json:"waiting"`
	Conflict int `json:"conflict"`
	LeftOut  int `json:"left_out"`
	Refused  int `json:"refused"`
}

// CarrySummary is one set as the list shows it.
type CarrySummary struct {
	ID        string      `json:"id"`
	RestoreID string      `json:"restore_id"`
	BackupID  string      `json:"backup_id"`
	SafetyID  string      `json:"safety_backup_id"`
	Source    string      `json:"source,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	Counts    CarryCounts `json:"counts"`
	History   int         `json:"history"`
	// Job is the set's latest bring-back.
	Job *CarryJob `json:"job,omitempty"`
}

// CarryItemView is one item as the detail shows it. It carries no row values.
type CarryItemView struct {
	Key        string `json:"key"`
	Table      string `json:"table"`
	Kind       string `json:"kind,omitempty"`
	RecordID   string `json:"record_id"`
	MatterID   string `json:"matter_id,omitempty"`
	MatterFrom string `json:"matter_from,omitempty"`
	// Needs are the keys of other new work the record can't come back without, not
	// brought back yet, such as a file's new version. A bring-back names them too.
	Needs        []string   `json:"needs,omitempty"`
	Op           string     `json:"op"`
	Fields       []string   `json:"fields,omitempty"`
	Status       string     `json:"status"`
	Reason       string     `json:"reason,omitempty"`
	HistoryCount int        `json:"history_count"`
	Mark         *CarryMark `json:"mark,omitempty"`
}

// CarryDetail is one set with its items.
type CarryDetail struct {
	CarrySummary
	Items []CarryItemView `json:"items"`
	// HistoryReady counts the history and mirror rows, which Items leaves out, that a
	// bring-back with all writes now with nothing skipped and without force
	// (carryAllHistory). A list can hold such rows and no item ready (a download of a
	// file that didn't change leaves only an audit row and a timeline event), so the
	// page offers Bring back all when this or the pending count is above zero.
	HistoryReady int `json:"history_ready"`
}

// CarryRefusal is a request for items that can't be brought back or left out as asked.
// The API answers it with 422.
type CarryRefusal struct {
	Message string
	Items   []string
}

func (e *CarryRefusal) Error() string { return e.Message }

// CarrySetID is the carry-over set id of a restore.
func CarrySetID(restoreID string) string {
	return "carry-" + strings.TrimPrefix(restoreID, "restore-")
}

// CarryDatabaseURL is the admin URL pointed at the core database: a role that can write
// every table, on the database the core uses.
func CarryDatabaseURL(adminURL, databaseURL string) (string, error) {
	if adminURL == "" {
		return "", fmt.Errorf("ADMIN_DATABASE_URL: %w", ErrBadRequest)
	}
	name, err := databaseName(databaseURL)
	if err != nil {
		return "", err
	}
	return withDatabase(adminURL, name)
}

func (c *Carryover) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Carryover) parse() func(io.Reader, func(string) bool) (CarryData, error) {
	if c.Parse != nil {
		return c.Parse
	}
	return ParseDump
}

func (c *Carryover) diff() func(saved, restored CarryData) []CarryItem {
	if c.Diff != nil {
		return c.Diff
	}
	return CarryDiff
}

func (c *Carryover) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Carryover) notify(subject, body string) {
	if c.Outbox != nil {
		_ = c.Outbox.Notify(context.Background(), subject, body)
	}
}

// BeginShutdown refuses new bring-backs.
func (c *Carryover) BeginShutdown() {
	if c != nil {
		c.shutting.Store(true)
	}
}

// Wait blocks until running bring-backs finish.
func (c *Carryover) Wait(ctx context.Context) error {
	if c == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		c.active.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Collect compares the safety backup taken just before a restore (the database as
// staff left it) with the live database the restore loaded, and saves every row that
// differs as the restore's set. The caller holds the gate and the core is stopped. A
// set with no items is not saved.
func (c *Carryover) Collect(ctx context.Context, rec RestoreRecord, safetyID string) (CarrySet, error) {
	set := CarrySet{ID: CarrySetID(rec.ID), RestoreID: rec.ID, BackupID: rec.BackupID, SafetyID: safetyID,
		Source: rec.Source, CreatedAt: c.now().UTC()}
	if !ValidCarryID(set.ID) {
		return set, fmt.Errorf("restore id %q: %w", rec.ID, ErrBadRequest)
	}
	if c.Store == nil || c.Backups == nil || c.DB == nil {
		return set, errors.New("carry-over is not configured")
	}
	pass, err := c.Store.pass()
	if err != nil {
		return set, err
	}
	keep := func(table string) bool { return !CarrySkipped(table) }
	var saved CarryData
	err = c.Backups.Restore(ctx, safetyID, pass, func(ctx context.Context, p RestorePayload) error {
		if p.Dump == nil {
			return fmt.Errorf("safety backup %s has no database dump", safetyID)
		}
		// The sum of its field key, so file items can be checked after a restart
		// that finds the safety backup pruned or unreadable (carryover_files.go).
		set.SafetyKeySum = carryKeySum(p.FieldKey)
		var perr error
		saved, perr = c.parse()(p.Dump, keep)
		return perr
	})
	if err != nil {
		return set, fmt.Errorf("read safety backup %s: %w", safetyID, err)
	}
	var names []string
	for name := range saved {
		if CarrySkipped(name) {
			delete(saved, name)
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	live, err := c.DB.Read(ctx, names)
	if err != nil {
		return set, err
	}
	set.Items = c.diff()(saved, live)
	if len(set.Items) == 0 {
		return set, nil
	}
	if err := c.Store.Save(set); err != nil {
		return set, err
	}
	return set, nil
}

// collectForRestore runs Collect for a committed restore and tells the admin what it
// found. A failure never fails the restore: the work stays in the safety backup.
func (c *Carryover) collectForRestore(ctx context.Context, rec RestoreRecord, safetyID string) {
	set, err := c.Collect(ctx, rec, safetyID)
	if err != nil {
		c.log().Warn("carry-over: work saved after the backup was not listed", "restore", rec.ID, "safety_backup", safetyID, "error", Scrub(err.Error()))
		c.notify("Restore finished: work saved after the backup wasn't listed",
			"Restore finished, but Togavsu couldn't list the work saved after the backup. That work is in safety backup "+safetyID+". Cause: "+Scrub(err.Error()))
		return
	}
	if len(set.Items) == 0 {
		return
	}
	m := carryMetaOf(set)
	var parts []string
	if n := m.Ops[CarryAdded]; n > 0 {
		parts = append(parts, countPhrase(n, "new record", "new records"))
	}
	if n := m.Ops[CarryChanged]; n > 0 {
		parts = append(parts, countPhrase(n, "changed record", "changed records"))
	}
	if n := m.Ops[CarryDeleted]; n > 0 {
		parts = append(parts, countPhrase(n, "deleted record", "deleted records"))
	}
	body := "Togavsu restored backup " + rec.BackupID + ". Staff saved work after that backup, and the restore took it out of the live database: " + strings.Join(parts, ", ") + "."
	if m.History > 0 {
		body += " " + countPhrase(m.History, "history entry comes", "history entries come") + " back with them."
	}
	body += " Nothing is lost. Open the Backups tab to bring that work back one record at a time or all at once. It is also in safety backup " + safetyID + "."
	c.notify("Work saved after the backup is waiting on the Backups tab", body)
}

func countPhrase(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// carryEval is one item with its status.
type carryEval struct {
	item CarryItem
	// base is the status the item's data gives it, marks aside.
	base   string
	status string
	reason string
	mark   *CarryMark
	// live is the live row read for it, and found whether there was one. Set only for
	// items read live.
	live  []string
	found bool
}

// carryHistoryOf is the record id a history or mirror row goes with: core.audit_log's
// entity_id, core.events' record_id, or the mirror table's record column, read from
// the row staff saved (from the restored row for a deleted mirror row).
func carryHistoryOf(it CarryItem) string {
	if _, ok := carryStoreHistory[it.Table][it.Kind]; ok {
		return it.RecordID
	}
	col := "entity_id"
	if it.Table == "core.events" {
		col = "record_id"
	}
	cols, row := it.SavedColumns, it.Saved
	if m, ok := carryMirrors[it.Table]; ok {
		col = m
		if it.Op == CarryDeleted {
			cols, row = it.RestoredColumns, it.Restored
		}
	}
	for i, c := range cols {
		if c == col && i < len(row) && row[i] != CarryNull {
			return row[i]
		}
	}
	return ""
}

// carryMissing lists the saved columns that hold a value and that the live table lacks,
// and for a deleted item the key columns it lacks.
func carryMissing(it CarryItem, live CarryLiveTable) []string {
	have := map[string]bool{}
	for _, c := range live.Columns {
		have[c] = true
	}
	var missing []string
	for i, c := range it.SavedColumns {
		if have[c] {
			continue
		}
		if i < len(it.Saved) && it.Saved[i] != CarryNull {
			missing = append(missing, c)
		}
	}
	if it.Op == CarryDeleted {
		for _, c := range it.KeyColumns {
			if !have[c] {
				missing = append(missing, c)
			}
		}
	}
	return missing
}

// carryMatches reports whether a row read in cols order holds want's values on every
// column both have, and they share at least one.
func carryMatches(cols, row, wantCols, want []string, live map[string]bool) bool {
	at := carryIndex(cols)
	shared := 0
	for i, c := range wantCols {
		j, ok := at[c]
		if !ok || (live != nil && !live[c]) {
			continue
		}
		if i >= len(want) || j >= len(row) || row[j] != want[i] {
			return false
		}
		shared++
	}
	return shared > 0
}

// evaluate works out every item's status against the live database: Schema once, then
// Rows for the items that could still be brought back.
func (c *Carryover) evaluate(ctx context.Context, set CarrySet, st CarryState) ([]carryEval, error) {
	schema, err := c.DB.Schema(ctx)
	if err != nil {
		return nil, err
	}
	evals := make([]carryEval, len(set.Items))
	// closed reads the field key once, and only when an item could hold a sealed value.
	// A key it can't read closes every sealed value.
	var key []byte
	keyRead, keyErr := false, error(nil)
	liveKey := func() ([]byte, error) {
		if !keyRead {
			keyRead = true
			if c.FieldKey != nil {
				key, keyErr = c.FieldKey(ctx)
			}
		}
		return key, keyErr
	}
	closed := func(it CarryItem) bool {
		key, keyErr := liveKey()
		return keyErr != nil || carrySealedClosed(it, key)
	}
	// bytesShut refuses a file version, rendition or location whose bytes may not open
	// with the key the core uses now (carryover_files.go).
	bytesShut := c.carryFilesCheck(ctx, set, liveKey)
	var probe []CarryItem
	var probeAt []int
	for i, it := range set.Items {
		// Sets collected before these tables were classified as mirrors
		// must also carry a receipt only with its contact.
		switch it.Table {
		case "core.portable_contact_provenance":
			it.History, it.Mirror = true, true
			sourceKey := []string{"source_system", "dataset_id", "entity", "source_id"}
			if it.Op == CarryAdded && carryHasAll(it.SavedColumns, sourceKey) {
				it.KeyColumns = sourceKey
			}
		case "core.portable_document_provenance":
			it.History, it.Mirror = true, true
			sourceKey := []string{"source_system", "dataset_id", "source_file_id"}
			if it.Op == CarryAdded && carryHasAll(it.SavedColumns, sourceKey) {
				it.KeyColumns = sourceKey
			}
		case "core.mycase_matter_mapping":
			it.History, it.Mirror = true, true
			sourceKey := []string{"dataset_id", "case_id"}
			if it.Op == CarryAdded && carryHasAll(it.SavedColumns, sourceKey) {
				it.KeyColumns = sourceKey
			}
		case "core.portable_contact_duplicate", "core.portable_document_version_provenance":
			it.History, it.Mirror = true, true
		}
		e := carryEval{item: it, base: CarryPending}
		if m, ok := st.Marks[it.Key]; ok && !(portableImportReservation(it.Table) && m.State == CarryLeftOut) {
			mark := m
			e.mark = &mark
		}
		live, ok := schema[it.Table]
		switch {
		case CarrySkipped(it.Table):
			e.base = CarryRefused
			e.reason = "This table belongs to the restored database and is not carried over."
		case carryPortableAudit(it) && !carryHasPortableAuditClassification(schema):
			e.base = CarryWaiting
			e.reason = "Update Togavsu so this portable import audit can be recovered as history."
		case !ok:
			e.base = CarryWaiting
			e.reason = "This version has no " + it.Table + " table yet. The record waits for an update that adds it."
		case it.Op == CarryChanged && len(it.KeyColumns) == 0:
			e.base = CarryWaiting
			e.reason = "The saved row has no stable key. Its newer column values are preserved here, but an update that can identify the correct row safely is needed to bring them back."
		case live.AppendOnly && it.Op != CarryAdded:
			e.base = CarryRefused
			e.reason = it.Table + " only takes new rows, so a change or delete there can't be written back."
		default:
			if missing := carryMissing(it, live); len(missing) > 0 {
				e.base = CarryWaiting
				e.reason = "This version of " + it.Table + " has no " + carryColumnWords(missing) + " yet. The record waits for an update that adds it."
			} else if carrySealed(it) && (e.mark == nil || e.mark.State != CarryApplied) && closed(it) {
				e.base = CarryRefused
				e.reason = "It holds a secret sealed with a key Togavsu no longer uses since the restore, so written back it couldn't be opened. Enter that secret again in Settings."
			} else if reason := bytesShut(it, e.mark); reason != "" {
				e.base, e.reason = CarryRefused, reason
			} else if e.mark == nil || e.mark.State != CarryApplied {
				probe = append(probe, it)
				probeAt = append(probeAt, i)
			}
		}
		evals[i] = e
	}
	if len(probe) > 0 {
		rows, err := c.DB.Rows(ctx, probe)
		// Items of a module Togavsu can't sign in as are refused, with the items that
		// need them; the rest are read as usual (carryover_unread.go).
		var unread *CarryUnreadError
		if err != nil && !errors.As(err, &unread) {
			return nil, err
		}
		// A row of a table with no key is checked by counting its copies, against the
		// count it should have now (carryover_copies.go). The job takes the item with it.
		carryCountCopies(evals, schema, rows, probeAt)
		for j, it := range probe {
			e := &evals[probeAt[j]]
			row, found := rows[it.Key]
			e.live, e.found = row, found
			if reason := carryConflict(e.item, schema[it.Table], row, found); reason != "" {
				e.base, e.reason = CarryConflict, reason
			}
		}
		if unread != nil {
			carryUnreadMark(evals, unread.Items)
		}
	}
	for i := range evals {
		e := &evals[i]
		e.status = e.base
		if e.mark != nil {
			switch e.mark.State {
			case CarryApplied:
				e.status, e.reason = CarryApplied, ""
			case CarryLeftOut:
				e.status = CarryLeftOut
			}
		}
	}
	// A file version or rendition comes back only with the rows that say where its bytes
	// are and whether a scanner quarantined it (carryover_companions.go).
	if err := c.carryCompanionsCheck(ctx, schema, evals); err != nil {
		return nil, err
	}
	// Its bytes must be in storage, with the size its row records (carryover_bytes.go).
	c.carryBytesCheck(ctx, set.ID, evals)
	// A trust write comes back only with the replay record that answers its client's
	// retry (carryover_idem.go).
	carryIdemCheck(evals)
	protectPortableImportReservations(evals)
	return evals, nil
}

func portableContactReceipt(table string) bool {
	return table == "core.portable_contact_provenance" || table == "core.portable_contact_duplicate"
}

func portableImportReservation(table string) bool {
	return portableContactReceipt(table) || table == "core.portable_document_provenance" ||
		table == "core.portable_document_version_provenance" || table == "core.mycase_matter_mapping"
}

// carryMyCaseConflictChange allows selective recovery to restore a block
// without changing its reservation or clearing a conflict.
func carryMyCaseConflictChange(it CarryItem) bool {
	if it.Table != "core.mycase_matter_mapping" || it.Op != CarryChanged ||
		len(it.Saved) != len(it.SavedColumns) || len(it.Restored) != len(it.RestoredColumns) {
		return false
	}
	for _, field := range it.Fields {
		if field != "case_conflict" {
			return false
		}
	}
	saved := carryRowVal(it.SavedColumns, it.Saved)
	restored := carryRowVal(it.RestoredColumns, it.Restored)
	for _, col := range []string{"dataset_id", "case_id", "matter_id"} {
		if saved(col) == "" || saved(col) != restored(col) {
			return false
		}
	}
	for _, cols := range [][]string{it.SavedColumns, it.RestoredColumns} {
		for _, col := range cols {
			if col != "case_conflict" && saved(col) != restored(col) {
				return false
			}
		}
	}
	switch restored("case_conflict") {
	case "", "f", "false":
		return saved("case_conflict") == "t" || saved("case_conflict") == "true"
	default:
		return false
	}
}

type carryRecordRef struct{ table, kind, id string }

func carryImportOwner(it CarryItem) (carryRecordRef, bool) {
	var ref carryRecordRef
	switch it.Table {
	case "core.contacts", "core.portable_contact_provenance", "core.portable_contact_duplicate":
		ref.table, ref.kind = "core.practice_records", "contact"
	case "core.mycase_matter_mapping":
		ref.table, ref.kind = "core.practice_records", "matter"
	case "core.portable_document_provenance":
		ref.table = "core.files"
	case "core.portable_document_version_provenance":
		ref.table = "core.file_versions"
	default:
		return carryRecordRef{}, false
	}
	ref.id = carryHistoryOf(it)
	return ref, true
}

func carryRecordOf(it CarryItem) carryRecordRef {
	ref := carryRecordRef{table: it.Table, id: it.RecordID}
	if it.Table == "core.practice_records" {
		ref.kind = it.Kind
	}
	return ref
}

func portableImportRecord(it CarryItem) bool {
	return it.Table == "core.files" || it.Table == "core.file_versions" ||
		(it.Table == "core.practice_records" && (it.Kind == "contact" || it.Kind == "matter"))
}

// A saved source reservation is immutable. Force cannot redirect replay
// to another imported record. A MyCase matter mapping may still bring back a
// saved case_conflict change, but never over a post-restore conflict.
func protectPortableImportReservations(evals []carryEval) {
	blocked := make(map[string]bool)
	for i := range evals {
		e := &evals[i]
		if !portableImportReservation(e.item.Table) {
			continue
		}
		conflictChange := carryMyCaseConflictChange(e.item)
		allowed := false
		switch {
		case e.status == CarryApplied:
			allowed = true
		case e.item.Op == CarryAdded:
			allowed = e.status != CarryConflict
		case conflictChange:
			allowed = e.status != CarryConflict && e.status != CarryRefused
		}
		if !allowed {
			e.base, e.status = CarryRefused, CarryRefused
			e.reason = "The restored database already has a different portable import reservation."
		}
		// A changed conflict flag leaves the reservation's identity and frozen
		// facts in place, so it does not block the matter or file that owns the
		// mapping. Waiting or left-out conflict changes are safe too.
		conflictBlocked := !(allowed && conflictChange)
		if e.status != CarryApplied && e.status != CarryPending && conflictBlocked {
			col := carryMirrors[e.item.Table]
			saved := carryRowVal(e.item.SavedColumns, e.item.Saved)
			restored := carryRowVal(e.item.RestoredColumns, e.item.Restored)
			live := carryRowVal(carryLiveColumns(e.item), e.live)
			blocked[saved(col)] = true
			blocked[restored(col)] = true
			blocked[live(col)] = true
			if e.item.Table == "core.portable_document_version_provenance" {
				blocked[saved("file_id")] = true
				blocked[restored("file_id")] = true
				blocked[live("file_id")] = true
			}
		}
	}
	delete(blocked, "")
	for i := range evals {
		e := &evals[i]
		blockedRecord := portableImportRecord(e.item) && blocked[e.item.RecordID]
		blockedDetail := blocked[carryContactDetailOf(e.item)]
		if e.status != CarryApplied && (blockedRecord || blockedDetail) {
			e.base, e.status = CarryRefused, CarryRefused
			e.reason = "This record cannot be brought back without replacing or losing its portable import reservation."
		}
	}
}

// carryConflict says why bringing it back would replace work saved after the restore,
// or "" when the live row still reads as the restore left it.
func carryConflict(it CarryItem, table CarryLiveTable, row []string, found bool) string {
	live := map[string]bool{}
	for _, col := range table.Columns {
		live[col] = !carryUnread(it.Table, col)
	}
	cols := carryLiveColumns(it)
	switch {
	case carryCounted(it, table.Key):
		// A row with no key is found by its values, so the copies it reads as are
		// counted instead (carryover_copies.go).
		if reason := carryCopiesConflict(it, row, found); reason != "" || it.Op == CarryAdded || !found {
			return reason
		}
	case it.Op == CarryAdded && found:
		return "A record with this id was saved after the restore. Bringing this one back would replace it."
	case it.Op == CarryAdded:
		return ""
	case !found:
		return "This record was deleted after the restore."
	case !carryMatches(cols, row, it.RestoredColumns, it.Restored, live):
		return "This record was changed after the restore. Bringing it back would replace that change."
	}
	if saved, unknown := carryNewerHeld(it, table, cols, row, live); len(saved) > 0 {
		return "Staff saved work in " + carryColumnWords(saved) + " after an update added " + carryThem(saved) + ". Bringing this record back would replace that work."
	} else if len(unknown) > 0 {
		return "An update added " + carryColumnWords(unknown) + " with a default Togavsu can't check, so staff may have saved work there. Bringing this record back would replace it."
	}
	return ""
}

// carryNewerHeld checks the live columns a bring-back writes that the restored row had
// no place for: columns an update added after the restore. Each held its default in
// every row the update found, so a live value other than that default is work staff
// saved since (saved), and a default that can't be read as a literal, such as now(),
// leaves no value to compare with (unknown). Either needs force. cols and row are the
// live row in carryLiveColumns order.
func carryNewerHeld(it CarryItem, table CarryLiveTable, cols, row []string, live map[string]bool) (saved, unknown []string) {
	if len(it.RestoredColumns) == 0 {
		return nil, nil
	}
	restored := carryIndex(it.RestoredColumns)
	for j, c := range cols {
		if _, ok := restored[c]; ok || !live[c] {
			continue
		}
		d, ok := table.Defaults[c]
		switch {
		case !ok || !d.known || j >= len(row):
			unknown = append(unknown, c)
		case !d.holds(row[j]):
			saved = append(saved, c)
		}
	}
	return saved, unknown
}

func carryThem(cols []string) string {
	if len(cols) == 1 {
		return "it"
	}
	return "them"
}

func carryColumnWords(cols []string) string {
	if len(cols) == 1 {
		return "column " + cols[0]
	}
	return "columns " + strings.Join(cols[:len(cols)-1], ", ") + " and " + cols[len(cols)-1]
}

func carryCount(counts *CarryCounts, status string) {
	switch status {
	case CarryPending:
		counts.Pending++
	case CarryApplied:
		counts.Applied++
	case CarryWaiting:
		counts.Waiting++
	case CarryConflict:
		counts.Conflict++
	case CarryLeftOut:
		counts.LeftOut++
	case CarryRefused:
		counts.Refused++
	}
}

func carryLatestJob(st CarryState) *CarryJob {
	if len(st.Jobs) == 0 {
		return nil
	}
	j := st.Jobs[len(st.Jobs)-1]
	return &j
}

func carrySummaryOf(m CarryMeta) CarrySummary {
	return CarrySummary{ID: m.ID, RestoreID: m.RestoreID, BackupID: m.BackupID, SafetyID: m.SafetyID,
		Source: m.Source, CreatedAt: m.CreatedAt, History: m.History}
}

// List returns every set, newest first. It reads only headers and states, so its counts
// split out only applied and left out; every other item counts as pending. Detail
// works out waiting, conflict and refused.
func (c *Carryover) List(ctx context.Context) ([]CarrySummary, error) {
	entries, err := c.Store.List()
	if err != nil {
		return nil, err
	}
	out := make([]CarrySummary, 0, len(entries))
	for _, e := range entries {
		s := carrySummaryOf(e.Meta)
		total := 0
		for _, n := range e.Meta.Ops {
			total += n
		}
		history := map[string]bool{}
		for _, k := range e.Meta.HistoryKeys {
			history[k] = true
		}
		for k, m := range e.State.Marks {
			if history[k] {
				continue
			}
			carryCount(&s.Counts, m.State)
		}
		s.Counts.Pending = max(total-s.Counts.Applied-s.Counts.LeftOut, 0)
		s.Job = carryLatestJob(e.State)
		out = append(out, s)
	}
	return out, nil
}

// Detail returns a set with each item's status.
func (c *Carryover) Detail(ctx context.Context, id string) (CarryDetail, error) {
	set, st, err := c.Store.Load(id)
	if err != nil {
		return CarryDetail{}, err
	}
	evals, err := c.evaluate(ctx, set, st)
	if err != nil {
		return CarryDetail{}, err
	}
	return carryDetailOf(set, st, evals), nil
}

func carryDetailOf(set CarrySet, st CarryState, evals []carryEval) CarryDetail {
	d := CarryDetail{CarrySummary: carrySummaryOf(carryMetaOf(set)), Items: []CarryItemView{}}
	hist := map[string]int{}
	for _, e := range evals {
		if e.item.History && !e.item.Mirror {
			if id := carryHistoryOf(e.item); id != "" {
				hist[id]++
			}
		}
	}
	need := carryNeeds(evals)
	ready := carryAllHistory(evals, need)
	for i := range evals {
		e := &evals[i]
		if e.item.History {
			if ready[e.item.Key] {
				d.HistoryReady++
			}
			continue
		}
		it := e.item
		seen := map[string]bool{it.Key: true}
		carryNoGoHistory([]*carryEval{e}, need, seen, nil, nil, true)
		carryCount(&d.Counts, e.status)
		d.Items = append(d.Items, CarryItemView{Key: it.Key, Table: it.Table, Kind: it.Kind, RecordID: it.RecordID,
			MatterID: it.MatterID, MatterFrom: it.MatterFrom, Op: it.Op, Fields: it.Fields,
			Needs:  carryNeedsMissing([]*carryEval{e}, need, seen),
			Status: e.status, Reason: e.reason, HistoryCount: hist[it.RecordID], Mark: e.mark})
	}
	d.Job = carryLatestJob(st)
	return d
}

// runningJob reports whether a job of the set is still running and holds any of keys
// (any key at all when keys is nil).
func carryRunning(st CarryState, keys map[string]bool) bool {
	for _, j := range st.Jobs {
		if j.Status != "running" {
			continue
		}
		if keys == nil {
			return true
		}
		for _, k := range j.Items {
			if keys[k] {
				return true
			}
		}
	}
	return false
}

// BringBack starts a job that writes the chosen items back. keys names items from the
// detail; all takes every item that is ready (pending, or in conflict with force) and
// was not left out. Waiting, refused and applied items are refused when named and
// skipped by all; a conflict needs force. History rows of the chosen records come with
// them (all: every history row still to write whose records aren't held, even when no
// listed item is ready, so a list of history rows alone still comes back), and so do
// the mirror rows of those records. skip names items all leaves alone, and history and
// mirror rows no bring-back takes; a skipped item's history and mirror rows stay too,
// named or all. The job runs on after this returns.
//
// Carry-over is admin-only, and an admin reaches every matter, so no matter limits
// what a bring-back writes.
func (c *Carryover) BringBack(ctx context.Context, id string, keys, skip []string, all, force bool, by string) (CarryJob, error) {
	return c.bringBackKeyed(ctx, id, keys, skip, all, force, by, "")
}

var errCarryKeyConflict = errors.New("this Idempotency-Key was used with a different bring-back request")

func (c *Carryover) bringBackKeyed(ctx context.Context, id string, keys, skip []string, all, force bool, by, key string) (CarryJob, error) {
	var request, body string
	if key != "" {
		if len(key) > domain.IdempotencyKeyMaxChars {
			return CarryJob{}, fmt.Errorf("Idempotency-Key is too long: %w", ErrBadRequest)
		}
		scope, err := json.Marshal([2]string{by, key})
		if err != nil {
			return CarryJob{}, err
		}
		raw, err := json.Marshal(struct {
			Items, Skip []string
			All, Force  bool
		}{keys, skip, all, force})
		if err != nil {
			return CarryJob{}, err
		}
		request = fmt.Sprintf("%x", sha256.Sum256(scope))
		body = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	replay := func() (CarryJob, error) {
		if request == "" {
			return CarryJob{}, nil
		}
		st, err := c.Store.State(id)
		if err != nil {
			return CarryJob{}, err
		}
		for _, job := range st.Jobs {
			if job.Request != request {
				continue
			}
			if job.RequestBody != body {
				return CarryJob{}, errCarryKeyConflict
			}
			return job, nil
		}
		return CarryJob{}, nil
	}
	if job, err := replay(); job.ID != "" || err != nil {
		return job, err
	}
	if c.shutting.Load() {
		return CarryJob{}, ErrShuttingDown
	}
	if !all && len(keys) == 0 {
		return CarryJob{}, fmt.Errorf("name the items to bring back, or ask for all: %w", ErrBadRequest)
	}
	// The gate is taken before the statuses are read, so a job that finishes in the
	// meantime can't leave this one working from stale marks.
	release, ok := c.Gate.Try()
	if !ok {
		return CarryJob{}, ErrBusy
	}
	// A request could have been accepted after the first lookup.
	if job, err := replay(); job.ID != "" || err != nil {
		release()
		return job, err
	}
	if c.Unresolved != nil {
		if err := c.Unresolved(); err != nil {
			release()
			return CarryJob{}, err
		}
	}
	if err := c.settle(ctx, id); err != nil {
		release()
		return CarryJob{}, err
	}
	job, err := c.bringBack(ctx, id, keys, skip, all, force, by, request, body, release)
	if err != nil {
		release()
	}
	return job, err
}

func (c *Carryover) bringBack(ctx context.Context, id string, keys, skip []string, all, force bool, by, request, body string, release func()) (CarryJob, error) {
	set, st, err := c.Store.Load(id)
	if err != nil {
		return CarryJob{}, err
	}
	evals, err := c.evaluate(ctx, set, st)
	if err != nil {
		return CarryJob{}, err
	}
	byKey := map[string]*carryEval{}
	for i := range evals {
		byKey[evals[i].item.Key] = &evals[i]
	}
	ready := func(e *carryEval) bool { return carryReady(e, force) }
	// skip names items and history or mirror rows. A skipped item's record keeps its
	// history and mirror rows out of the job too, named or all.
	skipped := map[string]bool{}
	skippedRecords := map[string]bool{}
	for _, k := range skip {
		if e, ok := byKey[k]; ok {
			skipped[k] = true
			if !e.item.History {
				skippedRecords[e.item.RecordID] = true
			}
		}
	}
	var chosen []*carryEval
	seen := map[string]bool{}
	if all {
		chosen = carryAllItems(evals, skipped, force, seen)
	} else {
		var refused []string
		for _, k := range keys {
			e, ok := byKey[k]
			if !ok || e.item.History {
				return CarryJob{}, fmt.Errorf("item %q is not in this carry-over: %w", k, ErrBadRequest)
			}
			if seen[k] {
				continue
			}
			if !ready(e) {
				refused = append(refused, k)
				continue
			}
			chosen = append(chosen, e)
			seen[k] = true
		}
		if len(refused) > 0 {
			return CarryJob{}, &CarryRefusal{Message: "Some of these items can't be brought back now: they were brought back already, they wait for an update, their table only takes new rows, or someone changed them after the restore (bring those back with force).", Items: refused}
		}
	}
	if !all {
		// A named version or rendition brings the rows that point back to it, such as
		// where its bytes are stored, in the same job (carryover_companions.go).
		chosen = carryWithCompanions(chosen, evals, seen, skipped, ready)
	}
	need := carryNeeds(evals)
	chosen = carryNoGoHistory(chosen, need, seen, skipped, skippedRecords, force)
	if all {
		chosen = carryWithNeeds(chosen, need, seen)
	} else if missing := carryNeedsMissing(chosen, need, seen); len(missing) > 0 {
		noGo := carryNoGoNeeds(evals)
		if slices.ContainsFunc(missing, func(key string) bool { return len(noGo[byKey[key]]) != 0 }) {
			return CarryJob{}, &CarryRefusal{Message: "A Conflict No-Go decision needs its matter, client login change, intake purge and sealed audit together. Choose the required listed records and clear any skips on required rows.", Items: missing}
		}
		return CarryJob{}, &CarryRefusal{Message: "These items need other saved work brought back with them, such as a file's new version or the record of where a version's contents are stored. Choose the items listed here too; one changed after the restore needs force, and one left out has to be taken back into the list first.", Items: missing}
	}
	chosen = append(chosen, carryHistoryWith(evals, chosen, need, seen, skipped, skippedRecords, all, force)...)
	records := make(map[carryRecordRef]bool)
	for _, item := range chosen {
		ref := carryRecordOf(item.item)
		changedMatter := ref.table == "core.practice_records" && ref.kind == "matter" && item.item.Op == CarryChanged
		if portableImportRecord(item.item) && (item.item.Op == CarryAdded || changedMatter) {
			records[ref] = true
		}
	}
	fileMatterSources := carryFileMatterSources(evals, records)
	for _, item := range evals {
		if !portableImportReservation(item.item.Table) {
			continue
		}
		owner, _ := carryImportOwner(item.item)
		needed := records[owner] || (item.item.Table == "core.mycase_matter_mapping" && fileMatterSources[carryMappingDestination(item.item)])
		if needed && item.status != CarryApplied && !seen[item.item.Key] {
			return CarryJob{}, &CarryRefusal{
				Message: "An imported record and its import receipt must be brought back together.",
				Items:   []string{item.item.Key},
			}
		}
	}

	// History and mirror rows start a job on their own: a download of a file that didn't
	// change leaves only an audit row and a timeline event, and Bring back all writes
	// them.
	if len(chosen) == 0 {
		return CarryJob{}, &CarryRefusal{Message: "Nothing in this carry-over is ready to bring back."}
	}
	if carryRunning(st, seen) {
		return CarryJob{}, ErrBusy
	}
	jobID, err := newBackupID(c.now())
	if err != nil {
		return CarryJob{}, err
	}
	job := CarryJob{ID: "job-" + jobID, SetID: id, Status: "running", Force: force, By: by, Started: c.now().UTC(), Request: request, RequestBody: body}
	items := make([]CarryItem, len(chosen))
	forced := map[string]carryLive{}
	for i, e := range chosen {
		items[i] = e.item
		job.Items = append(job.Items, e.item.Key)
		if e.base == CarryConflict {
			forced[e.item.Key] = carryLive{row: e.live, found: e.found}
		}
	}
	if err := c.Store.PutJob(id, job); err != nil {
		return CarryJob{}, err
	}
	c.active.Add(1)
	go c.run(job, items, forced, release)
	return job, nil
}

// carryReady reports whether a bring-back takes the item as it is: not brought back yet,
// and pending, or in conflict when the admin asked for force.
func carryReady(e *carryEval, force bool) bool {
	return e.status != CarryApplied && (e.base == CarryPending || (force && e.base == CarryConflict))
}

// carryAllItems is the listed items a bring-back of everything starts from: every ready
// item that is neither skipped nor left out. seen gets their keys. The caller then drops
// those held back for what they need (carryWithNeeds).
func carryAllItems(evals []carryEval, skipped map[string]bool, force bool, seen map[string]bool) []*carryEval {
	var chosen []*carryEval
	for i := range evals {
		e := &evals[i]
		if !e.item.History && !skipped[e.item.Key] && e.status != CarryLeftOut && carryReady(e, force) {
			chosen = append(chosen, e)
			seen[e.item.Key] = true
		}
	}
	return chosen
}

// carryHistoryWith returns the history and mirror rows still to write that come in a
// job whose listed items are chosen (seen holds their keys, and gets the rows' keys
// too). A row comes with a record the job writes, or with a bring-back of everything,
// unless a record it goes with stays held. It never comes when skip names it or a record
// it goes with. With all and no listed item ready, these rows are the whole job.
func carryHistoryWith(evals []carryEval, chosen []*carryEval, need map[*carryEval][]*carryEval, seen, skipped, skippedRecords map[string]bool, all, force bool) []*carryEval {
	records := map[string]bool{}
	selectedOwners := map[carryRecordRef]bool{}
	for _, e := range chosen {
		records[e.item.RecordID] = true
		if !e.item.History && portableImportRecord(e.item) {
			selectedOwners[carryRecordOf(e.item)] = true
		}
	}
	fileMatterSources := carryFileMatterSources(evals, selectedOwners)
	// held are the listed records that stay out of this job and were never brought
	// back: skipped, left out, waiting, refused, in conflict without force, or held back
	// for what they need. Their history and mirror rows stay out with them, so Bring
	// back all never writes the core.matters copy of a matter that was left out.
	held := map[string]bool{}
	heldOwners := map[carryRecordRef]bool{}
	for i := range evals {
		e := &evals[i]
		if !e.item.History && !seen[e.item.Key] && e.status != CarryApplied {
			held[e.item.RecordID] = true
		}
		if !e.item.History && portableImportRecord(e.item) && (skipped[e.item.Key] || (!seen[e.item.Key] && e.status != CarryApplied)) {
			heldOwners[carryRecordOf(e.item)] = true
		}
	}
	// A trust write's replay record goes with every row that write created
	// (carryover_idem.go); carryNeeds keeps those rows together, so it comes once, in
	// the job that writes them.
	covers, _ := carryIdemCovers(evals)
	var out []*carryEval
	for i := range evals {
		e := &evals[i]
		// Required No-Go history was considered with its bundle.
		if !e.item.History || seen[e.item.Key] || len(need[e]) != 0 {
			continue
		}
		// A mirror row changed after the restore only when its record was, so it comes
		// with force as its record does. A replay record whose key a client used again
		// after the restore is refused with its write, so force never brings it
		// (carryIdemCheck).
		if e.status != CarryPending && !(e.item.Mirror && force && e.status == CarryConflict) {
			continue
		}
		if skipped[e.item.Key] {
			continue
		}
		if owner, typed := carryImportOwner(e.item); typed {
			fileRequiresMapping := e.item.Table == "core.mycase_matter_mapping" && fileMatterSources[carryMappingDestination(e.item)]
			if owner.id != "" && (selectedOwners[owner] || (all && !heldOwners[owner]) || (fileRequiresMapping && !heldOwners[owner])) {
				out = append(out, e)
				seen[e.item.Key] = true
			}
			continue
		}
		// A row skip names stays out, and so does every row of a skipped item's record,
		// whether that record is listed or not.
		of := carryHistoryRecords(e, covers)
		if slices.ContainsFunc(of, func(r string) bool { return skippedRecords[r] }) {
			continue
		}
		if carryHistoryComes(of, records, held, all) {
			out = append(out, e)
			seen[e.item.Key] = true
		}
	}
	return out
}

// carryAllHistory is, by key, the history and mirror rows a bring-back of everything
// writes now with nothing skipped and without force. The detail counts them
// (history_ready), so the core can offer Bring back all for a list that holds only
// history rows.
func carryAllHistory(evals []carryEval, need map[*carryEval][]*carryEval) map[string]bool {
	seen := map[string]bool{}
	chosen := carryAllItems(evals, nil, false, seen)
	chosen = carryNoGoHistory(chosen, need, seen, nil, nil, false)
	chosen = carryWithNeeds(chosen, need, seen)
	out := map[string]bool{}
	for _, e := range chosen {
		if e.item.History {
			out[e.item.Key] = true
		}
	}
	for _, e := range carryHistoryWith(evals, chosen, need, seen, nil, nil, true, false) {
		out[e.item.Key] = true
	}
	return out
}

// carryNeeds maps each listed item to the items it can't come back without: rows added
// after the backup that its saved row points at. A column whose name ends in _id, or a
// field of its JSON document whose name ends in ID or _id, that holds the record id of
// an added item is such a pointer (a file's current_version_id and its new version, a
// time entry's MatterID and its new matter). A foreign key would refuse the write;
// current_version_id has none, so without this a file could come back pointing at a
// version that isn't there. A file version or rendition also needs the added or changed
// rows that point back to it, where its bytes are stored and its quarantine marks
// (carryCompanions), so it never comes back without them. A trust ledger entry needs
// its details even when the post had no idempotency key. When a replay record exists,
// carryIdemNeeds also groups any other rows the write created.
func carryNeeds(evals []carryEval) map[*carryEval][]*carryEval {
	added := map[string][]*carryEval{}
	for i := range evals {
		e := &evals[i]
		if !e.item.History && e.item.Op == CarryAdded && e.item.RecordID != "" {
			added[e.item.RecordID] = append(added[e.item.RecordID], e)
		}
	}
	out := carryCompanions(evals)
	for e, rows := range carryNoGoNeeds(evals) {
		out[e] = append(out[e], rows...)
	}
	// A location row comes back only with the version or rendition it places.
	carryLocationNeeds(evals, out)
	carryIdemNeeds(evals, out)
	carryPaymentNeeds(evals, out)
	if len(added) == 0 {
		return out
	}
	importedContacts := map[string]bool{}
	for _, e := range evals {
		if portableContactReceipt(e.item.Table) && e.item.Op != CarryDeleted {
			importedContacts[carryHistoryOf(e.item)] = true
		}
	}
	for i := range evals {
		e := &evals[i]
		if e.item.History || e.item.Op == CarryDeleted {
			continue
		}
		ledgerID := ""
		if e.item.Table == "core.trust_ledger_details" {
			ledgerID = carryRowVal(e.item.SavedColumns, e.item.Saved)("ledger_id")
		}
		for _, v := range carryPointers(e.item) {
			for _, d := range added[v] {
				if d != e && !slices.Contains(out[e], d) {
					out[e] = append(out[e], d)
				}
				if v == ledgerID && d.item.Table == "core.trust_ledger" && !slices.Contains(out[d], e) {
					out[d] = append(out[d], e)
				}
			}
		}
		contactID := carryContactDetailOf(e.item)
		for _, contact := range added[contactID] {
			if contact.item.Table != "core.practice_records" || contact.item.Kind != "contact" {
				continue
			}
			if !slices.Contains(out[e], contact) {
				out[e] = append(out[e], contact)
			}
			if importedContacts[contactID] {
				out[contact] = append(out[contact], e)
			}
		}
	}
	for i := range evals {
		it := evals[i].item
		if it.Table != "core.portable_contact_duplicate" || it.Op != CarryAdded {
			continue
		}
		original := carryRowVal(it.SavedColumns, it.Saved)("original_contact_id")
		for _, copyContact := range added[carryHistoryOf(it)] {
			if copyContact.item.Table != "core.practice_records" || copyContact.item.Kind != "contact" {
				continue
			}
			for _, originalContact := range added[original] {
				if originalContact.item.Table == "core.practice_records" && originalContact.item.Kind == "contact" &&
					copyContact != originalContact && !slices.Contains(out[copyContact], originalContact) {
					out[copyContact] = append(out[copyContact], originalContact)
				}
			}
		}
	}
	// A receipt can refer to earlier versions and to the matter where the
	// file was originally imported, even if the file has since moved.
	files := make(map[string]*carryEval)
	for i := range evals {
		e := &evals[i]
		if !e.item.History && e.item.Table == "core.files" && e.item.Op != CarryDeleted {
			files[e.item.RecordID] = e
		}
	}
	for i := range evals {
		it := evals[i].item
		if it.Op == CarryDeleted || (it.Table != "core.portable_document_provenance" && it.Table != "core.portable_document_version_provenance") {
			continue
		}
		values := carryRowVal(it.SavedColumns, it.Saved)
		file := files[values("file_id")]
		if file == nil {
			continue
		}
		for _, key := range []struct{ column, table, kind string }{
			{"version_id", "core.file_versions", ""}, {"matter_id", "core.practice_records", "matter"}, {"created_by", "core.users", ""},
		} {
			for _, parent := range added[values(key.column)] {
				if parent.item.Table == key.table && (key.kind == "" || parent.item.Kind == key.kind) && !slices.Contains(out[file], parent) {
					out[file] = append(out[file], parent)
				}
			}
		}
	}
	return out
}

// The provenance records the original matter even if the file has moved.
// MyCase file provenance uses the digest of the mapping table's dataset label.
type carryMappingTarget struct{ dataset, matter string }

const carryMyCaseSourceSystem = "mycase"

func carryMyCaseDatasetDigest(dataset string) string {
	sum := sha256.Sum256([]byte(dataset))
	return hex.EncodeToString(sum[:])
}

func carryMappingDestination(it CarryItem) carryMappingTarget {
	columns, row := it.SavedColumns, it.Saved
	if it.Op == CarryDeleted {
		columns, row = it.RestoredColumns, it.Restored
	}
	values := carryRowVal(columns, row)
	return carryMappingTarget{dataset: carryMyCaseDatasetDigest(values("dataset_id")), matter: values("matter_id")}
}

func carryFileMatterSources(evals []carryEval, selected map[carryRecordRef]bool) map[carryMappingTarget]bool {
	targets := make(map[carryMappingTarget]bool)
	for _, e := range evals {
		it := e.item
		if it.Table != "core.portable_document_provenance" || it.Op == CarryDeleted {
			continue
		}
		owner, _ := carryImportOwner(it)
		if !selected[owner] {
			continue
		}
		values := carryRowVal(it.SavedColumns, it.Saved)
		if values("source_system") != carryMyCaseSourceSystem {
			continue
		}
		dataset, matter := values("dataset_id"), values("matter_id")
		if dataset == "" || matter == "" {
			continue
		}
		targets[carryMappingTarget{dataset: dataset, matter: matter}] = true
	}
	return targets
}

func carryContactDetailOf(it CarryItem) string {
	if it.Table != "core.practice_records" {
		return ""
	}
	switch it.Kind {
	case "email", "phone", "address", "tag":
	default:
		return ""
	}
	var detail struct{ ContactID string }
	cols, row := it.SavedColumns, it.Saved
	if it.Op == CarryDeleted {
		cols, row = it.RestoredColumns, it.Restored
	}
	body := carryRowVal(cols, row)("body")
	if json.Unmarshal([]byte(body), &detail) != nil {
		return ""
	}
	return detail.ContactID
}

// carryPaymentNeeds keeps a flat-fee application or invoice transfer with its trust debit.
// It also groups payments with their changed invoice so its aggregate agrees with
// the payment history even when the billing writes supplied no idempotency key.
func carryPaymentNeeds(evals []carryEval, need map[*carryEval][]*carryEval) {
	byEntry := map[string][]*carryEval{}
	byInvoice := map[string][]*carryEval{}
	bundleEntry := map[string]bool{}
	bundleInvoice := map[string]bool{}
	feeMatterEntries := map[string][]string{}
	syncedMatterPayments := map[string][]*carryEval{}
	paymentInvoice := map[*carryEval]string{}
	for i := range evals {
		e := &evals[i]
		it := e.item
		if it.History || it.Op == CarryDeleted {
			continue
		}
		val := carryRowVal(it.SavedColumns, it.Saved)
		switch it.Table {
		case "core.trust_ledger":
			byEntry[it.RecordID] = append(byEntry[it.RecordID], e)
		case "core.trust_ledger_details":
			id := val("ledger_id")
			byEntry[id] = append(byEntry[id], e)
		case "core.trust_flat_fee_applications":
			id := val("trust_entry_id")
			if id != "" && id != CarryNull {
				bundleEntry[id] = true
				if matter := val("matter_id"); matter != "" {
					feeMatterEntries[matter] = append(feeMatterEntries[matter], id)
				}
				byEntry[id] = append(byEntry[id], e)
			}
		case "core.billing_records":
			switch it.Kind {
			case "payment":
				entry := carryBodyPath(val, "TrustEntryID")
				if entry == "" {
					entry = carryBodyPath(val, "trust_entry_id")
				}
				invoice := carryBodyPath(val, "InvoiceID")
				if invoice == "" {
					invoice = carryBodyPath(val, "invoice_id")
				}
				// Trust-page credits represent an aggregate by matter, not a
				// particular trust entry. Group the changed applications for the
				// same matter rather than guessing which debit funded a credit.
				var flags struct {
					TrustSynced bool `json:"trust_synced"`
				}
				if json.Unmarshal([]byte(val("body")), &flags) == nil && flags.TrustSynced {
					if matter := carryRowMatter(it.Table, val, it.RecordID); matter != "" {
						syncedMatterPayments[matter] = append(syncedMatterPayments[matter], e)
					}
				}
				if entry != "" {
					byEntry[entry] = append(byEntry[entry], e)
					if invoice != "" {
						bundleEntry[entry] = true
						bundleInvoice[invoice] = true
					}
				}
				if invoice != "" {
					byInvoice[invoice] = append(byInvoice[invoice], e)
					paymentInvoice[e] = invoice
				}
			case "invoice":
				byInvoice[it.RecordID] = append(byInvoice[it.RecordID], e)
				if it.Op == CarryChanged {
					bundleInvoice[it.RecordID] = true
				}
			}
		}
	}
	group := func(rows []*carryEval) {
		for _, e := range rows {
			for _, d := range rows {
				if d != e && !slices.Contains(need[e], d) {
					need[e] = append(need[e], d)
				}
			}
		}
	}
	for id := range bundleEntry {
		group(byEntry[id])
	}
	for matter, payments := range syncedMatterPayments {
		rows := append([]*carryEval(nil), payments...)
		for _, entry := range feeMatterEntries[matter] {
			rows = append(rows, byEntry[entry]...)
		}
		group(rows)
		for _, payment := range payments {
			if invoice := paymentInvoice[payment]; invoice != "" {
				bundleInvoice[invoice] = true
			}
		}
	}
	for id := range bundleInvoice {
		group(byInvoice[id])
	}
}

// carryPointers returns the values of an item's saved row that point at other records.
func carryPointers(it CarryItem) []string {
	var out []string
	for i, col := range it.SavedColumns {
		if i >= len(it.Saved) {
			break
		}
		v := it.Saved[i]
		if v == "" || v == CarryNull {
			continue
		}
		switch col {
		case "body", "data", "doc", "document", "payload":
			if !strings.HasPrefix(strings.TrimSpace(v), "{") {
				continue
			}
			var doc map[string]json.RawMessage
			if json.Unmarshal([]byte(v), &doc) != nil {
				continue
			}
			for k, raw := range doc {
				if k == "ID" || !(strings.HasSuffix(k, "ID") || strings.HasSuffix(k, "_id")) {
					continue
				}
				var s string
				if json.Unmarshal(raw, &s) == nil && s != "" {
					out = append(out, s)
				}
			}
		default:
			if strings.HasSuffix(col, "_id") {
				out = append(out, v)
			}
		}
	}
	return out
}

// carryNeedsMissing lists, for a named bring-back, the keys of the items the chosen ones need
// that are neither chosen nor brought back already, following needs of needs.
func carryNeedsMissing(chosen []*carryEval, need map[*carryEval][]*carryEval, seen map[string]bool) []string {
	var missing []string
	listed := map[string]bool{}
	queue := append([]*carryEval(nil), chosen...)
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		for _, d := range need[e] {
			k := d.item.Key
			if seen[k] || listed[k] || d.status == CarryApplied {
				continue
			}
			listed[k] = true
			missing = append(missing, k)
			queue = append(queue, d)
		}
	}
	sort.Strings(missing)
	return missing
}

// carryWithNeeds keeps, for a bring-back of everything, only the chosen items whose
// needs are chosen too or brought back already. The others stay in the list for later.
func carryWithNeeds(chosen []*carryEval, need map[*carryEval][]*carryEval, seen map[string]bool) []*carryEval {
	for {
		var kept []*carryEval
		for _, e := range chosen {
			ok := true
			for _, d := range need[e] {
				if !seen[d.item.Key] && d.status != CarryApplied {
					ok = false
					break
				}
			}
			if ok {
				kept = append(kept, e)
			} else {
				delete(seen, e.item.Key)
			}
		}
		if len(kept) == len(chosen) {
			return kept
		}
		chosen = kept
	}
}

// carryLive is the live row a forced item replaces, as read when it was chosen.
type carryLive struct {
	row   []string
	found bool
}

// run stops every running core, checks the items again, writes them in one
// transaction, and starts the cores again so they load the rows they keep in memory. It
// holds the gate throughout. forced holds the items the admin chose to bring back over
// a change made after the restore, with the live row each replaces; every item must
// still read as it did when the admin chose it, since staff could save in the moment
// before the cores stopped.
func (c *Carryover) run(job CarryJob, items []CarryItem, forced map[string]carryLive, release func()) {
	defer c.active.Done()
	defer release()
	ctx := context.Background()
	put := func() error {
		err := c.Store.PutJob(job.SetID, job)
		if err != nil {
			c.log().Warn("carry-over: job state not saved", "carryover", job.SetID, "job", job.ID, "error", Scrub(err.Error()))
		}
		return err
	}
	// held is why the write couldn't be settled, when it couldn't: the cores then stay
	// stopped and the logins off until it is (carryover_settle.go).
	var stopErr, checkErr, applyErr, markErr, held error
	unconfirmed, wrote := false, false
	// The stored bytes of the files it writes are checked, and put back from a backup
	// when missing, while the core still runs (carryover_bytes.go).
	storage := make(map[string]carryStorageCheck)
	checkErr = c.carryBytesReady(ctx, job.SetID, items, storage)
	if checkErr == nil {
		// A write of module records needs the database setting for its prepared
		// transactions and a way to sign in as each module; both are checked before any
		// core stops.
		checkErr = c.DB.WriteReady(ctx, items, forced)
	}
	var cores []ContainerInfo
	if checkErr == nil && c.Runtime != nil {
		list, err := c.Runtime.ListAllCores(ctx)
		if err != nil {
			stopErr = err
		}
		for _, core := range list {
			stop, reject := writerQuiescence(core)
			if reject && stopErr == nil {
				stopErr = fmt.Errorf("core %s is %q", core.ID, core.State)
			}
			if stop {
				cores = append(cores, core)
				job.Stopped = append(job.Stopped, core.ID)
			}
		}
	}
	if stopErr != nil {
		job.Stopped = nil
	} else if checkErr == nil {
		// The ids are saved before any stop, so a supervisor that restarts mid-job
		// starts them again. Without that record nothing is stopped.
		if err := put(); err != nil {
			stopErr = fmt.Errorf("Togavsu couldn't save which cores it was about to stop: %w", err)
			job.Stopped = nil
			cores = nil
		}
		for _, core := range cores {
			if err := c.Runtime.Stop(ctx, core.ID); err != nil {
				stopErr = fmt.Errorf("stop %s: %w", core.ID, err)
				break
			}
			info, err := c.Runtime.Inspect(ctx, core.ID)
			if err != nil {
				stopErr = fmt.Errorf("inspect %s: %w", core.ID, err)
				break
			}
			if info.Running || info.State == "running" {
				stopErr = fmt.Errorf("core %s is still running", core.ID)
				break
			}
		}
	}
	if stopErr == nil && checkErr == nil {
		// A module keeps running while the cores are stopped, so its database login is
		// turned off and its sessions ended before the recheck: nothing it does can then
		// move a record between the recheck and the write.
		checkErr = c.cutLogins(ctx, &job, put)
	}
	if stopErr == nil && checkErr == nil {
		// The module logins are off now: a read of a module's records signs in as the
		// module for that read alone (carryHooks).
		checkCtx, cancel := context.WithTimeout(ctx, domain.CarryoverRecheckLimit)
		checkErr = c.recheck(c.hooked(checkCtx, &job, put), items, forced)
		cancel()
	}
	if stopErr == nil && checkErr == nil {
		writeCtx, cancel := context.WithTimeout(ctx, domain.CarryoverWriteLimit)
		writeCtx = context.WithValue(writeCtx, carryStorageKey{}, storage)
		applyErr = c.DB.Apply(c.hooked(writeCtx, &job, put), job.ID, carryUnwritten(job, items), forced)
		// A module mid-transaction on a table the write needs fails the lock at once;
		// the write is tried again after a short pause, then the job fails with nothing
		// more written and the cores start again. A write in steps tries again only the
		// items no committed step wrote.
		for try := 1; errors.Is(applyErr, ErrCarryLockBusy) && job.Write == nil && writeCtx.Err() == nil && try < carryLockTries; try++ {
			c.sleep(carryLockPause)
			applyErr = c.DB.Apply(c.hooked(writeCtx, &job, put), job.ID, carryUnwritten(job, items), forced)
		}
		cancel()
		// Every write is settled before a login goes back on or a core starts
		// (carryover_settle.go): the sessions of the write still in the database are
		// ended, a step cut off after its sessions prepared is committed or rolled back as
		// it was saved, and the commit record, which the write saves last, is read. So an
		// error the connection gave after a commit is settled by that record too.
		done, oerr := c.outcome(ctx, &job)
		switch {
		case oerr != nil:
			held = oerr
			unconfirmed = applyErr != nil
		case applyErr != nil && done:
			applyErr = nil
		}
		if applyErr == nil {
			job.Applied = len(items)
			wrote = true
		} else if !unconfirmed {
			job.Applied = len(job.Written)
		}
	}
	job.Finished = c.now().UTC()
	switch {
	case stopErr != nil:
		job.Status = "failed"
		job.Error = "Togavsu couldn't stop the core, so nothing was written. Cause: " + Scrub(stopErr.Error())
	case errors.Is(checkErr, ErrCarryRestartNeeded):
		job.Status = "failed"
		job.Error = ErrCarryRestartNeeded.Error()
	case checkErr != nil:
		job.Status = "failed"
		job.Error = "Nothing was written. " + Scrub(checkErr.Error())
	case unconfirmed:
		job.Status = "running"
		job.Unconfirmed = true
		job.Error = "Togavsu lost touch with the database while writing and couldn't yet check whether the records went in. The core stays stopped until it can. It keeps checking until the database answers, and checks again before the next change to this list. Cause: " + Scrub(applyErr.Error())
	case applyErr != nil && len(job.Written) > 0:
		job.Status = "failed"
		job.Error = carryPartialMsg(job) + " Cause: " + Scrub(applyErr.Error())
	case applyErr != nil:
		job.Status = "failed"
		job.Error = "Nothing was written. Cause: " + Scrub(applyErr.Error())
	default:
		job.Status = "completed"
	}
	// The cores are owed from here until they are healthy: the mark is saved with the
	// outcome, before any login goes back on or any core starts, so a supervisor cut off
	// in between starts them.
	job.Restart = len(job.Stopped) > 0
	if held != nil {
		// The write isn't settled: the logins stay off and the cores stay stopped, and
		// the scheduled retry settles it once the database answers (tendJob).
		if !unconfirmed {
			job.Error = carryWithLine(job.Error, carryHeldMsg+Scrub(held.Error()))
		}
		c.holdCores(&job, held)
	}
	markErr = c.recordRun(&job, wrote, unconfirmed, put)
	var loginErr, startErr error
	if held == nil {
		// The logins go back on before the cores start, so the modules the cores call
		// can reach the database again by then.
		loginErr = c.restoreLogins(ctx, &job, nil)
		if loginErr == nil {
			startErr = c.startJobCores(ctx, &job)
		}
		var heldStart *carryHeldError
		switch {
		case errors.As(startErr, &heldStart):
			job.Error = carryWithLine(job.Error, carryHeldMsg+Scrub(heldStart.cause.Error()))
			c.holdCores(&job, heldStart.cause)
		case startErr != nil:
			job.Error = carryWithLine(job.Error, "The core didn't come back healthy. Togavsu keeps trying to start it. Cause: "+Scrub(startErr.Error()))
			c.restarts.Store(true)
		case loginErr == nil:
			job.Restart = false
		}
		if loginErr != nil {
			// The list stays on the job; the supervisor keeps trying, as it does for
			// Restart.
			job.Error = carryWithLine(job.Error, carryLoginsMsg+Scrub(loginErr.Error()))
		}
		_ = put()
	}
	switch {
	case unconfirmed || (held != nil && job.Status == "completed"):
		// holdCores told the admin.
	case job.Status == "failed":
		c.notify("Bringing back saved work failed", "Togavsu tried to bring back "+countPhrase(len(items), "record", "records")+" from carry-over "+job.SetID+". "+job.Error)
	case startErr != nil || markErr != nil || loginErr != nil || held != nil:
		c.notify("Saved work is back, but needs attention", "Togavsu brought back "+countPhrase(len(items), "record", "records")+" from carry-over "+job.SetID+". "+job.Error)
	}
}

// recordRun saves the outcome run reached, before any login goes back on or any core
// starts. A job that wrote its items, or some of them in steps, saves its marks with it
// in one write (FinishJob). When that fails, the job is kept unconfirmed so the commit
// record settles it before the list changes again; if even that can't be saved, the job
// still reads as running and the next supervisor start settles it from the same record.
// It returns the error of that one write.
func (c *Carryover) recordRun(job *CarryJob, wrote, unconfirmed bool, put func() error) error {
	if !wrote && (len(job.Written) == 0 || unconfirmed) {
		_ = put()
		return nil
	}
	markErr := c.Store.FinishJob(job.SetID, *job, wrote)
	if markErr == nil {
		return nil
	}
	c.log().Warn("carry-over: job state not saved", "carryover", job.SetID, "job", job.ID, "error", Scrub(markErr.Error()))
	job.Status, job.Unconfirmed, job.Applied = "running", true, 0
	what := "The records were written"
	if !wrote {
		what = "Some of the records were written"
	}
	job.Error = strings.TrimSpace(what + ", but Togavsu couldn't record that on the Backups tab yet. It keeps trying, and records it before the next change to this list. Cause: " + Scrub(markErr.Error()) + " " + job.Error)
	c.restarts.Store(true)
	_ = put()
	return markErr
}

// committed reads the job's commit record, trying again after a pause when the read
// fails or the write's session is still open (ErrCarryWriteOpen), since the connection
// that lost the write's answer may still be ending. It never reads "not written" while
// that session is open; an error leaves the job unconfirmed.
func (c *Carryover) committed(ctx context.Context, job string) (bool, error) {
	var err error
	for try := range carryCommitReads {
		if try > 0 {
			// The write's session may still be ending, or the connection recovering.
			c.sleep(carryLockPause)
		}
		var done bool
		if done, err = c.DB.Committed(ctx, job); err == nil {
			return done, nil
		}
	}
	return false, err
}

// hooked is ctx with the hooks a write in steps records its steps through: the logins
// the job turned off, the number of its next step, and a save that keeps the step on job
// and writes the job's state with put. A committed step moves its items to Written.
func (c *Carryover) hooked(ctx context.Context, job *CarryJob, put func() error) context.Context {
	return carryWithHooks(ctx, carryHooks{
		locked: append([]string(nil), job.LockedRoles...),
		next:   job.Waves + 1,
		save: func(w *CarryWrite) error {
			switch {
			case w == nil:
				job.Write = nil
			case w.Phase == carryPhaseCommitted:
				job.Written = append(job.Written, w.Items...)
				job.Waves = w.Wave
				job.Write = nil
			default:
				cp := *w
				cp.Gids = append([]string(nil), w.Gids...)
				cp.Items = append([]string(nil), w.Items...)
				job.Write = &cp
				job.Staged = true
			}
			return put()
		},
	})
}

// carryUnwritten are the items not yet written by a step of job.
func carryUnwritten(job CarryJob, items []CarryItem) []CarryItem {
	if len(job.Written) == 0 {
		return items
	}
	done := map[string]bool{}
	for _, k := range job.Written {
		done[k] = true
	}
	var out []CarryItem
	for _, it := range items {
		if !done[it.Key] {
			out = append(out, it)
		}
	}
	return out
}

// outcome settles job's write and reports whether every item is written. It first ends
// every session of the write still in the database (CarryDB.EndWrite): the caller has
// the write's psql back, or the supervisor restarted, so nothing more comes through them.
// Then it settles the step a job in steps was on (settleStep): what that step prepared is
// committed when it was saved as committing, else rolled back, and the step counts as
// written when its record is there. A job in one session has anything it prepared rolled
// back the same way (it never prepares) and is settled by its commit record (committed).
// An error leaves the write unsettled: the cores stay stopped (carryover_settle.go).
func (c *Carryover) outcome(ctx context.Context, job *CarryJob) (bool, error) {
	if err := c.DB.EndWrite(ctx, job.ID); err != nil {
		return false, err
	}
	if err := c.settleStep(ctx, job); err != nil {
		return false, err
	}
	if !job.Staged {
		return c.committed(ctx, job.ID)
	}
	return carryAllWritten(*job), nil
}

// carryAllWritten reports whether every item of job is in Written.
func carryAllWritten(job CarryJob) bool {
	done := map[string]bool{}
	for _, k := range job.Written {
		done[k] = true
	}
	for _, k := range job.Items {
		if !done[k] {
			return false
		}
	}
	return true
}

// settleStep settles the step a job in steps was on: the transactions it prepared are
// committed when the step was saved as committing and rolled back otherwise, once no
// session of the job is left; then the step's record says whether it committed. A job
// with no step on record still has any transaction it prepared rolled back, since none
// was ever cleared to commit. It tries as committed does, and an error leaves the step on
// the job for the next try.
func (c *Carryover) settleStep(ctx context.Context, job *CarryJob) error {
	var commit []string
	if job.Write != nil {
		switch job.Write.Phase {
		case CarryPhasePreparing:
		case CarryPhaseCommitting:
			if len(job.Write.Gids) == 0 {
				return errors.New("carry-over: the commit decision has no participants")
			}
			// Even a decision read from disk may be the result of a rename
			// whose directory sync failed. Re-save it before the first commit.
			if err := c.Store.PutJob(job.SetID, *job); err != nil {
				return fmt.Errorf("carry-over: persist the step's commit decision before recovery: %w", err)
			}
			commit = job.Write.Gids
		default:
			return fmt.Errorf("carry-over: unknown step phase %q", job.Write.Phase)
		}
	}
	var err error
	for try := range carryCommitReads {
		if try > 0 {
			c.sleep(carryLockPause)
		}
		if err = c.DB.EndPrepared(ctx, job.ID, commit); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	if job.Write == nil {
		return nil
	}
	done, err := c.committed(ctx, carryWaveRecord(job.ID, job.Write.Wave))
	if err != nil {
		return err
	}
	if done {
		job.Written = append(job.Written, job.Write.Items...)
		job.Waves = job.Write.Wave
	}
	job.Write = nil
	return nil
}

// carryPartialMsg is the error of a job in steps that wrote some of its items and then
// stopped.
func carryPartialMsg(job CarryJob) string {
	n, m := len(job.Written), len(job.Items)
	return fmt.Sprintf("Togavsu brought back %d of the %d records, in steps, and then stopped. The other %d weren't written and are still on the list. Bring them back again.", n, m, m-n)
}

func (c *Carryover) sleep(d time.Duration) {
	if c.pause != nil {
		c.pause(d)
		return
	}
	time.Sleep(d)
}

// carryLockTries is how many times a write that found its tables in use is tried, and
// carryLockPause the wait between tries.
const (
	carryLockTries = 5
	carryLockPause = 2 * time.Second
)

// carryCommitReads is how many times a lost write's commit record is read before the
// job is left unconfirmed.
const carryCommitReads = 3

// settle finishes the unconfirmed jobs of a set from their commit records. The caller
// holds the gate. A job whose write still can't be settled stays unconfirmed, and the
// request waits: ErrBusy, as for a running job. Once a job's outcome is recorded its
// logins go back on; a core such a job left down is started by the scheduled retry, not
// by the request (tendJob).
func (c *Carryover) settle(ctx context.Context, id string) error {
	st, err := c.Store.State(id)
	if err != nil {
		return err
	}
	for _, job := range st.Jobs {
		if job.Status == "running" && job.Unconfirmed {
			if err := c.settleJob(ctx, &job); err != nil {
				return err
			}
			// The write is settled: the logins go back on now. A list that still can't
			// stays on the job for the scheduled retry.
			if lerr := c.restoreLogins(ctx, &job, c.jobSaver(&job)); lerr != nil {
				job.Error = carryWithLine(job.Error, carryLoginsMsg+Scrub(lerr.Error()))
				_ = c.jobSaver(&job)()
			}
		}
	}
	return nil
}

// settleJob settles an unconfirmed job's write (outcome) and records how the job ended,
// from its commit record, on job and in the state file. It starts no core and turns on
// no login: a job that still has a core down keeps its Restart mark, and one with
// logins still off keeps its LockedRoles, and the caller or the scheduled retry goes on
// with them once the outcome is recorded (tendJob). When the write can't be settled yet
// it returns ErrBusy, and the job stays unconfirmed, its cores stopped, for the next try.
func (c *Carryover) settleJob(ctx context.Context, job *CarryJob) error {
	done, err := c.outcome(ctx, job)
	if err != nil {
		c.holdCores(job, err)
		_ = c.jobSaver(job)()
		return ErrBusy
	}
	job.Unconfirmed = false
	job.Finished = c.now().UTC()
	var subject, body string
	if done {
		job.Status, job.Applied, job.Error = "completed", len(job.Items), ""
		subject = "Saved work was brought back"
		body = "Togavsu checked the bring-back from carry-over " + job.SetID + " whose result wasn't recorded: " + countPhrase(len(job.Items), "record was", "records were") + " written."
	} else if len(job.Written) > 0 {
		job.Status, job.Applied = "failed", len(job.Written)
		job.Error = carryPartialMsg(*job) + " Togavsu lost touch with the database during the write."
		subject = "Bringing back saved work stopped partway"
		body = "Togavsu checked the bring-back from carry-over " + job.SetID + " whose result wasn't recorded. " + job.Error
	} else {
		job.Status = "failed"
		job.Error = "Nothing was written. Togavsu lost touch with the database during the write, and the write didn't finish. Bring the records back again."
		subject = "Bringing back saved work failed"
		body = "Togavsu checked the bring-back from carry-over " + job.SetID + " whose result wasn't recorded. Nothing was written. Open the Backups tab to bring those records back again."
	}
	if job.Restart {
		job.Error = strings.TrimSpace(job.Error + " " + carryCoreDownMsg)
		body += " " + carryCoreDownMsg
	}
	if job.Restart || len(job.LockedRoles) > 0 {
		// The outcome is recorded, but a core or a login is still down: the scheduled
		// retry keeps working on it.
		c.restarts.Store(true)
	}
	if err := c.Store.FinishJob(job.SetID, *job, done); err != nil {
		c.restarts.Store(true)
		return err
	}
	c.notify(subject, body)
	return nil
}

// carryCoreDownMsg is the line a settled job gets while a core it stopped isn't running
// and healthy again yet.
const carryCoreDownMsg = "The core isn't running again yet. Togavsu keeps trying to start it."

// recheck reads the items again once the cores have stopped and fails when any was
// saved over since the admin chose it: an item not in forced must still read as the
// restore left it, and a forced one as it read when it was chosen. It runs once the
// module logins are off and their sessions ended (cutLogins), so no module can change a
// record after it; Apply still locks the tables and checks the rows again inside its
// write.
func (c *Carryover) recheck(ctx context.Context, items []CarryItem, forced map[string]carryLive) error {
	probe := items
	if len(probe) == 0 {
		return nil
	}
	// A trust replay record never replaces a live one, with force or without
	// (carryover_idem.go).
	if err := carryIdemForced(items, forced); err != nil {
		return err
	}
	schema, err := c.DB.Schema(ctx)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't check the records again before writing them. Cause: %w", err)
	}
	rows, err := c.DB.Rows(ctx, probe)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't check the records again before writing them. Cause: %w", err)
	}
	changed := 0
	for _, it := range probe {
		row, found := rows[it.Key]
		if was, ok := forced[it.Key]; ok {
			if found != was.found || !slices.Equal(row, was.row) {
				changed++
			}
			continue
		}
		if carryConflict(it, schema[it.Table], row, found) != "" {
			changed++
		}
	}
	if changed > 0 {
		return fmt.Errorf("Staff saved %s while Togavsu was getting ready to bring them back. Open the list again: it shows what changed", countPhrase(changed, "change to one of these records", "changes to these records"))
	}
	return nil
}

// startCores starts each stopped core and waits for it to be healthy, as a restore
// does when it brings its writers back.
func (c *Carryover) startCores(ctx context.Context, ids []string) error {
	if c.Runtime == nil {
		return nil
	}
	var errs []error
	for _, id := range ids {
		info, err := c.Runtime.Inspect(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("inspect %s: %w", id, err))
			continue
		}
		if !info.Running && info.State != "running" && info.State != "" {
			if err := c.Runtime.Start(ctx, id); err != nil {
				errs = append(errs, fmt.Errorf("start %s: %w", id, err))
				continue
			}
		}
		if err := c.Runtime.WaitHealthy(ctx, id, time.Minute); err != nil {
			errs = append(errs, fmt.Errorf("health %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// carryWritten reports whether the live row shows the item was written: an added or
// changed item's row reads as staff saved it, a deleted item's row is gone.
func carryWritten(it CarryItem, rows map[string][]string) bool {
	row, found := rows[it.Key]
	if it.Op == CarryDeleted {
		return !found
	}
	if !found {
		return false
	}
	cols, _ := carryRowOf(it)
	live := map[string]bool{}
	for _, c := range cols {
		live[c] = !carryUnread(it.Table, c)
	}
	return carryMatches(cols, row, it.SavedColumns, it.Saved, live)
}

// carryUnread reports a column that is not read when comparing a row: billing_records'
// indexed, which a bring-back sets to 0 and the core sets back to 1 when it starts.
func carryUnread(table, col string) bool {
	return col == "indexed" && strings.HasSuffix(table, ".billing_records")
}

// Recover finishes bring-backs a supervisor restart cut off. It settles the job's write
// first (outcome): the write's sessions still in the database are ended, a step it was
// on is committed or rolled back as it was saved, and the commit record says whether the
// write committed. Apply is one transaction that records the job in its last statement,
// so either every item was written (the job completed) or none was (it was
// interrupted); a job in steps keeps the steps that committed. It records that and tells
// the admin, and only then turns the logins back on and starts the cores the job
// stopped (recoverJob). A job whose write can't be settled yet keeps its cores stopped.
// Every other job that left a duty open (logins still off, a core still down, an
// outcome not yet read) is taken on as the scheduled retry does (tendJob), and what
// still fails is left for that retry.
func (c *Carryover) Recover(ctx context.Context) error {
	if c == nil || c.Store == nil {
		return nil
	}
	release, ok := c.Gate.Acquire(ctx)
	if !ok {
		return ErrBusy
	}
	defer release()
	entries, err := c.Store.List()
	if err != nil {
		c.restarts.Store(true)
		return err
	}
	return c.recoverEntries(ctx, entries)
}

// recoverEntries finishes the cut off jobs of entries (recoverJob) and tries again the
// duties every other job left open (tendJob), once each. The caller holds the gate.
func (c *Carryover) recoverEntries(ctx context.Context, entries []CarryEntry) error {
	var errs []error
	for _, e := range entries {
		for _, job := range e.State.Jobs {
			if carryJobOpen(job) {
				if err := c.tendJob(ctx, job); err != nil {
					c.restarts.Store(true)
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// carryBusyError is ErrBusy with a message the admin can read. The API answers it
// with 409 operation_in_progress and this message.
type carryBusyError struct{ msg string }

func (e *carryBusyError) Error() string { return e.msg }
func (e *carryBusyError) Unwrap() error { return ErrBusy }

// carryOpenWhat says in plain words what a job still owes: logins still off, a core
// still down, or an outcome still being checked. A cut off job is still being checked.
func carryOpenWhat(job CarryJob) string {
	var parts []string
	if len(job.LockedRoles) > 0 {
		parts = append(parts, "the database logins of the modules are still turned off")
	}
	switch {
	case job.Status == "running" && job.Restart:
		parts = append(parts, "Togavsu is still checking whether its records went in, and the core it stopped stays stopped until then")
	case job.Restart:
		parts = append(parts, "a core it stopped hasn't come back healthy yet")
	case job.Status == "running":
		parts = append(parts, "Togavsu is still checking whether its records went in")
	}
	switch len(parts) {
	case 0:
		return "it isn't finished yet"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// carryDeleteRefusal refuses to delete a list while a job of it still owes a duty
// (carryJobOpen). The job's state file is what the scheduled retry and the next start
// read to turn the logins back on, start the cores and settle the outcome, so the list
// stays until each is done. Nil when no job of st is open.
func carryDeleteRefusal(id string, st CarryState) error {
	for _, job := range st.Jobs {
		if carryJobOpen(job) {
			return &carryBusyError{msg: "Carry-over " + id + " can't be deleted yet: a bring-back from it isn't finished, because " + carryOpenWhat(job) + ". Togavsu keeps working on it on its schedule. Delete the list once that is done."}
		}
	}
	return nil
}

// BeforeSwap is called before an operation that can replace or rewrite the live
// database, or replace the cores: a restore or an update (what names it, as "restore"
// or "update"). It refuses while a bring-back still owes a duty: logins still off, a
// core still down, or an outcome not yet read (carryJobOpen), or a job a supervisor
// restart cut off. An outcome is read from the commit record in the live database, so
// a database put in place before that read would answer for the wrong write. It first
// tries each open duty once (recoverEntries), so a job that can finish now doesn't
// hold the operation back. A list it can't read refuses too, since an open job might be
// on it. The caller holds the gate. A nil Carryover refuses nothing.
func (c *Carryover) BeforeSwap(ctx context.Context, what string) error {
	if c == nil || c.Store == nil {
		return nil
	}
	entries, err := c.Store.List()
	if err != nil {
		return fmt.Errorf("read the carry-over lists before the %s: %w", what, err)
	}
	if !carryAnyOpen(entries) {
		return nil
	}
	// Errors from this pass are on the jobs and in the admin notices; what counts here
	// is whether a job is still open once it ends.
	_ = c.recoverEntries(ctx, entries)
	if entries, err = c.Store.List(); err != nil {
		return fmt.Errorf("read the carry-over lists before the %s: %w", what, err)
	}
	for _, e := range entries {
		for _, job := range e.State.Jobs {
			if carryJobOpen(job) {
				article := "A "
				if strings.HasPrefix(what, "u") {
					article = "An "
				}
				return &carryBusyError{msg: article + what + " can't start yet: a bring-back from carry-over " + e.Meta.ID + " is still being checked, because " + carryOpenWhat(job) + ". Togavsu keeps checking it on its schedule. Start the " + what + " again once that is done."}
			}
		}
	}
	return nil
}

// carryAnyOpen reports whether any job of entries is running or still owes a duty.
func carryAnyOpen(entries []CarryEntry) bool {
	for _, e := range entries {
		for _, job := range e.State.Jobs {
			if carryJobOpen(job) {
				return true
			}
		}
	}
	return false
}

// carryJobOpen reports a job that left a duty open which tendJob takes on: logins still
// off, a core still down, or an outcome not yet read. A running job that isn't
// unconfirmed was cut off by a supervisor restart; tendJob finishes it as Recover does.
func carryJobOpen(job CarryJob) bool {
	return job.Status == "running" || job.Restart || len(job.LockedRoles) > 0
}

// tendJob retries the duties a job left open, in order: it settles the job's write first
// (outcome) and, for an unconfirmed job, records its outcome from the commit record
// (settleJob); only then does it turn back on the logins on LockedRoles, and then start
// the cores on Stopped while Restart is set (restartJob, which settles again before it
// starts them). The cores wait for the logins, so the modules they call can reach the
// database again by then. While the write can't be settled, the logins stay off and the
// cores stay stopped. A duty that fails stays on the job in the state file, so the
// scheduled retry and the next supervisor start try it again. A running job that isn't
// unconfirmed was cut off by a supervisor restart and is finished as Recover does
// (recoverJob). The caller holds the gate.
func (c *Carryover) tendJob(ctx context.Context, job CarryJob) error {
	if job.Status == "running" && !job.Unconfirmed {
		return c.recoverJob(ctx, job)
	}
	if job.Status == "running" {
		if err := c.settleJob(ctx, &job); errors.Is(err, ErrBusy) {
			return fmt.Errorf("carry-over %s job %s: Togavsu still can't read whether its write finished, so its logins stay off and its cores stay stopped", job.SetID, job.ID)
		} else if err != nil {
			return fmt.Errorf("carry-over %s job %s: record its outcome: %w", job.SetID, job.ID, err)
		}
	} else if _, err := c.outcome(ctx, &job); err != nil {
		c.holdCores(&job, err)
		_ = c.jobSaver(&job)()
		return fmt.Errorf("carry-over %s job %s: Togavsu can't reach the database to confirm its write ended, so its logins stay off and its cores stay stopped: %w", job.SetID, job.ID, err)
	}
	var errs []error
	if len(job.LockedRoles) > 0 {
		if loginErr := c.restoreLogins(ctx, &job, c.jobSaver(&job)); loginErr != nil {
			errs = append(errs, fmt.Errorf("carry-over %s job %s: turn database logins back on: %w", job.SetID, job.ID, loginErr))
			if !strings.Contains(job.Error, carryLoginsMsg) {
				job.Error = carryWithLine(job.Error, carryLoginsMsg+Scrub(loginErr.Error()))
				_ = c.jobSaver(&job)()
			}
		} else {
			c.notify("Database logins are back on", "Togavsu turned the database logins of the modules back on after a bring-back from carry-over "+job.SetID+".")
		}
	}
	if job.Restart && len(job.LockedRoles) == 0 {
		if err := c.restartJob(ctx, &job); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RetryRestarts retries what ended or unconfirmed jobs left open (tendJob): it settles
// the write of a job whose write lost its answer or couldn't be confirmed ended, and
// records its outcome; then it turns back on the database logins a job couldn't turn
// on, and starts again the cores that aren't running and healthy, once the write is
// settled. The supervisor calls it on its schedule, with no limit on the tries; it reads
// the job states only while such a job may exist, and it waits its turn behind other
// operations.
func (c *Carryover) RetryRestarts(ctx context.Context) error {
	if c == nil || c.Store == nil || !c.restarts.Load() {
		return nil
	}
	release, ok := c.Gate.Acquire(ctx)
	if !ok {
		return ErrBusy
	}
	defer release()
	entries, err := c.Store.List()
	if err != nil {
		return err
	}
	c.restarts.Store(false)
	return c.recoverEntries(ctx, entries)
}

// restartJob starts the cores a job stopped, once its outcome is recorded and its write
// settled (startJobCores). Once they are healthy it clears the job's Restart mark, on job
// and in the state file, and tells the admin; until then the mark stays and the next try
// comes on the schedule.
func (c *Carryover) restartJob(ctx context.Context, job *CarryJob) error {
	if err := c.startJobCores(ctx, job); err != nil {
		var held *carryHeldError
		if errors.As(err, &held) {
			c.holdCores(job, held.cause)
			_ = c.jobSaver(job)()
		}
		c.restarts.Store(true)
		return fmt.Errorf("carry-over %s job %s: %w", job.SetID, job.ID, err)
	}
	job.Restart = false
	if err := c.Store.PutJob(job.SetID, *job); err != nil {
		c.restarts.Store(true)
		return err
	}
	c.notify("Togavsu is running again", "The core that stopped for a bring-back from carry-over "+job.SetID+" is healthy again.")
	return nil
}

// recoverJob finishes a job a supervisor restart cut off. It settles the job's write
// first (outcome), then records the outcome with the cores still owed (Restart), and
// only then turns the logins back on and starts the cores (startJobCores). The logins go
// back on before the cores start, so the modules can reach the database. Failed login
// restoration stays on the job for retry. When the write can't be settled, the job
// stays running and unconfirmed with its logins off and its cores stopped, and the
// scheduled retry settles it once the database answers (tendJob).
func (c *Carryover) recoverJob(ctx context.Context, job CarryJob) error {
	// The write is one transaction that records the job in its last statement, so the
	// job either committed every item or none. A job in steps committed the items of
	// the steps it finished; the step it was on is committed when it was saved as
	// committing, and rolled back otherwise (outcome).
	done, err := c.outcome(ctx, &job)
	if err != nil {
		// The write can't be settled yet: the job stays open, unconfirmed, and the
		// scheduled retry, the next change to its list or the next start settles it.
		job.Status = "running"
		job.Unconfirmed = true
		job.Finished = time.Time{}
		job.Error = "The supervisor restarted during this bring-back, and Togavsu couldn't yet check whether the records went in. The core stays stopped until it can. It keeps checking until the database answers, and checks again before the next change to this list. Cause: " + Scrub(err.Error())
		c.holdCores(&job, err)
		return errors.Join(err, c.Store.PutJob(job.SetID, job))
	}
	written := 0
	if done {
		written = len(job.Items)
	}
	job.Finished = c.now().UTC()
	var subject, body string
	switch {
	case !done && len(job.Written) > 0:
		job.Status = "interrupted"
		job.Applied = len(job.Written)
		job.Error = "The supervisor restarted during this bring-back. " + carryPartialMsg(job)
		subject = "Bringing back saved work was interrupted"
		body = "The supervisor restarted while bringing back work from carry-over " + job.SetID + ". " + carryPartialMsg(job)
	case written > 0:
		job.Status = "completed"
		job.Applied = written
		subject = "Saved work was brought back"
		body = "The supervisor restarted during a bring-back from carry-over " + job.SetID + ". Its transaction had finished: " + countPhrase(written, "record was", "records were") + " written."
	default:
		job.Status = "interrupted"
		job.Error = "The supervisor restarted during this bring-back. Nothing was written; bring the records back again."
		subject = "Bringing back saved work was interrupted"
		body = "The supervisor restarted while bringing back work from carry-over " + job.SetID + ". Nothing was written. Open the Backups tab to bring those records back again."
	}
	// The outcome is recorded with the cores still owed, before any login goes back on
	// or any core starts, so a supervisor cut off in between starts them (tendJob).
	job.Restart = len(job.Stopped) > 0
	if err := c.Store.FinishJob(job.SetID, job, written > 0); err != nil {
		return fmt.Errorf("carry-over %s job %s: record recovered outcome before restarting: %w", job.SetID, job.ID, err)
	}
	loginErr := c.restoreLogins(ctx, &job, nil)
	var startErr error
	if loginErr == nil {
		startErr = c.startJobCores(ctx, &job)
	}
	var held *carryHeldError
	switch {
	case errors.As(startErr, &held):
		job.Error = carryWithLine(job.Error, carryHeldMsg+Scrub(held.cause.Error()))
		c.holdCores(&job, held.cause)
	case startErr != nil:
		job.Error = carryWithLine(job.Error, "The core didn't come back healthy. Togavsu keeps trying to start it. Cause: "+Scrub(startErr.Error()))
		body += " The core didn't come back healthy. Togavsu keeps trying to start it. Cause: " + Scrub(startErr.Error())
		c.restarts.Store(true)
	case loginErr == nil:
		job.Restart = false
	}
	if loginErr != nil {
		job.Error = carryWithLine(job.Error, carryLoginsMsg+Scrub(loginErr.Error()))
		body += " " + carryLoginsMsg + Scrub(loginErr.Error())
	}
	// Keep any remaining login or core duties on the job for the scheduled retry.
	perr := c.Store.FinishJob(job.SetID, job, written > 0)
	if perr != nil {
		c.restarts.Store(true)
	}
	c.notify(subject, body)
	return errors.Join(loginErr, startErr, perr)
}

// LeaveOut marks items left out, or with undo takes that mark away. An item brought
// back already is never marked. all takes every item not brought back. It holds the
// operation gate while it reads and marks, as a bring-back does from choosing its items
// until its job ends, so the two never act on the same items at once.
func (c *Carryover) LeaveOut(ctx context.Context, id string, keys, skip []string, all, undo bool, by string) (CarryDetail, error) {
	if !all && len(keys) == 0 {
		return CarryDetail{}, fmt.Errorf("name the items, or ask for all: %w", ErrBadRequest)
	}
	release, ok := c.Gate.Try()
	if !ok {
		return CarryDetail{}, ErrBusy
	}
	defer release()
	if err := c.settle(ctx, id); err != nil {
		return CarryDetail{}, err
	}
	set, st, err := c.Store.Load(id)
	if err != nil {
		return CarryDetail{}, err
	}
	byKey := map[string]CarryItem{}
	for _, it := range set.Items {
		byKey[it.Key] = it
	}
	var pick []string
	if all {
		skipped := map[string]bool{}
		for _, k := range skip {
			skipped[k] = true
		}
		for _, it := range set.Items {
			if it.History || portableImportReservation(it.Table) || skipped[it.Key] || st.Marks[it.Key].State == CarryApplied {
				continue
			}
			pick = append(pick, it.Key)
		}
	} else {
		var refused []string
		for _, k := range keys {
			it, ok := byKey[k]
			if !ok || it.History || portableImportReservation(it.Table) {
				return CarryDetail{}, fmt.Errorf("item %q is not in this carry-over: %w", k, ErrBadRequest)
			}
			if st.Marks[k].State == CarryApplied {
				refused = append(refused, k)
				continue
			}
			pick = append(pick, k)
		}
		if len(refused) > 0 {
			return CarryDetail{}, &CarryRefusal{Message: "These items were brought back already, so they can't be left out.", Items: refused}
		}
	}
	picked := map[string]bool{}
	for _, k := range pick {
		picked[k] = true
	}
	if carryRunning(st, picked) {
		return CarryDetail{}, ErrBusy
	}
	if undo {
		err = c.Store.Unmark(id, pick, CarryLeftOut)
	} else {
		err = c.Store.Mark(id, pick, CarryMark{State: CarryLeftOut, At: c.now().UTC(), By: by})
	}
	if err != nil {
		return CarryDetail{}, err
	}
	if st, err = c.Store.State(id); err != nil {
		return CarryDetail{}, err
	}
	evals, err := c.evaluate(ctx, set, st)
	if err != nil {
		return CarryDetail{}, err
	}
	return carryDetailOf(set, st, evals), nil
}

// Job returns one bring-back job.
func (c *Carryover) Job(id, jobID string) (CarryJob, error) {
	return c.Store.Job(id, jobID)
}

// Delete removes a set at the admin's request. A set with a bring-back running stays,
// and so does a set with a job that still owes a duty (carryDeleteRefusal): logins
// still off, a core still down, or an outcome not yet read. Delete only refuses then;
// the scheduled retry does the duty, and the admin deletes the list after that.
func (c *Carryover) Delete(ctx context.Context, id string) error {
	if _, err := c.Store.Meta(id); err != nil {
		return err
	}
	release, ok := c.Gate.Try()
	if !ok {
		return ErrBusy
	}
	defer release()
	if err := c.settle(ctx, id); err != nil {
		return err
	}
	st, err := c.Store.State(id)
	if err != nil {
		return err
	}
	if carryRunning(st, nil) {
		return ErrBusy
	}
	if err := carryDeleteRefusal(id, st); err != nil {
		return err
	}
	return c.Store.Delete(id)
}
