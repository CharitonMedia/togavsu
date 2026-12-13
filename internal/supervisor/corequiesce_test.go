package supervisor

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	resumeErrs     int
	resumeFailures int
	// resumeHold, when set, holds every resume call until it is closed.
	resumeHold chan struct{}
	// hang lists modules that take the pause and never answer: a quiesce call for one
	// returns only when its context ends, and a resume fails.
	hang map[string]bool
	// fence mirrors the SDK's rule that a resumed hold ID cannot pause again.
	fence map[string]bool
}

func (f *fakeQuiesce) Quiesce(ctx context.Context, action, backup string, modules []string) ([]QuiesceResult, error) {
	if action == quiesceAction && len(modules) == 1 && f.hang[modules[0]] {
		f.mu.Lock()
		call := action + ":" + modules[0]
		f.calls = append(f.calls, call)
		if f.rt != nil {
			f.rt.mu.Lock()
			f.rt.events = append(f.rt.events, call)
			f.rt.mu.Unlock()
		}
		f.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if action == resumeAction && f.resumeHold != nil {
		select {
		case <-f.resumeHold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
	if action == resumeAction && len(modules) == 0 && f.resumeFailures > 0 {
		f.resumeFailures--
		return []QuiesceResult{{Module: "docs", State: "failed", Error: "module answered 503"}}, nil
	}
	for _, m := range modules {
		key := backup + "/" + m
		switch {
		case action == resumeAction && f.hang[m]:
			out = append(out, QuiesceResult{Module: m, State: "failed", Error: "module answered 503 Service Unavailable"})
		case action == resumeAction:
			if f.fence != nil {
				f.fence[key] = true
			}
			out = append(out, QuiesceResult{Module: m, State: "resumed"})
		case f.fence[key]:
			out = append(out, QuiesceResult{Module: m, State: "failed", Error: "backup was already resumed"})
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
	store.Quiesce = &fakeQuiesce{rt: rt, fence: map[string]bool{}}
	if _, err := store.Create(context.Background(), reasonManual); err != nil {
		t.Fatal(err)
	}
	events := func() []string {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return append([]string(nil), rt.events...)
	}
	// The module that answers first is let go while the other finishes, then asked
	// again; both hold their writes from the pause to the copy and are resumed after.
	// Each wave has a distinct hold ID; the last resume for each module must
	// occur after thaw, regardless of which wave answered first.
	resumedAfterThaw := func() bool {
		got := events()
		thaw := slices.Index(got, "thaw")
		if thaw < 0 {
			return false
		}
		woke := map[string]bool{}
		for _, event := range got[thaw+1:] {
			if names, ok := strings.CutPrefix(event, "resume:"); ok {
				for _, m := range strings.Split(names, ",") {
					woke[m] = true
				}
			}
		}
		return woke["docs"] && woke["intake"]
	}
	waitFor(t, "both post-thaw resumes", resumedAfterThaw)
	got := events()
	freeze := slices.Index(got, "freeze:docs,intake")
	if freeze < 0 || len(got) < freeze+6 || strings.Join(got[freeze:freeze+5], "|") != "freeze:docs,intake|dump|export:docs|export:intake|thaw" {
		t.Fatalf("events %v", got)
	}
	for _, m := range []string{"docs", "intake"} {
		last := ""
		for _, e := range got[:freeze] {
			if strings.HasSuffix(e, ":"+m) {
				last = e
			}
		}
		if last != "quiesce:"+m {
			t.Fatalf("%s wasn't holding its writes when the backup paused it: %v", m, got)
		}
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
	meta, err := store.Create(context.Background(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, _ := backupModuleData(t, store, meta.ID)
	if !strings.Contains(entries["docs"].NotQuiet, "without a confirmed module drain") {
		t.Fatalf("safety copy falsely described as quiet: %+v", entries["docs"])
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

// A quiesce record the supervisor can't read leaves it not knowing which modules a
// backup left holding their writes, so the startup resume asks every module.
func TestStartupResumesEveryModuleWhenTheRecordCantBeRead(t *testing.T) {
	store := testStore(t)
	store.quiesceGate.firstWait = time.Millisecond
	if err := os.WriteFile(store.quiesceRecordPath(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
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
	// The asynchronous resumes must also finish their durable recovery-record
	// updates before the fixture's temporary directory can be removed.
	waitFor(t, "both resume records cleared", func() bool {
		store.quiesceGate.rec.Lock()
		defer store.quiesceGate.rec.Unlock()
		_, err := os.Stat(store.quiesceRecordPath())
		return os.IsNotExist(err)
	})
}

// The startup resume leaves a backup that started in this run to wake the modules
// it quieted, so a module is never woken while that backup copies it.
func TestStartupResumeLeavesARunningBackupsModulesAlone(t *testing.T) {
	store := testStore(t)
	q := &fakeQuiesce{}
	store.Quiesce = q
	if _, asked := store.quiesceModules(context.Background(), "bk1", []string{"docs"}); len(asked) == 0 {
		t.Fatal("the module wasn't asked to finish its work")
	}
	store.ResumeModules(context.Background())
	if got := strings.Join(q.callList(), "|"); got != "quiesce:docs" {
		t.Fatalf("the startup resume went out during the backup: %s", got)
	}
	store.resumeModules(context.Background(), "bk1", []string{"docs"})
	waitFor(t, "the backup's resume", func() bool { return len(q.callList()) == 2 })
	waitFor(t, "the record to clear", func() bool {
		_, err := os.Stat(store.quiesceRecordPath())
		return os.IsNotExist(err)
	})
}

// The fallback startup resume names no backup, so it waits while a backup has
// modules quiet and goes out once that backup has resumed them.
func TestFallbackStartupResumeWaitsOutABackupsQuiet(t *testing.T) {
	store := testStore(t)
	store.quiesceGate.firstWait = 10 * time.Millisecond
	q := &fakeQuiesce{}
	store.Quiesce = q
	store.quiesceGate.opened("bk1")
	if err := os.WriteFile(store.quiesceRecordPath(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		store.ResumeModules(context.Background())
		close(done)
	}()
	time.Sleep(300 * time.Millisecond)
	if got := strings.Join(q.callList(), "|"); got != "" {
		t.Fatalf("the startup resume went out during the backup: %s", got)
	}
	store.quiesceGate.closed("bk1")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the startup resume never went out")
	}
	if got := strings.Join(q.callList(), "|"); got != "resume:" {
		t.Fatalf("calls %s", got)
	}
}

// moduleCore stands in for the core's quiesce route and the modules behind it. Each
// module holds its writes for the backup that quieted it, as modulekit does: a resume
// for another backup leaves it holding them. A module listed in failResumes answers
// that many resumes as failed, inside a 200 answer.
type moduleCore struct {
	mu          sync.Mutex
	quietFor    map[string]string
	failResumes map[string]int
	resumes     []string
	quiesced    chan struct{}
}

func (c *moduleCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != CoreQuiescePath || r.Header.Get("Authorization") != "Bearer synthetic-token" {
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	var req struct {
		Action  string   `json:"action"`
		Backup  string   `json:"backup"`
		Modules []string `json:"modules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	var out []QuiesceResult
	for _, m := range req.Modules {
		switch req.Action {
		case quiesceAction:
			c.quietFor[m] = req.Backup
			out = append(out, QuiesceResult{Module: m, State: quiesceQuiet})
		case resumeAction:
			c.resumes = append(c.resumes, m+"@"+req.Backup)
			if c.failResumes[m] > 0 {
				c.failResumes[m]--
				out = append(out, QuiesceResult{Module: m, State: "failed", Error: "module answered 503"})
				continue
			}
			if b, quiet := c.quietFor[m]; !quiet || req.Backup == "" || b == req.Backup {
				delete(c.quietFor, m)
			}
			out = append(out, QuiesceResult{Module: m, State: "resumed"})
		}
	}
	c.mu.Unlock()
	if req.Action == quiesceAction && c.quiesced != nil {
		select {
		case c.quiesced <- struct{}{}:
		default:
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"modules": out})
}

func (c *moduleCore) quiet(m string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.quietFor[m]
	return b, ok
}

// TestQuiesceKilledHelper is the supervisor that TestARestartedSupervisorWakesAModuleABackupLeftQuiet
// kills. It starts a backup that copies the notes module's data and stops in the dump,
// after the module was asked to hold its writes and before it is woken.
func TestQuiesceKilledHelper(t *testing.T) {
	dir, url := os.Getenv("TOGAVSU_QUIESCE_KILL_DIR"), os.Getenv("TOGAVSU_QUIESCE_KILL_CORE")
	if dir == "" || url == "" {
		t.Skip("run by TestARestartedSupervisorWakesAModuleABackupLeftQuiet")
	}
	store := testStore(t)
	store.Dir = dir
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"notes": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})}}
	store.Quiesce = CoreQuiesce{Upstream: func() string { return url }, Token: "synthetic-token"}
	store.Dump = func(ctx context.Context, w io.Writer) error {
		if err := os.WriteFile(filepath.Join(dir, "in-dump"), nil, 0o600); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	_, _ = store.Create(context.Background(), reasonManual)
}

// A supervisor killed after a backup asked a module to hold its writes, and before it
// woke the module, wakes it on its next start: the backup recorded the module before
// it asked, and the restarted supervisor keeps asking, naming that backup, until the
// module answers, even when the core's first answers say the module didn't wake.
func TestARestartedSupervisorWakesAModuleABackupLeftQuiet(t *testing.T) {
	core := &moduleCore{quietFor: map[string]string{}, failResumes: map[string]int{"notes": 2}, quiesced: make(chan struct{}, 1)}
	srv := httptest.NewServer(core)
	defer srv.Close()
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestQuiesceKilledHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "TOGAVSU_QUIESCE_KILL_DIR="+dir, "TOGAVSU_QUIESCE_KILL_CORE="+srv.URL)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the backup to reach its dump", func() bool {
		_, err := os.Stat(filepath.Join(dir, "in-dump"))
		return err == nil
	})
	backup, quiet := core.quiet("notes")
	if !quiet || backup == "" {
		t.Fatalf("the module wasn't asked to hold its writes; supervisor output:\n%s", out.String())
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, still := core.quiet("notes"); !still {
		t.Fatal("the killed supervisor woke the module")
	}

	restarted := &Store{Dir: dir, Quiesce: CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "synthetic-token"}}
	restarted.quiesceGate.firstWait = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		restarted.ResumeModules(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the restarted supervisor never finished waking the module")
	}
	if b, still := core.quiet("notes"); still {
		t.Fatalf("the notes module still holds its writes for %s", b)
	}
	core.mu.Lock()
	resumes := strings.Join(core.resumes, "|")
	core.mu.Unlock()
	want := strings.Repeat("notes@"+backup+"|", 2) + "notes@" + backup
	if resumes != want {
		t.Fatalf("resumes %s, want %s", resumes, want)
	}
	if _, err := os.Stat(restarted.quiesceRecordPath()); !os.IsNotExist(err) {
		t.Fatalf("the quiesce record still names a module: %v", err)
	}
}

// A module the core says didn't wake, inside an answer that went through, is asked
// again, and once it has failed a few times the admins are told, once, while the
// supervisor keeps asking.
func TestAModuleThatDoesntWakeIsMailedOnceAndAskedAgain(t *testing.T) {
	core := &moduleCore{quietFor: map[string]string{}, failResumes: map[string]int{"notes": resumeMailAfter + 2}}
	srv := httptest.NewServer(core)
	defer srv.Close()
	store := testStore(t)
	store.Outbox = OpenOutbox(filepath.Join(t.TempDir(), MailOutboxFile))
	store.quiesceGate.firstWait = time.Millisecond
	store.Quiesce = CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "synthetic-token"}
	if _, asked := store.quiesceModules(context.Background(), "bk1", []string{"notes"}); len(asked) == 0 {
		t.Fatal("the module wasn't asked")
	}
	store.resumeModules(context.Background(), "bk1", []string{"notes"})
	waitFor(t, "the module to wake", func() bool {
		_, still := core.quiet("notes")
		return !still
	})
	waitFor(t, "the record to clear", func() bool {
		_, err := os.Stat(store.quiesceRecordPath())
		return os.IsNotExist(err)
	})
	notices, err := store.Outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Subject, "notes") || !strings.Contains(notices[0].Body, "bk1") {
		t.Fatalf("notices %+v", notices)
	}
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
	ops, rt, id, order := moduleDataOpsRT(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true, nil, nil, func(rt *dataRuntime) {
		rt.databaseOnly = []string{"ledger"}
	})
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if !containsEvent(rt, "hold:docs,ledger") {
		t.Fatalf("events %v", rt.events)
	}
	if got := strings.Join(*order, " "); strings.Index(got, "health") < 0 || strings.Index(got, "resume:ledger") < strings.Index(got, "health") {
		t.Fatalf("the database-only module started before the core was back: %s", got)
	}
	if !rt.resumed["ledger"] || rt.keptStopped["ledger"] || rt.keptStopped["docs"] || !rt.resumed["docs"] {
		t.Fatalf("resumed %v kept %v", rt.resumed, rt.keptStopped)
	}
	if len(rec.ModulesStopped) != 0 || strings.Contains(strings.Join(rec.ModuleData, "\n"), "ledger") {
		t.Fatalf("record %+v", rec)
	}
}

// A database-only module starts again after a restore only when the backup had it
// running at the version installed now; otherwise it stays stopped, and the restore's
// line and notice say why.
func TestRestoreKeepsADatabaseOnlyModuleTheBackupDidntRunStopped(t *testing.T) {
	for name, after := range map[string]func(*dataRuntime){
		"not running then": func(rt *dataRuntime) { rt.databaseOnly = []string{"ledger"} },
		"another version": func(rt *dataRuntime) {
			rt.mu.Lock()
			if rt.versions == nil {
				rt.versions = map[string]string{}
			}
			rt.versions["ledger"] = "2.0.0"
			rt.mu.Unlock()
		},
		// Disabled and enabled again after the backup: same version, new logins.
		"other logins": func(rt *dataRuntime) {
			rt.mu.Lock()
			rt.deployments = map[string]string{"ledger": "logins-ledger-new"}
			rt.mu.Unlock()
		},
		// Deployed before logins were recorded, so the backup can't say.
		"logins not recorded": func(rt *dataRuntime) {},
	} {
		t.Run(name, func(t *testing.T) {
			before := func(rt *dataRuntime) {}
			switch name {
			case "logins not recorded":
				before = func(rt *dataRuntime) {
					rt.databaseOnly = []string{"ledger"}
					rt.deployments = map[string]string{"ledger": ""}
				}
			case "another version", "other logins":
				before = func(rt *dataRuntime) { rt.databaseOnly = []string{"ledger"} }
			}
			ops, rt, id, _ := moduleDataOpsRT(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true, nil, nil, before)
			after(rt)
			rec, err := ops.Restore(context.Background(), id)
			if err != nil || rec.Status != "completed" {
				t.Fatalf("restore %+v %v", rec, err)
			}
			if rt.resumed["ledger"] || !rt.keptStopped["ledger"] {
				t.Fatalf("resumed %v kept %v", rt.resumed, rt.keptStopped)
			}
			if !contains(rec.ModulesStopped, "ledger") || !strings.Contains(strings.Join(rec.ModuleData, "\n"), "ledger: stopped:") {
				t.Fatalf("record %+v", rec)
			}
			if strings.Contains(name, "logins") && !strings.Contains(strings.Join(rec.ModuleData, "\n"), "Use Reconnect") {
				t.Fatalf("the line doesn't say how to reconnect it: %+v", rec.ModuleData)
			}
			notes, _ := ops.Outbox.List()
			found := false
			for _, n := range notes {
				found = found || strings.Contains(n.Body, "ledger: stopped:")
			}
			if !found {
				t.Fatalf("no notice names ledger: %+v", notes)
			}
		})
	}
}

// A database-only module a restore stopped starts again after the restore's file
// import fails and the rollback has put the previous database back, not before.
func TestRestoreStartsADatabaseOnlyModuleAfterItsRollback(t *testing.T) {
	ops, _, id, order := moduleDataOpsRT(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true, nil, func(store *Store) {
		store.FileBytes = func(_ context.Context, w io.Writer) error {
			_, err := w.Write(fileExport(t, syntheticObjects, nil))
			return err
		}
	}, func(rt *dataRuntime) {
		rt.databaseOnly = []string{"ledger"}
	})
	ops.RestoreFiles = func(context.Context, string) error { return errors.New("backend write failed") }
	rec, err := ops.Restore(context.Background(), id)
	if err == nil || rec.Error != "files_rolled_back" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	got := strings.Join(*order, " ")
	first := strings.Index(got, "resume:ledger")
	if first < 0 || first < strings.LastIndex(got, "dump") {
		t.Fatalf("the database-only module started before the rollback put the database back: %s", got)
	}
}

// A restore whose swap failed, and whose putting back failed too, leaves some of the
// module's files moved aside in its state folder. A restore drops that folder, so a
// backup puts them back before it copies the volume, and fails if it can't.
func TestBackupPutsBackFilesAFailedSwapLeftAside(t *testing.T) {
	st := ".togavsu-restore-" + strings.Repeat("ab", moduleStateBytes)
	half := dataTar(t, map[string]string{
		"togavsu-data/new.txt":              "from the stage",
		"togavsu-data/" + st + "/sig":       "sig",
		"togavsu-data/" + st + "/old/a.txt": "the module's file",
	})
	settled := dataTar(t, map[string]string{"togavsu-data/a.txt": "the module's file"})
	t.Run("put back", func(t *testing.T) {
		store := testStore(t)
		rt := &dataRuntime{vols: map[string][]byte{"docs": half}, settledTo: map[string][]byte{"docs": settled}}
		store.ModuleData = rt
		meta, err := store.Create(context.Background(), reasonManual)
		if err != nil {
			t.Fatal(err)
		}
		if !containsEvent(rt, "settle:docs:"+st) {
			t.Fatalf("events %v", rt.events)
		}
		_, names, _ := backupModuleData(t, store, meta.ID)
		if got := strings.Join(names["docs"], ","); strings.Contains(got, st) || !strings.Contains(got, "togavsu-data/a.txt") {
			t.Fatalf("the backup copied %s", got)
		}
	})
	t.Run("can't put back", func(t *testing.T) {
		store := testStore(t)
		store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": half}, settleErr: errors.New("module docs is running")}
		_, err := store.Create(context.Background(), reasonManual)
		if err == nil || !strings.Contains(err.Error(), "moved aside") {
			t.Fatalf("backup err %v", err)
		}
		if list, _ := store.List(); len(list) != 0 {
			t.Fatalf("a backup was published: %+v", list)
		}
	})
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

// hangingOps is a backup setup where the module stuck takes the pause and never
// answers, and the others answer at once.
func hangingOps(t *testing.T) (*Operations, *Store, *fakeQuiesce, *dataRuntime) {
	t.Helper()
	store := testStore(t)
	rt := &dataRuntime{vols: map[string][]byte{
		"docs":   dataTar(t, map[string]string{"togavsu-data/a.txt": "a"}),
		"intake": dataTar(t, map[string]string{"togavsu-data/b.txt": "b"}),
		"stuck":  dataTar(t, map[string]string{"togavsu-data/c.txt": "c"}),
	}}
	store.ModuleData = rt
	q := &fakeQuiesce{rt: rt, hang: map[string]bool{"stuck": true}, fence: map[string]bool{}}
	store.Quiesce = q
	store.Outbox = OpenOutbox(filepath.Join(t.TempDir(), MailOutboxFile))
	ops := &Operations{Store: store, Gate: &Gate{ScheduledWait: 20 * time.Second}, Passphrase: func() (string, error) { return store.Passphrase, nil }}
	return ops, store, q, rt
}

// waitingOn waits until a backup has asked stuck and let the others go back to work.
func waitingOn(t *testing.T, q *fakeQuiesce) {
	t.Helper()
	waitFor(t, "the backup to wait on the module that never answers", func() bool {
		calls := q.callList()
		return slices.Contains(calls, "quiesce:stuck") && slices.Contains(calls, "resume:docs") && slices.Contains(calls, "resume:intake")
	})
}

// countCalls counts the calls named call.
func countCalls(q *fakeQuiesce, call string) int {
	n := 0
	for _, c := range q.callList() {
		if c == call {
			n++
		}
	}
	return n
}

// A module that takes the pause and never answers holds up no other module: while
// the nightly backup waits on it the other modules write, and once the pause limit
// runs out the nightly finishes for every module, that one copied as it was, marked
// not quiet, with one notice to the admins. The next backup asks it again and waits
// the same limit.
func TestAModuleThatNeverAnswersIsCopiedAsItIsOnceTheLimitRunsOut(t *testing.T) {
	ops, store, q, _ := hangingOps(t)
	store.pauseLimit = 300 * time.Millisecond
	type result struct {
		meta BackupMeta
		err  error
	}
	nightly := make(chan result, 1)
	go func() {
		meta, err := ops.CreateBackup(Scheduled(context.Background()), reasonNightly)
		nightly <- result{meta, err}
	}()
	waitingOn(t, q)
	var r result
	select {
	case r = <-nightly:
	case <-time.After(20 * time.Second):
		t.Fatal("the nightly backup still waits on the module past the limit")
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	entries, _, _ := backupModuleData(t, store, r.meta.ID)
	if entries["docs"].NotQuiet != "" || entries["intake"].NotQuiet != "" || !strings.Contains(entries["stuck"].NotQuiet, "didn't finish within 3 minutes") {
		t.Fatalf("nightly entries %+v", entries)
	}
	notices, err := store.Outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Subject, "stuck") || !strings.Contains(notices[0].Body, "not quiet") || strings.Contains(notices[0].Body, "red line") {
		t.Fatalf("notices %+v", notices)
	}
	next, err := ops.CreateBackup(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if n := countCalls(q, "quiesce:stuck"); n != 2 {
		t.Fatalf("the next backup asked the module %d times in all, want 2: %v", n, q.callList())
	}
	entries, _, _ = backupModuleData(t, store, next.ID)
	if entries["docs"].NotQuiet != "" || entries["intake"].NotQuiet != "" || !strings.Contains(entries["stuck"].NotQuiet, "didn't finish within 3 minutes") {
		t.Fatalf("next entries %+v", entries)
	}
}

// Another backup started while one waits on a module that never answers calls the
// wait off at once. Modules already released for the second wave also lack a
// confirmed drain at copy time. The next backup can still drain them under new IDs.
func TestAnotherBackupCallsOffAWaitOnAModule(t *testing.T) {
	ops, store, q, _ := hangingOps(t)
	store.pauseLimit = 2 * time.Second
	type result struct {
		meta BackupMeta
		err  error
	}
	nightly := make(chan result, 1)
	go func() {
		meta, err := ops.CreateBackup(Scheduled(context.Background()), reasonNightly)
		nightly <- result{meta, err}
	}()
	waitingOn(t, q)
	next, err := ops.CreateBackup(context.Background(), reasonManual)
	if err != nil {
		t.Fatalf("the next backup waited behind the module: %v", err)
	}
	r := <-nightly
	if r.err != nil {
		t.Fatal(r.err)
	}
	entries, _, _ := backupModuleData(t, store, r.meta.ID)
	for _, m := range []string{"docs", "intake", "stuck"} {
		if !strings.Contains(entries[m].NotQuiet, "another backup started") {
			t.Fatalf("nightly entry for %s: %+v", m, entries[m])
		}
	}
	entries, _, _ = backupModuleData(t, store, next.ID)
	if entries["docs"].NotQuiet != "" || entries["intake"].NotQuiet != "" || !strings.Contains(entries["stuck"].NotQuiet, "didn't finish within 3 minutes") {
		t.Fatalf("next entries %+v", entries)
	}
	if n := countCalls(q, "quiesce:stuck"); n != 2 {
		t.Fatalf("the module was asked %d times, want 2: %v", n, q.callList())
	}
}

// A restore started while a backup waits on a module that never answers calls the
// wait off at once, and the restore goes ahead.
func TestARestoreCallsOffABackupsWaitOnAModule(t *testing.T) {
	ops, _, id, _ := moduleDataOpsWith(t, map[string][]byte{
		"docs":  dataTar(t, map[string]string{"togavsu-data/a": "a"}),
		"stuck": dataTar(t, map[string]string{"togavsu-data/b": "b"}),
	}, true, nil, nil)
	q := &fakeQuiesce{hang: map[string]bool{"stuck": true}}
	ops.Store.Quiesce = q
	ops.Store.Outbox = ops.Outbox
	nightly := make(chan error, 1)
	go func() {
		_, err := ops.CreateBackup(Scheduled(context.Background()), reasonNightly)
		nightly <- err
	}()
	waitFor(t, "the backup to wait on the module", func() bool {
		calls := q.callList()
		return slices.Contains(calls, "quiesce:stuck") && slices.Contains(calls, "resume:docs")
	})
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if err := <-nightly; err != nil {
		t.Fatal(err)
	}
}

// lockingData is dataRuntime with a real module lifecycle lock, so a module change
// is refused while a backup shares it.
type lockingData struct {
	*dataRuntime
	lk sync.RWMutex
}

func (l *lockingData) ShareModules() func() {
	l.lk.RLock()
	var once sync.Once
	return func() { once.Do(l.lk.RUnlock) }
}

func (l *lockingData) TryChangeModules() (func(), bool) {
	if !l.lk.TryLock() {
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(l.lk.Unlock) }, true
}

// An admin stopping (disabling) a module while a backup waits on it calls the wait
// off: the stop is refused as busy only until the backup, no longer waiting,
// finishes, and the core's next try goes through.
func TestDisablingAModuleCallsOffABackupsWaitOnIt(t *testing.T) {
	ops, rt, _, _ := moduleDataOpsWith(t, map[string][]byte{
		"docs":  dataTar(t, map[string]string{"togavsu-data/a": "a"}),
		"stuck": dataTar(t, map[string]string{"togavsu-data/b": "b"}),
	}, true, nil, nil)
	locked := &lockingData{dataRuntime: rt}
	ops.Runtime = locked
	ops.Store.ModuleData = locked
	q := &fakeQuiesce{hang: map[string]bool{"stuck": true}}
	ops.Store.Quiesce = q
	srv := httptest.NewServer(NewMux("local-token", ops, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	nightly := make(chan error, 1)
	go func() {
		_, err := ops.CreateBackup(Scheduled(context.Background()), reasonNightly)
		nightly <- err
	}()
	waitFor(t, "the backup to wait on the module", func() bool {
		calls := q.callList()
		return slices.Contains(calls, "quiesce:stuck") && slices.Contains(calls, "resume:docs")
	})
	// The core asks again while the supervisor answers busy (whenFree).
	var status int
	waitFor(t, "the stop to go through", func() bool {
		status = leaseCall(t, srv.URL, http.MethodPost, "/v1/modules/stuck/stop", "")
		return status == http.StatusOK
	})
	if err := <-nightly; err != nil {
		t.Fatal(err)
	}
}

// A connected core that never answers the intermediate resume cannot prevent
// completion of the backup, or leave its uncertain copy described as quiet.
func TestIntermediateResumeTimeoutDoesNotHoldBackup(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	resumed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string   `json:"action"`
			Modules []string `json:"modules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", 400)
			return
		}
		state := quiesceQuiet
		if req.Action == resumeAction {
			mu.Lock()
			resumed++
			n := resumed
			mu.Unlock()
			if n == 1 {
				once.Do(func() { close(started) })
				<-r.Context().Done()
				return
			}
			state = "resumed"
		} else if len(req.Modules) == 1 && req.Modules[0] == "slow" {
			select {
			case <-started:
			case <-r.Context().Done():
				return
			}
		}
		var out []QuiesceResult
		for _, m := range req.Modules {
			out = append(out, QuiesceResult{Module: m, State: state})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"modules": out})
	}))
	defer srv.Close()
	store := testStore(t)
	store.pauseLimit = 100 * time.Millisecond
	store.Quiesce = CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "synthetic-token"}
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"}), "slow": dataTar(t, map[string]string{"togavsu-data/b": "b"})}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	meta, err := store.Create(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, _ := backupModuleData(t, store, meta.ID)
	if !strings.Contains(entries["docs"].NotQuiet, "interim resume not confirmed") {
		t.Fatalf("uncertain copy %+v", entries["docs"])
	}
	waitFor(t, "resume retry", func() bool { mu.Lock(); defer mu.Unlock(); return resumed >= 2 })
}

func TestFallbackStartupResumeRetriesFailedModuleAnswer(t *testing.T) {
	store := testStore(t)
	store.quiesceGate.firstWait = time.Millisecond
	if err := os.WriteFile(store.quiesceRecordPath(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := &fakeQuiesce{resumeFailures: 2}
	store.Quiesce = q
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	store.ResumeModules(ctx)
	if got := strings.Join(q.callList(), "|"); got != "resume:|resume:|resume:" {
		t.Fatalf("calls %s", got)
	}
}

// An uninstall has already stopped the container and locked its login before
// requesting its backup. A core record that still says enabled cannot make
// that stopped container answer a network request.
func TestBackupCopiesStoppedModuleWithoutAskingItToQuiesce(t *testing.T) {
	store := testStore(t)
	store.ModuleData = &dataRuntime{
		vols:    map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a.txt": "a"})},
		stopped: map[string]bool{"docs": true},
	}
	q := &fakeQuiesce{fail: map[string]string{"docs": "connection refused"}}
	store.Quiesce = q
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	entries, names, _ := backupModuleData(t, store, meta.ID)
	if len(names["docs"]) == 0 || entries["docs"].NotQuiet != "" || len(q.callList()) != 0 {
		t.Fatalf("stopped module backup: entries=%+v files=%v calls=%v", entries, names, q.callList())
	}
}

// A competing restore during an interim resume cancels both pause waves.
func TestCompetingRestoreCancelsBothPauseWaves(t *testing.T) {
	resumed := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var pauses []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string   `json:"action"`
			Modules []string `json:"modules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", 400)
			return
		}
		m := req.Modules[0]
		if req.Action == quiesceAction {
			mu.Lock()
			pauses = append(pauses, m)
			mu.Unlock()
			if m == "slow" {
				<-r.Context().Done()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"modules": []QuiesceResult{{Module: m, State: quiesceQuiet}}})
			return
		}
		once.Do(func() { close(resumed) })
		<-r.Context().Done()
	}))
	defer srv.Close()
	store := testStore(t)
	store.pauseLimit = 30 * time.Second
	store.Quiesce = CoreQuiesce{Upstream: func() string { return srv.URL }, Token: "synthetic-token"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan map[string]string, 1)
	go func() {
		notQuiet, _ := store.quiesceModules(ctx, "synthetic", []string{"docs", "slow"})
		result <- notQuiet
	}()
	select {
	case <-resumed:
	case <-ctx.Done():
		t.Fatal("first-wave resume never started")
	}
	store.StopPauseWaits("a restore was requested")
	select {
	case notQuiet := <-result:
		if !strings.Contains(notQuiet["slow"], "restore") || !(strings.Contains(notQuiet["docs"], "interim resume not confirmed") || strings.Contains(notQuiet["docs"], "restore")) {
			t.Fatalf("incorrect copy status: %+v", notQuiet)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("restore cancellation did not end the second-wave wait")
	}
	mu.Lock()
	defer mu.Unlock()
	count := 0
	for _, m := range pauses {
		if m == "docs" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("module was paused again after cancellation: %v", pauses)
	}
}

type quiesceFunc func(context.Context, string, string, []string) ([]QuiesceResult, error)

func (f quiesceFunc) Quiesce(ctx context.Context, action, hold string, mods []string) ([]QuiesceResult, error) {
	return f(ctx, action, hold, mods)
}

func TestCopyWaveReleasesRespondersWhileAnotherModuleDrains(t *testing.T) {
	store := testStore(t)
	store.pauseLimit = 30 * time.Second
	firstReleased := make(chan struct{})
	slowCopyStarted := make(chan struct{})
	fastCopyReleased := make(chan struct{})
	finishSlowCopy := make(chan struct{})
	var mu sync.Mutex
	holding := map[string]string{}
	resumed := map[string]bool{}
	store.Quiesce = quiesceFunc(func(ctx context.Context, action, hold string, mods []string) ([]QuiesceResult, error) {
		m := mods[0]
		key := m + "/" + hold
		if action == resumeAction {
			mu.Lock()
			if !resumed[key] {
				switch key {
				case "quick/bk":
					close(firstReleased)
				case "quick/bk:copy":
					close(fastCopyReleased)
				}
			}
			resumed[key] = true
			if holding[m] == hold {
				delete(holding, m)
			}
			mu.Unlock()
			return []QuiesceResult{{Module: m, State: "resumed"}}, nil
		}
		if m == "slow" {
			wait := firstReleased
			if hold == "bk:copy" {
				close(slowCopyStarted)
				wait = finishSlowCopy
			}
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if _, ok := store.quiescedEntries(hold)[m]; !ok {
			t.Errorf("pause sent without durable intent: %s", key)
		}
		mu.Lock()
		defer mu.Unlock()
		if resumed[key] || holding[m] != "" {
			t.Errorf("nonunique or overlapping hold: %s (already holding %s)", key, holding[m])
		}
		holding[m] = hold
		return []QuiesceResult{{Module: m, State: quiesceQuiet}}, nil
	})

	type result struct {
		notQuiet map[string]string
		holds    map[string][]string
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	go func() {
		notQuiet, holds := store.quiesceModules(ctx, "bk", []string{"quick", "slow"})
		done <- result{notQuiet, holds}
	}()
	select {
	case <-slowCopyStarted:
	case <-ctx.Done():
		t.Fatal("second wave never started")
	}
	select {
	case <-fastCopyReleased:
	case <-ctx.Done():
		t.Fatal("quick responder was held throughout the slow second pause")
	}
	mu.Lock()
	if len(holding) != 0 || !resumed["slow/bk"] {
		t.Errorf("modules still holding during second wave: %v", holding)
	}
	mu.Unlock()
	close(finishSlowCopy)
	var r result
	select {
	case r = <-done:
	case <-ctx.Done():
		t.Fatal("copy wave did not finish after its last reply")
	}
	if !strings.Contains(r.notQuiet["quick"], "released") || r.notQuiet["slow"] != "" {
		t.Fatalf("wrong copy status after release: %v", r.notQuiet)
	}
	for hold, mods := range r.holds {
		store.resumeUntilDone(ctx, hold, mods)
	}
	if _, err := os.Stat(store.quiesceRecordPath()); !os.IsNotExist(err) {
		t.Fatalf("resume did not clear the recovery record: %v", err)
	}
}

func TestPauseAndFailedResumeNoticesAreIndependentAcrossRestart(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "new record"
		if legacy {
			name = "legacy mailed flag"
		}
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			store.Outbox = OpenOutbox(filepath.Join(t.TempDir(), MailOutboxFile))
			store.pauseLimit = 10 * time.Millisecond
			q := &fakeQuiesce{hang: map[string]bool{"notes": true}}
			store.Quiesce = q
			if legacy {
				if err := os.WriteFile(store.quiesceRecordPath(), []byte(`[{"backup":"bk","module":"notes","mailed":true}]`), 0o600); err != nil {
					t.Fatal(err)
				}
				store.mailPauseUnanswered(t.Context(), "bk", "notes", "timeout")
			} else {
				notQuiet, _ := store.quiesceModules(t.Context(), "bk", []string{"notes"})
				if !strings.Contains(notQuiet["notes"], "didn't finish") {
					t.Fatalf("missing timeout: %v", notQuiet)
				}
			}
			want := 2
			if legacy {
				want = 1
			}
			for range 2 {
				previous := countCalls(q, "resume:notes")
				restarted := &Store{Dir: store.Dir, Outbox: store.Outbox, Quiesce: store.Quiesce}
				restarted.quiesceGate.firstWait = time.Millisecond
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					restarted.ResumeModules(ctx)
					close(done)
				}()
				waitFor(t, "failed-resume notice recorded", func() bool {
					return countCalls(q, "resume:notes") > previous+resumeMailAfter &&
						restarted.quiescedEntries("bk")["notes"].ResumeMailed
				})
				cancel()
				<-done
			}
			notices, err := store.Outbox.List()
			if err != nil || len(notices) != want || notices[want-1].Subject != "Module paused after a backup: notes" {
				t.Fatalf("notice count or subject: %+v %v", notices, err)
			}
			if !legacy && notices[0].Subject != "Module didn't finish its work for a backup: notes" {
				t.Fatalf("missing timeout notice: %+v", notices)
			}
		})
	}
}
