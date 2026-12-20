package supervisor

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func carryTestRels() map[string]carryRel {
	rels := []carryRel{
		{Schema: "app", Name: "parent", Kind: "r",
			Columns: []carryCol{{Name: "id", Seq: `app.parent_id_seq`}, {Name: "name"}, {Name: "note"}},
			Key:     []string{"id"}},
		{Schema: "app", Name: "child", Kind: "r",
			Columns: []carryCol{{Name: "id"}, {Name: "parent_id"}, {Name: "body"}},
			Key:     []string{"id"},
			Refs:    []carryRelName{{Schema: "app", Name: "parent"}},
			FKs:     []carryFK{{Schema: "app", Name: "parent", Columns: []string{"parent_id"}, RefColumns: []string{"id"}, Del: "a"}}},
		{Schema: "app", Name: "nokey", Kind: "r",
			Columns: []carryCol{{Name: "a"}, {Name: "b"}}},
		{Schema: `we"ird`, Name: `ta"ble`, Kind: "p",
			Columns: []carryCol{{Name: `co"l`}, {Name: "x"}},
			Key:     []string{`co"l`}},
		{Schema: "core", Name: "audit_log", Kind: "r",
			Columns: []carryCol{{Name: "id"}, {Name: "msg"}},
			Key:     []string{"id"}},
	}
	out := map[string]carryRel{}
	for _, r := range rels {
		out[r.full()] = r
	}
	return out
}

func TestCarryQuoting(t *testing.T) {
	rels := carryTestRels()
	r := rels[`we"ird.ta"ble`]
	if got := r.quoted(); got != `"we""ird"."ta""ble"` {
		t.Fatalf("quoted %s", got)
	}
	if got := r.only(); got != `"we""ird"."ta""ble"` {
		t.Fatalf("partitioned only %s", got)
	}
	if got := rels["app.parent"].only(); got != `ONLY "app"."parent"` {
		t.Fatalf("only %s", got)
	}
	if got := carryColumnList([]string{`a"b`, "c d"}, "carry_t"); got != `carry_t."a""b", carry_t."c d"` {
		t.Fatalf("list %s", got)
	}
	if got := carryCopyOut(r); got != `COPY (SELECT "co""l", "x" FROM "we""ird"."ta""ble") TO STDOUT;`+"\n" {
		t.Fatalf("copy %s", got)
	}
	if got := carryLiteral(`o'k`); got != `'o''k'` {
		t.Fatalf("literal %s", got)
	}
	if got := carryLiteral(`a\'b`); got != `E'a\\''b'` {
		t.Fatalf("backslash literal %s", got)
	}
	if got := carryTempName([]string{"carry_item", "carry_item_"}, "carry_item"); got != "carry_item__" {
		t.Fatalf("temp name %s", got)
	}
	if !rels["core.audit_log"].appendOnly() || rels["app.parent"].appendOnly() {
		t.Fatal("append-only")
	}
}

