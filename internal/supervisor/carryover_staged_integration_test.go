//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/fieldkey"
)

// carryTestFieldKey is the field key the tests seal module passwords with.
var carryTestFieldKey = bytes.Repeat([]byte{7}, fieldkey.Size)

// carryNeedPrepared fails the test when the cluster can't prepare transactions: a write
// of module records needs max_prepared_transactions above 0, which PostgreSQL reads
// only when it starts.
func carryNeedPrepared(t *testing.T, db PsqlCarry) {
	t.Helper()
	got := carryQuery(t, db, "SHOW max_prepared_transactions")
	if len(got) != 1 || got[0] == "0" {
		t.Fatalf("the test cluster has max_prepared_transactions %v; writes of module records need it above 0 (set it, for example to 100, and restart PostgreSQL)", got)
	}
}

// carryRegisterModules makes core.modules as the supervisor reads it, with a row for
// each module role in passwords and its password sealed with carryTestFieldKey, and sets
// db's FieldKey to that key.
func carryRegisterModules(t *testing.T, db *PsqlCarry, exec func(string), passwords map[string]string) {
	t.Helper()
	carryNeedPrepared(t, *db)
	var sql strings.Builder
	sql.WriteString(`CREATE SCHEMA IF NOT EXISTS core;
CREATE TABLE IF NOT EXISTS core.modules (id text PRIMARY KEY, db_role text NOT NULL DEFAULT '', db_password text NOT NULL DEFAULT '');
`)
	for role, pw := range passwords {
		sealed := sealValue(t, derived(carryTestFieldKey, "togavsu-modules:seal"), "v1:", nil, pw)
		sql.WriteString("INSERT INTO core.modules VALUES (" + carryLiteral(role) + ", " + carryLiteral(role) + ", " + carryLiteral(sealed) + ");\n")
	}
	exec(sql.String())
	db.FieldKey = func(context.Context) ([]byte, error) { return carryTestFieldKey, nil }
}

// carryNoPrepared fails the test when a prepared transaction of job is left.
func carryNoPrepared(t *testing.T, db PsqlCarry, job string) {
	t.Helper()
	if got := carryPreparedOf(t, db, job); len(got) != 0 {
		t.Fatalf("prepared transactions left: %v", got)
	}
}

// carryPreparedOf lists the prepared transactions of job's write.
func carryPreparedOf(t *testing.T, db PsqlCarry, job string) []string {
	t.Helper()
	return carryQuery(t, db, "SELECT gid FROM pg_prepared_xacts WHERE starts_with(gid, "+carryLiteral(carryWriteName(job)+"-")+") ORDER BY gid")
}

// carryStagedDB is a database with the core's login role, a core schema it owns with
// matters and notes, and a module whose login role owns schema mod_w, listed in
// core.modules. The module's items point at core.matters. Its trigger sleeps for an
// item whose body is "slow", and sleeps and then raises for one whose body is "boom".
// Roles are named for the test, since they belong to the whole cluster.
func carryStagedDB(t *testing.T, name string) (admin, app PsqlCarry, mod string) {
	t.Helper()
	appRole, mod := name+"_app", name+"_mod"
	db, exec := carryGuardDB(t, name, appRole, mod)
	exec(`CREATE ROLE ` + appRole + ` LOGIN NOSUPERUSER PASSWORD 'carry-test-app';
CREATE ROLE ` + mod + ` LOGIN NOSUPERUSER PASSWORD 'carry-test-mod';
GRANT ` + mod + ` TO ` + appRole + `;
CREATE SCHEMA core AUTHORIZATION ` + appRole + `;
CREATE SCHEMA mod_w AUTHORIZATION ` + mod + `;
GRANT USAGE ON SCHEMA core TO ` + mod + `;
SET ROLE ` + appRole + `;
CREATE TABLE core.matters (id text PRIMARY KEY, name text);
CREATE TABLE core.notes (id text PRIMARY KEY, body text);
INSERT INTO core.matters VALUES ('m1', 'one');
GRANT REFERENCES ON core.matters TO ` + mod + `;
SET ROLE ` + mod + `;
CREATE TABLE mod_w.items (id text PRIMARY KEY, body text, matter_id text REFERENCES core.matters);
CREATE FUNCTION mod_w.act() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
  IF NEW.body = 'slow' THEN
    PERFORM pg_sleep(2);
  END IF;
  IF NEW.body = 'boom' THEN
    PERFORM pg_sleep(1);
    RAISE EXCEPTION 'the module refused the row';
  END IF;
  RETURN NEW;
END $f$;
CREATE TRIGGER act BEFORE INSERT OR UPDATE ON mod_w.items FOR EACH ROW EXECUTE FUNCTION mod_w.act();
RESET ROLE;`)
	app = PsqlCarry{Bin: db.Bin, URL: db.URL, App: appRole, AppURL: carryRoleURL(t, db.URL, appRole, "carry-test-app")}
	carryRegisterModules(t, &app, exec, map[string]string{mod: "carry-test-mod"})
	db.FieldKey = app.FieldKey
	return db, app, mod
}

