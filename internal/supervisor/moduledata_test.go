package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// dataRuntime is the restore test runtime plus module data volumes held in memory.
type dataRuntime struct {
	*scriptRuntime
	mu        sync.Mutex
	vols      map[string][]byte
	failOut   map[string]error
	failIn    map[string]error
	exported  []string
	importLog []string
	// events records freezes, thaws and exports in order.
	events []string
	// onImport runs before each import.
	onImport func(module string)
	// failRelease is what the restore's release of held modules returns.
	failRelease error
	// keptStopped is what the release was told to leave down; settled is what it
	// was told to start with any earlier hold cleared.
	keptStopped map[string]bool
	settled     map[string]bool
	// held are the modules an earlier restore left stopped.
	held map[string]bool
	// versions is each module's installed version.
	versions map[string]string
	// deployments is each module's login fingerprint; a module not named has
	// "logins-" and its name, and "" has none.
	deployments map[string]string
	// shared counts holders of the lifecycle lock.
	shared int
	// failList is what listing the module volumes returns.
	failList error
	// databaseOnly are running modules with no data volume.
	databaseOnly []string
	stopped      map[string]bool
	// resumed is what the release was told to start again.
	resumed map[string]bool
	// settledTo is each module's volume once a half-done swap is put back;
	// settleErr fails putting it back.
	settledTo map[string][]byte
	settleErr error
}

func (r *dataRuntime) SettleModuleStates(_ context.Context, module string, states []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "settle:"+module+":"+strings.Join(states, ","))
	if r.settleErr != nil {
		return r.settleErr
	}
	if v, ok := r.settledTo[module]; ok {
		r.vols[module] = v
	}
	return nil
}

func (r *dataRuntime) RunningModules(context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.databaseOnly...)
	for m := range r.vols {
		if !r.stopped[m] && (r.versions == nil || r.versions[m] != "") {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (r *dataRuntime) ShareModules() func() {
	r.mu.Lock()
	r.shared++
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.shared--
			r.mu.Unlock()
		})
	}
}

func (r *dataRuntime) ModuleVersions(_ context.Context, modules []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Every module is version 1.0.0 unless versions says otherwise; "" is a module
	// with no container.
	out := map[string]string{}
	for _, m := range modules {
		v, ok := r.versions[m]
		if !ok {
			v = "1.0.0"
		}
		if v != "" {
			out[m] = v
		}
	}
	return out, nil
}

func (r *dataRuntime) ModuleDeployments(_ context.Context, modules []string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]string{}
	for _, m := range modules {
		if v, ok := r.versions[m]; ok && v == "" {
			continue
		}
		d, ok := r.deployments[m]
		if !ok {
			d = "logins-" + m
		}
		if d != "" {
			out[m] = d
		}
	}
	return out, nil
}

func (r *dataRuntime) FreezeModules(_ context.Context, modules []string) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "freeze:"+strings.Join(modules, ","))
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.events = append(r.events, "thaw")
			r.mu.Unlock()
		})
	}, nil
}

func (r *dataRuntime) HoldModules(_ context.Context, modules []string) (func(context.Context, map[string]HoldOutcome, HoldOutcome) error, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "hold:"+strings.Join(modules, ","))
	if r.scriptRuntime != nil {
		r.add("hold:" + strings.Join(modules, ","))
	}
	decided := map[string]bool{}
	return func(_ context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error {
		fresh := false
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.keptStopped == nil {
			r.keptStopped = map[string]bool{}
		}
		if r.settled == nil {
			r.settled = map[string]bool{}
		}
		if r.resumed == nil {
			r.resumed = map[string]bool{}
		}
		for _, m := range modules {
			out, ok := outcome[m]
			if !ok {
				out = rest
			}
			if decided[m] || out == HoldLeave {
				continue
			}
			decided[m] = true
			fresh = true
			switch out {
			case HoldKeep:
				r.keptStopped[m] = true
			case HoldSettled:
				r.settled[m] = true
			case HoldResume:
				r.resumed[m] = true
				if r.scriptRuntime != nil {
					r.add("resume:" + m)
				}
			}
		}
		if rest != HoldLeave {
			r.events = append(r.events, "release")
			if r.scriptRuntime != nil {
				r.add("release")
			}
			if fresh {
				return r.failRelease
			}
		}
		return nil
	}, nil
}

func (r *dataRuntime) HeldModules(context.Context) (map[string]bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]bool{}
	for m := range r.held {
		out[m] = true
	}
	return out, nil
}

func (r *dataRuntime) ListModuleVolumes(context.Context) ([]ModuleVolume, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failList != nil {
		return nil, r.failList
	}
	var out []ModuleVolume
	for m := range r.vols {
		out = append(out, ModuleVolume{Module: m, Volume: "togavsu_mod_" + m + "_data"})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Module < out[j].Module })
	return out, nil
}

func (r *dataRuntime) ExportModuleVolume(_ context.Context, v ModuleVolume, w io.Writer) error {
	r.mu.Lock()
	raw, err := r.vols[v.Module], r.failOut[v.Module]
	r.exported = append(r.exported, v.Module)
	r.events = append(r.events, "export:"+v.Module)
	r.mu.Unlock()
	if err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}

func (r *dataRuntime) ImportModuleVolume(ctx context.Context, module string, in io.Reader) error {
	if r.onImport != nil {
		r.onImport(module)
	}
	// The steps go to the restore's record as the Docker runtime saves them.
	for _, step := range []string{moduleStepPrepare, moduleStepWrite, moduleStepSwap} {
		if err := moduleProgress(ctx, module, testState, step); err != nil {
			return err
		}
	}
	defer func() { _ = moduleProgress(ctx, module, testState, moduleStepDone) }()
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.failIn[module]; err != nil {
		return err
	}
	if r.scriptRuntime != nil {
		r.add("module-data:" + module)
	}
	r.importLog = append(r.importLog, module)
	r.vols[module] = raw
	return nil
}

func (r *dataRuntime) RemoveModuleVolume(_ context.Context, module string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.vols, module)
	return nil
}

// dataTar is a module data copy as the engine returns it: everything under togavsu-data.
func dataTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/", Mode: 0o700, Uid: 65532, Gid: 65532}); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o600, Size: int64(len(body)), Uid: 65532, Gid: 65532}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func moduleDataOps(t *testing.T, vols map[string][]byte, withData bool) (*Operations, *dataRuntime, string, *[]string) {
	t.Helper()
	return moduleDataOpsHeld(t, vols, withData, nil)
}

