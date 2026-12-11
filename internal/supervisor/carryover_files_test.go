package supervisor

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

var (
	carryVersionRowCols  = []string{"id", "file_id", "storage_backend_id", "storage_key"}
	carryRenditionCols   = []string{"id", "file_version_id", "storage_backend_id", "storage_key"}
	carryLocationRowCols = []string{"object_id", "object_kind", "storage_backend_id", "storage_key", "sealed"}
)

// carryFilesFixture adds a file version saved after the backup, its rendition, the
// location rows that say where their bytes live (the version's sealed, the rendition's
// not), and a deleted version, which writes no row that points to bytes.
func carryFilesFixture(set *CarrySet, db *fakeCarryDB) {
	added := func(key, table string, cols, saved []string) CarryItem {
		return CarryItem{Key: key, Table: table, RecordID: saved[0], MatterID: "m1", Op: CarryAdded,
			KeyColumns: []string{cols[0]}, SavedColumns: cols, Saved: saved}
	}
	set.Items = append(set.Items,
		added("version", "core.file_versions", carryVersionRowCols, []string{"v9", "f1", "b1", "v9"}),
		added("rendition", "core.file_renditions", carryRenditionCols, []string{"r9", "v9", "b1", "r9"}),
		added("sealedloc", "core.file_object_locations", carryLocationRowCols, []string{"v9", "version", "b1", "v9", "1"}),
		added("plainloc", "core.file_object_locations", carryLocationRowCols, []string{"r9", "rendition", "b1", "r9", "0"}),
		CarryItem{Key: "oldversion", Table: "core.file_versions", RecordID: "v0", MatterID: "m1", Op: CarryDeleted,
			KeyColumns: []string{"id"}, RestoredColumns: carryVersionRowCols, Restored: []string{"v0", "f1", "b1", "v0"}},
	)
	db.schema["core.file_versions"] = CarryLiveTable{Columns: carryVersionRowCols, Key: []string{"id"}}
	db.schema["core.file_renditions"] = CarryLiveTable{Columns: carryRenditionCols, Key: []string{"id"}}
	db.schema["core.file_object_locations"] = CarryLiveTable{Columns: carryLocationRowCols, Key: []string{"object_id"}}
	db.rows["oldversion"] = []string{"v0", "f1", "b1", "v0"}
}

func carryFilesKeys(t *testing.T, now, safety []byte, safetyErr error) (*Carryover, *int) {
	t.Helper()
	c, _, _, _ := testCarryoverWith(t, carryFilesFixture)
	c.FieldKey = func(context.Context) ([]byte, error) { return now, nil }
	reads := 0
	c.SafetyFieldKey = func(_ context.Context, id string) ([]byte, error) {
		reads++
		if id != "20261211T010200Z-0000000000000002" {
			t.Errorf("read the key of %q, not the set's safety backup", id)
		}
		return safety, safetyErr
	}
	return c, &reads
}

func carryFilesWant(t *testing.T, c *Carryover, want map[string]string, reason string) {
	t.Helper()
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	for key, status := range want {
		if st[key].Status != status {
			t.Errorf("%s: %s %q, want %s", key, st[key].Status, st[key].Reason, status)
		}
		if status == CarryRefused && st[key].Reason != reason {
			t.Errorf("%s: reason %q, want %q", key, st[key].Reason, reason)
		}
	}
}

// carryFilesFollows checks that a location row whose bytes need no key is refused with
// the rendition it places, which was refused for reason: a location comes back only
// with its object.
func carryFilesFollows(t *testing.T, c *Carryover, reason string) {
	t.Helper()
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	v := carryStatuses(d)["plainloc"]
	if v.Status != CarryRefused || !strings.HasPrefix(v.Reason, "This comes back only with the file rendition") || !strings.HasSuffix(v.Reason, reason) {
		t.Fatalf("plainloc %s %q", v.Status, v.Reason)
	}
}

