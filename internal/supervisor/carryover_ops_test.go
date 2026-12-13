package supervisor

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCarryDB is a live database in memory. rows holds each item's live row by item key,
// in the item's RestoredColumns order when it has them, else SavedColumns, as Rows
// returns it.
type fakeCarryDB struct {
	mu       sync.Mutex
	order    *[]string
	schema   map[string]CarryLiveTable
	live     CarryData
	rows     map[string][]string
	applyErr error
	rowsErr  error
	readErr  error
	applied  [][]CarryItem
	// forced holds the forced rows each Apply was handed, in call order.
	forced []map[string]carryLive
	// commits holds the jobs whose Apply committed, as carryCommitTable does.
	commits map[string]bool
	// onRows runs inside the nth call to Rows (from 1), before it answers.
	onRows    func(f *fakeCarryDB, n int)
	rowsCalls int
	// unread names items Rows can't read, by key, with the reason, as a module Togavsu
	// can't sign in as leaves them: Rows answers the rest with a *CarryUnreadError.
	unread map[string]string
	// lostAnswer makes Apply commit and then return this error, as a connection that
	// drops after COMMIT does.
	lostAnswer error
	// committedErr makes Committed fail, as an unreachable database does.
	committedErr error
	// openReads makes that many Committed calls answer ErrCarryWriteOpen, as a write
	// session that is still ending does.
	openReads int
	// applyHook, when set, runs first in Apply; an error it returns is Apply's, with
	// nothing written.
	applyHook func() error
	// roles are the logins LoginRoles lists; locked those CutLogins turned off and
	// RestoreLogins hasn't turned back on. rolesErr and cutErr make those calls fail;
	// RestoreLogins fails with restoreErr while restoreFails is above zero, each failure
	// counting one down.
	roles        []string
	locked       map[string]bool
	rolesErr     error
	cutErr       error
	restoreErr   error
	restoreFails int
	restores     int
	// readyErr is what WriteReady answers.
	readyErr        error
	storageVersions map[string]string
	// steps, when set, makes Apply write in steps, as a job with module records does:
	// each entry lists the keys of one step, in order (keys not handed to Apply are left
	// out). failStep (from 1) fails that step before its sessions prepare, with
	// stepErr. cutStep (from 1) stops that step once every session prepared and the
	// step was saved as committing, as a supervisor cut off there does: its
	// transactions stay in prepared, and Apply returns stepErr.
	steps    [][]string
	failStep int
	cutStep  int
	stepErr  error
	// prepared holds, by name, the prepared transactions left, each with the record
	// it commits and the items it writes.
	prepared map[string]fakePrepared
	// ends counts EndPrepared calls; endOpen makes that many answer ErrCarryWriteOpen.
	ends    int
	endOpen int
	// endWrites counts EndWrite calls. EndWrite fails with committedErr, as an
	// unreachable database does; otherwise it ends the write's sessions, so openReads and
	// endOpen go to zero.
	endWrites int
	// onSettle runs inside EndWrite, before it answers.
	onSettle func(f *fakeCarryDB)
}

// EndWrite ends the write's sessions: see CarryDB.
func (f *fakeCarryDB) EndWrite(_ context.Context, job string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("end-write")
	f.endWrites++
	if f.onSettle != nil {
		f.onSettle(f)
	}
	if f.committedErr != nil {
		return f.committedErr
	}
	f.openReads, f.endOpen = 0, 0
	return nil
}

// fakePrepared is a prepared transaction of the fake: the record and items it commits.
type fakePrepared struct {
	record string
	items  []CarryItem
}

func (f *fakeCarryDB) WriteReady(context.Context, []CarryItem, map[string]carryLive) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("write-ready")
	return f.readyErr
}

// EndPrepared commits the prepared transactions commit names and rolls back the rest.
func (f *fakeCarryDB) EndPrepared(_ context.Context, job string, commit []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends++
	if f.endOpen > 0 {
		f.endOpen--
		return ErrCarryWriteOpen
	}
	for gid, pr := range f.prepared {
		if !strings.HasPrefix(gid, carryWriteName(job)+"-") {
			continue
		}
		if slices.Contains(commit, gid) {
			f.commitLocked(pr.record, pr.items)
		}
		delete(f.prepared, gid)
	}
	return nil
}

// commitLocked writes items as committed under record. The caller holds mu.
func (f *fakeCarryDB) commitLocked(record string, items []CarryItem) {
	if f.commits == nil {
		f.commits = map[string]bool{}
	}
	f.commits[record] = true
	f.applied = append(f.applied, items)
	for _, it := range items {
		if it.Op == CarryDeleted {
			delete(f.rows, it.Key)
			continue
		}
		cols, _ := carryRowOf(it)
		at := carryIndex(it.SavedColumns)
		row := make([]string, len(cols))
		for i, c := range cols {
			if j, ok := at[c]; ok {
				row[i] = it.Saved[j]
			} else {
				row[i] = CarryNull
			}
		}
		f.rows[it.Key] = row
	}
}

// applySteps is Apply for a fake write in steps (steps). The caller holds mu.
func (f *fakeCarryDB) applySteps(ctx context.Context, job string, items []CarryItem) error {
	h := carryHooksOf(ctx)
	byKey := map[string]CarryItem{}
	for _, it := range items {
		byKey[it.Key] = it
	}
	n := h.next
	for i, keys := range f.steps {
		var step []CarryItem
		var names []string
		for _, k := range keys {
			if it, ok := byKey[k]; ok {
				step = append(step, it)
				names = append(names, k)
			}
		}
		if len(step) == 0 {
			continue
		}
		gid := carryWaveGid(job, n, 0)
		w := &CarryWrite{Wave: n, Phase: CarryPhasePreparing, Gids: []string{gid}, Items: names}
		if err := h.save(w); err != nil {
			return err
		}
		if f.failStep == i+1 {
			if err := h.save(nil); err != nil {
				return err
			}
			return f.stepErr
		}
		w.Phase = CarryPhaseCommitting
		if err := h.save(w); err != nil {
			return err
		}
		if f.cutStep == i+1 {
			if f.prepared == nil {
				f.prepared = map[string]fakePrepared{}
			}
			f.prepared[gid] = fakePrepared{record: carryWaveRecord(job, n), items: step}
			return f.stepErr
		}
		f.commitLocked(carryWaveRecord(job, n), step)
		w.Phase = carryPhaseCommitted
		_ = h.save(w)
		n++
	}
	return nil
}