// moduleDataOpsHeld is moduleDataOps with held naming the modules an earlier
// restore left stopped when the backup was taken.
func moduleDataOpsHeld(t *testing.T, vols map[string][]byte, withData bool, held map[string]bool) (*Operations, *dataRuntime, string, *[]string) {
	t.Helper()
	return moduleDataOpsWith(t, vols, withData, held, nil)
}

// moduleDataOpsWith is moduleDataOpsHeld with setup run on the store before the
// backup is taken.
func moduleDataOpsWith(t *testing.T, vols map[string][]byte, withData bool, held map[string]bool, setup func(*Store)) (*Operations, *dataRuntime, string, *[]string) {
	t.Helper()
	return moduleDataOpsRT(t, vols, withData, held, setup, nil)
}

// moduleDataOpsRT is moduleDataOpsWith with prep run on the runtime before the
// backup is taken.
func moduleDataOpsRT(t *testing.T, vols map[string][]byte, withData bool, held map[string]bool, setup func(*Store), prep func(*dataRuntime)) (*Operations, *dataRuntime, string, *[]string) {
	t.Helper()
	store := testStore(t)
	if setup != nil {
		setup(store)
	}
	order := &[]string{}
	rt := &dataRuntime{scriptRuntime: &scriptRuntime{order: order, cores: []ContainerInfo{{ID: "core-1", Name: "core", Image: "img"}}}, vols: vols, held: held}
	if prep != nil {
		prep(rt)
	}
	if withData {
		store.ModuleData = rt
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	store.ModuleData = rt
	state := t.TempDir()
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Now:        store.Now,
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyDump:  func(context.Context, io.Reader) error { *order = append(*order, "dump"); return nil },
		Runtime:    rt,
		Journal:    OpenJournal(filepath.Join(state, "restore-journal.jsonl")),
		Ledger:     OpenLedger(filepath.Join(state, "ledger.jsonl")),
		Outbox:     OpenOutbox(filepath.Join(state, "outbox.jsonl")),
	}
	return ops, rt, meta.ID, order
}

func TestValidModuleDataDir(t *testing.T) {
	for p, want := range map[string]bool{
		"/data": true, "/var/lib/module": true, "/srv/app-data_1": true, "/home/app/.cache": true,
		"": false, "/": false, "data": false, "/data/": false, "/data/../etc": false, "/a//b": false,
		"/etc": false, "/etc/app": false, "/run/secrets": false, "/proc/x": false, "/usr/local/data": false,
		"/var/run": false, "/var/run/app": false, "/togavsu-data": false, "/da ta": false, "/data;rm": false,
		"/" + strings.Repeat("a", 200): false,
	} {
		if got := ValidModuleDataDir(p); got != want {
			t.Errorf("ValidModuleDataDir(%q) = %v", p, got)
		}
	}
}

func TestDeploymentRefusesABadDataDir(t *testing.T) {
	dep := ModuleDeployment{Egress: "proxy", Module: "docs", Image: "img", Digest: "sha256:" + strings.Repeat("a", 64), Port: 8080, DataDir: "/etc"}
	if err := dep.Validate("docs"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a data folder over /etc was accepted: %v", err)
	}
	dep.DataDir = "/data"
	if err := dep.Validate("docs"); err != nil {
		t.Fatal(err)
	}
}

// A backup holds each module's data, a restore puts it back after the database and the
// core restart, and a module whose data isn't in the backup keeps what it has.
func TestRestorePutsModuleDataBackWithTheDatabase(t *testing.T) {
	before := dataTar(t, map[string]string{"togavsu-data/note.txt": "kept in the backup", "togavsu-data/.hidden": "dot file"})
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": before}, true)
	// After the backup the module changes its files and another module is installed.
	rt.vols["docs"] = dataTar(t, map[string]string{"togavsu-data/note.txt": "written after the backup"})
	rt.vols["intake"] = dataTar(t, map[string]string{"togavsu-data/draft.txt": "intake files"})
	intake := rt.vols["intake"]

	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	if !bytes.Equal(rt.vols["docs"], before) {
		t.Fatal("docs module files are not the backup's")
	}
	if !bytes.Equal(rt.vols["intake"], intake) {
		t.Fatal("a module the backup has no files for was changed")
	}
	got := strings.Join(*order, ",")
	// The swap commits, then the module files go back, then the core starts.
	if strings.Index(got, "dump") > strings.Index(got, "module-data:docs") || strings.Index(got, "module-data:docs") > strings.LastIndex(got, "restart:core-1") {
		t.Fatalf("module data did not go back between the swap and the core starting: %s", got)
	}
	// The module is down from before the swap until its files are back.
	if h, r := strings.Index(got, "hold:docs"), strings.Index(got, "release"); h < 0 || h > strings.Index(got, "dump") || r < strings.Index(got, "module-data:docs") {
		t.Fatalf("the module ran between the swap and its files going back: %s", got)
	}
	// The module installed after the backup keeps its files and stays stopped: the
	// restored database has no record of it.
	want := []string{"docs: put back from the backup", "intake: kept as it was, and stopped: it was installed after this backup, so the restored database doesn't have it. Install it again to use it."}
	if strings.Join(rec.ModuleData, "|") != strings.Join(want, "|") {
		t.Fatalf("module data lines %q", rec.ModuleData)
	}
	// Only the unmatched module stays stopped; the verified module resumes.
	if !rt.keptStopped["intake"] || rt.keptStopped["docs"] || !rt.resumed["docs"] || strings.Join(rec.ModulesStopped, ",") != "intake" {
		t.Fatalf("kept stopped %v settled %v record %v", rt.keptStopped, rt.settled, rec.ModulesStopped)
	}
	notes, _ := ops.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" || !strings.Contains(notes[len(notes)-1].Body, "These modules stay stopped until you start them: intake.") {
		t.Fatalf("notices %+v", notes)
	}
	// Both modules stop before the safety backup copies them.
	events := strings.Join(rt.events, ",")
	if !strings.Contains(events, "hold:docs,intake,freeze:docs,intake,export:docs,export:intake,thaw,release") {
		t.Fatalf("the safety backup ran with modules still writing: %s", events)
	}
	if rt.shared != 0 {
		t.Fatalf("module lifecycle lock still held %d times", rt.shared)
	}
	// The safety backup taken before the swap holds the files the restore replaced.
	if strings.Count(strings.Join(rt.exported, ","), "docs") != 2 {
		t.Fatalf("the safety backup did not copy module data: %v", rt.exported)
	}
	if item, ok := ops.journalItem(rec.ID); !ok || item.ModuleData != "" {
		t.Fatalf("journal still says module data is pending: %+v", item)
	}
}