func carryStagedItem(id, body, matter string) CarryItem {
	cols := []string{"id", "body", "matter_id"}
	return CarryItem{Key: "item-" + id, Table: "mod_w.items", Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{id, body, matter}}
}

func carryStagedNote(id string) CarryItem {
	return CarryItem{Key: "note-" + id, Table: "core.notes", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "body"}, Saved: []string{id, "note " + id}}
}

// A core record and a module record that points at it go in two steps: the core's
// matter first, then the module's item. Each step commits with its record, and nothing
// is left prepared.
func TestCarryStagedParentThenChild(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_waves")
	ctx := context.Background()
	matter := CarryItem{Key: "matter", Table: "core.matters", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "name"}, Saved: []string{"m3", "three"}}
	job := carryTestJobID()
	var steps []CarryWrite
	hooked := carryWithHooks(ctx, carryHooks{save: func(w *CarryWrite) error {
		if w != nil && w.Phase == carryPhaseCommitted {
			steps = append(steps, *w)
		}
		return nil
	}})
	if err := db.Apply(hooked, job, []CarryItem{carryStagedItem("d", "four", "m3"), matter}, nil); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || strings.Join(steps[0].Items, ",") != "matter" || strings.Join(steps[1].Items, ",") != "item-d" {
		t.Fatalf("steps %+v", steps)
	}
	if len(steps[0].Gids) != 1 || len(steps[1].Gids) != 2 {
		t.Fatalf("sessions per step %v %v", steps[0].Gids, steps[1].Gids)
	}
	for _, step := range []int{1, 2} {
		if done, err := db.Committed(ctx, carryWaveRecord(job, step)); err != nil || !done {
			t.Fatalf("step %d reads uncommitted: %v %v", step, done, err)
		}
	}
	if got := strings.Join(carryQuery(t, admin, "SELECT id || ':' || matter_id FROM mod_w.items ORDER BY id"), ","); got != "d:m3" {
		t.Fatalf("items %s", got)
	}
	if got := strings.Join(carryQuery(t, admin, "SELECT id FROM core.matters ORDER BY id"), ","); got != "m1,m3" {
		t.Fatalf("matters %s", got)
	}
	carryNoPrepared(t, admin, job)
}

