//go:build integration

package supervisor

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// carrySettleJobID names a job as the supervisor does, so the store takes it.
func carrySettleJobID(t *testing.T) string {
	t.Helper()
	id, err := newBackupID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return "job-" + id
}

// carrySettleTrustDB is carryStagedDB with a trust ledger table that, like the core's
// sealed ledgers, belongs to the ledger owner and is written as the core's role.
func carrySettleTrustDB(t *testing.T, name string) (admin, app PsqlCarry, mod string) {
	t.Helper()
	admin, app, mod = carryStagedDB(t, name)
	sql := `DO $r$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'togavsu_ledger_owner') THEN
    CREATE ROLE togavsu_ledger_owner NOLOGIN NOINHERIT NOSUPERUSER;
  END IF;
END $r$;
SET ROLE ` + app.App + `;
CREATE TABLE core.trust_ledger (id text PRIMARY KEY, matter_id text NOT NULL, cents bigint NOT NULL);
RESET ROLE;
ALTER TABLE core.trust_ledger OWNER TO togavsu_ledger_owner;
GRANT USAGE ON SCHEMA core TO togavsu_ledger_owner;
REVOKE ALL ON core.trust_ledger FROM PUBLIC;
GRANT SELECT, INSERT ON core.trust_ledger TO ` + app.App + `;`
	if err := ApplyCommand(admin.bin(), admin.URL)(context.Background(), strings.NewReader(sql)); err != nil {
		t.Fatal(err)
	}
	return admin, app, mod
}

func carrySettleTrustItem(id string) CarryItem {
	return CarryItem{Key: "trust-" + id, Table: "core.trust_ledger", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "matter_id", "cents"}, Saved: []string{id, "m1", "125000"}}
}

// carrySettleRecovery is a supervisor restarting after a crash: a Carryover on db whose
// store holds job, cut off while it ran, with core-1 stopped. look runs as the core is
// started, before it does, and reports what the database showed then.
func carrySettleRecovery(t *testing.T, db PsqlCarry, job CarryJob, look func() string) (CarryJob, string) {
	t.Helper()
	c, _, rt, _ := testCarryoverWith(t, nil)
	c.DB = db
	rt.states = map[string]string{"core-1": "exited"}
	var mu sync.Mutex
	seen, starts := "", 0
	c.Runtime = carryStartWatch{rt, func() {
		mu.Lock()
		defer mu.Unlock()
		starts++
		seen = look()
	}}
	job.SetID = carryTestSet
	job.Status = "running"
	job.By = "u1"
	job.Stopped = []string{"core-1"}
	job.Started = time.Now().UTC()
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if starts != 1 || rt.states["core-1"] != "running" {
		t.Fatalf("core started %d times, state %q", starts, rt.states["core-1"])
	}
	return got, seen
}

// carrySettleSeen is what the core would find as it starts: the trust ledger and module
// rows, the job's prepared transactions and sessions, and whether the module can log in.
func carrySettleSeen(t *testing.T, admin PsqlCarry, job, mod string) string {
	t.Helper()
	name := carryWriteName(job)
	got := carryQuery(t, admin, "SELECT (SELECT coalesce(string_agg(id || '=' || cents, ','), '') FROM core.trust_ledger) || '|' || "+
		"(SELECT coalesce(string_agg(id, ','), '') FROM mod_w.items) || '|prepared=' || "+
		"(SELECT count(*) FROM pg_prepared_xacts WHERE starts_with(gid, "+carryLiteral(name+"-")+")) || '|sessions=' || "+
		"(SELECT count(*) FROM pg_stat_activity WHERE application_name = "+carryLiteral(name)+" OR starts_with(application_name, "+carryLiteral(name+"-")+")) || '|login=' || "+
		"(SELECT rolcanlogin FROM pg_roles WHERE rolname = "+carryLiteral(mod)+")")
	return got[0]
}

// carrySettleCut runs a write of a trust ledger row and a module record in steps, with
// the module's login cut as a bring-back cuts it, and cuts the supervisor off once
// stop says so. It returns the step the job had on record then.
func carrySettleCut(t *testing.T, admin, db PsqlCarry, job, mod string, items []CarryItem, stop func(w CarryWrite, cancel func())) *CarryWrite {
	t.Helper()
	ctx := context.Background()
	if err := db.CutLogins(ctx, []string{mod}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.RestoreLogins(context.Background(), []string{mod}) })
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var saved *CarryWrite
	hooked := carryWithHooks(cut, carryHooks{locked: []string{mod}, save: func(w *CarryWrite) error {
		if w == nil {
			return nil
		}
		mu.Lock()
		c := *w
		saved = &c
		mu.Unlock()
		stop(c, cancel)
		return nil
	}})
	if err := db.Apply(hooked, job, items, nil); err == nil {
		t.Fatal("the cut off write reported success")
	}
	mu.Lock()
	defer mu.Unlock()
	if saved == nil {
		t.Fatal("no step on record")
	}
	return saved
}