// A backup's files go back, but a module whose installed version isn't the one the
// backup was taken with stays stopped, so newer code never runs on older rows and
// files.
func TestRestoreKeepsAModuleOfAnotherVersionStopped(t *testing.T) {
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rt.versions = map[string]string{"docs": "2.0.0"}
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	want := "docs: put back from the backup, and stopped: the backup holds version 1.0.0 and version 2.0.0 is installed. Install version 1.0.0 to run it."
	if strings.Join(rec.ModuleData, "|") != want || !rec.ModuleDataFailed {
		t.Fatalf("lines %q", rec.ModuleData)
	}
	if !rt.keptStopped["docs"] {
		t.Fatalf("kept stopped %v", rt.keptStopped)
	}
}

// An archive from before module data was backed up leaves the module files as they
// are, and keeps the modules stopped like every restore does.
func TestRestoreOfAnOlderArchiveLeavesModuleDataAlone(t *testing.T) {
	now := dataTar(t, map[string]string{"togavsu-data/a.txt": "current"})
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": now}, false)
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if len(rt.importLog) != 0 || !bytes.Equal(rt.vols["docs"], now) {
		t.Fatalf("an archive without module data wrote module data: %v", rt.importLog)
	}
	if strings.Join(rec.ModuleData, "|") != "docs: kept as it was; the backup has no files for it" || !rt.keptStopped["docs"] || strings.Join(rec.ModulesStopped, ",") != "docs" {
		t.Fatalf("lines %q kept %v for an archive without module data", rec.ModuleData, rt.keptStopped)
	}
}

// One module that can't take its files back doesn't undo the restore or stop the
// others; the admin is told which and where the previous files are.
func TestRestoreReportsAModuleWhoseFilesDidNotGoBack(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{
		"docs":   dataTar(t, map[string]string{"togavsu-data/a": "a"}),
		"intake": dataTar(t, map[string]string{"togavsu-data/b": "b"}),
	}, true)
	rt.failIn = map[string]error{"docs": errors.New("volume busy")}
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	lines := strings.Join(rec.ModuleData, "\n")
	if !strings.Contains(lines, "docs: not put back, and stopped: volume busy") || !strings.Contains(lines, "intake: put back from the backup") {
		t.Fatalf("lines %q", rec.ModuleData)
	}
	if !rt.keptStopped["docs"] || rt.keptStopped["intake"] || !rt.resumed["intake"] {
		t.Fatalf("failed docs must stay stopped, matching intake resume: %v %v", rt.keptStopped, rt.resumed)
	}
	notes, _ := ops.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" || !strings.Contains(notes[len(notes)-1].Body, "taken just before this restore") {
		t.Fatalf("notices %+v", notes)
	}
}

// A module copy holding anything outside togavsu-data, or not a tar at all, fails the
// restore before the database is touched.
func unsafeModuleTars(t *testing.T) map[string][]byte {
	t.Helper()
	var evil bytes.Buffer
	tw := tar.NewWriter(&evil)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "etc/passwd", Mode: 0o644, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	return map[string][]byte{"outside the data folder": evil.Bytes(), "not a tar": []byte("not a tar at all, just bytes")}
}

// A copy holding anything outside togavsu-data, or not a tar at all, fails the backup
// and names the module, so no published archive carries it.
func TestBackupRefusesUnsafeModuleData(t *testing.T) {
	for name, raw := range unsafeModuleTars(t) {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": raw}}
			if _, err := store.Create(context.Background(), reasonManual); err == nil || !strings.Contains(err.Error(), "module docs data") {
				t.Fatalf("backup with unsafe module data: %v", err)
			}
		})
	}
}

// A named pipe a module made in its folder is left out of the backup, so the
// archive still restores and the module's files go back.
func TestBackupLeavesOutEntriesARestoreCantWrite(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/", Mode: 0o700})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeFifo, Name: moduleDataRoot + "/pipe", Mode: 0o600})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: moduleDataRoot + "/note.txt", Mode: 0o600, Size: 4})
	_, _ = tw.Write([]byte("kept"))
	_ = tw.Close()
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": raw.Bytes()}, true)
	rt.vols["docs"] = dataTar(t, map[string]string{"togavsu-data/note.txt": "changed"})
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" || strings.Join(rec.ModuleData, "|") != "docs: put back from the backup. The backup left out 1 entry a restore can't write back, so it isn't there: togavsu-data/pipe" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	entries, _, _ := backupModuleData(t, ops.Store, id)
	if strings.Join(entries["docs"].Omitted, ",") != "togavsu-data/pipe" {
		t.Fatalf("the backup didn't record what it left out: %+v", entries["docs"])
	}
	tr := tar.NewReader(bytes.NewReader(rt.vols["docs"]))
	var names []string
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, hdr.Name)
	}
	if strings.Join(names, ",") != "togavsu-data/,togavsu-data/note.txt" {
		t.Fatalf("restored entries %v", names)
	}
}

// An archive whose module copy can't go back (written before the backup-time check)
// still restores the database and the other modules; that module is named, and it
// is held down through the swap and stays stopped after, so it never runs against
// the restored rows with files that don't match them.
func TestRestoreNamesAModuleWhoseCopyCantGoBack(t *testing.T) {
	for name, raw := range unsafeModuleTars(t) {
		t.Run(name, func(t *testing.T) {
			moduleTarFilter = func(r io.Reader, w io.Writer) ([]string, error) { _, err := io.Copy(w, r); return nil, err }
			ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": raw, "intake": dataTar(t, map[string]string{"togavsu-data/b": "b"})}, true)
			moduleTarFilter = filterModuleDataTar
			current := dataTar(t, map[string]string{"togavsu-data/a": "current"})
			rt.vols["docs"] = current
			rec, err := ops.Restore(context.Background(), id)
			if err != nil || rec.Status != "completed" {
				t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
			}
			lines := strings.Join(rec.ModuleData, "\n")
			if !strings.Contains(lines, "docs: not put back, and stopped: the backup's copy can't be written back") || !strings.Contains(lines, "intake: put back from the backup") {
				t.Fatalf("lines %q", rec.ModuleData)
			}
			if !bytes.Equal(rt.vols["docs"], current) {
				t.Fatalf("an unusable copy touched the module's files: %v", *order)
			}
			if s := strings.Join(*order, ","); !strings.Contains(s, "hold:docs") || strings.Index(s, "hold:docs") > strings.Index(s, "dump") {
				t.Fatalf("module not held through the swap: %v", s)
			}
			if !rt.keptStopped["docs"] || rt.keptStopped["intake"] || !rt.resumed["intake"] {
				t.Fatalf("failed docs must stay stopped, matching intake resume: %v %v", rt.keptStopped, rt.resumed)
			}
			notes, _ := ops.Outbox.List()
			if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" {
				t.Fatalf("notices %+v", notes)
			}
		})
	}
}