func (f *fakeCarryDB) LoginRoles(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("login-roles")
	if f.rolesErr != nil {
		return nil, f.rolesErr
	}
	return append([]string(nil), f.roles...), nil
}

func (f *fakeCarryDB) CutLogins(_ context.Context, roles []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("logins-off")
	if f.locked == nil {
		f.locked = map[string]bool{}
	}
	// A failure part way still leaves the first role off, as a cut that stops on a
	// session it can't end does.
	for i, r := range roles {
		if f.cutErr != nil && i > 0 {
			break
		}
		f.locked[r] = true
	}
	return f.cutErr
}

func (f *fakeCarryDB) RestoreLogins(_ context.Context, roles []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("logins-on")
	f.restores++
	if f.restoreFails > 0 {
		f.restoreFails--
		return f.restoreErr
	}
	for _, r := range roles {
		delete(f.locked, r)
	}
	return nil
}

func (f *fakeCarryDB) step(s string) {
	if f.order != nil {
		*f.order = append(*f.order, s)
	}
}

func (f *fakeCarryDB) Schema(context.Context) (map[string]CarryLiveTable, error) {
	return f.schema, nil
}

func (f *fakeCarryDB) Read(_ context.Context, tables []string) (CarryData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("carry-read")
	if f.readErr != nil {
		return nil, f.readErr
	}
	out := CarryData{}
	for _, n := range tables {
		if t, ok := f.live[n]; ok {
			out[n] = t
		}
	}
	return out, nil
}

func (f *fakeCarryDB) Rows(_ context.Context, items []CarryItem) (map[string][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rowsErr != nil {
		return nil, f.rowsErr
	}
	f.rowsCalls++
	if f.onRows != nil {
		f.onRows(f, f.rowsCalls)
	}
	out := map[string][]string{}
	unread := &CarryUnreadError{}
	for _, it := range items {
		if reason, ok := f.unread[it.Key]; ok {
			unread.add([]CarryItem{it}, reason)
			continue
		}
		if r, ok := f.rows[it.Key]; ok {
			out[it.Key] = r
		}
	}
	if len(unread.Items) > 0 {
		return out, unread
	}
	return out, nil
}

// Lookup answers from live: each table's ForeignKeys, and the first row of a table whose
// column holds the value.
func (f *fakeCarryDB) Lookup(_ context.Context, want []CarryLookup) (CarryLookupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := CarryLookupResult{ForeignKeys: map[string][]CarryForeignKey{}, Found: make([]CarryLookupRows, len(want))}
	for name, t := range f.live {
		if len(t.ForeignKeys) > 0 {
			res.ForeignKeys[name] = t.ForeignKeys
		}
	}
	for i, w := range want {
		t := f.live[w.Table]
		if t == nil {
			continue
		}
		ci, ok := carryIndex(t.Columns)[w.Column]
		if !ok {
			continue
		}
		res.Found[i] = CarryLookupRows{Columns: t.Columns, Rows: map[string][]string{}}
		for _, v := range w.Values {
			for _, row := range t.Rows {
				if row[ci] == v {
					res.Found[i].Rows[v] = row
					break
				}
			}
		}
	}
	return res, nil
}

func (f *fakeCarryDB) Committed(_ context.Context, job string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.committedErr != nil {
		return false, f.committedErr
	}
	if f.openReads > 0 {
		f.openReads--
		return false, ErrCarryWriteOpen
	}
	// A prepared transaction of the write leaves its outcome open.
	for gid := range f.prepared {
		if strings.HasPrefix(gid, carryWriteName(job)+"-") {
			return false, ErrCarryWriteOpen
		}
	}
	return f.commits[job], nil
}

func (f *fakeCarryDB) StorageVersions(_ context.Context, objects []CarryObject) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	versions := make([]string, len(objects))
	for i, obj := range objects {
		versions[i] = f.storageVersion(obj)
	}
	return versions, nil
}

func (f *fakeCarryDB) storageVersion(obj CarryObject) string {
	if obj.Location != nil {
		return f.storageVersions[obj.Location.BackendID]
	}
	return f.storageVersions[obj.BackendID]
}

func (f *fakeCarryDB) Apply(ctx context.Context, job string, items []CarryItem, forced map[string]carryLive) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.step("apply")
	storage, _ := ctx.Value(carryStorageKey{}).(map[string]carryStorageCheck)
	for _, check := range storage {
		if f.storageVersion(check.object) != check.version {
			return errors.New(carryStorageChanged)
		}
	}
	f.forced = append(f.forced, forced)
	if f.applyHook != nil {
		if err := f.applyHook(); err != nil {
			return err
		}
	}
	if f.applyErr != nil {
		return f.applyErr
	}
	if f.steps != nil {
		return f.applySteps(ctx, job, items)
	}
	f.applied = append(f.applied, items)
	if f.commits == nil {
		f.commits = map[string]bool{}
	}
	f.commits[job] = true
	if f.lostAnswer != nil {
		defer func() { err = f.lostAnswer }()
	}
	for _, it := range items {
		if it.Op == CarryDeleted {
			delete(f.rows, it.Key)
			continue
		}
		cols, _ := carryRowOf(it)
		at := carryIndex(it.SavedColumns)
		row := make([]string, len(cols))
		for i, c := range cols {
			if j, ok := at[c]; ok {
				row[i] = it.Saved[j]
			} else {
				row[i] = CarryNull
			}
		}
		f.rows[it.Key] = row
	}
	return nil
}

const carryTestSet = "carry-20261211T010203Z-00000000000000aa"

var carryPR = []string{"kind", "id", "body", "matter_id"}

