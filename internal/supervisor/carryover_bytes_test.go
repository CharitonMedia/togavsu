package supervisor

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeObjects is the core's storage as the carry-over checks see it: object id to the
// bytes stored for it.
type fakeObjects struct {
	mu        sync.Mutex
	stored    map[string][]byte
	noStorage map[string]bool
	down      error
	seen      []CarryObject
	fulls     []bool
	puts      []string
	order     *[]string
}

func carrySum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (f *fakeObjects) CheckCarryObjects(_ context.Context, objs []CarryObject, full bool) ([]CarryObjectState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.order != nil {
		*f.order = append(*f.order, "bytes-check")
	}
	f.fulls = append(f.fulls, full)
	f.seen = append(f.seen, objs...)
	if f.down != nil {
		return nil, f.down
	}
	out := make([]CarryObjectState, len(objs))
	for i, o := range objs {
		out[i] = CarryObjectState{ObjectID: o.ObjectID, State: carryObjectOK}
		b, ok := f.stored[o.ObjectID]
		switch {
		case f.noStorage[o.ObjectID]:
			out[i].State = carryObjectNoStorage
		case !ok:
			out[i].State = carryObjectMissing
		case int64(len(b)) != o.Size || (full && carrySum(b) != o.SHA256):
			out[i].State = carryObjectDamaged
		}
	}
	return out, nil
}

func (f *fakeObjects) PutCarryObject(_ context.Context, o CarryObject, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.order != nil {
		*f.order = append(*f.order, "bytes-put:"+o.ObjectID)
	}
	if int64(len(b)) != o.Size || carrySum(b) != o.SHA256 {
		return errors.New("not the object's bytes")
	}
	f.stored[o.ObjectID] = b
	f.puts = append(f.puts, o.ObjectID)
	return nil
}

var (
	carryBytesVersionCols = []string{"id", "file_id", "storage_backend_id", "storage_key", "size_bytes", "sha256"}
	carryBytesContent     = []byte("the brief staff saved after the backup")
)

// carryBytesFixture adds a version saved after the backup with its location row, which
// moved its bytes to storage b2 unsealed.
func carryBytesFixture(set *CarrySet, db *fakeCarryDB) {
	added := func(key, table string, cols, saved []string) CarryItem {
		return CarryItem{Key: key, Table: table, RecordID: saved[0], MatterID: "m1", Op: CarryAdded,
			KeyColumns: []string{cols[0]}, SavedColumns: cols, Saved: saved}
	}
	size := strconv.Itoa(len(carryBytesContent))
	set.Items = append(set.Items,
		added("version", "core.file_versions", carryBytesVersionCols, []string{"v9", "f1", "b1", "v9", size, carrySum(carryBytesContent)}),
		added("loc", carryLocationTable, carryCompLocCols, []string{"v9", "version", "b2", "v9", "0"}),
	)
	db.schema["core.file_versions"] = CarryLiveTable{Columns: carryBytesVersionCols, Key: []string{"id"}}
	db.schema[carryLocationTable] = CarryLiveTable{Columns: carryCompLocCols, Key: []string{"object_id"}}
}

func carryBytesSetup(t *testing.T, stored map[string][]byte) (*Carryover, *fakeCarryDB, *fakeObjects, *[]string) {
	t.Helper()
	c, db, _, order := testCarryoverWith(t, carryBytesFixture)
	objs := &fakeObjects{stored: stored, noStorage: map[string]bool{}, order: order}
	c.Objects = objs
	// The restore kept the field key, so pass 1's key check lets the version through.
	key := bytes.Repeat([]byte{7}, 32)
	c.FieldKey = func(context.Context) ([]byte, error) { return key, nil }
	c.SafetyFieldKey = func(context.Context, string) ([]byte, error) { return key, nil }
	return c, db, objs, order
}

// carryExportStore is a backup store with one backup whose file export holds objects.
func carryExportStore(t *testing.T, objects map[string][]byte) *Store {
	t.Helper()
	store := testStore(t)
	addCarryExport(t, store, objects)
	return store
}