// A module whose files can't be copied fails the backup and names the module, so no
// backup ever looks complete without them.
func TestBackupFailsWhenAModuleCopyFails(t *testing.T) {
	store := testStore(t)
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": nil}, failOut: map[string]error{"docs": errors.New("engine gone")}}
	if _, err := store.Create(context.Background(), reasonManual); err == nil || !strings.Contains(err.Error(), "module docs data") {
		t.Fatalf("backup %v", err)
	}
	store.ModuleData = &dataRuntime{vols: map[string][]byte{"docs": nil}}
	if _, err := store.Create(context.Background(), reasonManual); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("an empty copy was accepted: %v", err)
	}
}

// A supervisor that restarts after the swap no longer has the spooled module files.
// The restore still finishes on the restored database, and the record says the module
// files weren't put back and how to get them.
func TestRestoreAfterASupervisorRestartSaysModuleFilesWerentPutBack(t *testing.T) {
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	// The supervisor dies during the swap: the spool is gone, and the core doesn't
	// come back before the restart.
	apply := ops.ApplyDump
	ops.ApplyDump = func(ctx context.Context, r io.Reader) error {
		ops.jobsMu.Lock()
		ops.moduleSpool = nil
		ops.jobsMu.Unlock()
		return apply(ctx, r)
	}
	rt.health = errors.New("core not healthy")
	rec, err := ops.Restore(context.Background(), id)
	if err == nil || rec.Status != "running" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	if item, ok := ops.journalItem(rec.ID); !ok || item.ModuleData != filesPending || item.ModuleDataSafety == "" {
		t.Fatalf("journal does not say module data is pending: %+v", item)
	}
	rt.health = nil
	next := &Operations{
		Store: ops.Store, Gate: &Gate{}, Now: ops.Now, Passphrase: ops.Passphrase, ApplyDump: ops.ApplyDump,
		Runtime: rt, Journal: ops.Journal, Ledger: ops.Ledger, Outbox: ops.Outbox,
	}
	if err := next.Recover(context.Background()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	got, ok := next.Job(rec.ID)
	if !ok {
		item, _ := next.journalItem(rec.ID)
		got = item.Record
	}
	if got.Status != "completed" || len(got.ModuleData) != 1 || !strings.Contains(got.ModuleData[0], "supervisor restarted") {
		t.Fatalf("record %+v", got)
	}
	notes, _ := next.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" {
		t.Fatalf("notices %+v", notes)
	}
}

// A backup that lists its modules but holds no module files still journals the
// restore's module decision, so a supervisor that restarts after the swap keeps a
// module installed since the backup stopped instead of starting it on a database
// that predates it.
func TestRestoreOfAListedBackupWithoutModuleFilesJournalsTheModuleDecision(t *testing.T) {
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{}, true)
	rt.vols["intake"] = dataTar(t, map[string]string{"togavsu-data/draft.txt": "installed after the backup"})
	apply := ops.ApplyDump
	ops.ApplyDump = func(ctx context.Context, r io.Reader) error {
		if open, err := ops.Journal.Incomplete(); err != nil || len(open) != 1 || open[0].ModuleData != moduleDataListed {
			t.Errorf("journal before the swap: %+v %v", open, err)
		}
		ops.jobsMu.Lock()
		ops.moduleSpool = nil
		ops.jobsMu.Unlock()
		return apply(ctx, r)
	}
	rt.health = errors.New("core not healthy")
	rec, err := ops.Restore(context.Background(), id)
	if err == nil || rec.Status != "running" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	if item, ok := ops.journalItem(rec.ID); !ok || item.ModuleData != moduleDataListed {
		t.Fatalf("journal does not hold the module decision: %+v", item)
	}
	if hold, err := ops.FileHold(); err != nil || !hold {
		t.Fatalf("core not held while the module decision waits: %v %v", hold, err)
	}
	rt.health = nil
	next := &Operations{
		Store: ops.Store, Gate: &Gate{}, Now: ops.Now, Passphrase: ops.Passphrase, ApplyDump: ops.ApplyDump,
		Runtime: rt, Journal: ops.Journal, Ledger: ops.Ledger, Outbox: ops.Outbox,
	}
	if err := next.Recover(context.Background()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	got, ok := next.Job(rec.ID)
	if !ok {
		item, _ := next.journalItem(rec.ID)
		got = item.Record
	}
	if got.Status != "completed" || len(got.ModuleData) != 1 || !strings.Contains(got.ModuleData[0], "stay stopped") || !got.ModuleDataFailed {
		t.Fatalf("record %+v", got)
	}
	if strings.Contains(strings.Join(*order, ","), "release") {
		t.Fatalf("a module started after the recovery: %v", *order)
	}
}

// A core that doesn't come back after the swap leaves the restore pending; the
// module files still go back, and the modules stay stopped with their restart
// markers until the next recovery, so none runs on the files from before against
// the restored rows or before the restore's files are in.
func TestRestoreWithAnUnhealthyCoreStillPutsModuleFilesBack(t *testing.T) {
	before := dataTar(t, map[string]string{"togavsu-data/a": "from the backup"})
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": before}, true)
	rt.vols["docs"] = dataTar(t, map[string]string{"togavsu-data/a": "written after the backup"})
	rt.health = errors.New("core not healthy")
	rec, err := ops.Restore(context.Background(), id)
	if err == nil || rec.Status != "running" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	if !bytes.Equal(rt.vols["docs"], before) {
		t.Fatal("docs module files are not the backup's")
	}
	got := strings.Join(*order, ",")
	if !strings.Contains(got, "module-data:docs") || !rt.keptStopped["docs"] || len(rt.settled) != 0 {
		t.Fatalf("module not written, or not kept stopped: %s", got)
	}
	if item, ok := ops.journalItem(rec.ID); !ok || item.ModuleData != "" || strings.Join(item.Record.ModuleData, "|") != "docs: put back from the backup" {
		t.Fatalf("journal %+v", item)
	}
}

