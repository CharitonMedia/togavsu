package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testCarryStore(t *testing.T) *CarryStore {
	t.Helper()
	return &CarryStore{
		Dir:        CarryDir(t.TempDir()),
		Passphrase: func() (string, error) { return "synthetic-passphrase", nil },
	}
}

func testCarrySet(id string, at time.Time) CarrySet {
	return CarrySet{
		ID: id, RestoreID: "restore-" + strings.TrimPrefix(id, "carry-"), BackupID: "20260101T000000Z-0000000000000001",
		SafetyID: "20260102T000000Z-0000000000000002", CreatedAt: at,
		Items: []CarryItem{
			{Key: "k1", Table: "core.practice_records", Kind: "time", RecordID: "r1", Op: CarryAdded,
				SavedColumns: []string{"kind", "id", "body"}, Saved: []string{"time", "r1", `{"note":"PLAINTEXT-CLIENT-NOTE"}`}},
			{Key: "k2", Table: "core.practice_records", RecordID: "r2", Op: CarryChanged},
			{Key: "h1", Table: "core.audit_log", RecordID: "a1", Op: CarryAdded, History: true},
		},
	}
}

func TestCarryStoreRoundTripEncrypted(t *testing.T) {
	s := testCarryStore(t)
	at := time.Date(2026, 12, 11, 1, 2, 3, 0, time.UTC)
	set := testCarrySet("carry-20261211T010203Z-00000000000000aa", at)
	if err := s.Save(set); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, set.ID+".tgco"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PLAINTEXT-CLIENT-NOTE") || strings.Contains(string(raw), "practice_records") {
		t.Fatal("set file holds plaintext rows")
	}
	for _, name := range []string{set.ID + ".meta.json"} {
		meta, err := os.ReadFile(filepath.Join(s.Dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(meta), "PLAINTEXT-CLIENT-NOTE") {
			t.Fatalf("%s holds client data", name)
		}
	}
	got, st, err := s.Load(set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != set.ID || len(got.Items) != 3 || got.Items[0].Saved[2] != set.Items[0].Saved[2] || len(st.Marks) != 0 {
		t.Fatalf("%+v %+v", got, st)
	}
	meta, err := s.Meta(set.ID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Ops[CarryAdded] != 1 || meta.Ops[CarryChanged] != 1 || meta.History != 1 || len(meta.HistoryKeys) != 1 {
		t.Fatalf("%+v", meta)
	}
	wrong := &CarryStore{Dir: s.Dir, Passphrase: func() (string, error) { return "another-passphrase", nil }}
	if _, _, err := wrong.Load(set.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong passphrase: %v", err)
	}
}

func TestCarryStoreIDsAndState(t *testing.T) {
	s := testCarryStore(t)
	for _, bad := range []string{"", "../x", "carry-../../etc", "carry-20261211T010203Z-00000000000000AA", "restore-20261211T010203Z-00000000000000aa", "carry-20261211T010203Z-00000000000000aa/x"} {
		if _, _, err := s.Load(bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%q: %v", bad, err)
		}
		if err := s.Save(CarrySet{ID: bad}); err == nil {
			t.Fatalf("saved %q", bad)
		}
		if err := s.Delete(bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete %q: %v", bad, err)
		}
	}
	old := testCarrySet("carry-20261210T000000Z-00000000000000aa", time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	newer := testCarrySet("carry-20261211T000000Z-00000000000000bb", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC))
	for _, set := range []CarrySet{old, newer} {
		if err := s.Save(set); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Mark(old.ID, []string{"k1", "k2"}, CarryMark{State: CarryLeftOut, By: "u1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Mark(old.ID, []string{"h1"}, CarryMark{State: CarryApplied, Job: "job-1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Unmark(old.ID, []string{"k2", "h1"}, CarryLeftOut); err != nil {
		t.Fatal(err)
	}
	st, err := s.State(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Marks["k1"].State != CarryLeftOut || st.Marks["k1"].By != "u1" || st.Marks["h1"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks)
	}
	if _, ok := st.Marks["k2"]; ok {
		t.Fatalf("unmark kept k2: %+v", st.Marks)
	}
	job := CarryJob{ID: "job-20261211T000000Z-0000000000000001", SetID: old.ID, Status: "running", Items: []string{"k1"}}
	if err := s.PutJob(old.ID, job); err != nil {
		t.Fatal(err)
	}
	job.Status = "completed"
	if err := s.PutJob(old.ID, job); err != nil {
		t.Fatal(err)
	}
	got, err := s.Job(old.ID, job.ID)
	if err != nil || got.Status != "completed" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.Job(old.ID, "job-20261211T000000Z-0000000000000009"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.PutJob(old.ID, CarryJob{ID: "../job"}); err == nil {
		t.Fatal("bad job id saved")
	}
	if err := s.Mark("carry-20261211T000000Z-00000000000000cc", []string{"k1"}, CarryMark{State: CarryLeftOut}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mark on a missing set: %v", err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Meta.ID != newer.ID || list[1].Meta.ID != old.ID || len(list[1].State.Jobs) != 1 {
		t.Fatalf("%+v", list)
	}
	if err := s.Delete(old.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Load(old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(s.Dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), old.ID) {
			t.Fatalf("left %s", e.Name())
		}
	}
}

func TestBackupListAndPruneIgnoreCarryDir(t *testing.T) {
	store := testStore(t)
	s := &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }}
	set := testCarrySet("carry-20200101T000000Z-00000000000000aa", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err := s.Save(set); err != nil {
		t.Fatal(err)
	}
	list, err := store.List()
	if err != nil || len(list) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := store.Prune(t.Context(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Load(set.ID); err != nil {
		t.Fatalf("prune touched the set: %v", err)
	}
}
