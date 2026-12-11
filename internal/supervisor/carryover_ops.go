package supervisor

import (
	"context"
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
	// lostBytes names the objects a bring-back found missing and no backup holds.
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
	Key      string `json:"key"`
	Table    string `json:"table"`
	Kind     string `json:"kind,omitempty"`
	RecordID string `json:"record_id"`
	MatterID string `json:"matter_id,omitempty"`
	// WallUser is set on a matter wall row: the user it lets in. The core reads it to
	// apply the walls the saved work had; it does not pass it on.
	WallUser   string `json:"wall_user,omitempty"`
	MatterFrom string `json:"matter_from,omitempty"`
	// Matters is every matter the saved and the restored rows name or reach through
	// their parents, sorted, MatterID and MatterFrom among them (CarryItem.Matters; just
	// those two for a set saved before it was kept). The core applies every one's wall
	// and doesn't pass them on.
	Matters []string `json:"matters,omitempty"`
	// MatterNow is the matter the live record names now, when that isn't MatterID: staff
	// moved it after the restore. The core applies its wall too.
	MatterNow string `json:"matter_now,omitempty"`
	// MattersNow is every matter the record belongs to now beyond MatterID, sorted:
	// MatterNow, and for a row that takes its matter from more than one parent (a link
	// whose two files moved to two other matters) each other matter they lead to. The
	// core applies every one's wall, sends them back joined by commas in expect, and
	// doesn't pass them on.
	MattersNow []string `json:"matters_now,omitempty"`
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
	// WallVersions holds, by matter, the version of the wall of every matter an item
	// names (matter_id, matter_from, matter_now), history rows included. The core sends
	// back the versions it checked walls against, and a bring-back refuses work on a
	// matter whose wall changed since (carryover_walls.go). Only Detail sets it.
	WallVersions map[string]string `json:"wall_versions,omitempty"`
	// SavedWalls are the walls the safety backup had (CarrySet.SavedWalls) for every
	// matter an item names (matter_id, matter_from, matter_now, history rows included)
	// that was walled then; a named matter not listed had no wall. Null for a set saved
	// before the walls were kept. The core checks them beside the wall now and doesn't
	// pass them on.
	SavedWalls map[string]CarrySavedWall `json:"saved_walls"`
	// HistoryRows are the set's history and mirror rows, which Items leaves out, each
	// with the matters it is on (carryHistoryMatters). A bring-back can write one whose
	// record isn't listed at all (an event about a file that didn't change), so the core
	// checks its walls as it does an item's: it names the walled ones in skip, and leaves
	// their keys out of the jobs it shows. The core doesn't pass them on.
	HistoryRows []CarryHistoryView `json:"history_rows,omitempty"`
}

// CarryHistoryView is one history or mirror row as the detail shows it to the core. It
// carries no row values.
type CarryHistoryView struct {
	Key    string `json:"key"`
	Table  string `json:"table"`
	Mirror bool   `json:"mirror,omitempty"`
	// Matters are every matter the row is on: those it names, and those of the record
	// it goes with. Empty when none is known.
	Matters []string   `json:"matters,omitempty"`
	Status  string     `json:"status"`
	Mark    *CarryMark `json:"mark,omitempty"`
	// Ready is set on a row that Bring back all writes now, with nothing skipped and
	// without force (carryAllHistory). The core counts the ready rows it doesn't wall,
	// so the page offers Bring back all for a list that holds only history rows.
	Ready bool `json:"ready,omitempty"`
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
	// The walls as staff left them, so a wall changed after the restore can't widen who
	// sees the saved work.
	set.SavedWalls = CarrySavedWalls(saved)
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
		parts = append(parts, plural(n, "new record", "new records"))
	}
	if n := m.Ops[CarryChanged]; n > 0 {
		parts = append(parts, plural(n, "changed record", "changed records"))
	}
	if n := m.Ops[CarryDeleted]; n > 0 {
		parts = append(parts, plural(n, "deleted record", "deleted records"))
	}
	body := "Togavsu restored backup " + rec.BackupID + ". Staff saved work after that backup, and the restore took it out of the live database: " + strings.Join(parts, ", ") + "."
	if m.History > 0 {
		body += " " + plural(m.History, "history entry comes", "history entries come") + " back with them."
	}
	body += " Nothing is lost. Open the Backups tab to bring that work back one record at a time or all at once. It is also in safety backup " + safetyID + "."
	c.notify("Work saved after the backup is waiting on the Backups tab", body)
}