func TestBackupHoldsModulesStillFromTheDumpUntilTheirCopy(t *testing.T) {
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
	if _, err := store.Create(context.Background(), reasonManual); err != nil {
		t.Fatal(err)
	}
	want := "freeze:docs,intake|dump|export:docs|export:intake|thaw"
	if got := strings.Join(rt.events, "|"); got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
}

func TestRestoreHoldsTheCoreUntilModuleFilesAreBack(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/n.txt": "n"})}, true)
	var held []bool
	rt.onImport = func(string) {
		hold, err := ops.FileHold()
		if err != nil {
			t.Error(err)
		}
		held = append(held, hold)
	}
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if len(held) != 1 || !held[0] {
		t.Fatalf("core not held while module files went back: %v", held)
	}
	if hold, err := ops.FileHold(); err != nil || hold {
		t.Fatalf("core still held after the restore: %v %v", hold, err)
	}
}

func TestRestoreReportsModulesNotMarkedStopped(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rt.failRelease = errors.New("mark module docs stopped: no such image")
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if strings.Count(strings.Join(rec.ModuleData, "\n"), "not marked stopped after the restore, though they stay stopped: mark module docs") != 1 {
		t.Fatalf("lines %q", rec.ModuleData)
	}
	notes, _ := ops.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore needs attention: module files" {
		t.Fatalf("notices %+v", notes)
	}
}

func TestFailedRestoreStartsHeldModulesAgain(t *testing.T) {
	ops, rt, id, order := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	ops.ApplyDump = func(context.Context, io.Reader) error { return errors.New("database refused the dump") }
	if _, err := ops.Restore(context.Background(), id); err == nil {
		t.Fatal("restore succeeded")
	}
	got := strings.Join(*order, ",")
	if !strings.Contains(got, "hold:docs") || !strings.Contains(got, "release") {
		t.Fatalf("held module not started again after a failed restore: %s", got)
	}
	if len(rt.importLog) != 0 {
		t.Fatalf("module files written after a failed restore: %v", rt.importLog)
	}
}

// With a dump snapshot, the modules run again before pg_dump starts, so a paused
// module holding a lock can't stall it, and the dump still reads from the moment
// the modules were held.
func TestBackupTakesTheDumpSnapshotWhileModulesAreStill(t *testing.T) {
	store := testStore(t)
	rt := &dataRuntime{vols: map[string][]byte{
		"docs":   dataTar(t, map[string]string{"togavsu-data/a.txt": "a"}),
		"intake": dataTar(t, map[string]string{"togavsu-data/b.txt": "b"}),
	}}
	note := func(e string) {
		rt.mu.Lock()
		rt.events = append(rt.events, e)
		rt.mu.Unlock()
	}
	dump := store.Dump
	store.Dump = func(context.Context, io.Writer) error {
		t.Error("the dump ran without its snapshot")
		return nil
	}
	store.DumpSnapshot = func(_ context.Context, freeze func() error) (func(context.Context, io.Writer) error, func(), error) {
		note("fence")
		if err := freeze(); err != nil {
			return nil, nil, err
		}
		note("snapshot")
		return func(ctx context.Context, w io.Writer) error {
			note("dump")
			rt.mu.Lock()
			shared := rt.shared
			rt.mu.Unlock()
			if shared == 0 {
				t.Error("module lifecycle lock released before the snapshot dump")
			}
			return dump(ctx, w)
		}, func() { note("end") }, nil
	}
	store.ModuleData = rt
	if _, err := store.Create(context.Background(), reasonManual); err != nil {
		t.Fatal(err)
	}
	want := "fence|freeze:docs,intake|snapshot|export:docs|export:intake|thaw|dump|end"
	if got := strings.Join(rt.events, "|"); got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
}