// carryFixture is a set that holds one item of every status.
func carryFixture() (CarrySet, *fakeCarryDB) {
	pr := func(key, op, id string, saved, restored []string) CarryItem {
		it := CarryItem{Key: key, Table: "core.practice_records", Kind: "time", RecordID: id, MatterID: "m1", Op: op, KeyColumns: []string{"kind", "id"}}
		if saved != nil {
			it.SavedColumns, it.Saved = carryPR, saved
		}
		if restored != nil {
			it.RestoredColumns, it.Restored = carryPR, restored
		}
		if op == CarryChanged {
			it.Fields = []string{"body"}
		}
		return it
	}
	audit := func(key, entity string) CarryItem {
		return CarryItem{Key: key, Table: "core.audit_log", RecordID: key, Op: CarryAdded, History: true, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "entity_id", "action"}, Saved: []string{key, entity, "update"}}
	}
	set := CarrySet{ID: carryTestSet, RestoreID: "restore-20261211T010203Z-00000000000000aa",
		BackupID: "20261201T000000Z-0000000000000001", SafetyID: "20261211T010200Z-0000000000000002",
		CreatedAt: time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC),
		Items: []CarryItem{
			pr("pending", CarryAdded, "r1", []string{"time", "r1", "{}", "m1"}, nil),
			pr("same", CarryChanged, "r2", []string{"time", "r2", "new", "m1"}, []string{"time", "r2", "old", "m1"}),
			pr("changed", CarryChanged, "r3", []string{"time", "r3", "new", "m1"}, []string{"time", "r3", "old", "m1"}),
			pr("taken", CarryAdded, "r4", []string{"time", "r4", "{}", "m1"}, nil),
			pr("gone", CarryDeleted, "r5", nil, []string{"time", "r5", "old", "m1"}),
			{Key: "notable", Table: "core.new_things", RecordID: "n1", Op: CarryAdded, SavedColumns: []string{"id"}, Saved: []string{"n1"}},
			{Key: "nocol", Table: "core.time_entries", RecordID: "t1", Op: CarryAdded, KeyColumns: []string{"id"},
				SavedColumns: []string{"id", "minutes", "billable"}, Saved: []string{"t1", "30", "t"}},
			{Key: "nullcol", Table: "core.time_entries", RecordID: "t2", Op: CarryAdded, KeyColumns: []string{"id"},
				SavedColumns: []string{"id", "minutes", "billable"}, Saved: []string{"t2", "30", CarryNull}},
			{Key: "sealed", Table: "core.trust_ledger", RecordID: "l1", Op: CarryChanged, KeyColumns: []string{"id"},
				SavedColumns: []string{"id", "amount"}, Saved: []string{"l1", "5"}, RestoredColumns: []string{"id", "amount"}, Restored: []string{"l1", "4"}},
			pr("done", CarryAdded, "r6", []string{"time", "r6", "{}", "m1"}, nil),
			pr("skip", CarryAdded, "r7", []string{"time", "r7", "{}", "m1"}, nil),
			audit("h1", "r1"),
			audit("h2", "r1"),
			audit("h3", "r7"),
		},
	}
	db := &fakeCarryDB{
		schema: map[string]CarryLiveTable{
			"core.practice_records": {Columns: carryPR, Key: []string{"kind", "id"}},
			"core.time_entries":     {Columns: []string{"id", "minutes"}, Key: []string{"id"}},
			"core.trust_ledger":     {Columns: []string{"id", "amount"}, Key: []string{"id"}, AppendOnly: true},
			"core.audit_log":        {Columns: []string{"id", "entity_id", "action"}, Key: []string{"id"}, AppendOnly: true},
		},
		rows: map[string][]string{
			"same":    {"time", "r2", "old", "m1"},
			"changed": {"time", "r3", "edited", "m1"},
			"taken":   {"time", "r4", "{}", "m1"},
			"gone":    {"time", "r5", "old", "m1"},
		},
	}
	return set, db
}

func testCarryover(t *testing.T) (*Carryover, *fakeCarryDB, *scriptRuntime, *[]string) {
	t.Helper()
	return testCarryoverWith(t, nil)
}

