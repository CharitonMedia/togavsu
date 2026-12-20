package supervisor

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func carryNoGoFixture(t *testing.T, set *CarrySet, db *fakeCarryDB) {
	t.Helper()
	const practice, matters, users, audit = "core.practice_records", "core.matters", "core.users", "core.conflict_audit_records"
	const before = `{"ID":"m1","Status":"prospect","IntakeDOB":"2000-01-01","OpposingParty":"Synthetic","SituationBrief":"Synthetic intake","IntakeFlags":["synthetic"]}`
	const after = `{"ID":"m1","Status":"conflict_no_go","IntakeConflictsResult":"no_go","IntakeDOB":null,"OpposingParty":null,"SituationBrief":null,"IntakeFlags":[]}`
	const purgedReply = `{"ID":"m1","Status":"prospect","IntakeDOB":null,"OpposingParty":null,"SituationBrief":null,"IntakeFlags":[]}`
	// The response mentions a second matter but only the first was purged.
	replay := func(matter string) string {
		response := `{"matter":` + matter + `,"other":{"ID":"m2","SituationBrief":"Other intake"}}`
		doc, err := json.Marshal(struct{ Body []byte }{[]byte(response)})
		if err != nil {
			t.Fatal(err)
		}
		return string(doc)
	}
	table := func(name string, key, columns, rows string) *CarryTable {
		return carryTable(name, strings.Split(key, ","), strings.Split(columns, ","), strings.Split(rows, "\n")...)
	}
	saved := CarryData{
		practice: table(practice, "kind,id", "kind,id,body", "matter\tm1\t"+after+
			"\nmatter\tm2\t{\"ID\":\"m2\",\"Name\":\"Changed\"}\nidem\treplay\t"+replay(purgedReply)+
			"\ntask\tw2\t{\"MatterID\":\"m2\",\"UserID\":\"attorney\"}"),
		matters: table(matters, "id", "id,status,intake_dob", "m1\tconflict_no_go\t"+CarryNull),
		users:   table(users, "id", "id,contact_id,roles,active", "u1\tc1\t[\"client\"]\t0\nu2\tc2\t[\"client\"]\t0"),
		audit:   table(audit, "id", "id,matter_id,body,sealed_at", "a1\tm1\t{\"matter_id\":\"m1\",\"contact_id\":\"c1\",\"account_lock_outcome\":\"locked\"}\t2026-12-11 01:00:00+00"),
	}
	restored := CarryData{
		practice: table(practice, "kind,id", "kind,id,body", "matter\tm1\t"+before+
			"\nmatter\tm2\t{\"ID\":\"m2\",\"Name\":\"Original\"}\nidem\treplay\t"+replay(before)),
		matters: table(matters, "id", "id,status,intake_dob", "m1\tprospect\t2000-01-01"),
		users:   table(users, "id", "id,contact_id,roles,active", "u1\tc1\t[\"client\"]\t1\nu2\tc2\t[\"client\"]\t1"),
	}
	set.Items = CarryDiff(saved, restored)
	db.rows = map[string][]string{}
	db.schema = map[string]CarryLiveTable{}
	for _, item := range set.Items {
		db.schema[item.Table] = CarryLiveTable{Columns: saved[item.Table].Columns, Key: item.KeyColumns}
		if item.Restored != nil {
			db.rows[item.Key] = item.Restored
		}
	}
}

func TestCarryNoGoRefusesSeparateWriteSteps(t *testing.T) {
	var set CarrySet
	var db fakeCarryDB
	carryNoGoFixture(t, &set, &db)
	var units []*carryUnit
	var levels []int
	for _, item := range set.Items {
		unit := &carryUnit{table: item.Table, items: []CarryItem{item}}
		level := 0
		if item.Table == "core.users" && item.RecordID == "u1" {
			level = 1
		}
		units = append(units, unit)
		levels = append(levels, level)
	}
	if _, err := carryHistoryLevels(nil, units, levels); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("module steps would split the No-Go transaction: %v", err)
	}
}

func TestCarryNoGoRequiresCompleteSelection(t *testing.T) {
	for _, scenario := range []string{"partial selection", "skipped purge", "reused replay key", "complete selection", "all with a skipped purge"} {
		t.Run(scenario, func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) { carryNoGoFixture(t, set, db) })
			matter := CarryKey("core.practice_records", []string{"matter", "m1"})
			login := CarryKey("core.users", []string{"u1"})
			audit := CarryKey("core.conflict_audit_records", []string{"a1"})
			purge := CarryKey("core.practice_records", []string{"idem", "replay"})
			copy := CarryKey("core.matters", []string{"m1"})
			keys := []string{matter, login, audit}
			var skip []string
			var all, force bool
			switch scenario {
			case "partial selection":
				detail, err := c.Detail(t.Context(), carryTestSet)
				if err != nil {
					t.Fatal(err)
				}
				want := []string{login, audit}
				slices.Sort(want)
				if got := carryStatuses(detail)[matter].Needs; !slices.Equal(got, want) {
					t.Fatalf("matter needs %v, want %v", got, want)
				}
				keys = []string{matter}
			case "skipped purge", "all with a skipped purge":
				skip = []string{purge}
				all = scenario == "all with a skipped purge"
			case "reused replay key":
				db.rows[purge] = []string{"idem", "replay", `{"Body":"e30="}`}
				force = true
			}
			job, err := c.BringBack(t.Context(), carryTestSet, keys, skip, all, force, "synthetic-admin")
			if scenario != "complete selection" && !all {
				refused := carryRefused(t, err)
				want := []string{purge}
				if scenario == "partial selection" {
					want = []string{login, audit}
				}
				slices.Sort(want)
				if !slices.Equal(refused, want) || len(db.applied) != 0 {
					t.Fatalf("refused %v, writes %v", refused, db.applied)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := c.Job(carryTestSet, job.ID)
			if err != nil || got.Status != "completed" || len(db.applied) != 1 {
				t.Fatalf("job %+v, writes %v, err %v", got, db.applied, err)
			}
			var written []string
			for _, item := range db.applied[0] {
				written = append(written, item.Key)
			}
			want := append(keys, purge, copy)
			if all {
				want = []string{
					CarryKey("core.practice_records", []string{"matter", "m2"}),
					CarryKey("core.practice_records", []string{"task", "w2"}),
					CarryKey("core.users", []string{"u2"}),
				}
			}
			slices.Sort(written)
			slices.Sort(want)
			if !slices.Equal(written, want) {
				t.Fatalf("written %v, want %v", written, want)
			}
		})
	}
}
