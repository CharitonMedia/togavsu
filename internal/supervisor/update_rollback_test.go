package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// versionMigrator is a migration runner that commits versions, as core migrate does
// when it prints applied=.
type versionMigrator struct {
	order   *[]string
	applied []int
	err     error
	// stuck reports that the migrate container couldn't be removed afterwards.
	stuck bool
	// unknown reports that the migrate container's outcome couldn't be read.
	unknown bool
}

func (m versionMigrator) Apply(context.Context, string) (bool, error) {
	return len(m.applied) > 0, m.err
}

func (m versionMigrator) RunMigration(_ context.Context, image, name string, before migrationStep) (migrationStatus, error) {
	*m.order = append(*m.order, "migrate:"+image)
	st := migrationStatus{Known: true, Ran: len(m.applied) > 0, Applied: m.applied, Name: name}
	if m.unknown {
		st = migrationStatus{Name: name, ID: "mig-unknown"}
	} else if before != nil {
		if err := before("migration_reported", st); err != nil {
			return st, errors.Join(fmt.Errorf("%w: %v", ErrMigrationNotJournaled, err), m.err)
		}
	}
	if m.stuck {
		st.ID, st.CleanupPending = "mig-stuck", true
	}
	return st, m.err
}

type scriptReverter struct {
	order    *[]string
	err      error
	versions []int
	image    string
}

func (r *scriptReverter) Revert(_ context.Context, image, name string, versions []int) error {
	*r.order = append(*r.order, "revert:"+name)
	r.versions = versions
	r.image = image
	return r.err
}

func rollbackUpdater(t *testing.T, order *[]string, health error, rev *scriptReverter) (*Updater, *scriptRuntime) {
	t.Helper()
	rt := &scriptRuntime{order: order, cores: []ContainerInfo{{ID: "old", Image: "togavsu-core:1.0.0", Labels: map[string]string{"togavsu.version": "1.0.0"}}}, health: health}
	up := testUpdater(t, rt, order)
	up.Migrator = versionMigrator{order: order, applied: []int{3000, 3001}}
	up.Journal = OpenUpdateJournal(t.TempDir() + "/updates.jsonl")
	if rev != nil {
		up.Reverter = rev
	}
	return up, rt
}

// unstartedUpdater is rollbackUpdater for an update whose new core Docker refuses
// to start. That core never ran, so it changed nothing, and the update's database
// changes are undone.
func unstartedUpdater(t *testing.T, order *[]string, rev *scriptReverter) (*Updater, *scriptRuntime) {
	t.Helper()
	up, rt := rollbackUpdater(t, order, nil, rev)
	rt.neverStart = true
	return up, rt
}

func mailed(t *testing.T, up *Updater) []string {
	t.Helper()
	notes, err := upOutbox(t, up).List()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range notes {
		out = append(out, n.Subject+": "+n.Body)
	}
	return out
}