// The review finding: the restore brought back an archive's field key in place of the
// one staff saved under. A version saved after the backup points to bytes sealed with
// the old key, which the restarted core can't open, so it is refused and never written.
// Its location row and its rendition are refused too. A location whose bytes aren't
// sealed needs no key, but it comes back only with its rendition, so it is refused with
// it; a deleted version points to no bytes.
func TestCarryFileBytesUnderAnotherKeyRefused(t *testing.T) {
	before, now := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	c, reads := carryFilesKeys(t, now, before, nil)
	carryFilesWant(t, c, map[string]string{
		"version": CarryRefused, "rendition": CarryRefused, "sealedloc": CarryRefused,
		"oldversion": CarryPending, "pending": CarryPending,
	}, carryBytesKeyChanged)
	carryFilesFollows(t, c, carryBytesKeyChanged)
	_, err := c.BringBack(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1")
	if got := carryRefused(t, err); strings.Join(got, ",") != "version" {
		t.Fatalf("refused %v", got)
	}
	// all never takes a refused item, even with force.
	job, err := c.BringBack(t.Context(), carryTestSet, nil, nil, true, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range job.Items {
		if k == "version" || k == "rendition" || k == "sealedloc" || k == "plainloc" {
			t.Fatalf("job took %s: %v", k, job.Items)
		}
	}
	c.Wait(t.Context())
	// The safety backup's key is read once per set, not on every read of the list.
	if _, err := c.Detail(t.Context(), carryTestSet); err != nil {
		t.Fatal(err)
	}
	if *reads != 1 {
		t.Fatalf("safety key read %d times", *reads)
	}
}

// The restore kept the key staff saved under, so the bytes open as they did: the
// version, its rendition and its location are pending.
func TestCarryFileBytesUnderTheSameKeyPending(t *testing.T) {
	key := bytes.Repeat([]byte{3}, 32)
	c, _ := carryFilesKeys(t, key, key, nil)
	carryFilesWant(t, c, map[string]string{
		"version": CarryPending, "rendition": CarryPending, "sealedloc": CarryPending, "plainloc": CarryPending,
	}, "")
}

// A key that can't be read, on either side, can't vouch for the bytes: a version that
// may point to sealed bytes is refused until it can be checked.
func TestCarryFileBytesUncheckedRefused(t *testing.T) {
	key := bytes.Repeat([]byte{4}, 32)
	cases := map[string]func(*Carryover){
		"safety unreadable": func(c *Carryover) {
			c.SafetyFieldKey = func(context.Context, string) ([]byte, error) { return nil, errors.New("archive gone") }
		},
		"safety without key": func(c *Carryover) {
			c.SafetyFieldKey = func(context.Context, string) ([]byte, error) { return nil, nil }
		},
		"live unreadable": func(c *Carryover) {
			c.FieldKey = func(context.Context) ([]byte, error) { return nil, errors.New("database down") }
		},
		"no live key": func(c *Carryover) { c.FieldKey = nil },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := carryFilesKeys(t, key, key, nil)
			edit(c)
			carryFilesWant(t, c, map[string]string{
				"version": CarryRefused, "rendition": CarryRefused, "sealedloc": CarryRefused,
			}, carryBytesUnchecked)
			carryFilesFollows(t, c, carryBytesUnchecked)
		})
	}
}

// An item brought back already stays applied; its bytes aren't checked again.
func TestCarryFileBytesAppliedStaysApplied(t *testing.T) {
	c, reads := carryFilesKeys(t, bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{1}, 32), nil)
	if err := c.Store.Mark(carryTestSet, []string{"version", "rendition", "sealedloc"}, CarryMark{State: CarryApplied, Job: "job-x"}); err != nil {
		t.Fatal(err)
	}
	carryFilesWant(t, c, map[string]string{"version": CarryApplied, "rendition": CarryApplied, "sealedloc": CarryApplied}, "")
	if *reads != 0 {
		t.Fatalf("safety key read %d times", *reads)
	}
}

// By default the safety backup's key comes from its archive.
func TestCarryFileBytesKeyFromSafetyBackup(t *testing.T) {
	before, now := bytes.Repeat([]byte{5}, 32), bytes.Repeat([]byte{6}, 32)
	store := testStore(t)
	store.FieldKey = func(context.Context) ([]byte, error) { return before, nil }
	meta, err := store.Create(t.Context(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		live []byte
		want string
	}{{before, CarryPending}, {now, CarryRefused}} {
		c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
			carryFilesFixture(set, db)
			set.SafetyID = meta.ID
		})
		c.Backups = store
		c.FieldKey = func(context.Context) ([]byte, error) { return tc.live, nil }
		carryFilesWant(t, c, map[string]string{"version": tc.want, "rendition": tc.want}, carryBytesKeyChanged)
	}
}