func TestCarrySplit(t *testing.T) {
	out := "m 0\na\tb\n\nm 1\nm end\n"
	blocks, err := carrySplit(out, "m", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(blocks, [][]string{{"a\tb", ""}, nil}) {
		t.Fatalf("blocks %q", blocks)
	}
	for _, bad := range []string{"x\nm 0\nm end\n", "m 0\nrow\n", "m 5\nm end\n", "m end\nlate\n"} {
		if _, err := carrySplit(bad, "m", 2); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if f, err := carryFields("", 0); err != nil || len(f) != 0 {
		t.Fatalf("zero columns %q %v", f, err)
	}
	if _, err := carryFields("a\tb", 3); err == nil {
		t.Fatal("short row accepted")
	}
}

func TestCarryTopo(t *testing.T) {
	rels := carryTestRels()
	if got := carryTopo(rels, []string{"app.child", "app.nokey", "app.parent"}); !reflect.DeepEqual(got, []string{"app.nokey", "app.parent", "app.child"}) {
		t.Fatalf("order %q", got)
	}
	// A cycle falls back to name order.
	rels["app.parent"] = carryRel{Schema: "app", Name: "parent", Refs: []carryRelName{{Schema: "app", Name: "child"}}}
	if got := carryTopo(rels, []string{"app.parent", "app.child"}); !reflect.DeepEqual(got, []string{"app.child", "app.parent"}) {
		t.Fatalf("cycle order %q", got)
	}
}

func TestCarryApplyMarksBillingRowsForReindex(t *testing.T) {
	rels := map[string]carryRel{
		"core.billing_records": {Schema: "core", Name: "billing_records", Kind: "r", Key: []string{"kind", "id"},
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}, {Name: "body"}, {Name: "indexed"}}},
		"core.practice_records": {Schema: "core", Name: "practice_records", Kind: "r", Key: []string{"kind", "id"},
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}, {Name: "body"}}},
	}
	items := []CarryItem{
		{Key: "b", Table: "core.billing_records", Op: CarryAdded, SavedColumns: []string{"kind", "id", "body", "indexed"}, Saved: []string{"time_entry", "t1", "{}", "1"}},
		{Key: "p", Table: "core.practice_records", Op: CarryAdded, SavedColumns: []string{"kind", "id", "body"}, Saved: []string{"time", "t2", "{}"}},
	}
	plan, err := buildCarryApply(rels, items, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	want := `UPDATE "core"."billing_records" AS carry_t SET indexed = 0 FROM pg_temp.carry_0 AS carry_w WHERE carry_t."kind" = carry_w."kind" AND carry_t."id" = carry_w."id";`
	if !strings.Contains(script, want) || strings.Count(script, "SET indexed = 0") != 1 {
		t.Fatalf("script:\n%s", script)
	}
}