func stepIndex(order []string, prefix string) int {
	return slices.IndexFunc(order, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

// Docker refuses to start the new core after the migrations committed, so it
// changed nothing: the supervisor removes it, undoes exactly those migrations in
// place while the previous core keeps serving, restores nothing and tells the
// admin.
func TestUnstartedNewCoreUndoesMigrationsInPlace(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := unstartedUpdater(t, &order, rev)
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" {
		t.Fatalf("got %v", err)
	}
	if got.Rollback != "migrations_reversed" || got.Restored || !got.MigrationRan {
		t.Fatalf("result %+v", got)
	}
	if !slices.Equal(rev.versions, []int{3000, 3001}) || rev.image != testReleaseImage {
		t.Fatalf("reverted %v with %q", rev.versions, rev.image)
	}
	if containsStep(order, "restore") || containsStep(order, "stop:old") {
		t.Fatalf("the previous core was disturbed or the backup replayed: %v", order)
	}
	if removed, reverted := stepIndex(order, "remove:new-"), stepIndex(order, "revert:"); removed < 0 || reverted < removed {
		t.Fatalf("migrations undone before the new core was gone: %v", order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") || !strings.Contains(notes[0], "didn't start") || !strings.Contains(notes[0], testReleaseImage) {
		t.Fatalf("notes %q", notes)
	}
	evs, err := up.Ledger.List("update")
	if err != nil || len(evs) != 1 || evs[0].Fields["rollback"] != "migrations_reversed" {
		t.Fatalf("history %+v %v", evs, err)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || rec.RevertName != "" || !rec.terminal() {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
}

// A migration without a down section can't be undone in place, so the
// pre-update backup is restored instead, and the email says what was lost.
func TestNotReversibleMigrationRestoresBackup(t *testing.T) {
	for name, revErr := range map[string]error{
		"no down section": ErrMigrationNotReversible,
		"undo failed":     errors.New("migrate-down exited 1"),
		// The undo's container wasn't removed either. Its name stays for Recover,
		// and the backup is still restored because nothing was undone.
		"no down section, container left": errors.Join(ErrMigrationNotReversible, fmt.Errorf("%w: remove failed", ErrRevertCleanup)),
		"undo failed, container left":     errors.Join(fmt.Errorf("%w: exited 1", ErrRevertFailed), fmt.Errorf("%w: remove failed", ErrRevertCleanup)),
	} {
		t.Run(name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order, err: revErr}
			up, _ := unstartedUpdater(t, &order, rev)
			got, err := up.Apply(context.Background(), true)
			if err == nil || got.Reason != "start" {
				t.Fatalf("got %v", err)
			}
			if got.Rollback != "backup_restored" || !got.Restored {
				t.Fatalf("result %+v", got)
			}
			if reverted, restored := stepIndex(order, "revert:"), stepIndex(order, "restore"); reverted < 0 || restored < reverted {
				t.Fatalf("order %v", order)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], got.BackupID) || !strings.Contains(notes[0], "safety backup") {
				t.Fatalf("notes %q", notes)
			}
			if !errors.Is(revErr, ErrRevertCleanup) {
				return
			}
			rec, ok, err := up.Journal.Latest(got.BackupID)
			if err != nil || !ok || rec.RevertName == "" || !rec.RevertSettled {
				t.Fatalf("journal %+v %v %v", rec, ok, err)
			}
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !containsStep(order, "remove:"+rec.RevertName) || len(mailed(t, up)) != 1 {
				t.Fatalf("order %v", order)
			}
		})
	}
}

// When Togavsu can't tell whether the undo finished, the new core never started, so
// the pre-update backup is restored. The restore swaps the whole database in and
// ends every session on the old one, so the undo can't change it afterwards.
func TestUnknownUndoOutcomeRestoresTheBackup(t *testing.T) {
	for name, revErr := range map[string]error{
		"undo outcome unknown":                 fmt.Errorf("%w: migrate-down exited 137 without reporting", ErrMigrationUnknown),
		"undo outcome unknown, container left": errors.Join(fmt.Errorf("%w: lost", ErrMigrationUnknown), fmt.Errorf("%w: remove failed", ErrRevertCleanup)),
	} {
		t.Run(name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order, err: revErr}
			up, _ := unstartedUpdater(t, &order, rev)
			got, err := up.Apply(context.Background(), true)
			if err == nil || got.Reason != "start" || got.Rollback != "backup_restored" || !got.Restored {
				t.Fatalf("result %+v %v", got, err)
			}
			if !(stepIndex(order, "revert:") >= 0) || stepIndex(order, "restore") < stepIndex(order, "revert:") {
				t.Fatalf("order %v", order)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], "couldn't tell whether undoing") || !strings.Contains(notes[0], "restored backup "+got.BackupID) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// With atomic migrations a failed migration leaves nothing to undo: no revert,
// no restore, one email that says the database is unchanged.
func TestFailedMigrationLeavesDatabaseUnchanged(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Migrator = versionMigrator{order: &order, err: errors.New("migrate exited 1")}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "migration" || got.MigrationRan || got.Restored || got.Rollback != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if containsStep(order, "restore") || stepIndex(order, "revert:") >= 0 || stepIndex(order, "start:") >= 0 {
		t.Fatalf("order %v", order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database migration failed") || !strings.Contains(notes[0], "before any went in") {
		t.Fatalf("notes %q", notes)
	}
}

// A migration run that committed some of its migrations and then failed (a later
// migration, or the seal check after it)
// is undone like a failed health check.
func TestMigrationErrorAfterCommitIsUndone(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Migrator = versionMigrator{order: &order, applied: []int{3000}, err: errors.New("seal check failed")}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Rollback != "migrations_reversed" || !slices.Equal(rev.versions, []int{3000}) {
		t.Fatalf("%+v %v reverted %v", got, err, rev.versions)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.Contains(notes[0], "database changes failed") && !strings.Contains(notes[0], "finishing its database changes failed") {
		t.Fatalf("notes %q", notes)
	}
}

// Caddy refusing the new core after the migrations committed leaves them in place:
// the new core started, so it may have saved data in its startup work.
func TestCaddyRefusalAfterTheNewCoreStartedLeavesChanges(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Proxy = errProxy{fmt.Errorf("%w: caddy refused the new upstream", ErrSwitchNotApplied)}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "proxy" || got.Rollback != "preserved_writes" {
		t.Fatalf("%+v %v", got, err)
	}
	if stepIndex(order, "remove:new-") < 0 || stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database changes left for you") || !strings.Contains(notes[0], "restore backup "+got.BackupID) {
		t.Fatalf("notes %q", notes)
	}
}

// When the switch may have reached Caddy, the new core may have taken requests
// before the previous one was found serving. Staff may have saved work in the
// update's changes, so Togavsu neither undoes them nor restores the backup: it
// emails the admin which backup to restore, and going back is the admin's call.
func TestPreviousCoreServingAfterPossibleTrafficLeavesChanges(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Proxy = errProxy{errors.New("caddy load timed out")}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "proxy" || got.Rollback != "preserved_writes" || got.Restored {
		t.Fatalf("%+v %v", got, err)
	}
	if (stepIndex(order, "revert:") >= 0) || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database changes left for you") || !strings.Contains(notes[0], "restore backup "+got.BackupID) || !strings.Contains(notes[0], "Going back is your call") {
		t.Fatalf("notes %q", notes)
	}
}

// With no way to undo the change and no backup, the admin is told how to go back.
func TestNoUndoAndNoBackupPreservesWrites(t *testing.T) {
	var order []string
	up, _ := unstartedUpdater(t, &order, nil)
	up.Restore = nil
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" || got.Rollback != "preserved_writes" || got.Restored {
		t.Fatalf("%+v %v", got, err)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database changes not undone") {
		t.Fatalf("notes %q", notes)
	}
}

// A supervisor that stopped while it was undoing an update removes the one-shot
// container when it starts again. It can't tell whether the undo finished, and the
// new core never started, so it restores the pre-update backup and tells the admin.
func TestRecoverCleansUpInterruptedRevert(t *testing.T) {
	var order []string
	up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
	rt.removed = map[string]bool{}
	if err := up.Journal.Put(updateIntent{ID: "op1", Status: "failed", Phase: "failed", RevertName: "togavsu-migrate-abc", BackupID: "op1", RollbackPending: true, RollbackStarted: true, RollbackApplied: []int{3000}, RollbackReason: "start", RollbackImage: testReleaseImage}); err != nil {
		t.Fatal(err)
	}
	// A terminal record with a revert in flight must still count as incomplete.
	rec, _, _ := up.Journal.Latest("op1")
	rec.Status = "running"
	if err := up.Journal.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !containsStep(order, "remove:togavsu-migrate-abc") || stepIndex(order, "restore") < stepIndex(order, "remove:togavsu-migrate-abc") || stepIndex(order, "revert:") >= 0 {
		t.Fatalf("order %v", order)
	}
	got, _, _ := up.Journal.Latest("op1")
	if got.RevertName != "" || !got.terminal() {
		t.Fatalf("journal %+v", got)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], "supervisor stopped while that undo ran") {
		t.Fatalf("notes %q", notes)
	}
}

func TestAppliedVersions(t *testing.T) {
	logs := "2026-12-09T10:00:01Z migrated=true\r\n2026-12-09T10:00:01Z applied=3000,3001\r\n"
	if got := appliedVersions(logs); !slices.Equal(got, []int{3000, 3001}) {
		t.Fatalf("got %v", got)
	}
	for _, bad := range []string{"migrated=false\n", "applied=3000,x\n", "applied=0\n"} {
		if got := appliedVersions(bad); got != nil {
			t.Fatalf("%q gave %v", bad, got)
		}
	}
	if got := undoableVersions(logs); !slices.Equal(got, []int{3000, 3001}) {
		t.Fatalf("undoable %v", got)
	}
	// A renumbered ledger can't be undone in place, so no versions are offered and
	// a rollback restores the backup. A report with only that line is still whole.
	renumbered := logs + "2026-12-09T10:00:01Z renumbered=true\r\n2026-12-09T10:00:01Z migrate-report=done\r\n"
	if got := undoableVersions(renumbered); got != nil {
		t.Fatalf("renumbered gave %v", got)
	}
	only := "2026-12-09T10:00:01Z migrated=true\n2026-12-09T10:00:01Z renumbered=true\n2026-12-09T10:00:01Z migrate-report=done\n"
	if !completeMigrateReport(only) || !completeMigrateReport(renumbered) {
		t.Fatal("a renumbered report read as cut off")
	}
	if st := migrationReport("n", "id", only); !st.Known || !st.Ran || st.Applied != nil {
		t.Fatalf("status %+v", st)
	}
}