// (a) A step holding a trust ledger row prepared every session and was saved as
// committing; the supervisor crashed before COMMIT PREPARED. Startup recovery commits
// the step, reads its record and turns the module's login back on before it starts the
// core, so the core rebuilds trust balances from a ledger that holds the row.
func TestCarrySettleCommittingBeforeCoreStart(t *testing.T) {
	admin, db, mod := carrySettleTrustDB(t, "carry_test_settle_commit")
	job := carrySettleJobID(t)
	items := []CarryItem{carrySettleTrustItem("t1"), carryStagedItem("a", "one", "m1")}
	step := carrySettleCut(t, admin, db, job, mod, items, func(w CarryWrite, cancel func()) {
		if w.Phase == CarryPhaseCommitting {
			cancel()
		}
	})
	if step.Phase != CarryPhaseCommitting || len(step.Gids) != 2 {
		t.Fatalf("step on record %+v", step)
	}
	if got := carrySettleSeen(t, admin, job, mod); !strings.HasPrefix(got, "||prepared=2|") {
		t.Fatalf("before recovery: %s", got)
	}
	got, seen := carrySettleRecovery(t, db, CarryJob{ID: job, Items: []string{"trust-t1", "item-a"}, Staged: true,
		Write: step, LockedRoles: []string{mod}}, func() string { return carrySettleSeen(t, admin, job, mod) })
	if seen != "t1=125000|a|prepared=0|sessions=0|login=true" {
		t.Fatalf("as the core started: %s", seen)
	}
	if got.Status != "completed" || got.Write != nil || got.Restart || len(got.LockedRoles) != 0 {
		t.Fatalf("job %+v", got)
	}
	carryNoPrepared(t, admin, job)
}

// (b) The same step cut off while it was still preparing: the core's session prepared,
// the module's still writing, and the job never saved the step as committing. Startup
// recovery ends the module's session, rolls the core's back and only then starts the
// core, with nothing written.
func TestCarrySettlePreparingBeforeCoreStart(t *testing.T) {
	admin, db, mod := carrySettleTrustDB(t, "carry_test_settle_back")
	job := carrySettleJobID(t)
	core := carryWaveGid(job, 1, 1)
	items := []CarryItem{carrySettleTrustItem("t2"), carryStagedItem("b", "slow", "m1")}
	step := carrySettleCut(t, admin, db, job, mod, items, func(w CarryWrite, cancel func()) {
		if w.Phase != CarryPhasePreparing {
			return
		}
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
	})
	if step.Phase != CarryPhasePreparing {
		t.Fatalf("step on record %+v", step)
	}
	if got := carryPreparedOf(t, admin, job); strings.Join(got, ",") != core {
		t.Fatalf("prepared before recovery %v", got)
	}
	got, seen := carrySettleRecovery(t, db, CarryJob{ID: job, Items: []string{"trust-t2", "item-b"}, Staged: true,
		Write: step, LockedRoles: []string{mod}}, func() string { return carrySettleSeen(t, admin, job, mod) })
	if seen != "||prepared=0|sessions=0|login=true" {
		t.Fatalf("as the core started: %s", seen)
	}
	if got.Status != "interrupted" || got.Write != nil || len(got.Written) != 0 {
		t.Fatalf("job %+v", got)
	}
	carryNoPrepared(t, admin, job)
}

// (c) A single-session write is still open in the database after the supervisor that
// ran it restarted: a session named for the job, holding a trust ledger row it hasn't
// committed. Startup recovery ends that session before it starts the core, so the row
// is gone and the job reads as not written.
func TestCarrySettleLingeringWriteBeforeCoreStart(t *testing.T) {
	admin, db, mod := carrySettleTrustDB(t, "carry_test_settle_linger")
	job := carrySettleJobID(t)
	name := carryWriteName(job)
	bin := admin.bin()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", db.AppURL)
	cmd.Env = append(os.Environ(), "PGAPPNAME="+name)
	cmd.Stdin = strings.NewReader("BEGIN;\nINSERT INTO core.trust_ledger VALUES ('t3', 'm1', 99);\nSELECT pg_sleep(600);\nCOMMIT;\n")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	waiting := "SELECT count(*) FROM pg_stat_activity WHERE application_name = " + carryLiteral(name) + " AND wait_event = 'PgSleep'"
	for {
		if got := carryQuery(t, admin, waiting); len(got) == 1 && got[0] == "1" {
			break
		}
		select {
		case err := <-ended:
			t.Fatalf("the open write ended before it was seen: %v", err)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, seen := carrySettleRecovery(t, db, CarryJob{ID: job, Items: []string{"trust-t3"}},
		func() string { return carrySettleSeen(t, admin, job, mod) })
	if seen != "||prepared=0|sessions=0|login=true" {
		t.Fatalf("as the core started: %s", seen)
	}
	if got.Status != "interrupted" {
		t.Fatalf("job %+v", got)
	}
	// Recovery ended the session, so its psql has ended too, with an error.
	if err := <-ended; err == nil {
		t.Fatal("the open write committed")
	}
	if got := carryQuery(t, admin, "SELECT count(*) FROM core.trust_ledger"); got[0] != "0" {
		t.Fatalf("trust rows %v", got)
	}
}