func addCarryExport(t *testing.T, store *Store, objects map[string][]byte) BackupMeta {
	t.Helper()
	store.FileBytes = func(_ context.Context, w io.Writer) error {
		tw := tar.NewWriter(w)
		var list []exportObject
		var ids []string
		for id, b := range objects {
			list = append(list, exportObject{ObjectID: id, Size: int64(len(b)), SHA256: carrySum(b)})
			ids = append(ids, id)
		}
		slices.Sort(ids)
		raw, _ := json.Marshal(list)
		put := func(name string, b []byte) {
			if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(b)), Mode: 0o600, Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(b); err != nil {
				t.Fatal(err)
			}
		}
		put(fileManifestName, raw)
		for _, id := range ids {
			put("objects/"+id, objects[id])
		}
		return tw.Close()
	}
	meta, err := store.Create(t.Context(), reasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// The bytes are where the row says: the list checks their size, the bring-back reads
// them whole before the cores stop, and the location the version comes back with is the
// one checked.
func TestCarryBytesInStorageCheckedBeforeTheWrite(t *testing.T) {
	c, db, objs, order := carryBytesSetup(t, map[string][]byte{"v9": carryBytesContent})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.Reason != "" {
		t.Fatalf("%+v", v)
	}
	if !reflect.DeepEqual(objs.fulls, []bool{false}) {
		t.Fatalf("checks %v", objs.fulls)
	}
	want := CarryObject{ObjectID: "v9", Kind: "version", BackendID: "b1", Key: "v9", Size: int64(len(carryBytesContent)),
		SHA256: carrySum(carryBytesContent), Location: &CarryObjectLocation{BackendID: "b2", Key: "v9"}}
	if !reflect.DeepEqual(objs.seen[0], want) {
		t.Fatalf("checked %+v", objs.seen[0])
	}
	*order = nil
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || !reflect.DeepEqual(carryAppliedKeys(db), []string{"loc", "version"}) {
		t.Fatalf("%+v %v", job, carryAppliedKeys(db))
	}
	if got := objs.fulls[len(objs.fulls)-1]; !got {
		t.Fatal("the bring-back did not read the bytes whole")
	}
	check, stop := slices.Index(*order, "bytes-check"), slices.IndexFunc(*order, func(s string) bool { return strings.HasPrefix(s, "stop") })
	if check < 0 || stop < 0 || check > stop {
		t.Fatalf("order %v", *order)
	}
	if len(objs.puts) != 0 {
		t.Fatalf("put %v", objs.puts)
	}
}

// The finding: the bytes are gone and nothing on this computer holds them. The list
// refuses the version, so it is never marked applied over contents the core can't open.
func TestCarryBytesMissingWithNoBackupRefused(t *testing.T) {
	c, db, _, _ := carryBytesSetup(t, map[string][]byte{})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryRefused || v.Reason != carryBytesLost {
		t.Fatalf("%+v", v)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"version"}) {
		t.Fatalf("refused %v", got)
	}
	job := carryJobOf(t, c, nil, nil, true, false)
	if slices.Contains(job.Items, "version") || slices.Contains(job.Items, "loc") {
		t.Fatalf("all took %v", job.Items)
	}
	for _, k := range carryAppliedKeys(db) {
		if k == "version" || k == "loc" {
			t.Fatalf("wrote %v", carryAppliedKeys(db))
		}
	}
}

// A nightly backup taken after the version was saved holds its bytes in its file export.
// The bring-back puts them back through the core before the cores stop, then writes the
// rows.
func TestCarryBytesMissingPutBackFromABackup(t *testing.T) {
	c, db, objs, order := carryBytesSetup(t, map[string][]byte{})
	c.Backups = carryExportStore(t, map[string][]byte{"v9": carryBytesContent, "v1": []byte("older")})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.Reason != carryBytesRecover {
		t.Fatalf("%+v", v)
	}
	*order = nil
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || !reflect.DeepEqual(carryAppliedKeys(db), []string{"loc", "version"}) {
		t.Fatalf("%+v %v", job, carryAppliedKeys(db))
	}
	if !reflect.DeepEqual(objs.puts, []string{"v9"}) || !bytes.Equal(objs.stored["v9"], carryBytesContent) {
		t.Fatalf("put %v", objs.puts)
	}
	put, stop := slices.Index(*order, "bytes-put:v9"), slices.IndexFunc(*order, func(s string) bool { return strings.HasPrefix(s, "stop") })
	if put < 0 || stop < 0 || put > stop {
		t.Fatalf("order %v", *order)
	}
}