// DockerMigrator.Revert runs core migrate-down with the versions in a one-shot
// container of the new image, saves its logs, removes it, and maps exit status 3 to
// ErrMigrationNotReversible.
func TestDockerRevertRunsMigrateDown(t *testing.T) {
	for _, tc := range []struct {
		code  int
		want  error
		stuck bool
	}{{0, nil, false}, {3, ErrMigrationNotReversible, false}, {1, ErrRevertFailed, false}, {0, ErrRevertCleanup, true}, {3, ErrRevertCleanup, true}, {1, ErrRevertCleanup, true}} {
		var mu sync.Mutex
		var cmd []string
		gone := false
		mux := http.NewServeMux()
		mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Cmd []string `json:"Cmd"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			cmd = body.Cmd
			mu.Unlock()
			if r.URL.Query().Get("name") != "togavsu-migrate-undo" {
				http.Error(w, "name", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "rev"})
		})
		mux.HandleFunc("/v1.44/containers/rev/start", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
		mux.HandleFunc("/v1.44/containers/rev/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
		mux.HandleFunc("/v1.44/containers/rev/wait", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": tc.code})
		})
		mux.HandleFunc("/v1.44/containers/rev/logs", func(w http.ResponseWriter, r *http.Request) {
			if tc.code == 0 {
				_, _ = w.Write([]byte("reverted=3000,3001\n"))
				return
			}
			_, _ = w.Write([]byte("reverted=none\n"))
		})
		mux.HandleFunc("/v1.44/containers/rev/json", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if gone {
				http.Error(w, "no such container", http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"Id":"rev","State":{"Status":"exited","Running":false},"Config":{"Tty":true}}`))
		})
		mux.HandleFunc("/v1.44/containers/rev", func(w http.ResponseWriter, r *http.Request) {
			if tc.stuck {
				http.Error(w, "removal failed", http.StatusInternalServerError)
				return
			}
			mu.Lock()
			gone = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		})
		srv := httptest.NewServer(mux)
		dir := filepath.Join(t.TempDir(), "logs")
		err := (DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: dir}}).Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001})
		srv.Close()
		switch {
		case tc.code == 0 && tc.want == nil && err != nil, tc.want != nil && !errors.Is(err, tc.want), tc.code == 1 && (err == nil || errors.Is(err, ErrMigrationNotReversible)):
			t.Fatalf("exit %d: %v", tc.code, err)
		}
		if !slices.Equal(cmd, []string{"migrate-down", "3000,3001"}) || gone == tc.stuck {
			t.Fatalf("exit %d: cmd %v removed %v", tc.code, cmd, gone)
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "migrate-*.log")); len(files) != 1 {
			t.Fatalf("exit %d: saved logs %v", tc.code, files)
		}
	}
}

