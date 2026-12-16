package supervisor

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// carryWaveRels is a core table of matters, a module table of items that points at it,
// a core table of links that points at the items, and a table a superuser owns.
func carryWaveRels() (map[string]carryRel, carryOwners) {
	rels := []carryRel{
		{Schema: "core", Name: "matters", Kind: "r", Owner: "app",
			Columns: []carryCol{{Name: "id"}, {Name: "name"}}, Key: []string{"id"}},
		{Schema: "core", Name: "notes", Kind: "r", Owner: "app",
			Columns: []carryCol{{Name: "id"}, {Name: "body"}}, Key: []string{"id"}},
		{Schema: "mod_w", Name: "items", Kind: "r", Owner: "mod",
			Columns: []carryCol{{Name: "id"}, {Name: "matter_id"}}, Key: []string{"id"},
			Refs: []carryRelName{{Schema: "core", Name: "matters"}},
			FKs:  []carryFK{{Schema: "core", Name: "matters", Columns: []string{"matter_id"}, RefColumns: []string{"id"}, Del: "a"}}},
		{Schema: "core", Name: "links", Kind: "r", Owner: "app",
			Columns: []carryCol{{Name: "id"}, {Name: "item_id"}}, Key: []string{"id"},
			Refs: []carryRelName{{Schema: "mod_w", Name: "items"}},
			FKs:  []carryFK{{Schema: "mod_w", Name: "items", Columns: []string{"item_id"}, RefColumns: []string{"id"}, Del: "a"}}},
		{Schema: "public", Name: "loose", Kind: "r", Owner: "postgres", OwnerSuper: true,
			Columns: []carryCol{{Name: "id"}}, Key: []string{"id"}},
	}
	out := map[string]carryRel{}
	for _, r := range rels {
		out[r.full()] = r
	}
	return out, carryOwners{core: "app", modules: map[string]carryOwner{"mod": {Sealed: "v1:x", Schema: "mod_w", Login: true}}}
}

func carryWaveAdd(table, id, ref string) CarryItem {
	cols := []string{"id", "name"}
	switch table {
	case "mod_w.items":
		cols = []string{"id", "matter_id"}
	case "core.links":
		cols = []string{"id", "item_id"}
	case "core.notes":
		cols = []string{"id", "body"}
	case "public.loose":
		cols, ref = []string{"id"}, ""
	}
	saved := []string{id, ref}
	if len(cols) == 1 {
		saved = saved[:1]
	}
	return CarryItem{Key: "add-" + id, Table: table, Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: saved}
}

func carryWaveDel(table, id, ref string) CarryItem {
	it := carryWaveAdd(table, id, ref)
	it.Key = "del-" + id
	it.Op = CarryDeleted
	it.RestoredColumns, it.Restored = it.SavedColumns, it.Saved
	it.SavedColumns, it.Saved = nil, nil
	return it
}