// testCarryoverWith is testCarryover with edit run on the fixture before it is saved.
func testCarryoverWith(t *testing.T, edit func(*CarrySet, *fakeCarryDB)) (*Carryover, *fakeCarryDB, *scriptRuntime, *[]string) {
	t.Helper()
	set, db := carryFixture()
	if edit != nil {
		edit(&set, db)
	}
	var order []string
	db.order = &order
	rt := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}}
	c := &Carryover{
		Store:   testCarryStore(t),
		DB:      db,
		Runtime: rt,
		Outbox:  OpenOutbox(filepath.Join(t.TempDir(), "outbox.jsonl")),
		Gate:    &Gate{},
		Now:     func() time.Time { return time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) },
	}
	if err := c.Store.Save(set); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.Mark(set.ID, []string{"done"}, CarryMark{State: CarryApplied, Job: "job-x"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.Mark(set.ID, []string{"skip"}, CarryMark{State: CarryLeftOut, By: "u1"}); err != nil {
		t.Fatal(err)
	}
	return c, db, rt, &order
}

func carryStatuses(d CarryDetail) map[string]CarryItemView {
	out := map[string]CarryItemView{}
	for _, it := range d.Items {
		out[it.Key] = it
	}
	return out
}

func TestCarryDetailStatuses(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pending": CarryPending, "same": CarryPending, "changed": CarryConflict, "taken": CarryConflict,
		"gone": CarryPending, "notable": CarryWaiting, "nocol": CarryWaiting, "nullcol": CarryPending,
		"sealed": CarryRefused, "done": CarryApplied, "skip": CarryLeftOut,
	}
	got := carryStatuses(d)
	if len(got) != len(want) {
		t.Fatalf("items %d, want %d (history rows are not listed)", len(got), len(want))
	}
	for k, st := range want {
		if got[k].Status != st {
			t.Errorf("%s: %s (%s), want %s", k, got[k].Status, got[k].Reason, st)
		}
	}
	if !strings.Contains(got["nocol"].Reason, "billable") || strings.Contains(got["nocol"].Reason, "minutes") {
		t.Errorf("nocol reason %q", got["nocol"].Reason)
	}
	if !strings.Contains(got["notable"].Reason, "core.new_things") {
		t.Errorf("notable reason %q", got["notable"].Reason)
	}
	if !strings.Contains(got["changed"].Reason, "changed after the restore") {
		t.Errorf("changed reason %q", got["changed"].Reason)
	}
	if got["pending"].HistoryCount != 2 || got["skip"].HistoryCount != 1 || got["same"].HistoryCount != 0 {
		t.Errorf("history counts %d %d %d", got["pending"].HistoryCount, got["skip"].HistoryCount, got["same"].HistoryCount)
	}
	if got["done"].Mark == nil || got["done"].Mark.Job != "job-x" || got["skip"].Mark == nil || got["skip"].Mark.By != "u1" {
		t.Errorf("marks %+v %+v", got["done"].Mark, got["skip"].Mark)
	}
	if got["pending"].MatterID != "m1" || got["pending"].Kind != "time" || got["same"].Fields[0] != "body" {
		t.Errorf("%+v", got["pending"])
	}
	wantCounts := CarryCounts{Pending: 4, Applied: 1, Waiting: 2, Conflict: 2, LeftOut: 1, Refused: 1}
	if d.Counts != wantCounts || d.History != 3 {
		t.Fatalf("counts %+v history %d", d.Counts, d.History)
	}
	list, err := c.List(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	if list[0].Counts != (CarryCounts{Pending: 9, Applied: 1, LeftOut: 1}) || list[0].History != 3 {
		t.Fatalf("list counts %+v", list[0].Counts)
	}
}

func TestCarryBringBackRefusesAndForces(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	ctx := t.Context()
	for _, key := range []string{"notable", "sealed", "done", "changed"} {
		_, err := c.BringBack(ctx, carryTestSet, []string{key}, nil, false, false, "u1")
		var refusal *CarryRefusal
		if !errors.As(err, &refusal) || len(refusal.Items) != 1 || refusal.Items[0] != key {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if _, err := c.BringBack(ctx, carryTestSet, []string{"h1"}, nil, false, false, "u1"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("history key: %v", err)
	}
	if _, err := c.BringBack(ctx, carryTestSet, []string{"nope"}, nil, false, false, "u1"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown key: %v", err)
	}
	if _, err := c.BringBack(ctx, "carry-20261211T010203Z-00000000000000ff", nil, nil, true, false, "u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing set: %v", err)
	}
	job, err := c.BringBack(ctx, carryTestSet, []string{"changed"}, nil, false, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "completed" || got.Applied != 1 || !got.Force {
		t.Fatalf("%+v %v", got, err)
	}
	// Apply gets the live row the admin chose to replace, so it checks it again inside
	// the write.
	if len(db.forced) != 1 {
		t.Fatalf("Apply calls %d", len(db.forced))
	}
	if was, ok := db.forced[0]["changed"]; !ok || !was.found || strings.Join(was.row, ",") != "time,r3,edited,m1" || len(db.forced[0]) != 1 {
		t.Fatalf("forced %+v", db.forced[0])
	}
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if st := carryStatuses(d)["changed"]; st.Status != CarryApplied || st.Mark.Job != job.ID || st.Mark.By != "u1" {
		t.Fatalf("%+v", st)
	}
}

func TestCarryBringBackAllJob(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "running" || !ValidCarryJobID(job.ID) {
		t.Fatalf("%+v", job)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	// pending, same, gone and nullcol, with the two history rows of r1. h3 belongs to a
	// record that was left out, so it stays out with that record.
	want := []string{"pending", "same", "gone", "nullcol", "h1", "h2"}
	if got.Status != "completed" || got.Applied != len(want) || strings.Join(got.Items, ",") != strings.Join(want, ",") {
		t.Fatalf("%+v", got)
	}
	if len(got.Stopped) != 1 || got.Stopped[0] != "core-1" || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	seq := strings.Join(*order, " ")
	if !strings.Contains(seq, "stop:core-1") || strings.Index(seq, "stop:core-1") > strings.Index(seq, "apply") || strings.Index(seq, "apply") > strings.Index(seq, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
	if rt.states["core-1"] != "running" || len(db.applied) != 1 {
		t.Fatalf("%v %d", rt.states, len(db.applied))
	}
	st, _ := c.Store.State(carryTestSet)
	for _, k := range want {
		if st.Marks[k].State != CarryApplied || st.Marks[k].Job != job.ID {
			t.Fatalf("%s %+v", k, st.Marks[k])
		}
	}
	if st.Marks["skip"].State != CarryLeftOut {
		t.Fatalf("left-out item brought back: %+v", st.Marks["skip"])
	}
	if _, err := c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1"); err == nil {
		t.Fatal("a second bring-back of all found more to write")
	}
}

func TestCarryBringBackKeyReplaysAcceptedJob(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	ctx := t.Context()
	first, err := c.bringBackKeyed(ctx, carryTestSet, nil, nil, true, false, "u1", "lost-reply")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	// A completed job is found from durable state, even though the same
	// selection no longer contains the records that were originally pending.
	got, err := c.bringBackKeyed(ctx, carryTestSet, nil, nil, true, false, "u1", "lost-reply")
	if err != nil || got.ID != first.ID || len(db.applied) != 1 {
		t.Fatalf("replay returned job %q, writes %d, error %v", got.ID, len(db.applied), err)
	}
	if _, err := c.bringBackKeyed(ctx, carryTestSet, nil, nil, true, true, "u1", "lost-reply"); !errors.Is(err, errCarryKeyConflict) {
		t.Fatalf("expected conflict after changing the request: %v", err)
	}
}

type carryRecheckTimeoutDB struct {
	*fakeCarryDB
}

func (f carryRecheckTimeoutDB) Rows(ctx context.Context, items []CarryItem) (map[string][]string, error) {
	if _, bounded := ctx.Deadline(); bounded {
		return nil, context.DeadlineExceeded
	}
	return f.fakeCarryDB.Rows(ctx, items)
}

func TestCarryBringBackRecheckTimeoutRestartsCore(t *testing.T) {
	c, db, rt, _ := testCarryover(t)
	c.DB = carryRecheckTimeoutDB{db}
	db.roles = []string{"module-role"}
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "failed" || !strings.Contains(got.Error, "deadline exceeded") {
		t.Fatalf("recheck result: %+v %v", got, err)
	}
	if len(db.applied) != 0 || len(db.locked) != 0 || rt.states["core-1"] != "running" {
		t.Fatal("timeout must write nothing, restore logins and restart Core")
	}
}

func TestCarryBringBackApplyFailureRestartsCores(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.applyErr = errors.New("psql: insert failed on core.practice_records")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "failed" || got.Applied != 0 || !strings.Contains(got.Error, "Nothing was written") {
		t.Fatalf("%+v", got)
	}
	if !containsStep(*order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("core not restarted: %v", *order)
	}
	st, _ := c.Store.State(carryTestSet)
	for k, m := range st.Marks {
		if m.State == CarryApplied && k != "done" {
			t.Fatalf("%s marked applied after a failed apply", k)
		}
	}
	notices, _ := c.Outbox.List()
	if len(notices) != 1 || notices[0].Subject != "Bringing back saved work failed" {
		t.Fatalf("%+v", notices)
	}
	if _, release := c.Gate.Try(); !release {
		t.Fatal("gate still held")
	}
}

func TestCarryBringBackBusyGate(t *testing.T) {
	c, _, _, order := testCarryover(t)
	release, ok := c.Gate.Try()
	if !ok {
		t.Fatal("gate")
	}
	defer release()
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); !errors.Is(err, ErrBusy) {
		t.Fatalf("%v", err)
	}
	if len(*order) != 0 {
		t.Fatalf("busy bring-back touched something: %v", *order)
	}
}

func TestCarryLeaveOutAndUndo(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	ctx := t.Context()
	d, err := c.LeaveOut(ctx, carryTestSet, []string{"pending", "changed"}, nil, false, false, "u2")
	if err != nil {
		t.Fatal(err)
	}
	got := carryStatuses(d)
	if got["pending"].Status != CarryLeftOut || got["changed"].Status != CarryLeftOut || got["pending"].Mark.By != "u2" {
		t.Fatalf("%+v", got)
	}
	_, err = c.LeaveOut(ctx, carryTestSet, []string{"done"}, nil, false, false, "u2")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("left out an applied item: %v", err)
	}
	// A left-out item can still be named and brought back.
	if _, err := c.BringBack(ctx, carryTestSet, []string{"pending"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	d, err = c.LeaveOut(ctx, carryTestSet, nil, nil, true, true, "u2")
	if err != nil {
		t.Fatal(err)
	}
	got = carryStatuses(d)
	if got["pending"].Status != CarryApplied || got["changed"].Status != CarryConflict || got["skip"].Status != CarryPending {
		t.Fatalf("%+v", got)
	}
}

func TestCarryRecoverRunningJob(t *testing.T) {
	for _, tc := range []struct {
		name    string
		written bool
		status  string
		subject string
	}{
		{"committed", true, "completed", "Saved work was brought back"},
		{"not committed", false, "interrupted", "Bringing back saved work was interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, rt, order := testCarryover(t)
			rt.states = map[string]string{"core-1": "exited"}
			job := CarryJob{ID: "job-20261211T020000Z-0000000000000001", SetID: carryTestSet, Status: "running",
				Items: []string{"pending", "gone", "h1"}, Stopped: []string{"core-1"}, By: "u1"}
			if err := c.Store.PutJob(carryTestSet, job); err != nil {
				t.Fatal(err)
			}
			// Rows that read as written prove nothing: only the job's commit row does.
			db.rows["pending"] = []string{"time", "r1", "{}", "m1"}
			db.rows["h1"] = []string{"h1", "r1", "update"}
			delete(db.rows, "gone")
			if tc.written {
				db.commits = map[string]bool{job.ID: true}
			}
			if err := c.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !containsStep(*order, "restart:core-1") {
				t.Fatalf("stopped core not started: %v", *order)
			}
			got, _ := c.Job(carryTestSet, job.ID)
			if got.Status != tc.status || got.Finished.IsZero() {
				t.Fatalf("%+v", got)
			}
			st, _ := c.Store.State(carryTestSet)
			if applied := st.Marks["pending"].State == CarryApplied; applied != tc.written {
				t.Fatalf("pending marked applied %v", applied)
			}
			notices, _ := c.Outbox.List()
			if len(notices) != 1 || notices[0].Subject != tc.subject {
				t.Fatalf("%+v", notices)
			}
		})
	}
}

func TestCarryCollectSavesOnlyWhenThereIsWork(t *testing.T) {
	store := testStore(t)
	meta, err := store.Create(t.Context(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	set, db := carryFixture()
	db.live = CarryData{"core.practice_records": {Name: "core.practice_records"}}
	var keptTables []string
	c := &Carryover{
		Store:   &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }},
		Backups: store, DB: db, Gate: &Gate{},
		Parse: func(r io.Reader, keep func(string) bool) (CarryData, error) {
			raw, _ := io.ReadAll(r)
			if !strings.Contains(string(raw), "core.synthetic_items") {
				t.Errorf("parsed %q, not the safety backup's dump", raw)
			}
			for _, name := range []string{"core.practice_records", "core.sessions", "mod_x.sessions"} {
				if keep(name) {
					keptTables = append(keptTables, name)
				}
			}
			return CarryData{"core.practice_records": {Name: "core.practice_records"}, "core.sessions": {Name: "core.sessions"}}, nil
		},
	}
	var diffed []string
	c.Diff = func(saved, restored CarryData) []CarryItem {
		for name := range saved {
			diffed = append(diffed, name)
		}
		if _, ok := restored["core.practice_records"]; !ok {
			t.Error("live data not passed to diff")
		}
		return set.Items
	}
	rec := RestoreRecord{ID: "restore-20261211T010203Z-00000000000000aa", BackupID: "20261201T000000Z-0000000000000001"}
	got, err := c.Collect(t.Context(), rec, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != carryTestSet || got.SafetyID != meta.ID || len(got.Items) != len(set.Items) {
		t.Fatalf("%+v", got)
	}
	if strings.Join(keptTables, ",") != "core.practice_records,mod_x.sessions" || strings.Join(diffed, ",") != "core.practice_records" {
		t.Fatalf("kept %v diffed %v", keptTables, diffed)
	}
	if _, _, err := c.Store.Load(carryTestSet); err != nil {
		t.Fatal(err)
	}
	c.Diff = func(CarryData, CarryData) []CarryItem { return nil }
	rec.ID = "restore-20261211T010203Z-00000000000000bb"
	if got, err := c.Collect(t.Context(), rec, meta.ID); err != nil || len(got.Items) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, _, err := c.Store.Load(CarrySetID(rec.ID)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty set saved: %v", err)
	}
}

// carryRestoreHarness is an Operations that restores through ApplyDump with a carry-over
// whose Parse and Diff return the fixture.
func carryRestoreHarness(t *testing.T, withCarry bool) (*Operations, *Carryover, *scriptRuntime, *[]string, *int) {
	t.Helper()
	store := testStore(t)
	dir := t.TempDir()
	var order []string
	rt := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}}
	outbox := OpenOutbox(filepath.Join(dir, "outbox.jsonl"))
	gate := &Gate{}
	parsed := 0
	set, db := carryFixture()
	db.order = &order
	carry := &Carryover{
		Store:   &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }},
		Backups: store, DB: db, Runtime: rt, Outbox: outbox, Gate: gate,
		Parse: func(io.Reader, func(string) bool) (CarryData, error) {
			parsed++
			return CarryData{"core.practice_records": {Name: "core.practice_records"}}, nil
		},
		Diff: func(CarryData, CarryData) []CarryItem { return set.Items },
	}
	ops := &Operations{
		Store: store, Gate: gate, Now: store.Now, Runtime: rt, Outbox: outbox,
		Journal: OpenJournal(filepath.Join(dir, "restore-journal.jsonl")),
		Ledger:  OpenLedger(filepath.Join(dir, "ledger.jsonl")),
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(context.Context, io.Reader) error {
			order = append(order, "apply-dump")
			return nil
		},
	}
	if withCarry {
		ops.Carryover = carry
	}
	return ops, carry, rt, &order, &parsed
}

