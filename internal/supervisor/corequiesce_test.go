package supervisor

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeQuiesce stands in for the core's quiesce route.
type fakeQuiesce struct {
	mu    sync.Mutex
	rt    *dataRuntime
	calls []string
	// onQuiesce runs before a quiesce call answers, as the modules finish work.
	onQuiesce func()
	// fail answers these modules failed on quiesce.
	fail map[string]string
	// callErr fails every call with this error.
	callErr error
	// resumeErrs fails this many resume calls before one goes through.
	resumeErrs int
	// resumeHold, when set, holds every resume call until it is closed.
	resumeHold chan struct{}
}

func (f *fakeQuiesce) Quiesce(_ context.Context, action, backup string, modules []string) ([]QuiesceResult, error) {
	if action == resumeAction && f.resumeHold != nil {
		<-f.resumeHold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	call := action + ":" + strings.Join(modules, ",")
	f.calls = append(f.calls, call)
	if f.rt != nil {
		f.rt.mu.Lock()
		f.rt.events = append(f.rt.events, call)
		f.rt.mu.Unlock()
	}
	if f.callErr != nil {
		return nil, f.callErr
	}
	if action == resumeAction && f.resumeErrs > 0 {
		f.resumeErrs--
		return nil, errors.New("core not answering")
	}
	if action == quiesceAction && f.onQuiesce != nil {
		f.onQuiesce()
	}
	var out []QuiesceResult
	for _, m := range modules {
		switch {
		case action == resumeAction:
			out = append(out, QuiesceResult{Module: m, State: "resumed"})
		case f.fail[m] != "":
			out = append(out, QuiesceResult{Module: m, State: "failed", Error: f.fail[m]})
		default:
			out = append(out, QuiesceResult{Module: m, State: quiesceQuiet})
		}
	}
	return out, nil
}

func (f *fakeQuiesce) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func TestBackupQuiescesModulesBeforeThePauseAndResumesAfter(t *testing.T) {
	store := testStore(t)
	rt := &dataRuntime{vols: map[string][]byte{
		"docs":   dataTar(t, map[string]string{"togavsu-data/a.txt": "a"}),
		"intake": dataTar(t, map[string]string{"togavsu-data/b.txt": "b"}),
	}}
	dump := store.Dump
	store.Dump = func(ctx context.Context, w io.Writer) error {
		rt.mu.Lock()
		rt.events = append(rt.events, "dump")
		rt.mu.Unlock()
		return dump(ctx, w)
	}
	store.ModuleData = rt
	store.Quiesce = &fakeQuiesce{rt: rt}
	if _, err := store.Create(context.Background(), reasonManual); err != nil {
		t.Fatal(err)
	}
	want := "quiesce:docs,intake|freeze:docs,intake|dump|export:docs|export:intake|thaw|resume:docs,intake"
	events := func() string {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return strings.Join(rt.events, "|")
	}
	waitFor(t, "the resume", func() bool { return strings.HasSuffix(events(), "resume:docs,intake") })
	if got := events(); got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
}

// backupModuleData restores the backup's payload far enough to read each module's
// manifest entry and the names in its copy.
func backupModuleData(t *testing.T, store *Store, id string) (map[string]ManifestModuleData, map[string][]string, string) {
	t.Helper()
	entries := map[string]ManifestModuleData{}
	names := map[string][]string{}
	var dump string
	err := store.Restore(context.Background(), id, store.Passphrase, func(_ context.Context, p RestorePayload) error {
		raw, err := io.ReadAll(p.Dump)
		if err != nil {
			return err
		}
		dump = string(raw)
		for _, e := range p.Manifest.ModuleData {
			entries[e.Module] = e
		}
		for _, m := range p.ModuleData {
			f, err := os.Open(m.Path)
			if err != nil {
				return err
			}
			tr := tar.NewReader(f)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					f.Close()
					return err
				}
				names[m.Module] = append(names[m.Module], h.Name)
			}
			f.Close()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries, names, dump
}

// The case the quiesce step exists for: the module has committed note 2's row and
// is still writing note 2's file when the backup starts.
func TestBackupCopiesTheFileOfARowItsModuleWasStillWriting(t *testing.T) {
	for _, quiet := range []bool{true, false} {
		t.Run(map[bool]string{true: "quiet", false: "not quiet"}[quiet], func(t *testing.T) {
			store := testStore(t)
			store.Dump = func(_ context.Context, w io.Writer) error {
				_, err := io.WriteString(w, "COPY mod_docs.notes (id) FROM stdin;\n1\n2\n\\.\n")
				return err
			}
			rt := &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/1.txt": "one"})}}
			store.ModuleData = rt
			q := &fakeQuiesce{}
			if quiet {
				// The module finishes the file before it answers quiet.
				q.onQuiesce = func() {
					rt.mu.Lock()
					rt.vols["docs"] = dataTar(t, map[string]string{"togavsu-data/1.txt": "one", "togavsu-data/2.txt": "two"})
					rt.mu.Unlock()
				}
			} else {
				q.fail = map[string]string{"docs": "module answered 500 Internal Server Error"}
			}
			store.Quiesce = q
			meta, err := store.Create(context.Background(), reasonManual)
			if err != nil {
				t.Fatal(err)
			}
			entries, names, dump := backupModuleData(t, store, meta.ID)
			if !strings.Contains(dump, "\n2\n") {
				t.Fatalf("the dump lost note 2's row: %q", dump)
			}
			has2 := strings.Contains(strings.Join(names["docs"], ","), "togavsu-data/2.txt")
			if quiet {
				if !has2 || entries["docs"].NotQuiet != "" {
					t.Fatalf("note 2's row was backed up without its file: %v %+v", names["docs"], entries["docs"])
				}
			} else if has2 || entries["docs"].NotQuiet != "module answered 500 Internal Server Error" {
				t.Fatalf("a module that didn't answer quiet isn't named: %v %+v", names["docs"], entries["docs"])
			}
			if got := strings.Join(q.callList(), "|"); got != "quiesce:docs|resume:docs" {
				t.Fatalf("calls %s", got)
			}
		})
	}
}

func TestBackupGoesOnWhenTheCoreCantQuiesce(t *testing.T) {
	store := testStore(t)
	rt := &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})}}
	store.ModuleData = rt
	store.Quiesce = &fakeQuiesce{callErr: errors.New("dial tcp core:8080: connection refused")}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, _ := backupModuleData(t, store, meta.ID)
	if !strings.Contains(entries["docs"].NotQuiet, "connection refused") {
		t.Fatalf("entry %+v", entries["docs"])
	}
}