// carryFilesCollect collects, from a safety backup whose archive carries key, a set
// holding the file items of carryFilesFixture, and returns the backup store and the
// set's store.
func carryFilesCollect(t *testing.T, key []byte) (*Store, *CarryStore, CarrySet) {
	t.Helper()
	store := testStore(t)
	store.FieldKey = func(context.Context) ([]byte, error) { return key, nil }
	meta, err := store.Create(t.Context(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	set, db := carryFixture()
	carryFilesFixture(&set, db)
	cs := &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }}
	c := &Carryover{Store: cs, Backups: store, DB: db, Gate: &Gate{},
		Parse: func(io.Reader, func(string) bool) (CarryData, error) {
			return CarryData{"core.file_versions": {Name: "core.file_versions"}}, nil
		},
		Diff: func(CarryData, CarryData) []CarryItem { return set.Items },
	}
	got, err := c.Collect(t.Context(), RestoreRecord{ID: "restore-20261211T010203Z-00000000000000aa", BackupID: "20261201T000000Z-0000000000000001"}, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	return store, cs, got
}

// Collect keeps the sum of the safety backup's field key in the set, never the key. A
// supervisor that starts again after retention pruned the safety backup checks file
// items against that sum, so they come back when the key the core uses is the same and
// are refused when it isn't.
func TestCarryFileBytesKeySumKeptAtCollection(t *testing.T) {
	before, now := bytes.Repeat([]byte{7}, 32), bytes.Repeat([]byte{8}, 32)
	store, cs, got := carryFilesCollect(t, before)
	if got.SafetyKeySum == "" || got.SafetyKeySum != carryKeySum(before) {
		t.Fatalf("collected sum %q", got.SafetyKeySum)
	}
	loaded, _, err := cs.Load(got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SafetyKeySum != got.SafetyKeySum {
		t.Fatalf("saved sum %q, collected %q", loaded.SafetyKeySum, got.SafetyKeySum)
	}
	if raw, err := json.Marshal(loaded); err != nil || bytes.Contains(raw, []byte(hex.EncodeToString(before))) {
		t.Fatalf("the set holds the key itself (%v)", err)
	}
	if err := store.Delete(t.Context(), got.SafetyID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		live []byte
		want string
	}{{before, CarryPending}, {now, CarryRefused}} {
		// A new Carryover: nothing is cached from before the restart.
		set, db := carryFixture()
		carryFilesFixture(&set, db)
		c := &Carryover{Store: cs, Backups: store, DB: db, Gate: &Gate{},
			FieldKey: func(context.Context) ([]byte, error) { return tc.live, nil }}
		d, err := c.Detail(t.Context(), got.ID)
		if err != nil {
			t.Fatal(err)
		}
		st := carryStatuses(d)
		for _, k := range []string{"version", "rendition", "sealedloc"} {
			if st[k].Status != tc.want || (tc.want == CarryRefused && st[k].Reason != carryBytesKeyChanged) {
				t.Errorf("%s: %s %q, want %s", k, st[k].Status, st[k].Reason, tc.want)
			}
		}
	}
}

// The sum in the set wins over the safety backup: a test hook that would fail the read
// is never asked.
func TestCarryFileBytesKeySumBeforeSafetyBackup(t *testing.T) {
	key := bytes.Repeat([]byte{9}, 32)
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryFilesFixture(set, db)
		set.SafetyKeySum = carryKeySum(key)
	})
	c.FieldKey = func(context.Context) ([]byte, error) { return key, nil }
	c.SafetyFieldKey = func(context.Context, string) ([]byte, error) {
		t.Error("read the safety backup though the set holds the sum")
		return nil, errors.New("archive gone")
	}
	carryFilesWant(t, c, map[string]string{
		"version": CarryPending, "rendition": CarryPending, "sealedloc": CarryPending, "plainloc": CarryPending,
	}, "")
}

// A set saved before the sum was kept falls back to the safety backup: read while it is
// there, and refused as unchecked once retention pruned it.
func TestCarryFileBytesOldSetFallsBack(t *testing.T) {
	key := bytes.Repeat([]byte{10}, 32)
	store, cs, got := carryFilesCollect(t, key)
	got.SafetyKeySum = ""
	if err := cs.Save(got); err != nil {
		t.Fatal(err)
	}
	detail := func() map[string]CarryItemView {
		t.Helper()
		set, db := carryFixture()
		carryFilesFixture(&set, db)
		c := &Carryover{Store: cs, Backups: store, DB: db, Gate: &Gate{},
			FieldKey: func(context.Context) ([]byte, error) { return key, nil }}
		d, err := c.Detail(t.Context(), got.ID)
		if err != nil {
			t.Fatal(err)
		}
		return carryStatuses(d)
	}
	if v := detail()["version"]; v.Status != CarryPending {
		t.Fatalf("with the safety backup there: %+v", v)
	}
	if err := store.Delete(t.Context(), got.SafetyID); err != nil {
		t.Fatal(err)
	}
	if v := detail()["version"]; v.Status != CarryRefused || v.Reason != carryBytesUnchecked {
		t.Fatalf("with the safety backup gone: %+v", v)
	}
}