func carryStepIndex(order []string, step string) int {
	for i, s := range order {
		if s == step {
			return i
		}
	}
	return -1
}

func TestRestoreCollectsCarryoverBeforeWritersStart(t *testing.T) {
	ops, carry, _, order, _ := carryRestoreHarness(t, true)
	meta, err := ops.Store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(t.Context(), meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	stop, read, start := carryStepIndex(*order, "stop:core-1"), carryStepIndex(*order, "carry-read"), carryStepIndex(*order, "restart:core-1")
	if stop < 0 || read < stop || start < read || read < carryStepIndex(*order, "apply-dump") {
		t.Fatalf("carry-over must run after the swap and before the core starts: %v", *order)
	}
	set, _, err := carry.Store.Load(CarrySetID(rec.ID))
	if err != nil {
		t.Fatal(err)
	}
	if set.RestoreID != rec.ID || set.BackupID != meta.ID || set.SafetyID == "" || set.SafetyID == meta.ID {
		t.Fatalf("%+v", set)
	}
	if _, err := ops.Store.lookup(set.SafetyID); err != nil {
		t.Fatalf("set names a safety backup that isn't there: %v", err)
	}
	notices, _ := ops.Outbox.List()
	var found bool
	for _, n := range notices {
		if n.Subject == "Work saved after the backup is waiting on the Backups tab" {
			found = true
			if !strings.Contains(n.Body, "new records") || !strings.Contains(n.Body, set.SafetyID) {
				t.Fatalf("%q", n.Body)
			}
		}
	}
	if !found {
		t.Fatalf("no notice: %+v", notices)
	}
	item, ok, err := ops.Journal.Latest(rec.ID)
	if err != nil || !ok || item.SafetyID != "" {
		t.Fatalf("journal still owes the carry-over: %+v %v", item, err)
	}
}

func TestRestoreCarryoverFailureStillCompletes(t *testing.T) {
	ops, carry, _, order, _ := carryRestoreHarness(t, true)
	carry.Parse = func(io.Reader, func(string) bool) (CarryData, error) {
		return nil, errors.New("dump line 12: unexpected end of COPY data")
	}
	meta, err := ops.Store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(t.Context(), meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if !containsStep(*order, "restart:core-1") {
		t.Fatalf("%v", *order)
	}
	item, _, _ := ops.Journal.Latest(rec.ID)
	notices, _ := ops.Outbox.List()
	if len(notices) != 1 || !strings.Contains(notices[0].Body, "couldn't list the work saved after the backup") || !strings.Contains(notices[0].Body, "unexpected end of COPY data") {
		t.Fatalf("%+v", notices)
	}
	if list, _ := carry.Store.List(); len(list) != 0 || item.SafetyID != "" {
		t.Fatalf("%+v %+v", list, item)
	}
}

func TestRecoveredRestoreCollectsOnlyWhileCoresAreStopped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   string
		collect bool
	}{
		{"core still stopped", "exited", true},
		{"core already started", "running", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, carry, rt, order, parsed := carryRestoreHarness(t, false)
			rt.health = errors.New("core is not healthy")
			meta, err := ops.Store.Create(t.Context(), reasonManual)
			if err != nil {
				t.Fatal(err)
			}
			rec, err := ops.Restore(t.Context(), meta.ID)
			if err == nil || rec.Status != "running" {
				t.Fatalf("%+v %v", rec, err)
			}
			item, _, _ := ops.Journal.Latest(rec.ID)
			if item.SafetyID == "" || item.Phase != phaseApplied {
				t.Fatalf("%+v", item)
			}
			rt.health = nil
			rt.states["core-1"] = tc.state
			*order = nil
			next := &Operations{Store: ops.Store, Gate: carry.Gate, Runtime: rt, Journal: ops.Journal, Ledger: ops.Ledger, Outbox: ops.Outbox, Now: ops.Now, Carryover: carry}
			if err := next.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, ok, err := next.LookupRestore(rec.ID)
			if err != nil || !ok || got.Status != "completed" {
				t.Fatalf("%+v %v", got, err)
			}
			_, _, lerr := carry.Store.Load(CarrySetID(rec.ID))
			notices, _ := ops.Outbox.List()
			last := notices[len(notices)-1]
			if tc.collect {
				if *parsed != 1 || lerr != nil || carryStepIndex(*order, "carry-read") > carryStepIndex(*order, "restart:core-1") {
					t.Fatalf("parsed %d %v %v", *parsed, lerr, *order)
				}
				if last.Subject != "Work saved after the backup is waiting on the Backups tab" {
					t.Fatalf("%+v", last)
				}
			} else {
				if *parsed != 0 || !errors.Is(lerr, ErrNotFound) {
					t.Fatalf("collected after the core started: %d %v", *parsed, lerr)
				}
				if !strings.Contains(last.Body, "core started again") || !strings.Contains(last.Body, item.SafetyID) {
					t.Fatalf("%+v", last)
				}
			}
			item, _, _ = ops.Journal.Latest(rec.ID)
			if item.SafetyID != "" {
				t.Fatalf("%+v", item)
			}
			// A second recovery has nothing left to do.
			if err := next.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			if again, _ := ops.Outbox.List(); len(again) != len(notices) {
				t.Fatalf("second recovery mailed again: %+v", again[len(notices):])
			}
		})
	}
}