func plural(n int, one, many string) string {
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
	// live is the live row read for it, found whether there was one, and mattersNow
	// every matter the record belongs to now beyond MatterID (carryMattersNow). Set only
	// for items read live.
	live       []string
	found      bool
	mattersNow []string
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

// carryHistoryEntity is the kind of record an audit log row describes (its entity, such
// as "matter"), read from core.audit_log's entity column or the practice store's copy of
// the entry. "" for any other row.
func carryHistoryEntity(it CarryItem) string {
	cols, row := it.SavedColumns, it.Saved
	if row == nil {
		cols, row = it.RestoredColumns, it.Restored
	}
	val := carryRowVal(cols, row)
	switch {
	case it.Table == "core.audit_log":
		return val("entity")
	case it.Table == "core.practice_records" && it.Kind == "audit":
		return carryBodyPath(val, "Entry", "Entity")
	}
	return ""
}

// carryHistoryMatters returns, by key, the matters each history and mirror row is on:
// the matters the row names itself (carryItemMatters), and those of the record it goes
// with, read from that record's listed items and its other history and mirror rows. A
// row that names no matter (an audit log row) belongs to the matters its record does,
// and an audit log row about a matter is on that matter. The core checks the walls of
// all of them, so a row whose record isn't listed (an event about a file that didn't
// change) is never written by an admin its matter's wall keeps out. An audit log or
// timeline row's own matters (Matters and mattersNow) hold those of its subject, the
// record it describes, found in the saved and the restored data and in the live database
// with that record's parents, even when that record isn't in the set
// (carryover_subject.go). A row whose record shows no matter anywhere is on none, and
// one whose subject is found nowhere is refused (carryUnplaced).
func carryHistoryMatters(evals []carryEval) map[string][]string {
	of := make([]string, len(evals))
	byRecord := map[string][]string{}
	for i := range evals {
		e := &evals[i]
		id := e.item.RecordID
		if e.item.History {
			id = carryHistoryOf(e.item)
		}
		of[i] = id
		if id == "" {
			continue
		}
		byRecord[id] = append(byRecord[id], carryItemMatters(e.item, e.mattersNow)...)
		if e.item.History && carryHistoryEntity(e.item) == "matter" {
			byRecord[id] = append(byRecord[id], id)
		}
	}
	// A trust write's replay record is on the matters of every row that write created
	// (carryover_idem.go).
	covers, _ := carryIdemCovers(evals)
	out := map[string][]string{}
	for i := range evals {
		e := &evals[i]
		if !e.item.History {
			continue
		}
		ms := carryItemMatters(e.item, e.mattersNow)
		for _, id := range carryHistoryRecords(e, covers) {
			ms = append(ms, byRecord[id]...)
		}
		out[e.item.Key] = carryUniq(ms)
	}
	return out
}

// carryEvalMatters is every matter an item is on: for a history or mirror row the
// matters carryHistoryMatters found (hm), for a listed item carryItemMatters.
func carryEvalMatters(e *carryEval, hm map[string][]string) []string {
	if e.item.History {
		return hm[e.item.Key]
	}
	return carryItemMatters(e.item, e.mattersNow)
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
	var probe, done []CarryItem
	var probeAt, doneAt []int
	// subjectsLive are the history rows whose subject the live database holds.
	var subjectsLive map[string]bool
	for i, it := range set.Items {
		e := carryEval{item: it, base: CarryPending}
		if m, ok := st.Marks[it.Key]; ok {
			mark := m
			e.mark = &mark
		}
		live, ok := schema[it.Table]
		switch {
		case !ok:
			e.base = CarryWaiting
			e.reason = "This version has no " + it.Table + " table yet. The record waits for an update that adds it."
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
			// A record brought back already can still move: staff may put it, or a parent
			// it takes its matter from, on a walled matter later. Its matters now are read
			// too, so the core's walls keep hiding it; its status stays applied.
			if e.mark != nil && e.mark.State == CarryApplied {
				done = append(done, it)
				doneAt = append(doneAt, i)
			}
		}
		evals[i] = e
	}
	if len(probe) > 0 || len(done) > 0 {
		read := append(append([]CarryItem(nil), probe...), done...)
		rows, err := c.DB.Rows(ctx, read)
		if err != nil {
			return nil, err
		}
		// A record that takes its matter from a parent belongs now to the matter that
		// parent has now: staff may have moved it after the restore. Every such matter
		// is in mattersNow, so the core's walls and expect check cover each one.
		nows, subjects, err := carryMattersNow(ctx, c.DB, schema, read, rows)
		if err != nil {
			return nil, err
		}
		subjectsLive = subjects
		// An applied record gets only its matters now: its live row is not compared.
		for j, it := range done {
			evals[doneAt[j]].mattersNow = nows[it.Key]
		}
		// A row of a table with no key is checked by counting its copies, against the
		// count it should have now (carryover_copies.go). The job takes the item with it.
		carryCountCopies(evals, schema, rows, probeAt)
		for j, it := range probe {
			e := &evals[probeAt[j]]
			row, found := rows[it.Key]
			e.live, e.found = row, found
			e.mattersNow = nows[it.Key]
			if reason := carryConflict(e.item, schema[it.Table], row, found); reason != "" {
				e.base, e.reason = CarryConflict, reason
			}
		}
	}
	// An audit log or timeline row whose subject is found nowhere can't be placed on a
	// matter, so no wall could keep anyone out of it: it is refused (carryover_subject.go).
	carryUnplaced(evals, subjectsLive)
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
	return evals, nil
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
	d := carryDetailOf(set, st, evals)
	hm := carryHistoryMatters(evals)
	var matters []string
	for i := range evals {
		matters = append(matters, carryEvalMatters(&evals[i], hm)...)
	}
	if matters = carryUniq(matters); len(matters) > 0 {
		if d.WallVersions, err = c.DB.WallVersions(ctx, matters); err != nil {
			return CarryDetail{}, err
		}
	}
	return d, nil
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
	hm := carryHistoryMatters(evals)
	ready := carryAllHistory(evals, need)
	for i := range evals {
		e := &evals[i]
		if e.item.History {
			d.HistoryRows = append(d.HistoryRows, CarryHistoryView{Key: e.item.Key, Table: e.item.Table, Mirror: e.item.Mirror,
				Matters: hm[e.item.Key], Status: e.status, Mark: e.mark, Ready: ready[e.item.Key]})
			continue
		}
		it := e.item
		carryCount(&d.Counts, e.status)
		now := ""
		if len(e.mattersNow) > 0 {
			now = e.mattersNow[0]
		}
		d.Items = append(d.Items, CarryItemView{Key: it.Key, Table: it.Table, Kind: it.Kind, RecordID: it.RecordID,
			MatterID: it.MatterID, MatterFrom: it.MatterFrom, MatterNow: now, MattersNow: carryUniq(e.mattersNow),
			Matters:  carryUniq(carryItemMatters(it, nil)),
			WallUser: it.WallUser, Op: it.Op, Fields: it.Fields,
			Needs:  carryNeedsMissing([]*carryEval{e}, need, map[string]bool{it.Key: true}),
			Status: e.status, Reason: e.reason, HistoryCount: hist[it.RecordID], Mark: e.mark})
	}
	d.Job = carryLatestJob(st)
	if set.SavedWalls != nil {
		d.SavedWalls = map[string]CarrySavedWall{}
		for i := range evals {
			for _, m := range carryEvalMatters(&evals[i], hm) {
				if w, ok := set.SavedWalls[m]; ok {
					d.SavedWalls[m] = w
				}
			}
		}
	}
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
// the mirror rows of those records. skip names items all leaves alone, and history and mirror rows no
// bring-back takes (the core passes the items and rows on matters walled from the
// admin, by the detail's history_rows for the rows); a skipped item's history and
// mirror rows stay too, named or all. The job runs on after this returns.
func (c *Carryover) BringBack(ctx context.Context, id string, keys, skip []string, all, force bool, by string) (CarryJob, error) {
	return c.BringBackChecked(ctx, id, keys, skip, all, force, by, nil)
}

// BringBackChecked is BringBack for a caller that checked matter walls on the list it
// read: expect holds, by key, the matters_now that list showed, joined by commas
// (carryNowsKey: the matter_now alone when there is one, "" for none). A chosen item
// whose record belongs to another set of matters now moved after the caller checked it,
// so the request is refused. Nil expect checks nothing.
func (c *Carryover) BringBackChecked(ctx context.Context, id string, keys, skip []string, all, force bool, by string, expect map[string]string) (CarryJob, error) {
	return c.BringBackGuarded(ctx, id, keys, skip, all, force, by, expect, nil)
}

// BringBackGuarded is BringBackChecked with the wall versions the caller checked walls
// against: the detail's wall_versions. A chosen item on a matter whose wall reads
// another version now (or that the caller had no version for) is refused, since the
// caller's wall check is stale. Nil expectWalls checks nothing when choosing. Either way
// the job keeps the versions it reads when choosing and fails, with nothing written,
// when any differs once the cores have stopped.
func (c *Carryover) BringBackGuarded(ctx context.Context, id string, keys, skip []string, all, force bool, by string, expect, expectWalls map[string]string) (CarryJob, error) {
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
	job, err := c.bringBack(ctx, id, keys, skip, all, force, by, expect, expectWalls, release)
	if err != nil {
		release()
	}
	return job, err
}

func (c *Carryover) bringBack(ctx context.Context, id string, keys, skip []string, all, force bool, by string, expect, expectWalls map[string]string, release func()) (CarryJob, error) {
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
	if all {
		chosen = carryWithNeeds(chosen, need, seen)
	} else if missing := carryNeedsMissing(chosen, need, seen); len(missing) > 0 {
		return CarryJob{}, &CarryRefusal{Message: "These items need other saved work brought back with them, such as a file's new version or the record of where a version's contents are stored. Choose the items listed here too; one changed after the restore needs force, and one left out has to be taken back into the list first.", Items: missing}
	}
	if expect != nil {
		var moved []string
		for _, e := range chosen {
			// Every matter the record belongs to now is compared, so a link whose second
			// file moved since the list was read is caught as well as its first.
			if carryNowsKey(e.mattersNow) != expect[e.item.Key] {
				moved = append(moved, e.item.Key)
			}
		}
		if len(moved) > 0 {
			sort.Strings(moved)
			return CarryJob{}, &CarryRefusal{Message: "Staff moved these records to another matter since the list was opened. Open the list again before bringing them back.", Items: moved}
		}
	}
	chosen = append(chosen, carryHistoryWith(evals, chosen, seen, skipped, skippedRecords, all, force)...)
	// History and mirror rows start a job on their own: a download of a file that didn't
	// change leaves only an audit row and a timeline event, and Bring back all writes
	// them. They pass the same wall checks as any item (guardOf, recheck).
	if len(chosen) == 0 {
		return CarryJob{}, &CarryRefusal{Message: "Nothing in this carry-over is ready to bring back."}
	}
	if carryRunning(st, seen) {
		return CarryJob{}, ErrBusy
	}
	guard, err := c.guardOf(ctx, chosen, carryHistoryMatters(evals), expectWalls)
	if err != nil {
		return CarryJob{}, err
	}
	jobID, err := newBackupID(c.now())
	if err != nil {
		return CarryJob{}, err
	}
	job := CarryJob{ID: "job-" + jobID, SetID: id, Status: "running", Force: force, By: by, Started: c.now().UTC()}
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
	go c.run(job, items, forced, guard, release)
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
func carryHistoryWith(evals []carryEval, chosen []*carryEval, seen, skipped, skippedRecords map[string]bool, all, force bool) []*carryEval {
	records := map[string]bool{}
	for _, e := range chosen {
		records[e.item.RecordID] = true
	}
	// held are the listed records that stay out of this job and were never brought
	// back: skipped, left out, waiting, refused, in conflict without force, or held back
	// for what they need. Their history and mirror rows stay out with them, so Bring
	// back all never writes the core.matters copy of a matter that was left out.
	held := map[string]bool{}
	for i := range evals {
		e := &evals[i]
		if !e.item.History && !seen[e.item.Key] && e.status != CarryApplied {
			held[e.item.RecordID] = true
		}
	}
	// A trust write's replay record goes with every row that write created
	// (carryover_idem.go); carryNeeds keeps those rows together, so it comes once, in
	// the job that writes them.
	covers, _ := carryIdemCovers(evals)
	var out []*carryEval
	for i := range evals {
		e := &evals[i]
		if !e.item.History || seen[e.item.Key] {
			continue
		}
		// A mirror row changed after the restore only when its record was, so it comes
		// with force as its record does. A replay record whose key a client used again
		// after the restore is refused with its write, so force never brings it
		// (carryIdemCheck).
		if e.status != CarryPending && !(e.item.Mirror && force && e.status == CarryConflict) {
			continue
		}
		// The core skips a row on a matter walled from the admin, and every row of a
		// skipped item's record, whether that record is listed or not.
		of := carryHistoryRecords(e, covers)
		if skipped[e.item.Key] || slices.ContainsFunc(of, func(r string) bool { return skippedRecords[r] }) {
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
// writes now with nothing skipped and without force. The detail marks them ready, so
// the core can offer Bring back all for a list that holds only history rows; the core
// leaves out the rows it walls from the admin, and their records' rows go with them.
func carryAllHistory(evals []carryEval, need map[*carryEval][]*carryEval) map[string]bool {
	seen := map[string]bool{}
	chosen := carryWithNeeds(carryAllItems(evals, nil, false, seen), need, seen)
	out := map[string]bool{}
	for _, e := range carryHistoryWith(evals, chosen, seen, nil, nil, true, false) {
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
// (carryCompanions), so it never comes back without them. The rows one trust write
// created need each other, so they come back in one job with the replay record that
// answers that write's retry (carryIdemNeeds).
func carryNeeds(evals []carryEval) map[*carryEval][]*carryEval {
	added := map[string][]*carryEval{}
	for i := range evals {
		e := &evals[i]
		if !e.item.History && e.item.Op == CarryAdded && e.item.RecordID != "" {
			added[e.item.RecordID] = append(added[e.item.RecordID], e)
		}
	}
	out := carryCompanions(evals)
	// A location row comes back only with the version or rendition it places.
	carryLocationNeeds(evals, out)
	carryIdemNeeds(evals, out)
	if len(added) == 0 {
		return out
	}
	for i := range evals {
		e := &evals[i]
		if e.item.History || e.item.Op == CarryDeleted {
			continue
		}
		for _, v := range carryPointers(e.item) {
			for _, d := range added[v] {
				if d != e {
					out[e] = append(out[e], d)
				}
			}
		}
	}
	return out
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

// carryGuard is what a job's items were chosen against: by key, every matter each
// record belonged to then beyond MatterID (mattersNow, none for none), and by matter, the
// wall version of every matter in play. recheck compares both again once the cores have
// stopped.
type carryGuard struct {
	nows  map[string][]string
	walls map[string]string
}

// guardOf reads the wall versions of every matter the chosen items are on, history and
// mirror rows included (hm, from carryHistoryMatters), and refuses the items on a matter
// whose version differs from expectWalls (nil checks nothing).
func (c *Carryover) guardOf(ctx context.Context, chosen []*carryEval, hm map[string][]string, expectWalls map[string]string) (carryGuard, error) {
	g := carryGuard{nows: make(map[string][]string, len(chosen)), walls: map[string]string{}}
	var matters []string
	for _, e := range chosen {
		g.nows[e.item.Key] = e.mattersNow
		matters = append(matters, carryEvalMatters(e, hm)...)
	}
	if matters = carryUniq(matters); len(matters) > 0 {
		walls, err := c.DB.WallVersions(ctx, matters)
		if err != nil {
			return carryGuard{}, err
		}
		g.walls = walls
	}
	if expectWalls == nil {
		return g, nil
	}
	var changed []string
	for _, e := range chosen {
		for _, m := range carryEvalMatters(e, hm) {
			if want, ok := expectWalls[m]; !ok || want != g.walls[m] {
				changed = append(changed, e.item.Key)
				break
			}
		}
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		return carryGuard{}, &CarryRefusal{Message: "Someone changed who can see these matters since the list was opened. Open the list again before bringing them back.", Items: changed}
	}
	return g, nil
}

// run stops every running core, checks the items again, writes them in one
// transaction, and starts the cores again so they load the rows they keep in memory. It
// holds the gate throughout. forced holds the items the admin chose to bring back over
// a change made after the restore, with the live row each replaces; every item must
// still read as it did when the admin chose it, since staff could save in the moment
// before the cores stopped.
func (c *Carryover) run(job CarryJob, items []CarryItem, forced map[string]carryLive, guard carryGuard, release func()) {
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
	var stopErr, checkErr, applyErr, markErr error
	unconfirmed, wrote := false, false
	// The stored bytes of the files it writes are checked, and put back from a backup
	// when missing, while the core still runs (carryover_bytes.go).
	checkErr = c.carryBytesReady(ctx, job.SetID, items)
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
		checkErr = c.recheck(c.hooked(ctx, &job, put), items, forced, guard)
	}
	if stopErr == nil && checkErr == nil {
		applyErr = c.DB.Apply(c.hooked(ctx, &job, put), job.ID, carryUnwritten(job, items), forced)
		// A module mid-transaction on a table the write needs fails the lock at once;
		// the write is tried again after a short pause, then the job fails with nothing
		// more written and the cores start again. A write in steps tries again only the
		// items no committed step wrote.
		for try := 1; errors.Is(applyErr, ErrCarryLockBusy) && job.Write == nil && try < carryLockTries; try++ {
			c.sleep(carryLockPause)
			applyErr = c.DB.Apply(c.hooked(ctx, &job, put), job.ID, carryUnwritten(job, items), forced)
		}
		if applyErr != nil && (!errors.Is(applyErr, ErrCarryLockBusy) || job.Write != nil) {
			// The write records the job, or each step, last, so an error the connection
			// gave after a commit is settled by reading that record; a step cut off after
			// its sessions prepared is committed or rolled back as it was saved.
			done, cerr := c.outcome(ctx, &job)
			switch {
			case cerr != nil:
				unconfirmed = true
			case done:
				applyErr = nil
			}
		}
		if applyErr == nil {
			job.Applied = len(items)
			wrote = true
		} else if !unconfirmed {
			job.Applied = len(job.Written)
		}
	}
	// The logins go back on before the cores start, so the modules the cores call can
	// reach the database again by then.
	loginErr := c.restoreLogins(ctx, &job, put)
	startErr := c.startCores(ctx, job.Stopped)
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
		job.Error = "Togavsu lost touch with the database while writing and couldn't yet check whether the records went in. It keeps checking until the database answers, and checks again before the next change to this list. Cause: " + Scrub(applyErr.Error())
		// The scheduled retry settles the outcome once the commit record can be read.
		c.restarts.Store(true)
	case applyErr != nil && len(job.Written) > 0:
		job.Status = "failed"
		job.Error = carryPartialMsg(job) + " Cause: " + Scrub(applyErr.Error())
	case applyErr != nil:
		job.Status = "failed"
		job.Error = "Nothing was written. Cause: " + Scrub(applyErr.Error())
	default:
		job.Status = "completed"
	}
	if startErr != nil {
		if job.Error != "" {
			job.Error += " "
		}
		job.Error += "The core didn't come back healthy. Togavsu keeps trying to start it. Cause: " + Scrub(startErr.Error())
		job.Restart = true
		c.restarts.Store(true)
	}
	if loginErr != nil {
		// The list stays on the job; the supervisor keeps trying, as it does for Restart.
		job.Error = strings.TrimSpace(job.Error + " " + carryLoginsMsg + Scrub(loginErr.Error()))
	}
	if wrote || (len(job.Written) > 0 && !unconfirmed) {
		// The job and its marks go in one write (a job that stopped partway marks the
		// items of the steps that committed). When that fails, the job is kept
		// unconfirmed so the commit record settles it before the list changes again;
		// if even that can't be saved, the job still reads as running and the next
		// supervisor start settles it from the same record.
		if markErr = c.Store.FinishJob(job.SetID, job, wrote); markErr != nil {
			c.log().Warn("carry-over: job state not saved", "carryover", job.SetID, "job", job.ID, "error", Scrub(markErr.Error()))
			job.Status, job.Unconfirmed, job.Applied = "running", true, 0
			what := "The records were written"
			if !wrote {
				what = "Some of the records were written"
			}
			job.Error = strings.TrimSpace(what + ", but Togavsu couldn't record that on the Backups tab yet. It keeps trying, and records it before the next change to this list. Cause: " + Scrub(markErr.Error()) + " " + job.Error)
			c.restarts.Store(true)
			_ = put()
		}
	} else {
		_ = put()
	}
	switch {
	case unconfirmed:
		c.notify("Bringing back saved work needs a check", "Togavsu wrote "+plural(len(items), "record", "records")+" from carry-over "+job.SetID+" but lost touch with the database before it could confirm the write. "+job.Error)
	case job.Status == "failed":
		c.notify("Bringing back saved work failed", "Togavsu tried to bring back "+plural(len(items), "record", "records")+" from carry-over "+job.SetID+". "+job.Error)
	case startErr != nil || markErr != nil || loginErr != nil:
		c.notify("Saved work is back, but needs attention", "Togavsu brought back "+plural(len(items), "record", "records")+" from carry-over "+job.SetID+". "+job.Error)
	}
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

// outcome reads how far job's write got, and reports whether every item is written. A
// job in one session is settled by its commit record (committed). A job in steps first
// settles the step it was on (settleStep): what that step prepared is committed when it
// was saved as committing, else rolled back, and the step counts as written when its
// record is there. An error leaves the job unconfirmed.
func (c *Carryover) outcome(ctx context.Context, job *CarryJob) (bool, error) {
	if !job.Staged && job.Write == nil {
		return c.committed(ctx, job.ID)
	}
	if err := c.settleStep(ctx, job); err != nil {
		return false, err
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
	if job.Write != nil && job.Write.Phase == CarryPhaseCommitting {
		commit = job.Write.Gids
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
// holds the gate. A job whose record still can't be read stays unconfirmed, and the
// request waits: ErrBusy, as for a running job. A core such a job left down is started
// by the scheduled retry, not by the request (tendJob).
func (c *Carryover) settle(ctx context.Context, id string) error {
	st, err := c.Store.State(id)
	if err != nil {
		return err
	}
	for _, job := range st.Jobs {
		if job.Status == "running" && job.Unconfirmed {
			// Logins the job couldn't turn back on go back on first; a list that still
			// can't stays on the job for the scheduled retry, and the notice says so.
			loginErr := c.restoreLogins(ctx, &job, c.jobSaver(&job))
			if err := c.settleJob(ctx, job, loginErr); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleJob records how an unconfirmed job ended, from its commit record. loginErr is
// the error of the caller's try to turn the job's logins back on, if any. It starts no
// core and turns on no login: a job that still has a core down keeps its Restart mark,
// and one with logins still off keeps its LockedRoles, when its outcome is recorded,
// and the scheduled retry goes on with them (tendJob). When the record can't be read
// yet it returns ErrBusy, and the job stays unconfirmed for the next try.
func (c *Carryover) settleJob(ctx context.Context, job CarryJob, loginErr error) error {
	done, err := c.outcome(ctx, &job)
	if err != nil {
		c.restarts.Store(true)
		return ErrBusy
	}
	job.Unconfirmed = false
	job.Finished = c.now().UTC()
	var subject, body string
	if done {
		job.Status, job.Applied, job.Error = "completed", len(job.Items), ""
		subject = "Saved work was brought back"
		body = "Togavsu checked the bring-back from carry-over " + job.SetID + " whose result wasn't recorded: " + plural(len(job.Items), "record was", "records were") + " written."
	} else if len(job.Written) > 0 {
		job.Status, job.Applied = "failed", len(job.Written)
		job.Error = carryPartialMsg(job) + " Togavsu lost touch with the database during the write."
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
	if loginErr != nil {
		job.Error = strings.TrimSpace(job.Error + " " + carryLoginsMsg + Scrub(loginErr.Error()))
		body += " " + carryLoginsMsg + Scrub(loginErr.Error())
	}
	if job.Restart || len(job.LockedRoles) > 0 {
		// The outcome is recorded, but a core or a login is still down: the scheduled
		// retry keeps working on it.
		c.restarts.Store(true)
	}
	if err := c.Store.FinishJob(job.SetID, job, done); err != nil {
		c.restarts.Store(true)
		return err
	}
	c.notify(subject, body)
	return nil
}

// carryCoreDownMsg is the line a settled job gets while a core it stopped still isn't
// healthy.
const carryCoreDownMsg = "The core hasn't come back healthy yet. Togavsu keeps trying to start it."

// recheck reads the items again once the cores have stopped and fails when any was
// saved over since the admin chose it: an item not in forced must still read as the
// restore left it, and a forced one as it read when it was chosen, so a record staff
// moved to a walled matter in that moment is never written over. It then follows each
// record's parents again and fails when any record belongs to other matters now than
// when it was chosen, every one of them compared (staff moved a parent, such as a file,
// without touching the record itself), and reads the walls again and fails when the wall of any matter in play
// reads another version than guard holds. It runs once the module logins are off and
// their sessions ended (cutLogins), so no module can move a record after it; Apply still
// locks the tables and checks the rows again inside its write.
func (c *Carryover) recheck(ctx context.Context, items []CarryItem, forced map[string]carryLive, guard carryGuard) error {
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
		return fmt.Errorf("Staff saved %s while Togavsu was getting ready to bring them back. Open the list again: it shows what changed", plural(changed, "change to one of these records", "changes to these records"))
	}
	// A history row's matters now include those of its subject, read live again, so a
	// subject staff moved in that moment is caught too.
	nows, _, err := carryMattersNow(ctx, c.DB, schema, probe, rows)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't check the records again before writing them. Cause: %w", err)
	}
	moved := 0
	var matters []string
	for m := range guard.walls {
		matters = append(matters, m)
	}
	for _, it := range probe {
		// Every matter the record belongs to now, so a second parent moved in that moment
		// is caught as well as the first.
		now := nows[it.Key]
		if !carrySameNows(now, guard.nows[it.Key]) {
			moved++
		}
		matters = append(matters, carryItemMatters(it, now)...)
		matters = append(matters, guard.nows[it.Key]...)
	}
	if moved > 0 {
		return fmt.Errorf("Staff moved %s to another matter while Togavsu was getting ready to bring them back. Open the list again: it shows what changed", plural(moved, "of these records", "of these records"))
	}
	matters = carryUniq(matters)
	if len(matters) == 0 {
		return nil
	}
	walls, err := c.DB.WallVersions(ctx, matters)
	if err != nil {
		return fmt.Errorf("Togavsu couldn't check the records again before writing them. Cause: %w", err)
	}
	walled := 0
	for _, m := range matters {
		if want, ok := guard.walls[m]; !ok || walls[m] != want {
			walled++
		}
	}
	if walled > 0 {
		return fmt.Errorf("Staff changed who can see %s while Togavsu was getting ready to bring them back. Open the list again: it shows what changed", plural(walled, "matter these records are on", "matters these records are on"))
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

// Recover finishes bring-backs a supervisor restart cut off. It starts the cores the
// job stopped, then reads whether the job's write committed: Apply is one transaction
// that records the job in its last statement, so either every item was written (the job
// completed) or none was (it was interrupted). It tells the admin either way. Every other
// job that left a duty open (logins still off, a core still down, an outcome not yet
// read) has each duty tried again separately (tendJob), and what still fails is left
// for the scheduled retry.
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
			var err error
			switch {
			case job.Status == "running" && !job.Unconfirmed:
				err = c.recoverJob(ctx, job)
			case carryJobOpen(job):
				// Its logins, its cores and its outcome are each tried separately; a
				// duty that still fails stays on the job for the scheduled retry.
				err = c.tendJob(ctx, job)
			}
			if err != nil {
				errs = append(errs, err)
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
	if job.Restart {
		parts = append(parts, "a core it stopped hasn't come back healthy yet")
	}
	if job.Status == "running" {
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
			if job.Status == "running" || carryJobOpen(job) {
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
			if job.Status == "running" || carryJobOpen(job) {
				return true
			}
		}
	}
	return false
}

// carryJobOpen reports a job that left a duty open which tendJob takes on: logins still
// off, a core still down, or an outcome not yet read. A running job that isn't
// unconfirmed was cut off by a supervisor restart, and only its logins are taken on
// here; Recover finishes the rest.
func carryJobOpen(job CarryJob) bool {
	unsettled := job.Status == "running" && job.Unconfirmed
	return len(job.LockedRoles) > 0 || unsettled || (job.Restart && (job.Status != "running" || unsettled))
}

// tendJob retries the duties a job left open, each separately and whatever the job's
// outcome reads: it turns back on the logins on LockedRoles, starts the cores on
// Stopped while Restart is set, and reads the commit record of an unconfirmed job to
// record its outcome (settleJob). The cores wait for the logins, so the modules they
// call can reach the database again by then; the outcome waits for neither, and a recorded outcome keeps a core start
// or a login still owed. A duty that fails stays on the job in the state file, so the
// scheduled retry and the next supervisor start try it again, and the others go ahead.
// The caller holds the gate.
func (c *Carryover) tendJob(ctx context.Context, job CarryJob) error {
	unsettled := job.Status == "running" && job.Unconfirmed
	var errs []error
	var loginErr error
	if len(job.LockedRoles) > 0 {
		if loginErr = c.restoreLogins(ctx, &job, c.jobSaver(&job)); loginErr != nil {
			errs = append(errs, fmt.Errorf("carry-over %s job %s: turn database logins back on: %w", job.SetID, job.ID, loginErr))
		} else {
			c.notify("Database logins are back on", "Togavsu turned the database logins of the modules back on after a bring-back from carry-over "+job.SetID+".")
		}
	}
	if job.Restart && len(job.LockedRoles) == 0 && (job.Status != "running" || unsettled) {
		if err := c.restartJob(ctx, &job); err != nil {
			errs = append(errs, err)
		}
	}
	if unsettled {
		if err := c.settleJob(ctx, job, loginErr); errors.Is(err, ErrBusy) {
			errs = append(errs, fmt.Errorf("carry-over %s job %s: Togavsu still can't read whether its write finished", job.SetID, job.ID))
		} else if err != nil {
			errs = append(errs, fmt.Errorf("carry-over %s job %s: record its outcome: %w", job.SetID, job.ID, err))
		}
	}
	return errors.Join(errs...)
}

// RetryRestarts retries what ended or unconfirmed jobs left open (tendJob): it turns
// back on the database logins a job couldn't turn on, starts again the cores that didn't
// come back healthy, and settles the outcome of a job whose write lost its answer, each
// whatever the others and the job's outcome read. The supervisor calls it on its
// schedule; it reads the job states only while such a job may exist, and it waits its
// turn behind other operations.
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
	var errs []error
	for _, e := range entries {
		for _, job := range e.State.Jobs {
			// The gate is held here, so no job is mid-run: a job left running is
			// unconfirmed, or was cut off and waits for Recover (carryJobOpen).
			if carryJobOpen(job) {
				errs = append(errs, c.tendJob(ctx, job))
			}
		}
	}
	return errors.Join(errs...)
}

// restartJob starts the cores a job stopped, whether or not its outcome is recorded yet.
// Once they are healthy it clears the job's Restart mark, on job and in the state file,
// and tells the admin; until then the mark stays and the next try comes on the schedule.
func (c *Carryover) restartJob(ctx context.Context, job *CarryJob) error {
	if err := c.startCores(ctx, job.Stopped); err != nil {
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

func (c *Carryover) recoverJob(ctx context.Context, job CarryJob) error {
	// The logins the job turned off go back on before its cores start, since the core's
	// role is among them. A list that can't be turned on stays for the scheduled retry.
	loginErr := c.restoreLogins(ctx, &job, c.jobSaver(&job))
	startErr := c.startCores(ctx, job.Stopped)
	// The write is one transaction that records the job in its last statement, so the
	// job either committed every item or none. A job in steps committed the items of
	// the steps it finished; the step it was on is committed when it was saved as
	// committing, and rolled back otherwise (outcome).
	written := 0
	done, err := c.outcome(ctx, &job)
	if err == nil && done {
		written = len(job.Items)
	}
	job.Finished = c.now().UTC()
	var subject, body string
	switch {
	case err == nil && !done && len(job.Written) > 0:
		job.Status = "interrupted"
		job.Applied = len(job.Written)
		job.Error = "The supervisor restarted during this bring-back. " + carryPartialMsg(job)
		subject = "Bringing back saved work was interrupted"
		body = "The supervisor restarted while bringing back work from carry-over " + job.SetID + ". " + carryPartialMsg(job)
	case err != nil:
		// The commit record can't be read yet: the job stays open, unconfirmed, and
		// the next change to its list or the next start reads the record again.
		job.Status = "running"
		job.Unconfirmed = true
		job.Finished = time.Time{}
		job.Error = "The supervisor restarted during this bring-back, and Togavsu couldn't yet check whether the records went in. It keeps checking until the database answers, and checks again before the next change to this list. Cause: " + Scrub(err.Error())
		subject = "Bringing back saved work needs a check"
		body = "The supervisor restarted while bringing back work from carry-over " + job.SetID + ". Togavsu couldn't yet check what was written; it keeps checking, and checks again before that list changes. Cause: " + Scrub(err.Error())
		c.restarts.Store(true)
	case written > 0:
		job.Status = "completed"
		job.Applied = written
		subject = "Saved work was brought back"
		body = "The supervisor restarted during a bring-back from carry-over " + job.SetID + ". Its transaction had finished: " + plural(written, "record was", "records were") + " written."
	default:
		job.Status = "interrupted"
		job.Error = "The supervisor restarted during this bring-back. Nothing was written; bring the records back again."
		subject = "Bringing back saved work was interrupted"
		body = "The supervisor restarted while bringing back work from carry-over " + job.SetID + ". Nothing was written. Open the Backups tab to bring those records back again."
	}
	if startErr != nil {
		job.Error = strings.TrimSpace(job.Error + " The core didn't come back healthy. Togavsu keeps trying to start it. Cause: " + Scrub(startErr.Error()))
		body += " The core didn't come back healthy. Togavsu keeps trying to start it. Cause: " + Scrub(startErr.Error())
		job.Restart = true
		c.restarts.Store(true)
	}
	if loginErr != nil {
		job.Error = strings.TrimSpace(job.Error + " " + carryLoginsMsg + Scrub(loginErr.Error()))
		body += " " + carryLoginsMsg + Scrub(loginErr.Error())
	}
	perr := c.Store.FinishJob(job.SetID, job, written > 0)
	c.notify(subject, body)
	return errors.Join(loginErr, startErr, perr)
}

// carryMarkGuard is what the core checked matter walls against before it asked for a
// leave-out or a delete: by key, the matters_now each listed item showed (carryNowsKey),
// and by matter, the detail's wall_versions. The core sends both as expect and
// expect_walls, as it does with a bring-back.
type carryMarkGuard struct {
	matters map[string]string
	walls   map[string]string
}

// carryMarkGuardOf is the guard a leave-out or delete request carries, or an error when the
// request lacks one: the core always sends both, so a request without them comes from a
// caller that checked no walls, and the supervisor refuses it rather than mark or delete
// work it can't vouch for.
func carryMarkGuardOf(expect, expectWalls map[string]string, what string) (*carryMarkGuard, error) {
	if expect == nil || expectWalls == nil {
		return nil, fmt.Errorf("this %s doesn't say which matters and walls were checked (expect and expect_walls); open the list again and retry: %w", what, ErrBadRequest)
	}
	return &carryMarkGuard{matters: expect, walls: expectWalls}, nil
}

// carryTarget is one item, or history or mirror row, a leave-out or delete acts on, with
// the keys a refusal names for it (none for a delete, whose caller may not see them).
type carryTarget struct {
	e     *carryEval
	names []string
}

// carryMarkGuardCheck refuses a leave-out or delete when the walls the core checked are
// stale: a listed target's record belongs to other matters now than the core read
// (moved), or a matter any target is on has a wall that reads another version now, or
// no version in want (walled). It reads the live matters and walls, so the caller holds
// the gate and calls it just before its write. Each refusal is the CarryRefusal a
// bring-back gives, so the core answers 422 carryover_not_ready and the admin reloads.
func (c *Carryover) carryMarkGuardCheck(ctx context.Context, evals []carryEval, targets []carryTarget, want *carryMarkGuard, moved, walled string) error {
	hm := carryHistoryMatters(evals)
	var movedKeys []string
	anyMoved := false
	var matters []string
	for _, t := range targets {
		if !t.e.item.History && carryNowsKey(t.e.mattersNow) != want.matters[t.e.item.Key] {
			anyMoved = true
			movedKeys = append(movedKeys, t.names...)
		}
		matters = append(matters, carryEvalMatters(t.e, hm)...)
	}
	if anyMoved {
		return &CarryRefusal{Message: moved, Items: carryUniq(movedKeys)}
	}
	walls := map[string]string{}
	if matters = carryUniq(matters); len(matters) > 0 {
		var err error
		if walls, err = c.DB.WallVersions(ctx, matters); err != nil {
			return err
		}
	}
	var changedKeys []string
	anyChanged := false
	for _, t := range targets {
		for _, m := range carryEvalMatters(t.e, hm) {
			if v, ok := want.walls[m]; !ok || v != walls[m] {
				anyChanged = true
				changedKeys = append(changedKeys, t.names...)
				break
			}
		}
	}
	if anyChanged {
		return &CarryRefusal{Message: walled, Items: carryUniq(changedKeys)}
	}
	return nil
}

// LeaveOut marks items left out, or with undo takes that mark away, with no wall guard:
// for a caller that applies no matter walls. The supervisor's API calls
// LeaveOutGuarded.
func (c *Carryover) LeaveOut(ctx context.Context, id string, keys, skip []string, all, undo bool, by string) (CarryDetail, error) {
	return c.leaveOut(ctx, id, keys, skip, all, undo, by, nil)
}

// LeaveOutGuarded is LeaveOut for the core, which checked matter walls on the list it
// read: expect and expectWalls are what a bring-back sends (BringBackGuarded). Holding
// the gate, just before it marks, it reads the live matters of every picked item and the
// walls of every matter those items and the history and mirror rows of their records
// are on, and refuses when any differs from what the core checked. Nil expect or
// expectWalls is refused, not skipped.
func (c *Carryover) LeaveOutGuarded(ctx context.Context, id string, keys, skip []string, all, undo bool, by string, expect, expectWalls map[string]string) (CarryDetail, error) {
	if !all && len(keys) == 0 {
		return CarryDetail{}, fmt.Errorf("name the items, or ask for all: %w", ErrBadRequest)
	}
	want, err := carryMarkGuardOf(expect, expectWalls, "leave-out")
	if err != nil {
		return CarryDetail{}, err
	}
	return c.leaveOut(ctx, id, keys, skip, all, undo, by, want)
}

// leaveOut marks items left out, or with undo takes that mark away. An item brought
// back already is never marked. all takes every item not brought back. It holds the
// operation gate while it reads and marks, as a bring-back does from choosing its items
// until its job ends, so the two never act on the same items at once. A non-nil want is
// checked just before the marks are written (carryMarkGuardCheck).
func (c *Carryover) leaveOut(ctx context.Context, id string, keys, skip []string, all, undo bool, by string, want *carryMarkGuard) (CarryDetail, error) {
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
			if it.History || skipped[it.Key] || st.Marks[it.Key].State == CarryApplied {
				continue
			}
			pick = append(pick, it.Key)
		}
	} else {
		var refused []string
		for _, k := range keys {
			it, ok := byKey[k]
			if !ok || it.History {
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
	if want != nil {
		if err := c.leaveOutCheck(ctx, set, st, picked, want, undo); err != nil {
			return CarryDetail{}, err
		}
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

// leaveOutCheck applies want to a leave-out of the picked items: each one's live matters
// against expect, and the walls of every matter they are on, and of every matter the
// history and mirror rows of their records are on (leaving a record out holds those rows
// back too), against expect_walls. A refusal names the picked keys a change touches.
func (c *Carryover) leaveOutCheck(ctx context.Context, set CarrySet, st CarryState, picked map[string]bool, want *carryMarkGuard, undo bool) error {
	evals, err := c.evaluate(ctx, set, st)
	if err != nil {
		return err
	}
	var targets []carryTarget
	byRecord := map[string][]string{}
	for i := range evals {
		e := &evals[i]
		if e.item.History || !picked[e.item.Key] {
			continue
		}
		targets = append(targets, carryTarget{e: e, names: []string{e.item.Key}})
		byRecord[e.item.RecordID] = append(byRecord[e.item.RecordID], e.item.Key)
	}
	covers, _ := carryIdemCovers(evals)
	for i := range evals {
		e := &evals[i]
		if !e.item.History {
			continue
		}
		var names []string
		for _, r := range carryHistoryRecords(e, covers) {
			names = append(names, byRecord[r]...)
		}
		if len(names) > 0 {
			targets = append(targets, carryTarget{e: e, names: names})
		}
	}
	what := "leave them out"
	if undo {
		what = "put them back on the list"
	}
	return c.carryMarkGuardCheck(ctx, evals, targets, want,
		"Staff moved these records to another matter since the list was opened. Open the list again before you "+what+".",
		"Someone changed who can see these matters since the list was opened. Open the list again before you "+what+".")
}

// Job returns one bring-back job.
func (c *Carryover) Job(id, jobID string) (CarryJob, error) {
	return c.Store.Job(id, jobID)
}

// Delete removes a set with no wall guard: for a caller that applies no matter walls.
// The supervisor's API calls DeleteGuarded.
func (c *Carryover) Delete(ctx context.Context, id string) error {
	return c.deleteSet(ctx, id, nil)
}

// DeleteGuarded is Delete for the core, which checked matter walls on the list it read:
// expect and expectWalls are what a bring-back sends (BringBackGuarded). Holding the
// gate, just before it deletes, it reads the live matters of every item not brought back
// and the walls of every matter those items and every history and mirror row not
// brought back are on, and refuses when any differs from what the core checked, naming
// no keys, since the caller may not see that work. Nil expect or expectWalls is refused,
// not skipped.
func (c *Carryover) DeleteGuarded(ctx context.Context, id string, expect, expectWalls map[string]string) error {
	if _, err := c.Store.Meta(id); err != nil {
		return err
	}
	want, err := carryMarkGuardOf(expect, expectWalls, "delete")
	if err != nil {
		return err
	}
	return c.deleteSet(ctx, id, want)
}

// deleteCheck applies want to a delete: every item and every history and mirror row
// not brought back, so pending and left-out work alike.
func (c *Carryover) deleteCheck(ctx context.Context, id string, want *carryMarkGuard) error {
	set, st, err := c.Store.Load(id)
	if err != nil {
		return err
	}
	evals, err := c.evaluate(ctx, set, st)
	if err != nil {
		return err
	}
	var targets []carryTarget
	for i := range evals {
		if evals[i].status != CarryApplied {
			targets = append(targets, carryTarget{e: &evals[i]})
		}
	}
	return c.carryMarkGuardCheck(ctx, evals, targets, want,
		"Staff moved records on this list to another matter since it was opened. Open the list again before you delete it.",
		"Someone changed who can see matters on this list since it was opened. Open the list again before you delete it.")
}

// deleteSet removes a set at the admin's request. A set with a bring-back running stays,
// and so does a set with a job that still owes a duty (carryDeleteRefusal): logins
// still off, a core still down, or an outcome not yet read. Delete only refuses then;
// the scheduled retry does the duty, and the admin deletes the list after that. A
// non-nil want is checked just before the set is removed (deleteCheck).
func (c *Carryover) deleteSet(ctx context.Context, id string, want *carryMarkGuard) error {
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
	if want != nil {
		if err := c.deleteCheck(ctx, id, want); err != nil {
			return err
		}
	}
	return c.Store.Delete(id)
}