// A prepared transaction keeps its row lock after the session ends. An
// insert into a different table can still wait on that lock when it checks
// the foreign key. The write's SQL deadline leaves no half-written step.
func TestCarryStagedForeignKeyLockTimesOut(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_fk_lock")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const lockID = "carry-test-foreign-key-parent"
	if err := psqlExec(ctx, admin.Bin, admin.URL, "BEGIN; SELECT id FROM core.matters WHERE id = 'm1' FOR UPDATE; PREPARE TRANSACTION '"+lockID+"';"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = psqlExec(context.Background(), admin.Bin, admin.URL, "ROLLBACK PREPARED '"+lockID+"'") })
	hooked := carryWithHooks(ctx, carryHooks{save: func(*CarryWrite) error { return nil }})
	job := carryTestJobID()
	start := time.Now()
	err := db.Apply(hooked, job, []CarryItem{carryStagedItem("blocked", "test", "m1")}, nil)
	// The module error redacts PostgreSQL details. A failure after the SQL
	// lock limit and before context expiry distinguishes the two deadlines.
	if elapsed := time.Since(start); err == nil || !strings.Contains(err.Error(), "the database stopped the statement") || elapsed < domain.CarryoverWriteLockLimit || ctx.Err() != nil {
		t.Fatalf("expected PostgreSQL lock timeout before outer deadline, got %v after %s", err, elapsed)
	}
	if got := carryQuery(t, admin, "SELECT count(*) FROM mod_w.items"); len(got) != 1 || got[0] != "0" {
		t.Fatalf("failed write left a row: %v", got)
	}
	carryNoPrepared(t, admin, job)
}

// A module session that fails rolls back the core session of the same step, which had
// already prepared: nothing is written, and nothing is left prepared.
func TestCarryStagedModuleFailureRollsBackCore(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_fail")
	ctx := context.Background()
	job := carryTestJobID()
	core := carryWaveGid(job, 1, 1)
	sawCore := make(chan bool, 1)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				sawCore <- false
				return
			default:
			}
			if lines, err := psqlLines(ctx, admin.bin(), admin.URL, "SELECT gid FROM pg_prepared_xacts WHERE gid = "+carryLiteral(core)); err == nil && len(lines) == 1 {
				sawCore <- true
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	err := db.Apply(ctx, job, []CarryItem{carryStagedNote("n1"), carryStagedItem("e", "boom", "m1")}, nil)
	close(stop)
	if err == nil || !strings.Contains(err.Error(), "mod_w.items") || !strings.Contains(err.Error(), "the database refused the change") {
		t.Fatalf("error %v", err)
	}
	if !<-sawCore {
		t.Fatal("the core's session never prepared before the module's failed")
	}
	if got := carryQuery(t, admin, "SELECT (SELECT count(*) FROM core.notes) || ':' || (SELECT count(*) FROM mod_w.items)"); got[0] != "0:0" {
		t.Fatalf("rows written %v", got)
	}
	carryNoPrepared(t, admin, job)
	if done, err := db.Committed(ctx, carryWaveRecord(job, 1)); err != nil || done {
		t.Fatalf("the failed step reads committed: %v %v", done, err)
	}
}

// A write cut off after every session of a step prepared and the job recorded that it
// was committing, but before any COMMIT PREPARED, leaves the step's transactions
// prepared. The commit check gives no outcome while they are; recovery commits them.
func TestCarryStagedRecoveryCommitsPrepared(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_commit")
	job := carryTestJobID()
	cut, cancel := context.WithCancel(context.Background())
	defer cancel()
	var saved *CarryWrite
	hooked := carryWithHooks(cut, carryHooks{save: func(w *CarryWrite) error {
		if w != nil && w.Phase == CarryPhaseCommitting {
			c := *w
			saved = &c
			cancel()
		}
		return nil
	}})
	if err := db.Apply(hooked, job, []CarryItem{carryStagedNote("n2"), carryStagedItem("f", "six", "m1")}, nil); err == nil {
		t.Fatal("the cut off write reported success")
	}
	if saved == nil || len(saved.Gids) != 2 {
		t.Fatalf("recorded step %+v", saved)
	}
	if got := carryPreparedOf(t, admin, job); strings.Join(got, ",") != strings.Join(saved.Gids, ",") {
		t.Fatalf("prepared %v, recorded %v", got, saved.Gids)
	}
	ctx := context.Background()
	if _, err := db.Committed(ctx, carryWaveRecord(job, 1)); !errors.Is(err, ErrCarryWriteOpen) {
		t.Fatalf("the commit check answered while the step was prepared: %v", err)
	}
	if got := carryQuery(t, admin, "SELECT (SELECT count(*) FROM core.notes) || ':' || (SELECT count(*) FROM mod_w.items)"); got[0] != "0:0" {
		t.Fatalf("rows seen before the commit %v", got)
	}
	for {
		err := db.EndPrepared(ctx, job, saved.Gids)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrCarryWriteOpen) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	carryNoPrepared(t, admin, job)
	if done, err := db.Committed(ctx, carryWaveRecord(job, 1)); err != nil || !done {
		t.Fatalf("the recovered step reads uncommitted: %v %v", done, err)
	}
	if got := carryQuery(t, admin, "SELECT (SELECT string_agg(id, ',') FROM core.notes) || ':' || (SELECT string_agg(id, ',') FROM mod_w.items)"); got[0] != "n2:f" {
		t.Fatalf("rows after recovery %v", got)
	}
}