func TestBackupWithoutVolumesStillTakesTheDumpSnapshot(t *testing.T) {
	for _, reason := range []string{reasonManual, reasonNightly, reasonPreUpdate, reasonSafety} {
		t.Run(reason, func(t *testing.T) {
			store := testStore(t)
			dump := store.Dump
			store.Dump = nil
			store.DumpSnapshot = func(_ context.Context, freeze func() error) (func(context.Context, io.Writer) error, func(), error) {
				return dump, func() {}, freeze()
			}
			store.ModuleData = &dataRuntime{vols: map[string][]byte{}}
			if _, err := store.Create(context.Background(), reason); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// openRestoreWithModuleSpool sets up a restore left open after the swap step, with
// the docs module held and its backup copy spooled.
func openRestoreWithModuleSpool(t *testing.T, committed bool) (*Operations, *dataRuntime, RestoreRecord, []byte, *[]string) {
	t.Helper()
	ops, rt, _, order := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "before the restore"})}, true)
	backup := dataTar(t, map[string]string{"togavsu-data/a": "from the backup"})
	src := filepath.Join(t.TempDir(), "docs.tar")
	if err := os.WriteFile(src, backup, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := RestoreRecord{ID: "restore-open", BackupID: "backup", Status: "running", Started: time.Now().UTC()}
	rec, err := ops.persist(rec, phaseSwapIntended, func(cur *journalRecord) {
		cur.Database = &databaseIntent{Configured: "origdb", Fresh: "freshdb", Replaced: "origdb_replaced_abcd", SwapIntended: true, SwapCommitted: committed}
		cur.ModuleData = filesPending
		cur.ModuleDataSafety = "safety-backup"
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.holdModules(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := ops.keepModuleData(rec.ID, RestorePayload{ModuleData: []RestoredModuleData{{Module: "docs", Path: src}}}, "safety-backup"); err != nil {
		t.Fatal(err)
	}
	rec.Recovery = "catalog_unobserved"
	return ops, rt, rec, backup, order
}

// A restore left open after the journal recorded the swap's commit writes the
// module volumes: the restored database is live.
func TestOpenRestoreAfterACommittedSwapPutsModuleFilesBack(t *testing.T) {
	ops, rt, rec, backup, order := openRestoreWithModuleSpool(t, true)
	got := ops.settleModuleData(rec.ID, rec)
	if !bytes.Equal(rt.vols["docs"], backup) {
		t.Fatal("docs module files are not the backup's")
	}
	if s := strings.Join(*order, ","); !strings.Contains(s, "hold:docs,module-data:docs") || !rt.keptStopped["docs"] {
		t.Fatalf("order %s kept %v", s, rt.keptStopped)
	}
	if strings.Join(got.ModuleData, "|") != "docs: put back from the backup" || got.Status != "running" {
		t.Fatalf("record %+v", got)
	}
}

// A restore left open before the swap was confirmed keeps the modules stopped, as
// the core is, and the next start says why their files weren't put back.
func TestOpenRestoreBeforeAConfirmedSwapKeepsModulesStopped(t *testing.T) {
	ops, rt, rec, backup, order := openRestoreWithModuleSpool(t, false)
	ops.settleModuleData(rec.ID, rec)
	if bytes.Equal(rt.vols["docs"], backup) {
		t.Fatal("module files written before the swap was confirmed")
	}
	if s := strings.Join(*order, ","); strings.Contains(s, "release") {
		t.Fatalf("module started on its old files: %s", s)
	}
	if item, ok := ops.journalItem(rec.ID); !ok || item.ModuleData != moduleDataUnconfirmed {
		t.Fatalf("journal %+v", item)
	}
	if hold, err := ops.FileHold(); err != nil || hold {
		t.Fatalf("core held for module data that can't come back: %v %v", hold, err)
	}
	next := ops.importModuleData(rec)
	if len(next.ModuleData) != 1 || !strings.Contains(next.ModuleData[0], "couldn't confirm the database swap") {
		t.Fatalf("lines %q", next.ModuleData)
	}
}

func TestModuleDataTarRequiresOneDirectoryRoot(t *testing.T) {
	dir := tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/"}
	file := tar.Header{Typeflag: tar.TypeReg, Name: moduleDataRoot + "/payload"}
	for _, tc := range []struct {
		name    string
		entries []tar.Header
		want    error
	}{
		{"directory only", []tar.Header{dir}, nil},
		{"missing", []tar.Header{file}, ErrArchive},
		{"duplicate", []tar.Header{dir, dir}, ErrUnsafePath},
		{"symlink", []tar.Header{{Typeflag: tar.TypeSymlink, Name: moduleDataRoot, Linkname: "elsewhere"}, file}, ErrUnsafePath},
		{"file", []tar.Header{{Typeflag: tar.TypeReg, Name: moduleDataRoot}}, ErrUnsafePath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			for _, entry := range tc.entries {
				if err := tw.WriteHeader(&entry); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			name := filepath.Join(t.TempDir(), "data.tar")
			if err := os.WriteFile(name, b.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := checkModuleDataTar(name); !errors.Is(err, tc.want) {
				t.Fatalf("archive check = %v, want %v", err, tc.want)
			}
		})
	}
}

// Symlinks below the data root are kept. Hard links to anything other than an
// earlier file and entries written through a symlink are refused at restore time.
func TestModuleDataTarLinks(t *testing.T) {
	type entry struct {
		flag         byte
		name, target string
	}
	build := func(es ...entry) []byte {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/", Mode: 0o700})
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: moduleDataRoot + "/a.txt", Mode: 0o600, Size: 1})
		_, _ = tw.Write([]byte("a"))
		for _, e := range es {
			_ = tw.WriteHeader(&tar.Header{Typeflag: e.flag, Name: moduleDataRoot + "/" + e.name, Linkname: e.target, Mode: 0o600})
		}
		_ = tw.Close()
		return b.Bytes()
	}
	check := func(raw []byte) error {
		f := filepath.Join(t.TempDir(), "data.tar")
		if err := os.WriteFile(f, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return checkModuleDataTar(f)
	}
	// A symlink is kept as a symlink wherever it points, absolute or out of the
	// folder: the restore writes the link itself and never writes through it.
	good := build(entry{tar.TypeSymlink, "link", "a.txt"}, entry{tar.TypeLink, "hard", moduleDataRoot + "/a.txt"},
		entry{tar.TypeSymlink, "sub/up", "../a.txt"}, entry{tar.TypeSymlink, "abs", "/var/lib/module/a.txt"},
		entry{tar.TypeSymlink, "out", "../../etc/passwd"})
	var out bytes.Buffer
	if skipped, err := filterModuleDataTar(bytes.NewReader(good), &out); err != nil || len(skipped) != 0 {
		t.Fatalf("links: skipped %v, %v", skipped, err)
	}
	if err := check(out.Bytes()); err != nil {
		t.Fatalf("links refused at restore: %v", err)
	}
	kept := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(out.Bytes()))
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if hdr.Typeflag == tar.TypeSymlink {
			kept[hdr.Name] = hdr.Linkname
		}
	}
	if kept[moduleDataRoot+"/abs"] != "/var/lib/module/a.txt" || kept[moduleDataRoot+"/out"] != "../../etc/passwd" {
		t.Fatalf("symlinks not kept as symlinks: %v", kept)
	}
	bad := map[string]entry{
		"hard link outside":    {tar.TypeLink, "hard", "etc/passwd"},
		"hard link to nothing": {tar.TypeLink, "hard", moduleDataRoot + "/missing"},
	}
	for name, e := range bad {
		t.Run(name, func(t *testing.T) {
			raw := build(e)
			var out bytes.Buffer
			skipped, err := filterModuleDataTar(bytes.NewReader(raw), &out)
			if err != nil || len(skipped) != 1 {
				t.Fatalf("backup kept it: skipped %v, %v", skipped, err)
			}
			if err := check(raw); !errors.Is(err, ErrUnsafePath) {
				t.Fatalf("restore accepted it: %v", err)
			}
		})
	}
	t.Run("written through a link", func(t *testing.T) {
		raw := build(entry{tar.TypeSymlink, "dir", "."}, entry{tar.TypeReg, "dir/x", ""})
		var out bytes.Buffer
		skipped, err := filterModuleDataTar(bytes.NewReader(raw), &out)
		if err != nil || len(skipped) != 1 || skipped[0] != moduleDataRoot+"/dir/x" {
			t.Fatalf("backup kept it: skipped %v, %v", skipped, err)
		}
		if err := check(raw); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("restore accepted it: %v", err)
		}
	})
}

// A module held stopped when the backup was taken (its files and records didn't
// match) comes back stopped, named in the record, rather than started on them.
func TestRestoreKeepsAModuleHeldAtBackupStopped(t *testing.T) {
	ops, rt, id, _ := moduleDataOpsHeld(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true, map[string]bool{"docs": true})
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if !rt.keptStopped["docs"] || rt.settled["docs"] {
		t.Fatalf("kept %v settled %v", rt.keptStopped, rt.settled)
	}
	if strings.Join(rec.ModulesStopped, ",") != "docs" || !strings.Contains(strings.Join(rec.ModuleData, "\n"), "docs: put back from the backup, and stopped: it was stopped when this backup was taken") {
		t.Fatalf("record %+v", rec)
	}
}

// A module an earlier restore left stopped stays stopped after a later restore puts
// its files back, like every module a restore stops, until an admin starts it.
func TestRestoreKeepsAnEarlierHoldOnModulesItPutsBack(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rt.held = map[string]bool{"docs": true}
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if rt.settled["docs"] || !rt.keptStopped["docs"] || strings.Join(rec.ModulesStopped, ",") != "docs" {
		t.Fatalf("kept %v settled %v record %+v", rt.keptStopped, rt.settled, rec)
	}
	notes, _ := ops.Outbox.List()
	if len(notes) == 0 || notes[len(notes)-1].Subject != "Restore finished: start these modules" || !strings.Contains(notes[len(notes)-1].Body, "These modules stay stopped until you start them: docs.") || !strings.Contains(notes[len(notes)-1].Body, "docs: put back from the backup") {
		t.Fatalf("notices %+v", notes)
	}
}

// A restore saves each module's import step to its record on disk, and a finished
// import leaves nothing for the next start to settle.
func TestRestoreSavesEachModuleStepToItsRecord(t *testing.T) {
	ops, _, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	item, ok := ops.journalItem(rec.ID)
	if !ok {
		t.Fatal("no record")
	}
	if s := item.ModuleSteps["docs"]; s.Step != moduleStepDone || s.State != testState {
		t.Fatalf("step %+v", s)
	}
	if open, err := ops.Journal.OpenModuleSteps(); err != nil || len(open) != 0 {
		t.Fatalf("open steps %v %v", open, err)
	}
}

// The hold a restore leaves waiting for its file import keeps every module stopped
// when it ends, and ends once.
func TestModulesAfterFilesStayStopped(t *testing.T) {
	type call struct {
		outcome map[string]HoldOutcome
		rest    HoldOutcome
	}
	ops := &Operations{}
	var got []call
	unshared := 0
	k := keptModuleData{
		release: func(_ context.Context, outcome map[string]HoldOutcome, rest HoldOutcome) error {
			got = append(got, call{outcome, rest})
			return nil
		},
		unshare: func() { unshared++ },
	}
	ops.waitForFiles("r1", k)
	ops.releaseModulesAfterFiles(RestoreRecord{ID: "r1"})
	if len(got) != 1 || unshared != 1 || len(got[0].outcome) != 0 || got[0].rest != HoldKeep {
		t.Fatalf("calls %v unshared %d", got, unshared)
	}
	// A second call, as from a deferred leave, decides nothing more.
	ops.releaseModulesAfterFiles(RestoreRecord{ID: "r1"})
	ops.leaveModulesWaiting("r1")
	if len(got) != 1 || unshared != 1 {
		t.Fatalf("decided twice")
	}
}

// The next start keeps a module stopped when the restore named on its marker put
// the backup's database in place or isn't settled, and starts it when that restore
// ended without its swap.
func TestRestoreTouchedModulesFollowsTheJournal(t *testing.T) {
	ops := &Operations{Journal: OpenJournal(filepath.Join(t.TempDir(), "journal.jsonl"))}
	put := func(id, status string, db *databaseIntent) {
		t.Helper()
		if err := ops.Journal.Put(journalRecord{Record: RestoreRecord{ID: id, Status: status}, Phase: phaseRunning, Database: db}); err != nil {
			t.Fatal(err)
		}
	}
	put("committed", "completed", &databaseIntent{SwapCommitted: true})
	put("rolled-back-files", "failed", &databaseIntent{SwapCommitted: true})
	put("before-swap", "failed", &databaseIntent{SwapIntended: true})
	put("swap-undone", "failed", &databaseIntent{SwapRolledBack: true})
	put("open", "running", &databaseIntent{SwapIntended: true})
	for id, want := range map[string]bool{"committed": true, "rolled-back-files": true, "before-swap": false, "swap-undone": false, "open": true, "unknown": true} {
		if got := ops.restoreTouchedModules(id); got != want {
			t.Fatalf("%s: %v, want %v", id, got, want)
		}
	}
}

// A restore that creates a module's data volume and then can't write the core's
// files rolls back to the safety backup, which was taken before that volume
// existed, so the rollback removes it and a later install starts from nothing.
func TestFilesRollbackRemovesAVolumeTheRestoreCreated(t *testing.T) {
	filesRollbackRemovesCreatedVolume(t, false)
}

// When the restore can't list the volumes it records every module it writes,
// and the rollback still removes only the one its safety backup has no copy of.
func TestFilesRollbackRemovesACreatedVolumeWhenListingFailed(t *testing.T) {
	filesRollbackRemovesCreatedVolume(t, true)
}

func filesRollbackRemovesCreatedVolume(t *testing.T, listFails bool) {
	store := testStore(t)
	store.FileBytes = func(_ context.Context, w io.Writer) error {
		_, err := w.Write(fileExport(t, syntheticObjects, nil))
		return err
	}
	order := &[]string{}
	docs := dataTar(t, map[string]string{"togavsu-data/a": "docs"})
	intake := dataTar(t, map[string]string{"togavsu-data/draft.txt": "from the backup"})
	rt := &dataRuntime{scriptRuntime: &scriptRuntime{order: order, cores: []ContainerInfo{{ID: "core-1", Name: "core", Image: "img"}}},
		vols: map[string][]byte{"docs": docs, "intake": intake}}
	store.ModuleData = rt
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	// After the backup intake is uninstalled with its files deleted.
	delete(rt.vols, "intake")
	state := t.TempDir()
	ops := &Operations{
		Store: store, Gate: &Gate{}, Now: store.Now,
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyDump: func(context.Context, io.Reader) error {
			*order = append(*order, "dump")
			// Only the first restore's listing fails; the rollback lists again.
			if listFails && len(rt.importLog) == 0 {
				rt.mu.Lock()
				rt.failList = errors.New("docker listing failed")
				rt.mu.Unlock()
			}
			return nil
		},
		RestoreFiles: func(context.Context, string) error { return errors.New("backend write failed") },
		Runtime:      rt,
		Journal:      OpenJournal(filepath.Join(state, "restore-journal.jsonl")),
		Ledger:       OpenLedger(filepath.Join(state, "ledger.jsonl")),
		Outbox:       OpenOutbox(filepath.Join(state, "outbox.jsonl")),
	}
	rt.onImport = func(string) {
		rt.mu.Lock()
		rt.failList = nil
		rt.mu.Unlock()
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err == nil || rec.Status != "failed" || rec.Error != "files_rolled_back" {
		t.Fatalf("restore %+v %v (order %v)", rec, err, *order)
	}
	if strings.Count(strings.Join(rt.importLog, ","), "intake") != 1 {
		t.Fatalf("the restore didn't write intake's files: %v", rt.importLog)
	}
	if _, left := rt.vols["intake"]; left {
		t.Fatal("the rollback left the volume the failed restore created")
	}
	if !bytes.Equal(rt.vols["docs"], docs) {
		t.Fatal("the rollback changed a volume the safety backup holds")
	}
	wantAdded := "intake"
	if listFails {
		wantAdded = "docs,intake"
	}
	if item, ok := ops.journalItem(rec.ID); !ok || strings.Join(item.ModuleVolumesAdded, ",") != wantAdded {
		t.Fatalf("the restore's record doesn't name the volume it created: %+v", item)
	}
	notes, _ := ops.Outbox.List()
	found := false
	for _, n := range notes {
		if strings.Contains(n.Body, "intake: files the undone restore added are removed; this backup has none for it") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no notice names the removed volume: %+v", notes)
	}
}

// symlinkVolume is a module folder holding an absolute symlink, a file and a named
// pipe, the one entry kind a restore can't write back.
func symlinkVolume(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/", Mode: 0o700})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: moduleDataRoot + "/a.txt", Mode: 0o600, Size: 1})
	_, _ = tw.Write([]byte("a"))
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: moduleDataRoot + "/current", Linkname: "/var/lib/module/a.txt", Mode: 0o777})
	_ = tw.Close()
	return raw.Bytes()
}