func TestSafetyBackupDoesntQuiesce(t *testing.T) {
	store := testStore(t)
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})}}
	q := &fakeQuiesce{}
	store.Quiesce = q
	if _, err := store.Create(context.Background(), reasonSafety); err != nil {
		t.Fatal(err)
	}
	if calls := q.callList(); len(calls) != 0 {
		t.Fatalf("the safety backup called the stopped core: %v", calls)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); {
		if time.Now().After(end) {
			t.Fatalf("waited for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestResumeAfterABackupIsTriedUntilItGoesThrough(t *testing.T) {
	store := testStore(t)
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})}}
	q := &fakeQuiesce{resumeErrs: 1}
	store.Quiesce = q
	if _, err := store.Create(context.Background(), reasonManual); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second resume", func() bool { return len(q.callList()) == 3 })
	if got := strings.Join(q.callList(), "|"); got != "quiesce:docs|resume:docs|resume:docs" {
		t.Fatalf("calls %s", got)
	}
}

func TestStartupResumesEveryModuleOnceTheCoreAnswers(t *testing.T) {
	store := testStore(t)
	q := &fakeQuiesce{resumeErrs: 2}
	store.Quiesce = q
	store.ResumeModules(context.Background())
	if got := strings.Join(q.callList(), "|"); got != "resume:|resume:|resume:" {
		t.Fatalf("calls %s", got)
	}
}