func TestCarryStagedDecisionSaveFailure(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_decision")
	for _, tc := range []struct {
		name    string
		visible bool
		want    string
	}{
		{"rename lost, interrupted rollback", false, "0:0"},
		{"rename visible, commit recovered", true, "1:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, _, _, _ := testCarryover(t)
			c.DB = db
			items := []CarryItem{carryStagedNote("n"), carryStagedItem("i", "normal", "m1")}
			job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "running", Items: []string{items[0].Key, items[1].Key}}
			save := c.jobSaver(&job)
			fault := errors.New("injected decision persistence failure")
			hooked := c.hooked(ctx, &job, func() error {
				if job.Write == nil || job.Write.Phase != CarryPhaseCommitting {
					return save()
				}
				if tc.visible {
					if err := save(); err != nil {
						return err
					}
				}
				return fault
			})
			if err := db.Apply(hooked, job.ID, items, nil); !errors.Is(err, fault) {
				t.Fatalf("apply error: %v", err)
			}
			gids := carryPreparedOf(t, admin, job.ID)
			if len(gids) != 2 {
				t.Fatalf("decision failure lost participants: %v", gids)
			}
			t.Cleanup(func() {
				for _, gid := range gids {
					_ = psqlExec(context.Background(), admin.bin(), admin.URL, "ROLLBACK PREPARED "+carryLiteral(gid))
				}
			})

			// Live recovery has the committing phase in memory. If it still cannot
			// persist the decision, it must preserve both prepared participants.
			dir := c.Store.Dir
			c.Store.Dir = filepath.Join(dir, "missing")
			_, err := c.outcome(ctx, &job)
			c.Store.Dir = dir
			if err == nil || len(carryPreparedOf(t, admin, job.ID)) != 2 {
				t.Fatalf("recovery settled an unconfirmed decision: %v", err)
			}
			saved, err := c.Job(job.SetID, job.ID)
			if err != nil || saved.Write == nil {
				t.Fatalf("missing recovery state: %+v %v", saved, err)
			}
			if !tc.visible {
				if saved.Write.Phase != CarryPhasePreparing {
					t.Fatalf("lost rename left phase %q", saved.Write.Phase)
				}
				// Simulate a restart partway through recovery's rollback.
				if err := psqlExec(ctx, admin.bin(), admin.URL, "ROLLBACK PREPARED "+carryLiteral(gids[0])); err != nil {
					t.Fatal(err)
				}
			} else if saved.Write.Phase != CarryPhaseCommitting {
				t.Fatalf("visible rename left phase %q", saved.Write.Phase)
			}
			if done, err := c.outcome(ctx, &saved); err != nil || done != tc.visible {
				t.Fatalf("recovered commit=%t, error=%v", done, err)
			}
			carryNoPrepared(t, admin, job.ID)
			if got := carryQuery(t, admin, "SELECT (SELECT count(*) FROM core.notes) || ':' || (SELECT count(*) FROM mod_w.items)"); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("rows after recovery: %v, want %s", got, tc.want)
			}
		})
	}
}

