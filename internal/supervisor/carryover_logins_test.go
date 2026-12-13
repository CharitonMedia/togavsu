package supervisor

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCarryTerminationWaitsForDelayedExit(t *testing.T) {
	for _, test := range []struct {
		name string
		end  func(*testing.T, PsqlCarry) error
	}{
		{"write session", func(t *testing.T, db PsqlCarry) error { return db.EndWrite(t.Context(), "job-test") }},
		{"module login", func(t *testing.T, db PsqlCarry) error {
			return db.CutLogins(t.Context(), []string{"carry_test_module"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TOGAVSU_TEST_TERMINATION_COUNT", filepath.Join(t.TempDir(), "count"))
			bin := fakePsql(t, `
if ! grep -q pg_terminate_backend; then exit 0; fi
count=0
if [ -f "$TOGAVSU_TEST_TERMINATION_COUNT" ]; then
	read -r count < "$TOGAVSU_TEST_TERMINATION_COUNT"
fi
echo "$((count + 1))" > "$TOGAVSU_TEST_TERMINATION_COUNT"
if [ "$count" -lt 6 ]; then echo '123 true'; fi
`)
			if err := test.end(t, PsqlCarry{Bin: bin, URL: "postgres://test"}); err != nil {
				t.Fatalf("accepted signal was reported as refused: %v", err)
			}
		})
	}
}

// carryLoginJob runs a bring-back of "pending" with two logins to cut and records each
// Rows call as a step, so the recheck shows in the order. It returns the job as saved.
func carryLoginJob(t *testing.T, edit func(db *fakeCarryDB)) (*Carryover, *fakeCarryDB, CarryJob, []string) {
	t.Helper()
	c, db, _, order := testCarryover(t)
	db.roles = []string{"mod_a_1234", "mod_b_5678"}
	db.onRows = func(f *fakeCarryDB, _ int) { f.step("rows") }
	if edit != nil {
		edit(db)
	}
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c, db, got, *order
}

func carryStepAt(t *testing.T, order []string, step string) int {
	t.Helper()
	i := slices.Index(order, step)
	if i < 0 {
		t.Fatalf("no %s in %v", step, order)
	}
	return i
}

// The logins go off once the cores have stopped and before the recheck reads the rows,
// stay off through the write, and come back on before the cores start.
func TestCarryLoginsCutBetweenStopAndStart(t *testing.T) {
	var during []string
	_, db, job, order := carryLoginJob(t, func(db *fakeCarryDB) {
		db.applyHook = func() error {
			for r := range db.locked {
				during = append(during, r)
			}
			slices.Sort(during)
			return nil
		}
	})
	if job.Status != "completed" || job.Error != "" || len(job.LockedRoles) != 0 {
		t.Fatalf("%+v", job)
	}
	stop := carryStepAt(t, order, "stop:core-1")
	roles := carryStepAt(t, order, "login-roles")
	off := carryStepAt(t, order, "logins-off")
	recheck := slices.Index(order[stop:], "rows") + stop
	apply := carryStepAt(t, order, "apply")
	on := carryStepAt(t, order, "logins-on")
	start := carryStepAt(t, order, "restart:core-1")
	if recheck < stop || !(stop < roles && roles < off && off < recheck && recheck < apply && apply < on && on < start) {
		t.Fatalf("order %v", order)
	}
	if strings.Join(during, ",") != "mod_a_1234,mod_b_5678" || len(db.locked) != 0 {
		t.Fatalf("off during the write %v, still off %v", during, db.locked)
	}
}

// A failed write still turns the logins back on before the cores start.
func TestCarryLoginsRestoredOnApplyFailure(t *testing.T) {
	_, db, job, order := carryLoginJob(t, func(db *fakeCarryDB) { db.applyErr = errors.New("psql: insert failed") })
	if job.Status != "failed" || len(job.LockedRoles) != 0 {
		t.Fatalf("%+v", job)
	}
	if carryStepAt(t, order, "logins-on") > carryStepAt(t, order, "restart:core-1") || len(db.locked) != 0 {
		t.Fatalf("order %v locked %v", order, db.locked)
	}
}

// A cut that fails part way writes nothing, and the logins it turned off come back on.
func TestCarryLoginsCutFailureWritesNothing(t *testing.T) {
	_, db, job, order := carryLoginJob(t, func(db *fakeCarryDB) { db.cutErr = errors.New("the database refused to end a session") })
	if job.Status != "failed" || !strings.Contains(job.Error, "Nothing was written") || len(job.LockedRoles) != 0 {
		t.Fatalf("%+v", job)
	}
	if containsStep(order, "apply") || len(db.applied) != 0 {
		t.Fatalf("wrote after a failed cut: %v", order)
	}
	if !containsStep(order, "logins-on") || len(db.locked) != 0 || !containsStep(order, "restart:core-1") {
		t.Fatalf("order %v locked %v", order, db.locked)
	}
}

// A list that can't be read fails the job with nothing written and nothing cut.
func TestCarryLoginsListFailureWritesNothing(t *testing.T) {
	_, _, job, order := carryLoginJob(t, func(db *fakeCarryDB) { db.rolesErr = errors.New("psql: connection refused") })
	if job.Status != "failed" || !strings.Contains(job.Error, "Nothing was written") || containsStep(order, "logins-off") || containsStep(order, "apply") {
		t.Fatalf("%+v %v", job, order)
	}
}

// The list is saved before any login goes off; when that save fails nothing goes off.
func TestCarryCutLoginsSavesFirst(t *testing.T) {
	c, db, _, order := testCarryover(t)
	db.roles = []string{"mod_a_1234"}
	job := CarryJob{ID: "job-20261211T020000Z-0000000000000001", SetID: carryTestSet}
	var saved []string
	err := c.cutLogins(t.Context(), &job, func() error {
		saved = append([]string(nil), job.LockedRoles...)
		return errors.New("disk full")
	})
	if err == nil || len(job.LockedRoles) != 0 || containsStep(*order, "logins-off") || strings.Join(saved, ",") != "mod_a_1234" {
		t.Fatalf("err %v job %+v saved %v order %v", err, job, saved, *order)
	}
}

// A restore that fails keeps the list on the job and tells the admin; the scheduled
// retry turns the logins back on and then starts the core.
func TestCarryLoginsRestoreFailureIsRetried(t *testing.T) {
	c, db, job, order := carryLoginJob(t, func(db *fakeCarryDB) {
		db.restoreErr, db.restoreFails = errors.New("psql: connection refused"), 1
	})
	if job.Status != "completed" || strings.Join(job.LockedRoles, ",") != "mod_a_1234,mod_b_5678" || !strings.Contains(job.Error, "logins") {
		t.Fatalf("%+v", job)
	}
	if len(db.locked) != 2 || !job.Restart || !c.restarts.Load() || containsStep(order, "restart:core-1") {
		t.Fatalf("job %+v locked %v order %v", job, db.locked, order)
	}
	notices, _ := c.Outbox.List()
	if len(notices) != 1 || notices[0].Subject != "Saved work is back, but needs attention" || !strings.Contains(notices[0].Body, "logins") {
		t.Fatalf("%+v", notices)
	}
	*db.order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if len(got.LockedRoles) != 0 || len(db.locked) != 0 || got.Restart {
		t.Fatalf("%+v locked %v", got, db.locked)
	}
	order = *db.order
	if carryStepAt(t, order, "restart:core-1") <= carryStepAt(t, order, "logins-on") || db.restores != 2 {
		t.Fatalf("order %v, login restore attempts %d", order, db.restores)
	}
	notices, _ = c.Outbox.List()
	if len(notices) != 3 || notices[1].Subject != "Database logins are back on" || notices[2].Subject != "Togavsu is running again" {
		t.Fatalf("%+v", notices)
	}
}

func TestCarryRecoverKeepsRestartDutyUntilLoginsRestored(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	job := CarryJob{
		ID: "job-20261211T020000Z-0000000000000001", SetID: carryTestSet, Status: "running",
		Items: []string{"pending"}, Stopped: []string{"core-1"}, LockedRoles: []string{"mod_a_1234"},
	}
	rt.states = map[string]string{"core-1": "exited"}
	db.locked = map[string]bool{"mod_a_1234": true}
	db.commits = map[string]bool{job.ID: true}
	db.restoreErr, db.restoreFails = errors.New("database unavailable"), 1
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(t.Context()); !errors.Is(err, db.restoreErr) {
		t.Fatalf("recover: %v", err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "completed" || !got.Restart || len(got.LockedRoles) != 1 ||
		containsStep(*order, "restart:core-1") || !c.restarts.Load() {
		t.Fatalf("job %+v, order %v, err %v", got, *order, err)
	}
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err = c.Job(carryTestSet, job.ID)
	if err != nil || got.Restart || len(got.LockedRoles) != 0 || len(db.locked) != 0 ||
		carryStepAt(t, *order, "logins-on") >= carryStepAt(t, *order, "restart:core-1") {
		t.Fatalf("job %+v, locked %v, order %v, err %v", got, db.locked, *order, err)
	}
}

// A retry that still can't turn them on keeps the list and tries again later.
func TestCarryLoginsRetryKeepsListOnFailure(t *testing.T) {
	c, db, job, _ := carryLoginJob(t, func(db *fakeCarryDB) {
		db.restoreErr, db.restoreFails = errors.New("psql: connection refused"), 2
	})
	if err := c.RetryRestarts(t.Context()); err == nil {
		t.Fatal("a failed retry reported no error")
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if len(got.LockedRoles) != 2 || !c.restarts.Load() || len(db.locked) != 2 {
		t.Fatalf("%+v restarts %v", got, c.restarts.Load())
	}
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ = c.Job(carryTestSet, job.ID); len(got.LockedRoles) != 0 || len(db.locked) != 0 {
		t.Fatalf("%+v", got)
	}
}

// A supervisor that restarts mid-job turns the logins back on before it starts the
// cores, for a running job, an unconfirmed one and a finished one alike.
func TestCarryRecoverRestoresLogins(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  CarryJob
	}{
		{"running", CarryJob{Status: "running", Stopped: []string{"core-1"}}},
		{"unconfirmed", CarryJob{Status: "running", Unconfirmed: true}},
		{"finished", CarryJob{Status: "completed", Restart: true, Stopped: []string{"core-1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, rt, order := testCarryover(t)
			rt.states = map[string]string{"core-1": "exited"}
			job := tc.job
			job.ID, job.SetID, job.Items = "job-20261211T020000Z-0000000000000001", carryTestSet, []string{"pending"}
			job.LockedRoles = []string{"mod_a_1234", "mod_b_5678"}
			db.locked = map[string]bool{"mod_a_1234": true, "mod_b_5678": true}
			if err := c.Store.PutJob(carryTestSet, job); err != nil {
				t.Fatal(err)
			}
			if err := c.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, _ := c.Job(carryTestSet, job.ID)
			if len(got.LockedRoles) != 0 || len(db.locked) != 0 {
				t.Fatalf("%+v locked %v", got, db.locked)
			}
			if len(job.Stopped) > 0 && carryStepAt(t, *order, "logins-on") > carryStepAt(t, *order, "restart:core-1") {
				t.Fatalf("order %v", *order)
			}
		})
	}
}

// carryFileLinkData is three files on three matters and a link table whose rows can
// name a matter and up to three files.
func carryFileLinkData(links ...string) CarryData {
	files := carryTable("core.files", []string{"id"}, []string{"id", "matter_id"}, "f1\tm1", "f2\tm2", "f3\tm3", "f4\tm4")
	files.ForeignKeys = []CarryForeignKey{fk("matter_id", "core.matters")}
	l := carryTable("core.file_links", []string{"id"}, []string{"id", "a_file_id", "b_file_id", "c_file_id", "matter_id"}, links...)
	l.ForeignKeys = []CarryForeignKey{fk("a_file_id", "core.files"), fk("b_file_id", "core.files"), fk("c_file_id", "core.files")}
	return CarryData{"core.files": files, "core.file_links": l}
}

// carryRelate fills in the two matters an item shows: the first two its parents reach,
// or the matter it names, and for a moved record the matter the restored row had.
func TestCarryRelateShowsTwoMatters(t *testing.T) {
	saved := carryFileLinkData(
		"l1\tf1\tf2\tf3\t\\N",  // three files on three matters
		"l2\tf1\t\\N\t\\N\tm5", // names a matter and links a file on another
		"l3\tf2\tf3\t\\N\t\\N", // moved: the restore had it on f1 and f4
	)
	restored := carryFileLinkData("l3\tf1\tf4\t\\N\t\\N")
	got := carryByRecord(CarryDiff(saved, restored))
	for _, tc := range []struct {
		id, matter, from string
	}{
		{"l1", "m1", "m2"},
		{"l2", "m5", ""},
		{"l3", "m2", "m1"},
	} {
		if it := got["core.file_links/"+tc.id]; it.MatterID != tc.matter || it.MatterFrom != tc.from {
			t.Fatalf("%s: %+v", tc.id, it)
		}
	}
}

// The scripts quote each role as an identifier, and as a literal where they match it.
// The core's role is never on the list to cut, since the write logs in as it.
func TestCarryLoginScripts(t *testing.T) {
	list := buildCarryLoginRoles(`app"x`)
	if !strings.Contains(list, `r.rolname <> 'app"x'`) || strings.Contains(list, `r.rolname = 'app"x'`) || !strings.Contains(list, "rolcanlogin AND NOT r.rolsuper") || !strings.Contains(list, "session_user") || !strings.Contains(list, "nspowner = r.oid") {
		t.Fatalf("%s", list)
	}
	if strings.Contains(buildCarryLoginRoles(""), "r.rolname <> ''") {
		t.Fatal("an empty app role is matched")
	}
	cut := buildCarryCut([]string{`mod"a`})
	if !strings.Contains(cut, `ALTER ROLE "mod""a" NOLOGIN;`) || !strings.Contains(cut, "BEGIN;") {
		t.Fatalf("%s", cut)
	}
	if end := buildCarryEnd([]string{"o'k"}); !strings.Contains(end, "usename IN ('o''k')") || !strings.Contains(end, "current_database()") {
		t.Fatalf("%s", end)
	}
	if on := buildCarryRestore([]string{"m"}); !strings.Contains(on, `ALTER ROLE "m" LOGIN;`) {
		t.Fatalf("%s", on)
	}
}