func TestCoreQuiesceClient(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != CoreQuiescePath || r.Header.Get("Authorization") != "Bearer synthetic-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		// The module takes longer than the client's time limit; the call waits.
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"modules":[{"module":"docs","state":"quiet"},{"module":"intake","state":"failed","error":"module answered 500"}]}`)
	}))
	defer srv.Close()
	c := CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "synthetic-token", HTTP: &http.Client{Timeout: 10 * time.Millisecond}}
	res, err := c.Quiesce(context.Background(), quiesceAction, "b-1", []string{"docs", "intake"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].State != quiesceQuiet || res[1].Error != "module answered 500" {
		t.Fatalf("results %+v", res)
	}
	if got["action"] != "quiesce" || got["backup"] != "b-1" || len(got["modules"].([]any)) != 2 {
		t.Fatalf("body %v", got)
	}
	if _, err := (CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "wrong"}).Quiesce(context.Background(), resumeAction, "", nil); err == nil {
		t.Fatal("a refused call succeeded")
	}
}

// The resume after a backup runs in the background: a core that doesn't answer it
// holds up neither that backup nor the next one.
func TestAResumeTheCoreDoesntAnswerHoldsUpNoBackup(t *testing.T) {
	store := testStore(t)
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})}}
	q := &fakeQuiesce{resumeHold: make(chan struct{})}
	store.Quiesce = q
	done := make(chan error, 1)
	go func() {
		for range 2 {
			if _, err := store.Create(context.Background(), reasonManual); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a backup waited on the resume")
	}
	close(q.resumeHold)
	waitFor(t, "both resumes", func() bool { return len(q.callList()) == 4 })
}

// The startup resume names no backup, so it waits while a backup has modules quiet
// and goes out once that backup has resumed them.
func TestStartupResumeWaitsOutABackupsQuiet(t *testing.T) {
	store := testStore(t)
	q := &fakeQuiesce{}
	store.Quiesce = q
	store.quiesceModules(context.Background(), "bk1", []string{"docs"})
	done := make(chan struct{})
	go func() {
		store.ResumeModules(context.Background())
		close(done)
	}()
	time.Sleep(1500 * time.Millisecond)
	if got := strings.Join(q.callList(), "|"); got != "quiesce:docs" {
		t.Fatalf("the startup resume went out during the backup: %s", got)
	}
	store.resumeModules(context.Background(), "bk1", []string{"docs"})
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the startup resume never went out")
	}
	waitFor(t, "both resumes", func() bool { return len(q.callList()) == 3 })
}

// A restore says which module the backup copied before it finished its work, in
// the module's line and in a notice to the admins, so a missing file has a reason.
func TestRestoreNamesAModuleCopiedBeforeItWasQuiet(t *testing.T) {
	ops, _, id, _ := moduleDataOpsWith(t, map[string][]byte{
		"docs":   dataTar(t, map[string]string{"togavsu-data/a": "a"}),
		"intake": dataTar(t, map[string]string{"togavsu-data/b": "b"}),
	}, true, nil, func(s *Store) {
		s.Quiesce = &fakeQuiesce{fail: map[string]string{"docs": "module answered 503 Service Unavailable"}}
	})
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	lines := strings.Join(rec.ModuleData, "\n")
	if !strings.Contains(lines, "docs: put back from the backup. It hadn't finished its work when the backup was taken, so a file that goes with one of its last records may be missing: module answered 503") {
		t.Fatalf("lines %s", lines)
	}
	if !strings.Contains(lines, "intake: put back from the backup") || strings.Contains(lines, "intake: put back from the backup.") {
		t.Fatalf("lines %s", lines)
	}
	notes, _ := ops.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" || !strings.Contains(notes[len(notes)-1].Body, "docs: put back from the backup. It hadn't finished its work") {
		t.Fatalf("notices %+v", notes)
	}
}

// A module with no data folder writes to the database with its login, so a restore
// stops it too while the dump loads, then starts it again; it isn't named among the
// modules left stopped.
func TestRestoreStopsADatabaseOnlyModuleAndStartsItAgain(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rt.databaseOnly = []string{"ledger"}
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if !containsEvent(rt, "hold:docs,ledger") {
		t.Fatalf("events %v", rt.events)
	}
	if !rt.resumed["ledger"] || rt.keptStopped["ledger"] || !rt.keptStopped["docs"] {
		t.Fatalf("resumed %v kept %v", rt.resumed, rt.keptStopped)
	}
	if strings.Join(rec.ModulesStopped, ",") != "docs" || strings.Contains(strings.Join(rec.ModuleData, "\n"), "ledger") {
		t.Fatalf("record %+v", rec)
	}
}

func containsEvent(rt *dataRuntime, want string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, e := range rt.events {
		if e == want {
			return true
		}
	}
	return false
}