func TestCarryMyCaseMappingApplyUpdatesOnlyConflict(t *testing.T) {
	cols := []string{"dataset_id", "case_id", "matter_id", "source_title", "source_practice_area", "source_opened_on", "case_conflict"}
	rels := map[string]carryRel{
		"core.mycase_matter_mapping": {Schema: "core", Name: "mycase_matter_mapping", Kind: "r",
			Columns: []carryCol{{Name: "dataset_id"}, {Name: "case_id"}, {Name: "matter_id"},
				{Name: "source_title"}, {Name: "source_practice_area"}, {Name: "source_opened_on"}, {Name: "case_conflict"}},
			Key: []string{"dataset_id", "case_id"}},
		"core.portable_installation_identity": {Schema: "core", Name: "portable_installation_identity", Kind: "r",
			Columns: []carryCol{{Name: "singleton"}, {Name: "provisional"}, {Name: "registration_recovery"}},
			Key:     []string{"singleton"}},
	}
	changed := CarryItem{Key: "map", Table: "core.mycase_matter_mapping", Op: CarryChanged,
		KeyColumns: []string{"dataset_id", "case_id"}, Fields: []string{"case_conflict"},
		SavedColumns: cols, Saved: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02", "t"},
		RestoredColumns: cols, Restored: []string{"dataset", "case-1", "m1", "Title", "Area", "2026-01-02", "f"}}
	plan, err := buildCarryApply(rels, []CarryItem{changed}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	for _, want := range []string{
		`ON CONFLICT ("dataset_id", "case_id") DO UPDATE SET "case_conflict" = TRUE`,
		`UPDATE core.portable_installation_identity SET provisional = FALSE`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script lacks %s\n%s", want, script)
		}
	}
	for _, banned := range []string{`DO UPDATE SET "dataset_id"`, `DO UPDATE SET "matter_id"`, `DO UPDATE SET "source_title"`} {
		if strings.Contains(script, banned) {
			t.Fatalf("script can replace an immutable mapping field: %s\n%s", banned, script)
		}
	}
	added := CarryItem{Key: "added-map", Table: changed.Table, Op: CarryAdded,
		KeyColumns: changed.KeyColumns, SavedColumns: cols,
		Saved: []string{"dataset", "case-2", "m2", "Title", "Area", "2026-01-02", "f"}}
	for _, items := range [][]CarryItem{{added, changed}, {changed, added}} {
		mixed, err := buildCarryApply(rels, items, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		mixedSQL := mixed.script.b.String()
		if strings.Count(mixedSQL, `INSERT INTO "core"."mycase_matter_mapping"`) != 2 ||
			strings.Count(mixedSQL, `ON CONFLICT ("dataset_id", "case_id") DO UPDATE SET "case_conflict" = TRUE`) != 1 {
			t.Fatalf("mixed mapping writes must have one insert and one conflict update:\n%s", mixedSQL)
		}
	}

	// An older saved mapping is inserted without an upsert.
	addedOld := CarryItem{Key: "old-map", Table: "core.mycase_matter_mapping", Op: CarryAdded,
		KeyColumns:   []string{"dataset_id", "case_id"},
		SavedColumns: cols[:6], Saved: []string{"dataset", "case-2", "m2", "Title", "Area", "2026-01-02"}}
	oldPlan, err := buildCarryApply(rels, []CarryItem{addedOld}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	oldScript := oldPlan.script.b.String()
	if strings.Contains(oldScript, `ON CONFLICT ("dataset_id", "case_id")`) {
		t.Fatalf("an added mapping may update an existing reservation:\n%s", oldScript)
	}
}

func TestCarryMyCaseMappingApplyRefusesImmutableChangesForceAndDeletes(t *testing.T) {
	cols := []string{"dataset_id", "case_id", "matter_id", "source_title", "source_practice_area", "source_opened_on", "case_conflict"}
	rels := map[string]carryRel{
		"core.mycase_matter_mapping": {Schema: "core", Name: "mycase_matter_mapping", Kind: "r",
			Columns: []carryCol{{Name: "dataset_id"}, {Name: "case_id"}, {Name: "matter_id"},
				{Name: "source_title"}, {Name: "source_practice_area"}, {Name: "source_opened_on"}, {Name: "case_conflict"}},
			Key: []string{"dataset_id", "case_id"}},
		"core.portable_installation_identity": {Schema: "core", Name: "portable_installation_identity", Kind: "r",
			Columns: []carryCol{{Name: "singleton"}, {Name: "provisional"}, {Name: "registration_recovery"}},
			Key:     []string{"singleton"}},
	}
	row := func(title, conflict string) []string {
		return []string{"dataset", "case-1", "m1", title, "Area", "2026-01-02", conflict}
	}
	changed := CarryItem{Key: "map", Table: "core.mycase_matter_mapping", Op: CarryChanged,
		KeyColumns: []string{"dataset_id", "case_id"}, Fields: []string{"case_conflict"},
		SavedColumns: cols, Saved: row("Title", "t"), RestoredColumns: cols, Restored: row("Title", "f")}
	if _, err := buildCarryApply(rels, []CarryItem{changed}, map[string]carryLive{"map": {}}, ""); err == nil || !errors.Is(err, ErrBadRequest) {
		t.Fatalf("forced mapping change was accepted: %v", err)
	}
	clear := changed
	clear.Saved, clear.Restored = row("Title", "f"), row("Title", "t")
	if _, err := buildCarryApply(rels, []CarryItem{clear}, nil, ""); err == nil || !errors.Is(err, ErrBadRequest) {
		t.Fatalf("a carry-over row was allowed to clear a block: %v", err)
	}
	immutable := changed
	immutable.Saved, immutable.Fields = row("New", "t"), []string{"source_title", "case_conflict"}
	if _, err := buildCarryApply(rels, []CarryItem{immutable}, nil, ""); err == nil || !errors.Is(err, ErrBadRequest) {
		t.Fatalf("immutable mapping change was accepted: %v", err)
	}
	deleted := CarryItem{Key: "map-delete", Table: "core.mycase_matter_mapping", Op: CarryDeleted,
		KeyColumns: []string{"dataset_id", "case_id"}, RestoredColumns: cols, Restored: row("Title", "f")}
	if _, err := buildCarryApply(rels, []CarryItem{deleted}, nil, ""); err == nil || !errors.Is(err, ErrBadRequest) {
		t.Fatalf("mapping delete was accepted: %v", err)
	}
}

func TestCarryApplyScript(t *testing.T) {
	rels := carryTestRels()
	items := []CarryItem{
		{Key: "c-add", Table: "app.child", Op: CarryAdded, SavedColumns: []string{"id", "parent_id", "body"}, Saved: []string{"11", "3", `a\tb`}},
		{Key: "p-add", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "name", "gone"}, Saved: []string{"3", "three", CarryNull}},
		{Key: "p-chg", Table: "app.parent", Op: CarryChanged, SavedColumns: []string{"id", "name", "gone"}, Saved: []string{"1", "uno", CarryNull},
			RestoredColumns: []string{"id", "name"}, Restored: []string{"1", "one"}},
		{Key: "c-del", Table: "app.child", Op: CarryDeleted, KeyColumns: []string{"id"},
			RestoredColumns: []string{"id", "parent_id", "body"}, Restored: []string{"12", "2", "x"}},
		{Key: "p-del", Table: "app.parent", Op: CarryDeleted, KeyColumns: []string{"id"},
			RestoredColumns: []string{"id", "name"}, Restored: []string{"2", "two"}},
		{Key: "n-del", Table: "app.nokey", Op: CarryDeleted, RestoredColumns: []string{"a", "b"}, Restored: []string{"1", CarryNull},
			Copies: &CarryCopies{Restored: 1, Live: 1}},
		{Key: "l-add", Table: "core.audit_log", Op: CarryAdded, SavedColumns: []string{"id", "msg"}, Saved: []string{"9", "m"}},
	}
	plan, err := buildCarryApply(rels, items, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	want := []string{
		carrySession + "BEGIN;\n",
		// Every table written, and every table that points at one deleted from, is locked,
		// one at a time in name order, each as its owner.
		`WHERE c.oid = '"app"."child"'::regclass;`,
		`EXECUTE format('SET LOCAL ROLE %I', carry_o);`,
		"LOCK TABLE \"app\".\"child\" IN EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		`WHERE c.oid = '"app"."nokey"'::regclass;`,
		"LOCK TABLE \"app\".\"nokey\" IN EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		`WHERE c.oid = '"app"."parent"'::regclass;`,
		"LOCK TABLE \"app\".\"parent\" IN EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		`WHERE c.oid = '"core"."audit_log"'::regclass;`,
		"LOCK TABLE \"core\".\"audit_log\" IN EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		// Each item is checked inside the write, as the table's owner: the changed row
		// still reads as restored.
		`WHERE c.oid = '"app"."parent"'::regclass;`,
		`EXECUTE format('SET LOCAL ROLE %I', carry_o);`,
		`CREATE TEMP TABLE carry_check_2 ON COMMIT DROP AS SELECT "id" AS carry_v0, "name" AS carry_v1 FROM "app"."parent" WITH NO DATA;`,
		"COPY pg_temp.carry_check_2 (carry_v0, carry_v1) FROM STDIN;\n1\tone\n\\.\n",
		`IF EXISTS (SELECT 1 FROM pg_temp.carry_check_2 AS carry_d WHERE NOT EXISTS (SELECT 1 FROM ONLY "app"."parent" AS carry_t WHERE carry_t."id"::text IS NOT DISTINCT FROM carry_d.carry_v0::text AND carry_t."name"::text IS NOT DISTINCT FROM carry_d.carry_v1::text)) THEN RAISE EXCEPTION USING ERRCODE = 'P0001', MESSAGE = 'carry-over row changed before the write';`,
		"RESET ROLE;\n",
		// Parents before children; tables with no parent among them come first, by name.
		// The rows are loaded and written as the table's owner, so a module's domain
		// check never runs as the superuser.
		`WHERE c.oid = '"app"."parent"'::regclass;`,
		`EXECUTE format('SET LOCAL ROLE %I', carry_o);`,
		`CREATE TEMP TABLE carry_0 ON COMMIT DROP AS SELECT "id", "name" FROM "app"."parent" WITH NO DATA;`,
		"COPY pg_temp.carry_0 (\"id\", \"name\") FROM STDIN;\n3\tthree\n1\tuno\n\\.\n",
		`INSERT INTO "app"."parent" ("id", "name") SELECT "id", "name" FROM pg_temp.carry_0 ON CONFLICT ("id") DO UPDATE SET "name" = EXCLUDED."name";`,
		"RESET ROLE;\n",
		`INSERT INTO "core"."audit_log" ("id", "msg") SELECT "id", "msg" FROM pg_temp.carry_1 ON CONFLICT DO NOTHING;`,
		"COPY pg_temp.carry_2 (\"id\", \"parent_id\", \"body\") FROM STDIN;\n11\t3\ta\\tb\n\\.\n",
		`INSERT INTO "app"."child" ("id", "parent_id", "body") SELECT "id", "parent_id", "body" FROM pg_temp.carry_2 ON CONFLICT ("id") DO UPDATE SET "parent_id" = EXCLUDED."parent_id", "body" = EXCLUDED."body";`,
		// Children deleted before parents.
		"COPY pg_temp.carry_3 (\"id\") FROM STDIN;\n12\n\\.\n",
		`DELETE FROM ONLY "app"."child" AS carry_t USING pg_temp.carry_3 AS carry_d WHERE carry_t."id" = carry_d."id";`,
		"COPY pg_temp.carry_4 (\"id\") FROM STDIN;\n2\n\\.\n",
		"RESET ROLE;\n",
		// No row the job keeps may point at a row it deletes: each foreign key that points
		// at the table is looked through, in the session that owns the child table.
		`IF EXISTS (SELECT 1 FROM ONLY "app"."child" AS carry_c JOIN (SELECT carry_t."id" AS carry_p0 FROM ONLY "app"."parent" AS carry_t JOIN pg_temp.carry_4 AS carry_d ON carry_t."id" = carry_d."id") AS carry_k ON carry_c."parent_id" = carry_k.carry_p0) THEN RAISE EXCEPTION USING ERRCODE = 'P0001', MESSAGE = 'carry-over row still referenced by a newer row';`,
		`WHERE c.oid = '"app"."parent"'::regclass;`,
		`EXECUTE format('SET LOCAL ROLE %I', carry_o);`,
		`DELETE FROM ONLY "app"."parent" AS carry_t USING pg_temp.carry_4 AS carry_d WHERE carry_t."id" = carry_d."id";`,
		"RESET ROLE;\n",
		"COPY pg_temp.carry_5 (\"carry_item\", \"a\", \"b\") FROM STDIN;\n0\t1\t\\N\n\\.\n",
		`DELETE FROM ONLY "app"."nokey" AS carry_t WHERE (carry_t.tableoid, carry_t.ctid) = (SELECT carry_s.tableoid, carry_s.ctid FROM ONLY "app"."nokey" AS carry_s, pg_temp.carry_5 AS carry_d WHERE carry_d."carry_item" = 0 AND carry_s."a"::text IS NOT DISTINCT FROM carry_d."a"::text AND carry_s."b"::text IS NOT DISTINCT FROM carry_d."b"::text LIMIT 1);`,
		`SELECT setval('app.parent_id_seq'::regclass, carry_m.m) FROM (SELECT max("id") AS m FROM "app"."parent") AS carry_m, app.parent_id_seq AS carry_s`,
		"COMMIT;\n",
	}
	at := 0
	for _, w := range want {
		i := strings.Index(script[at:], w)
		if i < 0 {
			t.Fatalf("script lacks, in order:\n%s\n\nscript:\n%s", w, script)
		}
		at += i + len(w)
	}
	for _, banned := range []string{"session_replication_role", "DISABLE TRIGGER"} {
		if strings.Contains(script, banned) {
			t.Fatalf("script uses %s", banned)
		}
	}
	if !reflect.DeepEqual(plan.copies["carry_0"], []string{"p-add", "p-chg"}) {
		t.Fatalf("copies %q", plan.copies)
	}
	// psql's error line maps back to the table and the COPY line to the item.
	line := 0
	for i, l := range strings.Split(script, "\n") {
		if strings.HasPrefix(l, "3\tthree") {
			line = i + 1
		}
	}
	got := plan.where("psql:<stdin>:" + strconv.Itoa(line+2) + ": ERROR:  bad\nCONTEXT:  COPY carry_0, line 2, column id: \"1\"\n")
	if got != " on app.parent item p-chg" {
		t.Fatalf("where %q", got)
	}
}

func TestCarryApplyRefuses(t *testing.T) {
	rels := carryTestRels()
	cases := map[string]CarryItem{
		"missing table": {Key: "k", Table: "app.gone", Op: CarryAdded, SavedColumns: []string{"id"}, Saved: []string{"1"}},
		"lost value":    {Key: "k", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "gone"}, Saved: []string{"1", "v"}},
		"no key column": {Key: "k", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"name"}, Saved: []string{"v"}},
		"short row":     {Key: "k", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "name"}, Saved: []string{"1"}},
		"append change": {Key: "k", Table: "core.audit_log", Op: CarryChanged, SavedColumns: []string{"id", "msg"}, Saved: []string{"1", "m"}, RestoredColumns: []string{"id", "msg"}, Restored: []string{"1", "n"}},
		"append delete": {Key: "k", Table: "core.audit_log", Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: []string{"id", "msg"}, Restored: []string{"1", "n"}},
		"nokey change":  {Key: "k", Table: "app.nokey", Op: CarryChanged, SavedColumns: []string{"a", "b"}, Saved: []string{"1", "2"}},
		"raw tab":       {Key: "k", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "name"}, Saved: []string{"1", "a\tb"}},
		"raw newline":   {Key: "k", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "name"}, Saved: []string{"1", "a\nb"}},
		"end marker":    {Key: "k", Table: "app.nokey", Op: CarryAdded, SavedColumns: []string{"a"}, Saved: []string{`\.`}},
		"delete key":    {Key: "k", Table: "app.child", Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: []string{"body"}, Restored: []string{"x"}},
		"bad op":        {Key: "k", Table: "app.parent", Op: "moved", SavedColumns: []string{"id"}, Saved: []string{"1"}},
	}
	for name, it := range cases {
		if _, err := buildCarryApply(rels, []CarryItem{it}, nil, ""); err == nil || !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: error %v", name, err)
		}
	}
}