// An absolute symlink inside a module's folder is backed up as a symlink and
// counts toward a whole copy. A copy that left entries out, one taken while the
// module was still working, and one older than a restore that replaced the module's
// files are never used to clear the module's data on uninstall.
func TestOnlyAWholeQuietCopyClearsAModulesData(t *testing.T) {
	ctx := context.Background()
	var piped bytes.Buffer
	tw := tar.NewWriter(&piped)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: moduleDataRoot + "/", Mode: 0o700})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: moduleDataRoot + "/abs", Linkname: "/etc/hostname", Mode: 0o777})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeFifo, Name: moduleDataRoot + "/pipe", Mode: 0o600})
	_ = tw.Close()
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": symlinkVolume(t), "intake": piped.Bytes()}, true)
	_, names, _ := backupModuleData(t, ops.Store, id)
	if !slices.Contains(names["docs"], moduleDataRoot+"/current") || !slices.Contains(names["intake"], moduleDataRoot+"/abs") {
		t.Fatalf("the backup didn't keep the symlinks: %v", names)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", id); err != nil {
		t.Fatalf("a whole copy with an absolute symlink was refused: %v", err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "intake", id); !errors.Is(err, ErrNoModuleCopy) || !strings.Contains(err.Error(), "left out 1 of module intake's entries: togavsu-data/pipe") {
		t.Fatalf("a copy that left an entry out counted: %v", err)
	}

	// A copy taken while the module was still working doesn't count.
	ops.Store.Quiesce = &fakeQuiesce{fail: map[string]string{"docs": "module answered 503 Service Unavailable"}}
	busy, err := ops.Store.Create(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", busy.ID); !errors.Is(err, ErrNoModuleCopy) || !strings.Contains(err.Error(), "while it was still working") {
		t.Fatalf("a not-quiet copy counted: %v", err)
	}
	ops.Store.Quiesce = nil

	// After a restore puts back another backup's module files, a backup from before
	// it doesn't count; restoring that backup again, or a new backup, does.
	ops.ApplyDump = func(ctx context.Context, _ io.Reader) error {
		return recordSwapCommitted(ctx, "origdb", "freshdb", "replaceddb")
	}
	var tick sync.Mutex
	clock := time.Now()
	ops.Now = func() time.Time {
		tick.Lock()
		defer tick.Unlock()
		clock = clock.Add(time.Minute)
		return clock
	}
	ops.Store.Now = ops.Now
	if rec, err := ops.Restore(ctx, busy.ID); err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", id); !errors.Is(err, ErrNoModuleCopy) || !strings.Contains(err.Error(), "take a new backup first") {
		t.Fatalf("a backup older than the restore counted: %v", err)
	}
	if rec, err := ops.Restore(ctx, id); err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", id); err != nil {
		t.Fatalf("the backup the latest restore put back was refused: %v", err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", busy.ID); !errors.Is(err, ErrNoModuleCopy) {
		t.Fatalf("a backup another restore replaced counted: %v", err)
	}
	fresh, err := ops.Store.Create(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", fresh.ID); err != nil {
		t.Fatalf("a backup taken after the restore was refused: %v", err)
	}
}