// A write cut off while the module's session was still writing leaves only the core's
// session prepared, and the job never recorded that the step was committing. Recovery
// waits for the module's session to end and rolls the core's back: nothing is written.
func TestCarryStagedRecoveryRollsBackUnprepared(t *testing.T) {
	admin, db, _ := carryStagedDB(t, "carry_test_st_back")
	job := carryTestJobID()
	core := carryWaveGid(job, 1, 1)
	cut, cancel := context.WithCancel(context.Background())
	defer cancel()
	committing := false
	hooked := carryWithHooks(cut, carryHooks{save: func(w *CarryWrite) error {
		if w == nil {
			return nil
		}
		if w.Phase == CarryPhaseCommitting {
			committing = true
		}
		if w.Phase == CarryPhasePreparing {
			go func() {
				for {
					lines, err := psqlLines(context.Background(), admin.bin(), admin.URL, "SELECT gid FROM pg_prepared_xacts WHERE gid = "+carryLiteral(core))
					if err == nil && len(lines) == 1 {
						cancel()
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
		}
		return nil
	}})
	if err := db.Apply(hooked, job, []CarryItem{carryStagedNote("n3"), carryStagedItem("g", "slow", "m1")}, nil); err == nil {
		t.Fatal("the cut off write reported success")
	}
	if committing {
		t.Fatal("the step was recorded as committing")
	}
	ctx := context.Background()
	for {
		err := db.EndPrepared(ctx, job, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrCarryWriteOpen) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	carryNoPrepared(t, admin, job)
	if done, err := db.Committed(ctx, carryWaveRecord(job, 1)); err != nil || done {
		t.Fatalf("the rolled back step reads committed: %v %v", done, err)
	}
	if got := carryQuery(t, admin, "SELECT (SELECT count(*) FROM core.notes) || ':' || (SELECT count(*) FROM mod_w.items)"); got[0] != "0:0" {
		t.Fatalf("rows written %v", got)
	}
}

// While a bring-back has a module's login cut, the write turns it on only to sign in,
// and cuts it again once its session holds its locks: during the write nobody else can
// sign in as the module, and no other session of it is left. The login stays cut after.
func TestCarryStagedLoginStaysCut(t *testing.T) {
	admin, db, mod := carryStagedDB(t, "carry_test_st_login")
	ctx := context.Background()
	if err := db.CutLogins(ctx, []string{mod}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.RestoreLogins(context.Background(), []string{mod}) })
	job := carryTestJobID()
	hooked := carryWithHooks(ctx, carryHooks{locked: []string{mod}})
	done := make(chan error, 1)
	go func() { done <- db.Apply(hooked, job, []CarryItem{carryStagedItem("h", "slow", "m1")}, nil) }()
	writing := "SELECT count(*) FROM pg_stat_activity WHERE usename = " + carryLiteral(mod) + " AND starts_with(application_name, " +
		carryLiteral(carryWriteName(job)+"-") + ") AND wait_event = 'PgSleep'"
	for {
		got := carryQuery(t, admin, writing)
		if len(got) == 1 && got[0] == "1" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the write ended before it was seen: %v", err)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := carryQuery(t, admin, "SELECT rolcanlogin FROM pg_roles WHERE rolname = "+carryLiteral(mod)); got[0] != "f" {
		t.Fatalf("the module's login was on during the write: %v", got)
	}
	err := psqlExec(ctx, admin.bin(), carryRoleURL(t, admin.URL, mod, "carry-test-mod"), "SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "not permitted to log in") {
		t.Fatalf("another session signed in as the module during the write: %v", err)
	}
	others := "SELECT count(*) FROM pg_stat_activity WHERE usename = " + carryLiteral(mod) + " AND NOT starts_with(application_name, " + carryLiteral(carryWriteName(job)+"-") + ")"
	if got := carryQuery(t, admin, others); got[0] != "0" {
		t.Fatalf("other sessions of the module: %v", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, admin, "SELECT rolcanlogin FROM pg_roles WHERE rolname = "+carryLiteral(mod)); got[0] != "f" {
		t.Fatalf("the module's login was left on: %v", got)
	}
	if got := carryQuery(t, admin, "SELECT string_agg(id, ',') FROM mod_w.items"); got[0] != "h" {
		t.Fatalf("items %v", got)
	}
	carryNoPrepared(t, admin, job)
}