func TestCarryRowsScript(t *testing.T) {
	rels := carryTestRels()
	items := []CarryItem{
		{Key: "a", Table: "app.parent", KeyColumns: []string{"id"}, SavedColumns: []string{"id", "name"}, Saved: []string{"3", "x"}},
		{Key: "b", Table: "app.parent", KeyColumns: []string{"id"}, RestoredColumns: []string{"id", "name"}, Restored: []string{"1", "y"}},
		{Key: "c", Table: "app.nokey", RestoredColumns: []string{"a", "b"}, Restored: []string{"1", "2"}},
		{Key: "d", Table: "app.gone", KeyColumns: []string{"id"}, Saved: []string{"1"}, SavedColumns: []string{"id"}},
	}
	plan, err := buildCarryRows(rels, items, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.groups) != 1 || len(plan.groups[0].items) != 2 || len(plan.whole["app.nokey"]) != 1 {
		t.Fatalf("plan %+v", plan)
	}
	for _, w := range []string{
		"COPY pg_temp.carry_rows_0 (\"carry_item\", \"id\") FROM STDIN;\n0\t3\n1\t1\n\\.\n",
		`COPY (SELECT carry_d."carry_item", carry_t."id", carry_t."name", carry_t."note" FROM ONLY "app"."parent" AS carry_t JOIN pg_temp.carry_rows_0 AS carry_d ON carry_t."id" = carry_d."id") TO STDOUT;`,
		"ROLLBACK;\n",
	} {
		if !strings.Contains(plan.script, w) {
			t.Fatalf("script lacks %s\n%s", w, plan.script)
		}
	}
	live := carryIndex([]string{"id", "name", "note"})
	if got := carryProject([]string{"name", "gone", "id"}, live, []string{"1", "n", "z"}); !reflect.DeepEqual(got, []string{"n", CarryNull, "1"}) {
		t.Fatalf("project %q", got)
	}
	if !carryWholeMatch([]string{"a", "gone"}, []string{"1", "x"}, carryIndex([]string{"a", "b"}), []string{"1", "2"}) {
		t.Fatal("whole-row match on shared columns failed")
	}
	if carryWholeMatch([]string{"a"}, []string{"1"}, carryIndex([]string{"a"}), []string{"2"}) {
		t.Fatal("different rows matched")
	}
}