// A leave-out waits for the gate, so it can't mark items a bring-back is choosing or
// writing at the same moment.
func TestCarryLeaveOutWhileBusy(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	release, ok := c.Gate.Try()
	if !ok {
		t.Fatal("gate busy")
	}
	_, err := c.LeaveOut(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u2")
	release()
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("leave-out ran while the gate was held: %v", err)
	}
	st, err := c.Store.State(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if _, marked := st.Marks["pending"]; marked {
		t.Fatalf("busy leave-out marked an item: %+v", st.Marks["pending"])
	}
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u2"); err != nil {
		t.Fatal(err)
	}
}

func TestCarryApplyLostAnswerCommitted(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	db.lostAnswer = errors.New("psql: server closed the connection unexpectedly")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Applied != len(got.Items) || got.Unconfirmed {
		t.Fatalf("%+v", got)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("committed write not marked: %+v", st.Marks["pending"])
	}
}

func TestCarryApplyLostAnswerUnconfirmedSettles(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.lostAnswer = errors.New("psql: server closed the connection unexpectedly")
	db.committedErr = errors.New("psql: could not connect to server")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || strings.Contains(got.Error, "Nothing was written") {
		t.Fatalf("lost answer recorded as an outcome: %+v", got)
	}
	// The write isn't settled, so the core stays stopped and the job owes its start.
	if containsStep(*order, "restart:core-1") || rt.states["core-1"] == "running" || !got.Restart || !got.HeldNotice {
		t.Fatalf("core started before the write settled: %v %+v", *order, got)
	}
	if n := carryNoticeCount(t, c, "Togavsu is finishing a bring-back"); n != 1 {
		t.Fatalf("held notices %d", n)
	}
	if release, ok := c.Gate.Try(); !ok {
		t.Fatal("gate still held")
	} else {
		release()
	}
	// While the record can't be read, changes to the list wait.
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"skip"}, nil, false, false, "u1"); !errors.Is(err, ErrBusy) {
		t.Fatalf("leave-out ran past an unconfirmed write: %v", err)
	}
	if err := c.Delete(t.Context(), carryTestSet); !errors.Is(err, ErrBusy) {
		t.Fatalf("delete ran past an unconfirmed write: %v", err)
	}
	// Once the database answers, the next request settles the job from the record.
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"skip"}, nil, false, true, "u1"); err != nil {
		t.Fatal(err)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Applied != len(got.Items) || got.Unconfirmed || !got.Restart {
		t.Fatalf("%+v", got)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied || st.Marks["pending"].Job != job.ID {
		t.Fatalf("%+v", st.Marks["pending"])
	}
	// The request records the outcome; the scheduled retry starts the core, after it
	// settles the write again.
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if carryStepAt(t, *order, "end-write") > carryStepAt(t, *order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("order %v", *order)
	}
	if n := carryNoticeCount(t, c, "Togavsu is finishing a bring-back"); n != 1 {
		t.Fatalf("held notices %d", n)
	}
}

// A lost answer while the write's session is still open is never read as "not
// written": the job ends the session first (EndWrite), then reads the commit record, and
// records the outcome only then; the core starts after that.
func TestCarryApplyLostAnswerWaitsForSession(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	c.pause = func(time.Duration) {}
	db.lostAnswer = errors.New("psql: server closed the connection unexpectedly")
	// Without EndWrite these reads would find the session open every time.
	db.openReads = 100
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || got.Restart || db.endWrites == 0 {
		t.Fatalf("job %+v, %d session ends", got, db.endWrites)
	}
	if carryStepAt(t, *order, "end-write") > carryStepAt(t, *order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("order %v", *order)
	}
}

// Every write is settled before the cores start, also one that answered without an
// error: a write's session that lingers is ended first.
func TestCarrySettleBeforeStartNormalPath(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.roles = []string{"mod_a_1234"}
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Restart || len(got.LockedRoles) != 0 || rt.states["core-1"] != "running" {
		t.Fatalf("%+v", got)
	}
	apply := carryStepAt(t, *order, "apply")
	end := carryStepAt(t, *order, "end-write")
	on := carryStepAt(t, *order, "logins-on")
	start := carryStepAt(t, *order, "restart:core-1")
	if !(apply < end && end < on && on < start) {
		t.Fatalf("order %v", *order)
	}
}

// A failed write is settled before the cores start too.
func TestCarrySettleBeforeStartFailedWrite(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.applyErr = errors.New("psql: insert failed")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "failed" || got.Restart || rt.states["core-1"] != "running" {
		t.Fatalf("%+v", got)
	}
	if carryStepAt(t, *order, "apply") > carryStepAt(t, *order, "end-write") || carryStepAt(t, *order, "end-write") > carryStepAt(t, *order, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
}

// A write that answered but whose sessions can't be confirmed ended, because the
// database stopped answering right after, is recorded as written; its cores stay
// stopped and its logins off until the database answers, with one notice.
func TestCarrySettleHeldAfterWrite(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.roles = []string{"mod_a_1234"}
	db.onSettle = func(f *fakeCarryDB) {
		if f.endWrites == 1 {
			f.committedErr = errors.New("psql: could not connect to server")
		}
	}
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || !got.Restart || len(got.LockedRoles) != 1 || !strings.Contains(got.Error, "stays stopped") {
		t.Fatalf("%+v", got)
	}
	if containsStep(*order, "restart:core-1") || containsStep(*order, "logins-on") || rt.states["core-1"] == "running" {
		t.Fatalf("started before the write settled: %v", *order)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
	// The database is still down: every scheduled pass keeps the core stopped, and the
	// admin hears once.
	for range 3 {
		*order = nil
		if err := c.RetryRestarts(t.Context()); err == nil {
			t.Fatal("retry reported success while the database is down")
		}
		if containsStep(*order, "restart:core-1") || containsStep(*order, "logins-on") {
			t.Fatalf("started while the database is down: %v", *order)
		}
	}
	if n := carryNoticeCount(t, c, "Togavsu is finishing a bring-back"); n != 1 {
		t.Fatalf("held notices %d", n)
	}
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	end := carryStepAt(t, *order, "end-write")
	on := carryStepAt(t, *order, "logins-on")
	start := carryStepAt(t, *order, "restart:core-1")
	if !(end < on && on < start) || rt.states["core-1"] != "running" {
		t.Fatalf("order %v", *order)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Restart || len(got.LockedRoles) != 0 || carryJobOpen(got) {
		t.Fatalf("%+v", got)
	}
}

func TestCarryRecoverSettlesUnconfirmed(t *testing.T) {
	c, db, _, order := testCarryover(t)
	job := CarryJob{ID: "job-20261211T020000Z-0000000000000001", SetID: carryTestSet, Status: "running", Unconfirmed: true, Items: []string{"pending"}, By: "u1", Stopped: []string{"core-1"}}
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "failed" || got.Unconfirmed || !strings.Contains(got.Error, "Nothing was written") {
		t.Fatalf("%+v", got)
	}
	if containsStep(*order, "restart:core-1") {
		t.Fatalf("settling restarted a core: %v", *order)
	}
	_ = db
}

func TestCarryMarksNotSavedSettleFromCommitRecord(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	fail := errors.New("disk full")
	c.Store.failFinish = func() error { return fail }
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed {
		t.Fatalf("a write whose marks weren't saved reads as finished: %+v", got)
	}
	// The items can't be offered for a second write while the marks are missing.
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); !errors.Is(err, fail) {
		t.Fatalf("second bring-back went ahead: %v", err)
	}
	c.Store.failFinish = nil
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); err == nil {
		t.Fatal("the written item was offered again")
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed {
		t.Fatalf("%+v", got)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied || st.Marks["pending"].Job != job.ID {
		t.Fatalf("%+v", st.Marks["pending"])
	}
}

func TestCarryRecoverMarksCommittedRunningJob(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	id := "job-20261211T020000Z-0000000000000002"
	db.mu.Lock()
	if db.commits == nil {
		db.commits = map[string]bool{}
	}
	db.commits[id] = true
	db.mu.Unlock()
	job := CarryJob{ID: id, SetID: carryTestSet, Status: "running", Items: []string{"pending"}, By: "u1", Stopped: []string{"core-1"}}
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
	got, _ := c.Job(carryTestSet, id)
	if got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
}

func TestCarryRecoverRunningJobUnreadableRecord(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	rt.states = map[string]string{"core-1": "exited"}
	job := CarryJob{ID: "job-20261211T020000Z-0000000000000003", SetID: carryTestSet, Status: "running",
		Items: []string{"pending"}, Stopped: []string{"core-1"}, By: "u1"}
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	db.commits = map[string]bool{job.ID: true}
	db.committedErr = errors.New("psql: could not connect to server")
	if err := c.Recover(t.Context()); err == nil {
		t.Fatal("recovery reported a write it couldn't settle as finished")
	}
	// The write isn't settled, so the core stays stopped at startup.
	if containsStep(*order, "restart:core-1") || rt.states["core-1"] == "running" {
		t.Fatalf("stopped core started before the write settled: %v", *order)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || !got.Restart {
		t.Fatalf("recovery recorded an outcome it couldn't check: %+v", got)
	}
	if n := carryNoticeCount(t, c, "Togavsu is finishing a bring-back"); n != 1 {
		t.Fatalf("held notices %d", n)
	}
	if err := c.Delete(t.Context(), carryTestSet); !errors.Is(err, ErrBusy) {
		t.Fatalf("list deleted while its write is unchecked: %v", err)
	}
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"skip"}, nil, false, true, "u1"); err != nil {
		t.Fatal(err)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
}

func TestCarryApplyRetriesBusyLocks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		busy   int
		status string
	}{
		{"frees up", 2, "completed"},
		{"stays busy", carryLockTries, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, rt, order := testCarryover(t)
			var pauses int
			c.pause = func(time.Duration) { pauses++ }
			left := tc.busy
			db.applyHook = func() error {
				if left > 0 {
					left--
					return ErrCarryLockBusy
				}
				return nil
			}
			job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, _ := c.Job(carryTestSet, job.ID)
			if got.Status != tc.status {
				t.Fatalf("%+v", got)
			}
			if tc.status == "failed" && !strings.Contains(got.Error, "Nothing was written") {
				t.Fatalf("%+v", got)
			}
			if pauses != min(tc.busy, carryLockTries-1) {
				t.Fatalf("paused %d times", pauses)
			}
			if !containsStep(*order, "restart:core-1") || rt.states["core-1"] != "running" {
				t.Fatalf("core not restarted: %v", *order)
			}
		})
	}
}