// An undo that runs longer than the engine call limit still finishes in place. Cutting
// its wait short would send the rollback on to the backup and lose later writes.
func TestSlowRevertIsNotCutShort(t *testing.T) {
	old := dockerWaitLimit
	dockerWaitLimit = 100 * time.Millisecond
	t.Cleanup(func() { dockerWaitLimit = old })
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "rev"})
	})
	mux.HandleFunc("/v1.44/containers/rev/start", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/v1.44/containers/rev/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
	mux.HandleFunc("/v1.44/containers/rev/wait", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
	})
	mux.HandleFunc("/v1.44/containers/rev/logs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("reverted=3000\n")) })
	var mu sync.Mutex
	gone := false
	mux.HandleFunc("/v1.44/containers/rev/json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if gone {
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"Id":"rev","State":{"Status":"exited","Running":false},"Config":{"Tty":true}}`))
	})
	mux.HandleFunc("/v1.44/containers/rev", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gone = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	// The installed client carries dockerWaitLimit as its own timeout, like DockerSocketClient.
	client := &http.Client{Timeout: dockerWaitLimit, Transport: &http.Transport{ResponseHeaderTimeout: dockerWaitLimit}}
	rt := &DockerRuntime{Client: client, BaseURL: srv.URL, LogDir: filepath.Join(t.TempDir(), "logs")}
	if err := (DockerMigrator{Docker: rt}).Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000}); err != nil {
		t.Fatalf("slow undo: %v", err)
	}
}

// A failed update whose migrations can't be undone in place restores the pre-update
// backup through Operations while Update still holds the gate: every core stops while
// the dump loads and starts again after, and the gate is free once Update returns.
func TestFailedUpdateRestoresBackupUnderTheUpdateGate(t *testing.T) {
	store := testStore(t)
	var order []string
	state := t.TempDir()
	script := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "old", Name: "core", Image: "togavsu-core:1.0.0", Labels: map[string]string{"togavsu.version": "1.0.0"}}}}
	script.neverStart = true
	rt := newCoreUnhealthy{script}
	ops := &Operations{
		Store:         store,
		Gate:          &Gate{},
		Now:           store.Now,
		Passphrase:    func() (string, error) { return store.Passphrase, nil },
		ApplyDump:     func(context.Context, io.Reader) error { order = append(order, "dump"); return nil },
		Runtime:       rt,
		Ledger:        OpenLedger(filepath.Join(state, "ledger.jsonl")),
		Outbox:        OpenOutbox(filepath.Join(state, "outbox.jsonl")),
		Journal:       OpenJournal(filepath.Join(state, "restores.jsonl")),
		UpdateJournal: OpenUpdateJournal(filepath.Join(state, "updates.jsonl")),
	}
	up := testUpdater(t, script, &order)
	up.Runtime = rt
	up.Migrator = versionMigrator{order: &order, applied: []int{3000}}
	up.Reverter = &scriptReverter{order: &order, err: ErrMigrationNotReversible}
	up.Backup = func(ctx context.Context, reason string) (BackupMeta, error) { return store.Create(ctx, reason) }
	up.Restore = ops.RestoreForUpdate
	ops.Updater = up
	got, err := ops.Update(context.Background(), true)
	if err == nil || got.Reason != "start" || got.Rollback != "backup_restored" || !got.Restored {
		t.Fatalf("%+v %v (order %v)", got, err, order)
	}
	stop, dump, restart := slices.Index(order, "stop:old"), slices.Index(order, "dump"), slices.Index(order, "restart:old")
	if stop < 0 || dump < stop || restart < dump {
		t.Fatalf("the core was not stopped around the dump: %v", order)
	}
	release, ok := ops.Gate.Acquire(context.Background())
	if !ok {
		t.Fatal("the gate is still held after the update")
	}
	release()
	evs, err := ops.Ledger.List("restore")
	if err != nil || len(evs) == 0 || evs[len(evs)-1].Fields["source"] != RestoreSourceUpdate || evs[len(evs)-1].Fields["backup"] != got.BackupID {
		t.Fatalf("restore history %+v %v", evs, err)
	}
}

// newCoreUnhealthy fails the health check of the update's new core only, so the
// previous core comes back healthy after a restore.
type newCoreUnhealthy struct{ *scriptRuntime }

func (r newCoreUnhealthy) WaitHealthy(ctx context.Context, id string, timeout time.Duration) error {
	if err := r.scriptRuntime.WaitHealthy(ctx, id, timeout); err != nil {
		return err
	}
	if strings.HasPrefix(id, "new-") {
		return errors.New("unhealthy")
	}
	return nil
}

// migrate-down committed but its finished container couldn't be removed. The
// undo stands: no backup is restored, the admin hears the changes were reversed,
// and Recover removes the container later without a second email.
func TestRevertCleanupFailureKeepsTheUndo(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order, err: fmt.Errorf("%w: remove failed", ErrRevertCleanup)}
	up, _ := unstartedUpdater(t, &order, rev)
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" {
		t.Fatalf("got %v", err)
	}
	if got.Rollback != "migrations_reversed" || got.Restored || containsStep(order, "restore") {
		t.Fatalf("result %+v order %v", got, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || rec.RevertName == "" || !rec.RevertSettled || rec.terminal() {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !containsStep(order, "remove:"+rec.RevertName) {
		t.Fatalf("order %v", order)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RevertName != "" || after.RevertSettled || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") {
		t.Fatalf("notes %q", notes)
	}
}

// Docker refused to start the new core, and it couldn't be confirmed gone. Its
// database changes stay until it is, so it never runs against a schema being
// taken out from under it. Recover removes it, then undoes them.
func TestRollbackWaitsForTheNewCoreToBeGone(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := unstartedUpdater(t, &order, rev)
	rt.failRemove = 2
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" || !strings.Contains(err.Error(), "still present") {
		t.Fatalf("got %v", err)
	}
	if got.Rollback != "cleanup_unreconciled" || (stepIndex(order, "revert:") >= 0) || containsStep(order, "restore") {
		t.Fatalf("result %+v order %v", got, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || !rec.RollbackPending || !slices.Equal(rec.RollbackApplied, []int{3000, 3001}) || rec.RollbackReason != "start" || rec.terminal() {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.Contains(notes[0], "Togavsu undoes them once that container is gone") {
		t.Fatalf("notes %q", notes)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	removed, reverted := stepIndex(order, "remove:new-"), stepIndex(order, "revert:")
	if removed < 0 || reverted < removed || !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("order %v reverted %v", order, rev.versions)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RollbackPending || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
	notes = mailed(t, up)
	if len(notes) != 2 || !strings.HasPrefix(notes[1], "Update undone: database changes reversed") {
		t.Fatalf("notes %q", notes)
	}
}

// Caddy's route couldn't be confirmed after the switch, so the new core stays up and
// the committed migrations stay too. Recover finds the previous core serving and
// removes the new one. The new core may have taken requests, so the changes stay
// and the admin is emailed which backup to restore.
func TestUnreconciledProxyLeavesChangesOnceThePreviousCoreServes(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Proxy = errProxy{ErrProxyUnreconciled}
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrProxyUnreconciled) || (stepIndex(order, "revert:") >= 0) {
		t.Fatalf("got %+v %v order %v", got, err, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || !rec.RollbackPending || rec.RollbackReason != "proxy" || !slices.Equal(rec.RollbackApplied, []int{3000, 3001}) {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	if !rec.RollbackMayHaveServed {
		t.Fatalf("journal %+v", rec)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.Contains(notes[0], "won't undo its database changes on its own") {
		t.Fatalf("notes %q", notes)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "remove:new-") < 0 || (stepIndex(order, "revert:") >= 0) || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RollbackPending || after.RollbackMayHaveServed || !after.terminal() || after.Status != "failed" {
		t.Fatalf("journal %+v", after)
	}
	notes = mailed(t, up)
	if len(notes) != 2 || !strings.HasPrefix(notes[1], "Update stopped: database changes left for you") || !strings.Contains(notes[1], "restore backup "+got.BackupID) {
		t.Fatalf("notes %q", notes)
	}
}

// Caddy's settings couldn't be read, so the switch never went out and the route
// couldn't be confirmed. The new core started, so it may have saved data: once
// Recover finds the previous core serving, the changes stay and the admin is
// emailed which backup to restore.
func TestUnreadCaddyConfigLeavesChangesOnceThePreviousCoreServes(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Proxy = errProxy{fmt.Errorf("%w: %w: %v", ErrSwitchNotApplied, ErrProxyUnreconciled, errConfigUnread)}
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrProxyUnreconciled) || stepIndex(order, "revert:") >= 0 {
		t.Fatalf("got %+v %v order %v", got, err, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || !rec.RollbackPending || rec.RollbackMayHaveServed || !rec.CandidateStarted {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update needs attention: web server settings unreadable") || !strings.Contains(notes[0], "leaves them in place") {
		t.Fatalf("notes %q", notes)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "remove:new-") < 0 || stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RollbackPending || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
	notes = mailed(t, up)
	if len(notes) != 2 || !strings.HasPrefix(notes[1], "Update stopped: database changes left for you") || !strings.Contains(notes[1], "restore backup "+got.BackupID) {
		t.Fatalf("notes %q", notes)
	}
}

// The route couldn't be read after the switch. Recover finds the new core serving,
// so the update finished and its database changes stay.
func TestUnknownRouteKeepsTheChangesWhenTheNewCoreServes(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	proxy := &blindAfterSwitch{scriptProxy: up.Proxy.(*scriptProxy), blind: true}
	up.Proxy = proxy
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Rollback != "proxy_unknown" || (stepIndex(order, "revert:") >= 0) {
		t.Fatalf("got %+v %v order %v", got, err, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || !rec.RollbackPending {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	proxy.blind = false
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if (stepIndex(order, "revert:") >= 0) || after.RollbackPending || after.Status != "completed" || !after.terminal() {
		t.Fatalf("journal %+v order %v", after, order)
	}
}

// blindAfterSwitch switches like scriptProxy but can't read the route back after a
// switch while blind is set.
type blindAfterSwitch struct {
	*scriptProxy
	blind    bool
	switched bool
}

func (p *blindAfterSwitch) Switch(ctx context.Context, upstream string) error {
	p.switched = true
	return p.scriptProxy.Switch(ctx, upstream)
}

func (p *blindAfterSwitch) ActiveUpstream(ctx context.Context) (string, error) {
	if p.blind && p.switched {
		return "", errors.New("admin API down")
	}
	return p.scriptProxy.ActiveUpstream(ctx)
}

// The migrations committed but the migrate container couldn't be removed. The undo
// waits until Recover confirms that container gone, then runs and is emailed.
func TestStuckMigrateContainerUndoesOnceItIsGone(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Migrator = versionMigrator{order: &order, applied: []int{3000, 3001}, stuck: true, err: errors.New("container still present")}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Rollback != "cleanup_unreconciled" || !got.MigrationRan || (stepIndex(order, "revert:") >= 0) || stepIndex(order, "start:") >= 0 {
		t.Fatalf("got %+v %v order %v", got, err, order)
	}
	rec, ok, err := up.Journal.Latest(got.BackupID)
	if err != nil || !ok || !rec.RollbackPending || rec.RollbackReason != "migration" || !slices.Equal(rec.RollbackApplied, []int{3000, 3001}) {
		t.Fatalf("journal %+v %v %v", rec, ok, err)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.Contains(notes[0], "database changes went in") {
		t.Fatalf("notes %q", notes)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	removed, reverted := stepIndex(order, "remove:mig-stuck"), stepIndex(order, "revert:")
	if removed < 0 || reverted < removed || !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("order %v reverted %v", order, rev.versions)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RollbackPending || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
	notes = mailed(t, up)
	if len(notes) != 2 || !strings.HasPrefix(notes[1], "Update undone: database changes reversed") {
		t.Fatalf("notes %q", notes)
	}
}

type funcReverter func(ctx context.Context, image, name string, versions []int) error

func (f funcReverter) Revert(ctx context.Context, image, name string, versions []int) error {
	return f(ctx, image, name, versions)
}

// A held rollback marks itself started before it changes the database, and a
// supervisor that stops after that point never runs the undo again: a second undo
// would fail on versions already undone. The new core never started, so unless the
// undo is known to have committed, it restores the pre-update backup.
func TestInterruptedHeldRollbackIsNotRunAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		revert  string
		undone  bool
		restore string
	}{
		{"undo cut short", "togavsu-migrate-abc", false, "supervisor stopped while that undo ran"},
		{"started, outcome not recorded", "", false, "couldn't confirm that undoing"},
		{"undo committed", "", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			if err := up.Journal.Put(updateIntent{ID: "op1", Status: "failed", Phase: "failed", BackupID: "op1", RevertName: tc.revert, RevertUndone: tc.undone, RollbackPending: true, RollbackStarted: true, RollbackApplied: []int{3000, 3001}, RollbackReason: "health", RollbackImage: "togavsu-core:2.0.0"}); err != nil {
				t.Fatal(err)
			}
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") != (tc.restore != "") {
				t.Fatalf("order %v", order)
			}
			got, _, _ := up.Journal.Latest("op1")
			if got.RollbackPending || got.RollbackStarted || got.RevertName != "" || !got.terminal() {
				t.Fatalf("journal %+v", got)
			}
			notes := mailed(t, up)
			if tc.restore == "" {
				// The undo committed, so nothing is restored; the admin still hears
				// what happened, since the email may not have gone out before the stop.
				if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") {
					t.Fatalf("notes %q", notes)
				}
				return
			}
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], tc.restore) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
	t.Run("marked before the undo", func(t *testing.T) {
		var order []string
		up, _ := rollbackUpdater(t, &order, nil, nil)
		started := false
		up.Reverter = funcReverter(func(_ context.Context, _, _ string, _ []int) error {
			rec, _, _ := up.Journal.Latest("op1")
			started = rec.RollbackStarted && rec.RevertName != ""
			return nil
		})
		if err := up.Journal.Put(updateIntent{ID: "op1", Status: "failed", Phase: "failed", BackupID: "op1", RollbackPending: true, RollbackApplied: []int{3000, 3001}, RollbackReason: "health", RollbackImage: "togavsu-core:2.0.0"}); err != nil {
			t.Fatal(err)
		}
		if err := up.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, _, _ := up.Journal.Latest("op1")
		if !started || got.RollbackStarted || got.RollbackPending || !got.terminal() {
			t.Fatalf("started=%v journal %+v", started, got)
		}
	})
}

// A held rollback whose new core never started puts the database back like any
// other failure before that point: when its undo fails, can't run or has no list,
// the pre-update backup is restored. Only once the new core may have started is
// going back the admin's call.
func TestHeldRollbackWhoseUndoFailsRestoresTheBackup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		applied []int
	}{{"undo fails", ErrRevertFailed, []int{3000, 3001}}, {"no down section", ErrMigrationNotReversible, []int{3000, 3001}}, {"versions unknown", nil, nil}} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, _ := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order, err: tc.err})
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			if err := up.Journal.Put(updateIntent{ID: "op1", Status: "failed", Phase: "failed", BackupID: "op1", RollbackPending: true, RollbackApplied: tc.applied, RollbackReason: "health", RollbackImage: "togavsu-core:2.0.0"}); err != nil {
				t.Fatal(err)
			}
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !containsStep(order, "restore") {
				t.Fatalf("held rollback left the changes: %v", order)
			}
			got, _, _ := up.Journal.Latest("op1")
			if got.RollbackPending || !got.terminal() {
				t.Fatalf("journal %+v", got)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], "restored backup op1") {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// When core migrate's outcome can't be read, the changes may or may not have gone
// in, and the new core never started. Togavsu can't undo an unknown list, so once
// the migrate container is gone it restores the pre-update backup, and both emails
// say so.
func TestUnknownMigrateOutcomeRestoresTheBackup(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	restored := false
	up.Restore = func(context.Context, string) error { restored = true; return nil }
	up.Migrator = versionMigrator{order: &order, unknown: true, err: ErrMigrationUnknown}
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrMigrationUnknown) || got.Rollback != "cleanup_unreconciled" || got.MigrationRan {
		t.Fatalf("got %+v %v", got, err)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.Contains(notes[0], "may have gone in") || !strings.Contains(notes[0], "restores backup "+got.BackupID) {
		t.Fatalf("notes %q", notes)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "revert:") >= 0 || !restored {
		t.Fatalf("unknown outcome: order %v restored %v", order, restored)
	}
	notes = mailed(t, up)
	if len(notes) != 2 || !strings.HasPrefix(notes[1], "Update undone: pre-update backup restored") {
		t.Fatalf("notes %q", notes)
	}
	after, _, _ := up.Journal.Latest(got.BackupID)
	if after.RollbackPending || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
}

// fakeMigrateDocker serves the Docker calls of one migrate or migrate-down one-shot
// named id that exits with code and prints logs. It records the labels it was made with.
func fakeMigrateDocker(t *testing.T, id string, code int, logs string, labels *map[string]string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	gone := false
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
	})
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Labels map[string]string `json:"Labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		*labels = body.Labels
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": id})
	})
	mux.HandleFunc("/v1.44/containers/"+id+"/start", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/v1.44/containers/"+id+"/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
	mux.HandleFunc("/v1.44/containers/"+id+"/wait", func(w http.ResponseWriter, r *http.Request) {
		if code < 0 {
			// Docker's reply to the wait is lost.
			http.Error(w, "connection reset", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": code})
	})
	mux.HandleFunc("/v1.44/containers/"+id+"/logs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(logs)) })
	mux.HandleFunc("/v1.44/containers/"+id+"/json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if gone {
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"Id":"` + id + `","State":{"Status":"exited","Running":false},"Config":{"Tty":true}}`))
	})
	mux.HandleFunc("/v1.44/containers/"+id, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gone = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	return httptest.NewServer(mux)
}

// core migrate prints its report, ending in migrate-report=done, once its database
// work is over. A run that ends without all of it (killed partway, say) may have
// committed some migrations, so its outcome is unknown; exit 2 is the image refusing to start before touching the
// database. Both one-shots are labelled as migrate jobs, not cores, so a restore
// never restarts them.
func TestMigrateWithoutItsReportIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		logs    string
		unknown bool
		ran     bool
	}{
		{"killed partway", 137, "applying 2300\n", true, false},
		{"exit 1 with no report", 1, "", true, false},
		{"exit 0 with no report", 0, "", true, false},
		{"refused to start", 2, "core entrypoint: migrate needs the admin url\n", false, false},
		{"failed after one went in", 1, "migrated=true\napplied=2300\nmigrate-report=done\n", false, true},
		{"nothing to do", 0, "migrated=false\n", false, false},
		// Stopped between core migrate's writes: the versions aren't certain.
		{"report cut off before its versions", 1, "migrated=true\n", true, false},
		{"report cut off before its last line", 1, "migrated=true\napplied=2300\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var labels map[string]string
			srv := fakeMigrateDocker(t, "mig", tc.code, tc.logs, &labels)
			defer srv.Close()
			m := DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}}
			reported := false
			st, err := m.RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-x", func(phase string, got migrationStatus) error {
				if phase != "migration_reported" {
					return nil
				}
				// The report is journaled while the container that holds it is still there.
				res, err := srv.Client().Get(srv.URL + "/v1.44/containers/mig/json")
				if err != nil || res.StatusCode != http.StatusOK {
					t.Fatalf("container gone before the report was journaled: %v", err)
				}
				res.Body.Close()
				reported = got.Known && got.Ran == tc.ran
				return nil
			})
			if errors.Is(err, ErrMigrationUnknown) != tc.unknown || st.Known == tc.unknown || st.Ran != tc.ran || reported == tc.unknown {
				t.Fatalf("status %+v err %v reported %v", st, err, reported)
			}
			if labels["togavsu.role"] != "migrate" {
				t.Fatalf("labels %v", labels)
			}
		})
	}
	var labels map[string]string
	srv := fakeMigrateDocker(t, "rev", 0, "reverted=2300\n", &labels)
	defer srv.Close()
	m := DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}}
	if err := m.Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{2300}); err != nil || labels["togavsu.role"] != "migrate" {
		t.Fatalf("revert %v labels %v", err, labels)
	}
}

// When Docker's reply to the wait is lost, the stopped container's log still holds
// core migrate's report: it goes in the journal, and the versions it lists are
// undone like any failed migration. A report that can't be journaled keeps the
// container, which holds it, until the update settles.
func TestLostWaitReplyStillReadsTheReport(t *testing.T) {
	for _, tc := range []struct {
		name          string
		code          int
		logs          string
		journalFails  bool
		unknown, kept bool
		want          error
	}{
		{"lost reply, report complete", -1, "migrated=true\napplied=2300\nmigrate-report=done\n", false, false, false, nil},
		{"lost reply, report not journaled", -1, "migrated=true\napplied=2300\nmigrate-report=done\n", true, false, true, ErrMigrationNotJournaled},
		{"lost reply, no report", -1, "applying 2300\n", false, true, false, ErrMigrationUnknown},
		{"lost reply, report cut off", -1, "migrated=true\napplied=2300\n", false, true, false, ErrMigrationUnknown},
		{"report not journaled", 0, "migrated=true\napplied=2300\nmigrate-report=done\n", true, false, true, ErrMigrationNotJournaled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var labels map[string]string
			srv := fakeMigrateDocker(t, "mig", tc.code, tc.logs, &labels)
			defer srv.Close()
			m := DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}}
			journaled := false
			st, err := m.RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-x", func(phase string, got migrationStatus) error {
				if phase != "migration_reported" {
					return nil
				}
				if tc.journalFails {
					return errors.New("disk full")
				}
				journaled = slices.Equal(got.Applied, []int{2300})
				return nil
			})
			if err == nil || errors.Is(err, ErrMigrationUnknown) != tc.unknown || st.Known == tc.unknown {
				t.Fatalf("status %+v err %v", st, err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if !tc.unknown && (!st.Ran || !slices.Equal(st.Applied, []int{2300})) {
				t.Fatalf("status %+v", st)
			}
			if journaled != (!tc.unknown && !tc.journalFails) {
				t.Fatalf("journaled %v", journaled)
			}
			_, ierr := m.Docker.Inspect(context.Background(), "mig")
			if kept := ierr == nil; kept != tc.kept {
				t.Fatalf("container kept %v (%v)", kept, ierr)
			}
		})
	}
}

type panicProxy struct{}

func (panicProxy) ActiveUpstream(context.Context) (string, error) { return "core:8080", nil }
func (panicProxy) Switch(context.Context, string) error           { panic("supervisor stopped") }

// The list of database changes goes in the journal as soon as core migrate reports
// them, so a supervisor that stops partway still knows what to undo. Recover undoes
// them when the new core never took requests. Once the switch to the new core may
// have reached Caddy, staff may have saved work, so the changes stay and the admin
// is told which backup to restore.
func TestStoppedSupervisorStillKnowsTheChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		crash  func(up *Updater, rt *scriptRuntime)
		served bool
	}{
		{"before the new core starts", func(_ *Updater, rt *scriptRuntime) {
			rt.afterStart = func() { panic("supervisor stopped") }
		}, false},
		{"after the switch was sent", func(up *Updater, _ *scriptRuntime) { up.Proxy = panicProxy{} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order}
			up, rt := rollbackUpdater(t, &order, nil, rev)
			tc.crash(up, rt)
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("update didn't stop partway")
					}
				}()
				_, _ = up.Apply(context.Background(), true)
			}()
			pending, err := up.Journal.Incomplete()
			if err != nil || len(pending) != 1 {
				t.Fatalf("journal %+v %v", pending, err)
			}
			rec := pending[0]
			if !rec.RollbackPending || !slices.Equal(rec.RollbackApplied, []int{3000, 3001}) || rec.RollbackMayHaveServed != tc.served {
				t.Fatalf("journal %+v", rec)
			}
			up.Proxy = errProxy{}
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			after, _, _ := up.Journal.Latest(rec.ID)
			if after.RollbackPending || !after.terminal() || after.Status != "failed" {
				t.Fatalf("journal %+v", after)
			}
			notes := mailed(t, up)
			if tc.served {
				if stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
					t.Fatalf("changes undone after the switch: %v", order)
				}
				if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database changes left for you") || !strings.Contains(notes[0], "restore backup "+rec.BackupID) {
					t.Fatalf("notes %q", notes)
				}
				return
			}
			if !slices.Equal(rev.versions, []int{3000, 3001}) || containsStep(order, "restore") {
				t.Fatalf("order %v reverted %v", order, rev.versions)
			}
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") || !strings.Contains(notes[0], "the supervisor stopped before the update finished") {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// A rollback that runs during the update itself is dropped from the journal once
// it's done, so Recover doesn't treat it as interrupted or run it again.
func TestDirectRollbackClearsTheHold(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := unstartedUpdater(t, &order, rev)
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" || got.Rollback != "migrations_reversed" {
		t.Fatalf("got %+v %v", got, err)
	}
	rec, _, _ := up.Journal.Latest(got.BackupID)
	if rec.RollbackPending || rec.RollbackStarted || !rec.terminal() {
		t.Fatalf("journal %+v", rec)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(mailed(t, up)) != 1 {
		t.Fatalf("notes %q", mailed(t, up))
	}
}

// core migrate-down says reverted=<versions> as soon as its undo commits and
// reverted=none when it surely changed nothing. A run that ends without either (killed,
// or a COMMIT that errored) has an unknown outcome, and one that errors after its
// commit still undid the changes.
func TestRevertOutcomeComesFromItsReport(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		logs string
		want error
	}{
		{"check failed after the commit", 1, "reverted=3000,3001\ncore: migrate-down: core: after migrate-down: unsealed\n", ErrRevertAfterCommit},
		{"killed right after the commit", 137, "reverted=3000,3001\n", ErrRevertAfterCommit},
		{"killed before reporting", 137, "", ErrMigrationUnknown},
		{"commit outcome unknown", 1, "core: migrate-down: db: commit outcome unknown\n", ErrMigrationUnknown},
		{"exit 0 with no report", 0, "", ErrMigrationUnknown},
		{"undo rolled back", 1, "reverted=none\n", ErrRevertFailed},
		{"refused to start", 2, "core entrypoint: migrate-down needs the admin url\n", ErrRevertFailed},
		// Docker loses its reply to the wait (code -1): the report in the stopped
		// container decides.
		{"exit status lost after the commit", -1, "reverted=3000,3001\n", nil},
		{"exit status lost, nothing changed", -1, "reverted=none\n", ErrRevertFailed},
		{"exit status lost, no report", -1, "", ErrMigrationUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var labels map[string]string
			srv := fakeMigrateDocker(t, "rev", tc.code, tc.logs, &labels)
			defer srv.Close()
			m := DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}}
			err := m.Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v", err)
			}
			if tc.want == ErrRevertAfterCommit && (errors.Is(err, ErrRevertFailed) || errors.Is(err, ErrMigrationUnknown)) {
				t.Fatalf("a committed undo read as failed: %v", err)
			}
		})
	}
}

// An undo that committed and then hit an error (the ledger check after it, say)
// stands: nothing is restored, so no work saved during the update is lost, and the
// admin email passes on the error.
func TestUndoThatCommittedIsNotFollowedByARestore(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order, err: fmt.Errorf("%w: exited 1", ErrRevertAfterCommit)}
	up, _ := unstartedUpdater(t, &order, rev)
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Reason != "start" || got.Rollback != "migrations_reversed" || got.Restored || containsStep(order, "restore") {
		t.Fatalf("result %+v %v order %v", got, err, order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") || !strings.Contains(notes[0], "reported an error") {
		t.Fatalf("notes %q", notes)
	}
}

// core migrate's report goes in the journal before its container is removed. When
// that write fails, the update stops and undoes the changes at once, while it still
// has the list.
func TestUnjournaledMigrationReportIsUndoneAtOnce(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, nil, rev)
	up.Journal.failPhase = "migration_reported"
	up.Journal.failRemaining = 1
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrMigrationNotJournaled) || got.Rollback != "migrations_reversed" || stepIndex(order, "start:") >= 0 {
		t.Fatalf("result %+v %v order %v", got, err, order)
	}
	if !slices.Equal(rev.versions, []int{3000, 3001}) || containsStep(order, "restore") {
		t.Fatalf("order %v reverted %v", order, rev.versions)
	}
	rec, _, _ := up.Journal.Latest(got.BackupID)
	if rec.RollbackPending || !rec.terminal() {
		t.Fatalf("journal %+v", rec)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") || !strings.Contains(notes[0], "couldn't record which database changes went in") {
		t.Fatalf("notes %q", notes)
	}
}

// journalBreaker fails every update journal write from core migrate's report on,
// while the journal stays readable.
type journalBreaker struct {
	versionMigrator
	journal *UpdateJournal
}

func (m journalBreaker) RunMigration(ctx context.Context, image, name string, before migrationStep) (migrationStatus, error) {
	return m.versionMigrator.RunMigration(ctx, image, name, func(phase string, st migrationStatus) error {
		if phase == "migration_reported" {
			m.journal.mu.Lock()
			m.journal.failPhase, m.journal.failRemaining = "", 1<<30
			m.journal.mu.Unlock()
		}
		return before(phase, st)
	})
}

// A journal write failure before the new core starts rolls the update back like any
// other failure there. When the journal stays unwritable the undo can't be recorded,
// so it doesn't run and the pre-update backup is restored; when only the report's
// write failed and the undo then fails, the backup is restored too. No case leaves
// the changes in place.
func TestJournalFailureRestoresTheBackup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		persistent bool
		revertErr  error
		reverted   bool
	}{
		{"journal stays unwritable", true, nil, false},
		{"undo fails after the report's write failed", false, ErrMigrationNotReversible, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order, err: tc.revertErr}
			up, _ := rollbackUpdater(t, &order, nil, rev)
			if tc.persistent {
				up.Migrator = journalBreaker{versionMigrator: versionMigrator{order: &order, applied: []int{3000, 3001}}, journal: up.Journal}
			} else {
				up.Journal.failPhase = "migration_reported"
				up.Journal.failRemaining = 1
			}
			got, err := up.Apply(context.Background(), true)
			if !errors.Is(err, ErrMigrationNotJournaled) || got.Rollback != "backup_restored" || !got.Restored || stepIndex(order, "start:") >= 0 {
				t.Fatalf("result %+v %v order %v", got, err, order)
			}
			if !containsStep(order, "restore") || (stepIndex(order, "revert:") >= 0) != tc.reverted {
				t.Fatalf("order %v", order)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], "restored backup "+got.BackupID) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// A supervisor that stopped after core migrate started, or lost Docker's reply
// while it ran, and so never journaled its report, reads the report from the saved
// migrate log on restart. When the log has no complete report, the versions that
// went in aren't known and the new core never started, so the pre-update backup is
// restored.
func TestRestartReadsTheSavedMigrateLog(t *testing.T) {
	type testCase struct {
		name, phase string
		logs        string
		reverted    bool
		restored    bool
		mail        string
		noticeSent  bool
	}
	const restoredMail = "Update undone: pre-update backup restored"
	var cases []testCase
	for _, phase := range []string{"migration_starting", "migration_unknown"} {
		sent := phase == "migration_unknown"
		cases = append(cases,
			testCase{phase + ": changes went in", phase, "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z applied=3000,3001\n2026-01-02T02:30:01Z migrate-report=done\n", true, false, "Update undone: database changes reversed", sent},
			testCase{phase + ": nothing changed", phase, "2026-01-02T02:30:01Z migrated=false\n", false, false, "", sent},
			testCase{phase + ": no saved log", phase, "", false, true, restoredMail, sent},
			// Stopped between core migrate's writes: the versions aren't certain, so
			// the backup is restored.
			testCase{phase + ": report cut off", phase, "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z applied=3000,3001\n", false, true, restoredMail, sent},
			// Old migration numbers were moved in the ledger, which no down section puts
			// back, so the backup is restored even with the versions known.
			testCase{phase + ": ledger renumbered", phase, "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z applied=3000,3001\n2026-01-02T02:30:01Z renumbered=true\n2026-01-02T02:30:01Z migrate-report=done\n", false, true, restoredMail, sent},
			testCase{phase + ": only the ledger renumbered", phase, "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z renumbered=true\n2026-01-02T02:30:01Z migrate-report=done\n", false, true, restoredMail, sent},
		)
	}
	// The supervisor stopped after journaling migration_unknown and before the email
	// about it went out; the restore email covers it.
	cases = append(cases, testCase{"migration_unknown: email not sent", "migration_unknown", "", false, true, restoredMail, false})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order}
			up, rt := rollbackUpdater(t, &order, nil, rev)
			rt.removed = map[string]bool{}
			if tc.logs != "" {
				rt.savedLogs = map[string]string{"mig1": tc.logs}
			}
			if err := up.Journal.Put(updateIntent{ID: "op1", Status: "running", Phase: tc.phase, MigrationName: "togavsu-migrate-abc", MigrationID: "mig1", MigrationImage: testReleaseImage, BackupID: "op1", CurrentID: "old", CurrentName: "core", UnknownNoticeSent: tc.noticeSent}); err != nil {
				t.Fatal(err)
			}
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := stepIndex(order, "revert:") >= 0; got != tc.reverted || containsStep(order, "restore") != tc.restored {
				t.Fatalf("order %v", order)
			}
			if tc.reverted && (!slices.Equal(rev.versions, []int{3000, 3001}) || rev.image != testReleaseImage) {
				t.Fatalf("reverted %v with %s", rev.versions, rev.image)
			}
			after, _, _ := up.Journal.Latest("op1")
			if after.RollbackPending || !after.terminal() || after.Status != "failed" {
				t.Fatalf("journal %+v", after)
			}
			notes := mailed(t, up)
			if tc.mail == "" {
				if len(notes) != 0 {
					t.Fatalf("notes %q", notes)
				}
				return
			}
			if len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) || (tc.restored && !strings.Contains(notes[0], "restored backup op1")) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// Docker can start a one-shot and lose the reply. Only a container still in the
// created state surely never ran; any other answer means its report is read, so a
// committed undo or migration isn't mistaken for one that never happened.
func TestLostStartReplyStillReadsTheReport(t *testing.T) {
	serve := func(state string, code int, logs string) *httptest.Server {
		var mu sync.Mutex
		gone := false
		mux := http.NewServeMux()
		mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
		})
		mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "one"})
		})
		mux.HandleFunc("/v1.44/containers/one/start", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "connection reset", http.StatusInternalServerError)
		})
		mux.HandleFunc("/v1.44/containers/one/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
		mux.HandleFunc("/v1.44/containers/one/wait", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": code})
		})
		mux.HandleFunc("/v1.44/containers/one/logs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(logs)) })
		mux.HandleFunc("/v1.44/containers/one/json", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if gone {
				http.Error(w, "no such container", http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"Id":"one","State":{"Status":"` + state + `","Running":false},"Config":{"Tty":true}}`))
		})
		mux.HandleFunc("/v1.44/containers/one", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gone = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		})
		return httptest.NewServer(mux)
	}
	migrator := func(srv *httptest.Server) DockerMigrator {
		return DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}}
	}
	t.Run("undo committed", func(t *testing.T) {
		srv := serve("exited", 0, "reverted=3000,3001\n")
		defer srv.Close()
		if err := migrator(srv).Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001}); err != nil {
			t.Fatalf("revert %v", err)
		}
	})
	t.Run("undo never started", func(t *testing.T) {
		srv := serve("created", 0, "")
		defer srv.Close()
		if err := migrator(srv).Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000}); !errors.Is(err, ErrRevertFailed) {
			t.Fatalf("revert %v", err)
		}
	})
	t.Run("migration committed", func(t *testing.T) {
		srv := serve("exited", 1, "migrated=true\napplied=3000\nmigrate-report=done\n")
		defer srv.Close()
		st, err := migrator(srv).RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-x", func(string, migrationStatus) error { return nil })
		if err == nil || errors.Is(err, ErrMigrationUnknown) || !st.Known || !st.Ran || !slices.Equal(st.Applied, []int{3000}) {
			t.Fatalf("status %+v err %v", st, err)
		}
	})
	t.Run("migration never started", func(t *testing.T) {
		srv := serve("created", 0, "")
		defer srv.Close()
		st, err := migrator(srv).RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-x", func(string, migrationStatus) error { return nil })
		if err == nil || st.Ran {
			t.Fatalf("status %+v err %v", st, err)
		}
	})
}