// carryWaveKeys is the keys of each step, by session: module roles first, the core last
// as "core".
func carryWaveKeys(waves []carryWave) []string {
	var out []string
	for _, w := range waves {
		var parts []string
		for _, g := range w.groups() {
			name := g
			if g == "" {
				name = "core"
			}
			var keys []string
			for _, it := range w.items[g] {
				keys = append(keys, it.Key)
			}
			parts = append(parts, name+"="+strings.Join(keys, ","))
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

func TestCarryPlanWaves(t *testing.T) {
	rels, o := carryWaveRels()
	for _, tc := range []struct {
		name   string
		items  []CarryItem
		staged bool
		want   []string
	}{
		{"core only keeps one session", []CarryItem{carryWaveAdd("core.matters", "m3", "x"), carryWaveDel("core.notes", "n1", "y")}, false, nil},
		{"parent added before the module's child", []CarryItem{carryWaveAdd("mod_w.items", "d", "m3"), carryWaveAdd("core.matters", "m3", "x")}, true,
			[]string{"core=add-m3", "mod=add-d core="}},
		{"unrelated tables share a step", []CarryItem{carryWaveAdd("core.notes", "n1", "x"), carryWaveAdd("mod_w.items", "e", "m1")}, true,
			[]string{"mod=add-e core=add-n1"}},
		{"child deleted before the core's parent", []CarryItem{carryWaveDel("core.matters", "m2", "x"), carryWaveDel("mod_w.items", "b", "m2")}, true,
			// The module's session of the second step only checks that no item still
			// points at m2.
			[]string{"mod=del-b core=", "mod= core=del-m2"}},
		{"adds go before deletes", []CarryItem{carryWaveDel("mod_w.items", "b", "m2"), carryWaveAdd("mod_w.items", "c", "m1")}, true,
			[]string{"mod=add-c core=", "mod=del-b core="}},
		{"a core delete a module points at is staged", []CarryItem{carryWaveDel("core.matters", "m2", "x")}, true,
			[]string{"mod= core=del-m2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waves, staged, err := carryPlanWaves(rels, tc.items, nil, o)
			if err != nil {
				t.Fatal(err)
			}
			if staged != tc.staged {
				t.Fatalf("staged %v", staged)
			}
			if got := carryWaveKeys(waves); strings.Join(got, " | ") != strings.Join(tc.want, " | ") {
				t.Fatalf("steps\n%s\nwant\n%s", strings.Join(got, " | "), strings.Join(tc.want, " | "))
			}
		})
	}
}

// A core delete that a module's table points at is checked in the module's session,
// against the deleted keys passed as data.
func TestCarryPlanWavesForeignCheck(t *testing.T) {
	rels, o := carryWaveRels()
	waves, _, err := carryPlanWaves(rels, []CarryItem{carryWaveDel("core.matters", "m2", "x")}, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	fc := waves[0].foreign["mod"]
	if len(fc) != 1 || fc[0].child.full() != "mod_w.items" || len(fc[0].values) != 1 || strings.Join(fc[0].values[0], ",") != "m2" {
		t.Fatalf("foreign checks %+v", waves[0].foreign)
	}
}

// A table that belongs to neither the core's role nor a module is refused with a plain
// reason, as is a module that owns no schema to work in.
func TestCarryPlanWavesRefusesOtherOwners(t *testing.T) {
	rels, o := carryWaveRels()
	_, _, err := carryPlanWaves(rels, []CarryItem{carryWaveAdd("public.loose", "z", "")}, nil, o)
	if !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), "public.loose") {
		t.Fatalf("error %v", err)
	}
	o.modules["mod"] = carryOwner{Sealed: "v1:x", Login: true}
	waves, _, err := carryPlanWaves(rels, []CarryItem{carryWaveAdd("mod_w.items", "e", "m1")}, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (PsqlCarry{}).buildCarryWave(rels, o, waves[0], nil, "job-x", 1, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("error %v", err)
	}
}

func TestCarryWaveNames(t *testing.T) {
	if got := carryWaveRecord("job-x", 2); got != "job-x-w2" {
		t.Fatalf("record %s", got)
	}
	if got := carryWaveGid("job-x", 2, 1); got != "togavsu-carry-job-x-w2-1" {
		t.Fatalf("gid %s", got)
	}
	// A gid starts with the job's write name and a hyphen, so the commit check and
	// recovery find every one of the job's steps by that prefix.
	if !strings.HasPrefix(carryWaveGid("job-x", 9, 0), carryWriteName("job-x")+"-") {
		t.Fatal("gid outside the job's prefix")
	}
	// The longest job id still leaves a session name PostgreSQL keeps whole.
	long := "job-20261211T020000Z-0000000000000001"
	if n := len(carryWaveGid(long, 99, 9)); n > 63 {
		t.Fatalf("gid of %d characters", n)
	}
}

// Each session of a step ends by preparing its transaction under its gid. A module's
// session changes no role, makes its work tables in the module's schema and drops them
// before it prepares, and reports where its locks are held. The core's session carries
// the step's commit record.
func TestCarryWaveScripts(t *testing.T) {
	rels, o := carryWaveRels()
	items := []CarryItem{carryWaveAdd("core.notes", "n1", "x"), carryWaveAdd("mod_w.items", "e", "m1"),
		{Key: "chg-a", Table: "mod_w.items", Op: CarryChanged, KeyColumns: []string{"id"}, SavedColumns: []string{"id", "matter_id"}, Saved: []string{"a", "m1"},
			RestoredColumns: []string{"id", "matter_id"}, Restored: []string{"a", "m2"}}}
	waves, staged, err := carryPlanWaves(rels, items, nil, o)
	if err != nil || !staged || len(waves) != 1 {
		t.Fatalf("%v %v %d", err, staged, len(waves))
	}
	sessions, err := (PsqlCarry{App: "app"}).buildCarryWave(rels, o, waves[0], nil, "job-x", 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].group != "mod" || sessions[1].group != "" {
		t.Fatalf("sessions %+v", sessions)
	}
	for i, s := range sessions {
		gid := carryWaveGid("job-x", 3, i)
		if s.gid != gid || !strings.HasSuffix(s.script, "PREPARE TRANSACTION '"+gid+"';\n") {
			t.Fatalf("session %d ends %q", i, s.script[max(0, len(s.script)-80):])
		}
		if strings.Contains(s.script, "COMMIT;") || strings.Contains(s.script, "pg_temp") {
			t.Fatalf("session %d commits by itself or uses temp tables:\n%s", i, s.script)
		}
	}
	mod := sessions[0].script
	for _, bad := range []string{"SET ROLE", "SET LOCAL ROLE", "RESET ROLE", "togavsu_carry_commit"} {
		if strings.Contains(mod, bad) {
			t.Fatalf("module session has %q:\n%s", bad, mod)
		}
	}
	if !strings.Contains(mod, `CREATE UNLOGGED TABLE "mod_w".togavsu_carry_`) || !strings.Contains(mod, `DROP TABLE "mod_w".togavsu_carry_`) {
		t.Fatalf("module session work tables:\n%s", mod)
	}
	if sessions[0].marker == "" || !strings.Contains(mod, sessions[0].marker) || sessions[0].plan.split <= 0 {
		t.Fatalf("module session has no marker after its locks:\n%s", mod)
	}
	if strings.Index(mod, "LOCK TABLE") > sessions[0].plan.split {
		t.Fatal("module session marks its locks before taking them")
	}
	core := sessions[1].script
	if !strings.Contains(core, "INSERT INTO core.togavsu_carry_commit (job_id) VALUES ('job-x-w3');\n") {
		t.Fatalf("core session has no commit record:\n%s", core)
	}
	if strings.Contains(core, "mod_w.items") || strings.Contains(core, `"mod_w"."items"`) {
		t.Fatalf("core session touches the module's table:\n%s", core)
	}
}

// The most sessions any step needs is what max_prepared_transactions must allow.
func TestCarryWaveMax(t *testing.T) {
	rels, o := carryWaveRels()
	waves, _, err := carryPlanWaves(rels, []CarryItem{carryWaveAdd("core.matters", "m3", "x"), carryWaveAdd("mod_w.items", "d", "m3")}, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := carryWaveMax(waves); got != 2 {
		t.Fatalf("most sessions %d", got)
	}
}

func TestCarryReaderAndWriter(t *testing.T) {
	rels, o := carryWaveRels()
	if got := o.reader(rels["mod_w.items"]); got != "mod" {
		t.Fatalf("reader %q", got)
	}
	if got := o.reader(rels["public.loose"]); got != "" {
		t.Fatalf("reader of a superuser's table %q", got)
	}
	if g, err := o.writer(rels["core.matters"]); err != nil || g != "" {
		t.Fatalf("writer %q %v", g, err)
	}
	if _, err := o.writer(rels["public.loose"]); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("writer of a superuser's table %v", err)
	}
	if got := carryItemRels(rels, []CarryItem{carryWaveDel("core.matters", "m2", "x")}); !slices.ContainsFunc(got, func(r carryRel) bool { return r.full() == "mod_w.items" }) {
		t.Fatalf("a delete's check doesn't read the module's table: %v", got)
	}
}

// An audit row and a replay record go in the step of the record they describe, so a
// later step that fails never leaves them written without it.
func TestCarryPlanWavesHistoryWithItsRecord(t *testing.T) {
	rels, o := carryWaveRels()
	for _, r := range []carryRel{
		{Schema: "core", Name: "audit_log", Kind: "r", Owner: "app",
			Columns: []carryCol{{Name: "id"}, {Name: "entity_id"}}, Key: []string{"id"}},
		{Schema: "core", Name: "core_idempotency", Kind: "r", Owner: "app",
			Columns: []carryCol{{Name: "actor"}, {Name: "operation"}, {Name: "idem_key"}, {Name: "request_hash"}, {Name: "status"}, {Name: "response"}, {Name: "created_at"}},
			Key:     []string{"actor", "operation", "idem_key"}},
	} {
		rels[r.full()] = r
	}
	parent := carryWaveAdd("core.matters", "m3", "x")
	parent.RecordID = "m3"
	child := carryWaveAdd("mod_w.items", "d", "m3")
	child.RecordID = "d"
	audit := CarryItem{Key: "audit-1", Table: "core.audit_log", RecordID: "a1", Op: CarryAdded, History: true,
		KeyColumns: []string{"id"}, SavedColumns: []string{"id", "entity_id"}, Saved: []string{"a1", "d"}}
	replay := CarryItem{Key: "idem-1", Table: "core.core_idempotency", RecordID: "u|create|k1", Op: CarryAdded, History: true, Mirror: true,
		KeyColumns:   []string{"actor", "operation", "idem_key"},
		SavedColumns: []string{"actor", "operation", "idem_key", "request_hash", "status", "response", "created_at"},
		Saved:        []string{"u", "create", "k1", "h", "201", `{"id":"d"}`, "1"}}
	waves, staged, err := carryPlanWaves(rels, []CarryItem{audit, replay, child, parent}, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	if !staged {
		t.Fatal("not staged")
	}
	got := strings.Join(carryWaveKeys(waves), " | ")
	if want := "core=add-m3 | mod=add-d core=audit-1,idem-1"; got != want {
		t.Fatalf("steps\n%s\nwant\n%s", got, want)
	}
	// This reply names both writes. They cannot commit together because the
	// module child needs a parent committed by a different owner first.
	replay.Saved[5] = `[{"id":"m3"},{"id":"d"}]`
	if got, _, err := carryPlanWaves(rels, []CarryItem{audit, replay, child, parent}, nil, o); !errors.Is(err, ErrBadRequest) || len(got) != 0 {
		t.Fatalf("split replay must be refused before any step: %v %v", got, err)
	}
}
