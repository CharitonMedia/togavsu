package supervisor

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// carrySavedWallsDump is a safety backup: matter m1 walled to u1 (the same wall as the
// restored database had), m2 walled to u3 and u2 with u3 twice, a wall row with no
// user on m3, and a time entry on m1 staff added after the backup. m4 has no wall.
const carrySavedWallsDump = `CREATE TABLE core.practice_records (
    kind text NOT NULL,
    id text NOT NULL,
    seq bigint NOT NULL,
    body text NOT NULL
);

COPY core.practice_records (kind, id, seq, body) FROM stdin;
matter	m1	1	{"id":"m1","name":"Smith"}
wall	w1	2	{"ID":"w1","MatterID":"m1","UserID":"u1"}
wall	w2	3	{"ID":"w2","MatterID":"m2","UserID":"u3"}
wall	w3	4	{"ID":"w3","MatterID":"m2","UserID":"u2"}
wall	w4	5	{"ID":"w4","MatterID":"m2","UserID":"u3"}
wall	w5	6	{"ID":"w5","MatterID":"m3"}
matter	m4	7	{"id":"m4","name":"Jones"}
time	t1	8	{"id":"t1","matter_id":"m1"}
\.

ALTER TABLE ONLY core.practice_records
    ADD CONSTRAINT practice_records_pkey PRIMARY KEY (kind, id);
`

// carrySavedWallsRestored is the database the restore loaded: the same walls, no t1.
func carrySavedWallsRestored(t *testing.T) CarryData {
	t.Helper()
	saved, err := ParseDump(strings.NewReader(carrySavedWallsDump), func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	s := saved["core.practice_records"]
	r := &CarryTable{Name: s.Name, Columns: s.Columns, Key: s.Key}
	for _, row := range s.Rows {
		if row[1] != "t1" {
			r.Rows = append(r.Rows, row)
		}
	}
	return CarryData{"core.practice_records": r}
}

// The review finding: a wall that was the same in the safety backup and the restored
// database leaves no row in the diff, so the wall the saved work had has to come from
// the safety backup's dump itself.
func TestCarrySavedWallsFromDump(t *testing.T) {
	saved, err := ParseDump(strings.NewReader(carrySavedWallsDump), func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	items := CarryDiff(saved, carrySavedWallsRestored(t))
	if len(items) != 1 || items[0].RecordID != "t1" || items[0].MatterID != "m1" {
		t.Fatalf("diff %+v", items)
	}
	got := CarrySavedWalls(saved)
	want := map[string]CarrySavedWall{
		"m1": {Users: []string{"u1"}},
		"m2": {Users: []string{"u2", "u3"}},
		"m3": {Users: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("saved walls %+v", got)
	}
	if CarrySavedWalls(CarryData{"core.time_entries": {Name: "core.time_entries"}}) != nil {
		t.Fatal("a dump with no practice_records table reads as having no walls")
	}
	if w := CarrySavedWalls(CarryData{"core.practice_records": {Name: "core.practice_records", Columns: []string{"kind", "id", "body"}}}); w == nil || len(w) != 0 {
		t.Fatalf("a practice_records table with no wall rows: %v", w)
	}
}

// Collect keeps the safety backup's walls in the encrypted set and nowhere else.
func TestCarryCollectKeepsSavedWalls(t *testing.T) {
	store := testStore(t)
	meta, err := store.Create(t.Context(), reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	_, db := carryFixture()
	db.live = carrySavedWallsRestored(t)
	c := &Carryover{
		Store:   &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }},
		Backups: store, DB: db, Gate: &Gate{},
		Parse: func(r io.Reader, keep func(string) bool) (CarryData, error) {
			_, _ = io.Copy(io.Discard, r)
			return ParseDump(strings.NewReader(carrySavedWallsDump), keep)
		},
	}
	rec := RestoreRecord{ID: "restore-20261211T010203Z-00000000000000aa", BackupID: "20261201T000000Z-0000000000000001"}
	if _, err := c.Collect(t.Context(), rec, meta.ID); err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.SavedWalls["m1"].Users; len(set.Items) != 1 || !reflect.DeepEqual(got, []string{"u1"}) || len(set.SavedWalls) != 3 {
		t.Fatalf("items %d saved walls %+v", len(set.Items), set.SavedWalls)
	}
	for _, suffix := range []string{".meta.json", ".state.json", ".tgco"} {
		raw, err := os.ReadFile(filepath.Join(c.Store.Dir, carryTestSet+suffix))
		if err != nil && suffix != ".state.json" {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"u1"`) || strings.Contains(string(raw), "saved_walls") || strings.Contains(string(raw), `"users"`) {
			t.Fatalf("%s holds the saved walls in plaintext", suffix)
		}
	}
}

// The detail names the saved wall of each named matter that had one, null for a list
// saved before the walls were kept, and an empty object when nothing named was walled.
func TestCarryDetailSavedWalls(t *testing.T) {
	for _, tc := range []struct {
		name  string
		walls map[string]CarrySavedWall
		want  string
	}{
		{"kept", map[string]CarrySavedWall{"m1": {Users: []string{"u1"}}, "m9": {Users: []string{"u9"}}}, `{"m1":{"users":["u1"]}}`},
		{"none walled", map[string]CarrySavedWall{}, `{}`},
		{"from before", nil, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, _ *fakeCarryDB) { set.SavedWalls = tc.walls })
			d, err := c.Detail(t.Context(), carryTestSet)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				SavedWalls json.RawMessage `json:"saved_walls"`
			}
			raw, _ := json.Marshal(d)
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if string(got.SavedWalls) != tc.want {
				t.Fatalf("saved_walls %s, want %s", got.SavedWalls, tc.want)
			}
		})
	}
}