func TestCarryPsqlErrorKeepsNoRowValues(t *testing.T) {
	cases := map[string]string{
		"psql:<stdin>:12: ERROR:  duplicate key value violates unique constraint \"clients_email_key\"\nDETAIL:  Key (email)=(jane.secret@example.com) already exists.\n":                                  "the change breaks the unique rule clients_email_key",
		"psql:<stdin>:9: ERROR:  insert or update on table \"files\" violates foreign key constraint \"files_matter_id_fkey\"\nDETAIL:  Key (matter_id)=(m-hidden) is not present in table \"matters\".\n": "the change breaks the foreign key rule files_matter_id_fkey",
		"psql:<stdin>:4: ERROR:  null value in column \"name\" of relation \"contacts\" violates not-null constraint\nDETAIL:  Failing row contains (c1, null, Jane Doe SSN 123).\n":                       "a required value is missing",
		"psql:<stdin>:4: ERROR:  invalid input syntax for type integer: \"Jane Doe\"\n":                                                                                                                    "a value has the wrong form for its column",
		"psql:<stdin>:4: ERROR:  something new about \"Jane Doe\"\n":                                                                                                                                       "the database refused the change",
		"psql: error: connection to server at \"db\" (10.0.0.2), port 5432 failed: Connection refused\n":                                                                                                   "the database connection failed",
		"": "no error text",
	}
	for in, want := range cases {
		got := carryPsqlError(in)
		if got != want {
			t.Errorf("carryPsqlError(%q) = %q, want %q", in, got, want)
		}
		for _, leak := range []string{"jane.secret", "m-hidden", "Jane Doe", "123"} {
			if strings.Contains(got, leak) {
				t.Errorf("carryPsqlError(%q) leaked %q", in, leak)
			}
		}
	}
}