// Bytes of the right size that don't match the SHA-256 pass the list's quick check and
// fail the bring-back's full one; a backup's copy replaces them.
func TestCarryBytesDamagedPutBackFromABackup(t *testing.T) {
	bad := bytes.Repeat([]byte{'x'}, len(carryBytesContent))
	c, db, objs, _ := carryBytesSetup(t, map[string][]byte{"v9": bad})
	c.Backups = carryExportStore(t, map[string][]byte{"v9": carryBytesContent})
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || len(db.applied) != 1 || !bytes.Equal(objs.stored["v9"], carryBytesContent) {
		t.Fatalf("%+v %v", job, objs.puts)
	}
}

// A backup holds a file export, but not these bytes (or another version of them). The
// job writes nothing and stops no core, and the list then refuses the version.
func TestCarryBytesNoBackupHoldsThemNothingWritten(t *testing.T) {
	c, db, objs, order := carryBytesSetup(t, map[string][]byte{})
	// The export holds an object under the same id, but with other bytes.
	c.Backups = carryExportStore(t, map[string][]byte{"v1": []byte("older"), "v9": []byte("another file's bytes")})
	*order = nil
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || !strings.Contains(job.Error, "no backup on this computer holds them") || len(db.applied) != 0 {
		t.Fatalf("%+v %v", job, db.applied)
	}
	if slices.ContainsFunc(*order, func(s string) bool { return strings.HasPrefix(s, "stop") }) || len(objs.puts) != 0 {
		t.Fatalf("order %v puts %v", *order, objs.puts)
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryRefused || v.Reason != carryBytesLost {
		t.Fatalf("%+v", v)
	}

	list, err := c.Backups.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("backup list %v: %v", list, err)
	}
	path := filepath.Join(c.Backups.Dir, list[0].ID+".tgbk")
	if err := os.Rename(path, path+".unavailable"); err != nil {
		t.Fatal(err)
	}
	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.Reason != carryBytesBackupRetry {
		t.Fatalf("a change in archive availability left a cached refusal: %+v", v)
	}
	if err := os.Rename(path+".unavailable", path); err != nil {
		t.Fatal(err)
	}
	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.Reason != carryBytesRecover {
		t.Fatalf("the available archive could not be retried: %+v", v)
	}
	job = carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || !strings.Contains(job.Error, "no backup on this computer holds them") {
		t.Fatalf("retry should find no matching backup: %+v", job)
	}

	addCarryExport(t, c.Backups, map[string][]byte{"v9": carryBytesContent})
	job = carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), []string{"loc", "version"}) {
		t.Fatalf("new backup wasn't searched: %+v, wrote %v", job, carryAppliedKeys(db))
	}
}

func TestCarryBytesBackupErrorsAreRetryable(t *testing.T) {
	for _, tc := range []struct {
		name, problem   string
		makeUnavailable func(*testing.T, *Carryover, BackupMeta) func()
	}{
		{"list", "list backups", func(t *testing.T, c *Carryover, _ BackupMeta) func() {
			dir := c.Backups.Dir
			file := filepath.Join(t.TempDir(), "not-a-directory")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			c.Backups.Dir = file
			return func() { c.Backups.Dir = dir }
		}},
		{"read", "read file export", func(t *testing.T, c *Carryover, meta BackupMeta) func() {
			path := filepath.Join(c.Backups.Dir, meta.ID+".tgbk")
			if err := os.Rename(path, path+".unavailable"); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Rename(path+".unavailable", path); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"passphrase", "read file export", func(_ *testing.T, c *Carryover, _ BackupMeta) func() {
			pass := c.Store.Passphrase
			c.Store.Passphrase = func() (string, error) { return "other-synthetic-passphrase", nil }
			return func() { c.Store.Passphrase = pass }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, _, _ := carryBytesSetup(t, map[string][]byte{})
			c.Backups = carryExportStore(t, map[string][]byte{"v1": []byte("older")})
			backup := addCarryExport(t, c.Backups, map[string][]byte{"v9": carryBytesContent})
			makeAvailable := tc.makeUnavailable(t, c, backup)
			job := carryJobOf(t, c, []string{"version"}, nil, false, false)
			if job.Status != "failed" || !strings.Contains(job.Error, tc.problem) || len(db.applied) != 0 {
				t.Fatalf("job %+v, wrote %v", job, carryAppliedKeys(db))
			}
			d, err := c.Detail(t.Context(), carryTestSet)
			if err != nil {
				t.Fatal(err)
			}
			if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.Reason == carryBytesLost {
				t.Fatalf("backup error prevented retry: %+v", v)
			}
			makeAvailable()
			job = carryJobOf(t, c, []string{"version"}, nil, false, false)
			if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), []string{"loc", "version"}) {
				t.Fatalf("retry %+v, wrote %v", job, carryAppliedKeys(db))
			}
		})
	}
}