// crashMigrator stands in for a supervisor that stops just after core migrate
// started: it journals migration_starting and returns, leaving the container.
type crashMigrator struct{ journal *UpdateJournal }

func (m crashMigrator) Apply(context.Context, string) (bool, error) { return false, nil }

func (m crashMigrator) RunMigration(_ context.Context, _, name string, before migrationStep) (migrationStatus, error) {
	if err := before("migration_starting", migrationStatus{Name: name, ID: "mig1"}); err != nil {
		return migrationStatus{}, err
	}
	return migrationStatus{}, errors.New("supervisor stopped")
}

// The backup ID goes in the journal before core migrate starts, and a recovery
// that can't remove the migrate container keeps the "may have started" phase, so
// the recovery that finally removes it still reads the saved report and undoes
// the committed changes.
func TestFailedCleanupKeepsTheStartedMigration(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	up.Migrator = crashMigrator{journal: up.Journal}
	ctx := context.Background()
	if _, err := up.Apply(ctx, false); err == nil {
		t.Fatal("apply should fail")
	}
	var opID string
	recs, err := up.Journal.read()
	if err != nil || len(recs) == 0 {
		t.Fatalf("journal %v %v", recs, err)
	}
	for id := range recs {
		opID = id
	}
	if rec := recs[opID]; rec.BackupID == "" || rec.MigrationName == "" {
		t.Fatalf("migration started without the backup ID: %+v", rec)
	}
	// Put the journal back where a crash would have left it.
	latest, _, _ := up.Journal.Latest(opID)
	latest.Status, latest.Phase, latest.Cleanup, latest.Finished = "running", "migration_starting", "", time.Time{}
	latest.MigrationImage = testReleaseImage
	if err := up.Journal.Put(latest); err != nil {
		t.Fatal(err)
	}
	order = nil
	rt.savedLogs = map[string]string{"mig1": "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z applied=3000,3001\n2026-01-02T02:30:01Z migrate-report=done\n"}
	rt.failRemove = 1
	rt.removed = map[string]bool{}
	if err := up.Recover(ctx); err == nil {
		t.Fatal("first recovery should report the container still present")
	}
	mid, _, _ := up.Journal.Latest(opID)
	if mid.Phase != "migration_starting" || mid.Cleanup != "migration" {
		t.Fatalf("cleanup retry lost the phase: %+v", mid)
	}
	if err := up.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "revert:") < 0 || !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("order %v reverted %v", order, rev.versions)
	}
	after, _, _ := up.Journal.Latest(opID)
	if after.RollbackPending || !after.terminal() {
		t.Fatalf("journal %+v", after)
	}
}

// A new core that started could change data in its startup work and background
// workers before any switch. When it then fails its health check, its database
// changes stay and the admin is emailed, as for a core that served.
func TestStartedNewCoreLeavesTheDatabaseChanges(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, _ := rollbackUpdater(t, &order, errors.New("unhealthy"), rev)
	res, err := up.Apply(context.Background(), false)
	if err == nil || res.Rollback != "preserved_writes" {
		t.Fatalf("apply %+v %v", res, err)
	}
	if stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
		t.Fatalf("undid the changes: %v", order)
	}
	notes := mailed(t, up)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update stopped: database changes left for you") {
		t.Fatalf("notes %q", notes)
	}
	recs, _ := up.Journal.read()
	for _, rec := range recs {
		if rec.RollbackPending || !rec.terminal() || !rec.CandidateStarted {
			t.Fatalf("journal %+v", rec)
		}
	}
}
