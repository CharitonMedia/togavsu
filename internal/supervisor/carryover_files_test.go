package supervisor

import (
	"bytes"
	"context"
	"errors"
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

// The review finding: the restore brought back an archive's field key in place of the
// one staff saved under. A version saved after the backup points to bytes sealed with
// the old key, which the restarted core can't open, so it is refused and never written.
// Its location row and its rendition are refused too. A location whose bytes aren't
// sealed needs no key and stays pending; a deleted version points to no bytes.
func TestCarryFileBytesUnderAnotherKeyRefused(t *testing.T) {
	before, now := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	c, reads := carryFilesKeys(t, now, before, nil)
	carryFilesWant(t, c, map[string]string{
		"version": CarryRefused, "rendition": CarryRefused, "sealedloc": CarryRefused,
		"plainloc": CarryPending, "oldversion": CarryPending, "pending": CarryPending,
	}, carryBytesKeyChanged)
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
		if k == "version" || k == "rendition" || k == "sealedloc" {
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
				"version": CarryRefused, "rendition": CarryRefused, "sealedloc": CarryRefused, "plainloc": CarryPending,
			}, carryBytesUnchecked)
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
		carryFilesWant(t, c, map[string]string{"version": tc.want, "plainloc": CarryPending}, carryBytesKeyChanged)
	}
}