func TestCarryBytesSearchInvalidatedByPassphraseChange(t *testing.T) {
	c, _, _, _ := carryBytesSetup(t, map[string][]byte{})
	c.Backups = carryExportStore(t, map[string][]byte{"v1": []byte("older")})
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || !strings.Contains(job.Error, "no backup on this computer holds them") {
		t.Fatalf("job %+v", job)
	}
	c.Store.Passphrase = func() (string, error) { return "other-synthetic-passphrase", nil }
	job = carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || !strings.Contains(job.Error, "read file export") {
		t.Fatalf("the passphrase change did not trigger a fresh search: %+v", job)
	}
}

// Bytes that went missing between the list and the bring-back fail the job, with no
// backup to put them back from.
func TestCarryBytesGoneBeforeTheJobNothingWritten(t *testing.T) {
	c, db, objs, _ := carryBytesSetup(t, map[string][]byte{})
	c.Objects = &goneAfterQuick{fakeObjects: objs}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending {
		t.Fatalf("%+v", v)
	}
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || len(db.applied) != 0 {
		t.Fatalf("%+v %v", job, db.applied)
	}
}

// goneAfterQuick answers the list's quick check as if the bytes were there, and the full
// check from what is stored.
type goneAfterQuick struct{ *fakeObjects }

func (g *goneAfterQuick) CheckCarryObjects(ctx context.Context, objs []CarryObject, full bool) ([]CarryObjectState, error) {
	if !full {
		out := make([]CarryObjectState, len(objs))
		for i, o := range objs {
			out[i] = CarryObjectState{ObjectID: o.ObjectID, State: carryObjectOK}
		}
		return out, nil
	}
	return g.fakeObjects.CheckCarryObjects(ctx, objs, full)
}

// Storage that isn't on this server, or a core that can't be asked, refuses the version
// with a reason that says which.
func TestCarryBytesUncheckableRefused(t *testing.T) {
	c, _, objs, _ := carryBytesSetup(t, map[string][]byte{"v9": carryBytesContent})
	objs.noStorage["v9"] = true
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryRefused || v.Reason != carryBytesNoStorage {
		t.Fatalf("%+v", v)
	}
	objs.noStorage["v9"] = false
	objs.down = errors.New("core is restarting")
	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryRefused || v.Reason != carryBytesUnreachable {
		t.Fatalf("%+v", v)
	}
}