func TestCarryStorageCheckLocksEffectiveDestinationBeforeWrite(t *testing.T) {
	rels := map[string]carryRel{
		"core.storage_backends": {Schema: "core", Name: "storage_backends", Kind: "r"},
		carryLocationTable:      {Schema: "core", Name: "file_object_locations", Kind: "r"},
		"core.file_versions": {Schema: "core", Name: "file_versions", Kind: "r",
			Key: []string{"id"}, Columns: []carryCol{{Name: "id"}}},
	}
	part := carryPart{
		items: []CarryItem{
			{Key: "carried-location", Table: "core.file_versions", Op: CarryAdded, SavedColumns: []string{"id"}, Saved: []string{"v1"}},
			{Key: "live-location", Table: "core.file_versions", Op: CarryAdded, SavedColumns: []string{"id"}, Saved: []string{"v2"}},
		},
		storage: map[string]carryStorageCheck{
			"carried-location": {object: CarryObject{ObjectID: "v1", BackendID: "original", Location: &CarryObjectLocation{BackendID: "moved"}}, version: "-:10"},
			"live-location":    {object: CarryObject{ObjectID: "v2", BackendID: "fallback"}, version: "12:13"},
		},
	}
	plan, err := buildCarryPart(rels, part, nil)
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	for _, want := range []string{
		"BEGIN ISOLATION LEVEL READ COMMITTED;",
		`LOCK TABLE "core"."file_object_locations" IN SHARE MODE NOWAIT;`,
		`LOCK TABLE "core"."storage_backends" IN SHARE MODE NOWAIT;`,
		`FROM (VALUES (0,'moved',NULL::text),(1,'fallback','v2'))`,
		`backend.id = coalesce(loc.storage_backend_id, want.backend_id)`,
		`IS DISTINCT FROM ARRAY['-:10','12:13']::text[]`,
		carryStorageChanged,
		`INSERT INTO "core"."file_versions"`,
		"COMMIT;",
	} {
		at := strings.Index(script, want)
		if at < 0 {
			t.Fatalf("missing or out of order: %s\n%s", want, plan.script.b.String())
		}
		script = script[at+len(want):]
	}
}