// A module set up again with new logins after the backup (disabled and enabled)
// gets its files back, and its line says how to reconnect it, since the restored
// records name its old logins.
func TestRestoreSaysHowToReconnectAModuleWithNewLogins(t *testing.T) {
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "a"})}, true)
	rt.mu.Lock()
	rt.deployments = map[string]string{"docs": "logins-docs-new"}
	rt.mu.Unlock()
	rec, err := ops.Restore(context.Background(), id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if got := strings.Join(rec.ModuleData, "\n"); !strings.Contains(got, "docs: put back from the backup. It may not connect as it is: it was set up again with new logins") {
		t.Fatalf("line %q", got)
	}
}

// A restore can swap the database while failing to import just one volume.
// The archive's ID alone never authorizes deleting that volume.
func TestFailedReplayOfSameBackupDoesNotAuthorizeModuleDeletion(t *testing.T) {
	ctx := context.Background()
	ops, rt, id, _ := moduleDataOps(t, map[string][]byte{"docs": dataTar(t, map[string]string{"togavsu-data/a": "old"}), "intake": dataTar(t, map[string]string{"togavsu-data/b": "old"})}, true)
	ops.ApplyDump = func(ctx context.Context, _ io.Reader) error {
		return recordSwapCommitted(ctx, "origdb", "freshdb", "replaceddb")
	}
	rt.vols["docs"] = dataTar(t, map[string]string{"togavsu-data/a": "new unsaved files"})
	rt.failIn = map[string]error{"docs": errors.New("volume busy")}
	rec, err := ops.Restore(ctx, id)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "docs", id); !errors.Is(err, ErrNoModuleCopy) {
		t.Fatalf("failed replay authorized deletion: %v", err)
	}
	if err := ops.backupCoversModuleData(ctx, rt, "intake", id); err != nil {
		t.Fatalf("verified specific volume was refused: %v", err)
	}
}