// The supervisor's client sends the token and the object, and reads the core's answer.
func TestCoreFilesCarryObjectsWire(t *testing.T) {
	var gotPut CarryObject
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == CoreCarryObjectsPath+"/check":
			var req struct {
				Full    bool          `json:"full"`
				Objects []CarryObject `json:"objects"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Full || len(req.Objects) != 1 {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"objects": []CarryObjectState{{ObjectID: req.Objects[0].ObjectID, State: carryObjectMissing}}})
		case r.Method == http.MethodPut && r.URL.Path == CoreCarryObjectsPath+"/v9":
			_ = json.Unmarshal([]byte(r.Header.Get(carryObjectHeader)), &gotPut)
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cf := CoreFiles{Upstream: func() string { return srv.URL }, Token: "tok"}
	o := CarryObject{ObjectID: "v9", Kind: "version", BackendID: "b1", Key: "v9", Size: int64(len(carryBytesContent)), SHA256: carrySum(carryBytesContent)}
	states, err := cf.CheckCarryObjects(t.Context(), []CarryObject{o}, true)
	if err != nil || len(states) != 1 || states[0].State != carryObjectMissing {
		t.Fatalf("%v %v", states, err)
	}
	if err := cf.PutCarryObject(t.Context(), o, bytes.NewReader(carryBytesContent)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotPut, o) || !bytes.Equal(gotBody, carryBytesContent) {
		t.Fatalf("%+v %q", gotPut, gotBody)
	}
	bad := CoreFiles{Upstream: func() string { return srv.URL }, Token: "wrong"}
	if _, err := bad.CheckCarryObjects(t.Context(), []CarryObject{o}, false); err == nil {
		t.Fatal("a refused check answered")
	}
}

func TestCarryBytesRequiresStorageChangeToSettleFirst(t *testing.T) {
	c, _, objs, _ := carryBytesSetup(t, map[string][]byte{"v9": carryBytesContent})
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	var version, location CarryItem
	for _, it := range set.Items {
		switch it.Key {
		case "version":
			version = it
		case "loc":
			location = it
		}
	}
	backend := CarryItem{Table: "core.storage_backends", RecordID: "b2", Op: CarryChanged,
		SavedColumns: []string{"id", "settings_ciphertext"}, Saved: []string{"b2", "new synthetic settings"}}
	for _, items := range [][]CarryItem{{version, location, backend}, {version, backend}} {
		if err := c.carryBytesReady(t.Context(), carryTestSet, items, make(map[string]carryStorageCheck)); err == nil || !strings.Contains(err.Error(), "bring back the storage changes first") {
			t.Fatalf("checked bytes at the old destination: %v", err)
		}
	}
	if len(objs.seen) != 0 || len(objs.puts) != 0 {
		t.Fatalf("used the old storage: checks %v writes %v", objs.seen, objs.puts)
	}
	// An explicit carried location on b2 is independent of a change to b1.
	backend.RecordID, backend.Saved[0] = "b1", "b1"
	if err := c.carryBytesReady(t.Context(), carryTestSet, []CarryItem{version, location, backend}, make(map[string]carryStorageCheck)); err != nil {
		t.Fatal(err)
	}
	if len(objs.seen) != 1 || objs.seen[0].Location.BackendID != "b2" || !objs.fulls[0] {
		t.Fatalf("effective destination not fully checked: %+v full %v", objs.seen, objs.fulls)
	}
}

func TestCarryBytesRejectsBackendChangeAfterVerification(t *testing.T) {
	c, db, objs, order := carryBytesSetup(t, map[string][]byte{"v9": carryBytesContent})
	db.storageVersions = map[string]string{"b1": "old-b1", "b2": "old-b2"}
	rt := c.Runtime.(*scriptRuntime)
	rt.stopHook = func() {
		// The version names b1, but the location it brings uses b2.
		db.storageVersions["b2"] = "new-b2"
	}
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "failed" || !strings.Contains(job.Error, carryStorageChanged) || len(db.applied) != 0 {
		t.Fatalf("file was not held after storage changed: %+v, applied %v", job, carryAppliedKeys(db))
	}
	if !slices.Contains(objs.fulls, true) || !containsStep(*order, "restart:core-1") {
		t.Fatalf("expected verification and restart: %v", *order)
	}
	rt.stopHook = nil
	job = carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), []string{"loc", "version"}) {
		t.Fatalf("retry did not use the current configuration: %+v", job)
	}
}

func TestCarryBytesSoleBackupSurvivesRetentionUntilApplied(t *testing.T) {
	c, db, objs, _ := carryBytesSetup(t, map[string][]byte{})
	store := testStore(t)
	export := addCarryExport(t, store, map[string][]byte{"v9": carryBytesContent})
	safety, err := store.Create(t.Context(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	set.SafetyID = safety.ID
	set.CreatedAt = store.Now().Add(time.Hour)
	c.Store.Dir = CarryDir(store.Dir)
	if err := c.Store.Save(set); err != nil {
		t.Fatal(err)
	}
	c.Backups = store
	store.Now = func() time.Time { return set.CreatedAt.Add(48 * time.Hour) }

	// A restore's safety backup has no file export because the core is stopped.
	// The older local export holds the only copy, and is past the retention cutoff.
	if _, err := store.Prune(t.Context(), 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := store.lookup(export.ID); err != nil {
		t.Fatalf("retention removed the sole file export: %v", err)
	}
	if _, err := store.lookup(safety.ID); err != nil {
		t.Fatalf("retention removed the pending set's safety backup: %v", err)
	}

	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), []string{"loc", "version"}) ||
		!bytes.Equal(objs.stored["v9"], carryBytesContent) {
		t.Fatalf("bring-back after retention: %+v, put %v", job, objs.puts)
	}
	if _, err := store.Prune(t.Context(), 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := store.lookup(export.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the completed carry-over still retains the expired export: %v", err)
	}
	if _, err := store.lookup(safety.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the completed carry-over still retains its expired safety backup: %v", err)
	}
}
