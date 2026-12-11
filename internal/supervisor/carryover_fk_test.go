package supervisor

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseDumpReadsForeignKeys(t *testing.T) {
	dump := `COPY core.files (id, matter_id) FROM stdin;
f1	m1
\.

COPY core.file_versions (id, file_id, saved_by) FROM stdin;
v1	f1	u1
\.

ALTER TABLE ONLY core.file_versions
    ADD CONSTRAINT file_versions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY core.file_versions
    ADD CONSTRAINT file_versions_file_id_fkey FOREIGN KEY (file_id) REFERENCES core.files(id) ON DELETE RESTRICT;

ALTER TABLE core.file_versions ADD CONSTRAINT "Saved By" FOREIGN KEY (saved_by) REFERENCES "core"."users" ("id") NOT VALID;

ALTER TABLE ONLY core.file_versions
    ADD CONSTRAINT bad_fkey FOREIGN KEY (missing) REFERENCES core.files(id);

ALTER TABLE ONLY core.files
    ADD CONSTRAINT files_check CHECK ((id <> ''::text));
`
	data, err := ParseDump(strings.NewReader(dump), nil)
	if err != nil {
		t.Fatal(err)
	}
	v := data["core.file_versions"]
	want := []CarryForeignKey{
		{Columns: []string{"file_id"}, RefTable: "core.files", RefColumns: []string{"id"}},
		{Columns: []string{"saved_by"}, RefTable: "core.users", RefColumns: []string{"id"}},
	}
	if !reflect.DeepEqual(v.ForeignKeys, want) {
		t.Fatalf("foreign keys = %+v", v.ForeignKeys)
	}
	if !reflect.DeepEqual(v.Key, []string{"id"}) {
		t.Fatalf("key = %v", v.Key)
	}
	if len(data["core.files"].ForeignKeys) != 0 {
		t.Fatalf("files = %+v", data["core.files"])
	}
}

func TestParseForeignKeyTwoColumns(t *testing.T) {
	name, fk, ok := parseForeignKey("ALTER TABLE ONLY core.payment_plan_occurrences\n    ADD CONSTRAINT occ_fkey FOREIGN KEY (plan_id, processor) REFERENCES core.payment_plans(id, processor);")
	if !ok || name != "core.payment_plan_occurrences" || !reflect.DeepEqual(fk.Columns, []string{"plan_id", "processor"}) || !reflect.DeepEqual(fk.RefColumns, []string{"id", "processor"}) {
		t.Fatalf("%q %+v %v", name, fk, ok)
	}
	if _, _, ok := parseForeignKey("ALTER TABLE ONLY core.a\n    ADD CONSTRAINT a_pkey PRIMARY KEY (id);"); ok {
		t.Fatal("read a primary key as a foreign key")
	}
}

func fk(col, ref string) CarryForeignKey {
	return CarryForeignKey{Columns: []string{col}, RefTable: ref, RefColumns: []string{"id"}}
}

// carryFileData is a matter, a file on it, a version of that file and a rendition of the
// version, linked by foreign keys as the dump declares them.
func carryFileData() CarryData {
	files := carryTable("core.files", []string{"id"}, []string{"id", "matter_id", "name"}, "f1\tm1\tA")
	files.ForeignKeys = []CarryForeignKey{fk("matter_id", "core.matters")}
	versions := carryTable("core.file_versions", []string{"id"}, []string{"id", "saved_by", "file_id", "number"}, "v1\tu1\tf1\t1")
	versions.ForeignKeys = []CarryForeignKey{fk("saved_by", "core.users"), fk("file_id", "core.files")}
	renditions := carryTable("core.file_renditions", []string{"id"}, []string{"id", "file_version_id"}, "r1\tv1")
	renditions.ForeignKeys = []CarryForeignKey{fk("file_version_id", "core.file_versions")}
	return CarryData{
		"core.users":           carryTable("core.users", []string{"id"}, []string{"id", "name"}, "u1\tPat"),
		"core.files":           files,
		"core.file_versions":   versions,
		"core.file_renditions": renditions,
	}
}

func carryByRecord(items []CarryItem) map[string]CarryItem {
	out := map[string]CarryItem{}
	for _, it := range items {
		out[it.Table+"/"+it.RecordID] = it
	}
	return out
}

func TestCarryDiffMatterThroughForeignKey(t *testing.T) {
	saved := carryFileData()
	saved["core.file_versions"].Rows = append(saved["core.file_versions"].Rows, []string{"v2", "u1", "f1", "2"})
	restored := carryFileData()
	got := carryByRecord(CarryDiff(saved, restored))
	if it := got["core.file_versions/v2"]; it.Op != CarryAdded || it.MatterID != "m1" || it.MatterFrom != "" {
		t.Fatalf("version = %+v", it)
	}
}

func TestCarryDiffMatterThroughChain(t *testing.T) {
	saved := carryFileData()
	saved["core.file_renditions"].Rows = append(saved["core.file_renditions"].Rows, []string{"r2", "v1"})
	got := carryByRecord(CarryDiff(saved, carryFileData()))
	if it := got["core.file_renditions/r2"]; it.MatterID != "m1" {
		t.Fatalf("rendition = %+v", it)
	}
	// The parents are only in the restored data: the lookup falls back to it.
	only := CarryData{"core.file_renditions": saved["core.file_renditions"]}
	got = carryByRecord(CarryDiff(only, carryFileData()))
	if it := got["core.file_renditions/r2"]; it.MatterID != "m1" {
		t.Fatalf("rendition from restored parents = %+v", it)
	}
}

func TestCarryDiffMatterCycleEnds(t *testing.T) {
	a := carryTable("m.a", []string{"id"}, []string{"id", "b_id"}, "a1\tb1", "a2\tb1")
	a.ForeignKeys = []CarryForeignKey{fk("b_id", "m.b")}
	b := carryTable("m.b", []string{"id"}, []string{"id", "a_id"}, "b1\ta1")
	b.ForeignKeys = []CarryForeignKey{fk("a_id", "m.a")}
	saved := CarryData{"m.a": a, "m.b": b}
	restored := CarryData{"m.a": carryTable("m.a", []string{"id"}, []string{"id", "b_id"}, "a1\tb1"), "m.b": carryTable("m.b", []string{"id"}, []string{"id", "a_id"}, "b1\ta1")}
	got := carryByRecord(CarryDiff(saved, restored))
	if it, ok := got["m.a/a2"]; !ok || it.MatterID != "" {
		t.Fatalf("cycle = %+v", it)
	}
	// A matter at the end of a chain longer than the cap is not reached.
	long := CarryData{}
	for i := 0; i < carryGraphDepth+2; i++ {
		name := "m.t" + string(rune('a'+i))
		tb := carryTable(name, []string{"id"}, []string{"id", "up"}, "x\tx")
		tb.ForeignKeys = []CarryForeignKey{fk("up", "m.t"+string(rune('a'+i+1)))}
		long[name] = tb
	}
	long["m.t"+string(rune('a'+carryGraphDepth+2))] = carryTable("m.t"+string(rune('a'+carryGraphDepth+2)), []string{"id"}, []string{"id", "matter_id"}, "x\tm9")
	if it := carryByRecord(CarryDiff(long, CarryData{}))["m.ta/x"]; it.MatterID != "" {
		t.Fatalf("followed past the cap: %+v", it)
	}
}

func TestCarryDiffDeletedChildUsesRestoredParent(t *testing.T) {
	// Staff deleted version v1 and moved file f1 to m2 after the backup. The restore put
	// both back; the deleted version belongs to the matter the restored file is on.
	saved := carryFileData()
	saved["core.file_versions"].Rows = nil
	saved["core.file_renditions"].Rows = nil
	saved["core.files"].Rows = [][]string{{"f1", "m2", "A"}}
	got := carryByRecord(CarryDiff(saved, carryFileData()))
	if it := got["core.file_versions/v1"]; it.Op != CarryDeleted || it.MatterID != "m1" {
		t.Fatalf("deleted version = %+v", it)
	}
	if it := got["core.file_renditions/r1"]; it.Op != CarryDeleted || it.MatterID != "m1" {
		t.Fatalf("deleted rendition = %+v", it)
	}
}

func TestCarryDiffMoveSetsMatterFrom(t *testing.T) {
	saved := carryFileData()
	saved["core.files"].Rows = [][]string{{"f1", "m2", "A"}}
	saved["core.file_versions"].Rows = [][]string{{"v1", "u1", "f1", "9"}}
	got := carryByRecord(CarryDiff(saved, carryFileData()))
	if it := got["core.files/f1"]; it.Op != CarryChanged || it.MatterID != "m2" || it.MatterFrom != "m1" {
		t.Fatalf("moved file = %+v", it)
	}
	// A changed version of the moved file: the saved file is on m2, the restored one on m1.
	if it := got["core.file_versions/v1"]; it.Op != CarryChanged || it.MatterID != "m2" || it.MatterFrom != "m1" {
		t.Fatalf("version of moved file = %+v", it)
	}
	// A change that stays on its matter has no MatterFrom.
	saved = carryFileData()
	saved["core.files"].Rows = [][]string{{"f1", "m1", "B"}}
	if it := carryByRecord(CarryDiff(saved, carryFileData()))["core.files/f1"]; it.MatterID != "m1" || it.MatterFrom != "" {
		t.Fatalf("renamed file = %+v", it)
	}
	// A JSON document that moves matters.
	saved = CarryData{"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, []string{"kind", "id", "body"}, `time	t1	{"MatterID":"m2"}`)}
	restored := CarryData{"core.practice_records": carryTable("core.practice_records", []string{"kind", "id"}, []string{"kind", "id", "body"}, `time	t1	{"MatterID":"m1"}`)}
	if it := carryByRecord(CarryDiff(saved, restored))["core.practice_records/t1"]; it.MatterID != "m2" || it.MatterFrom != "m1" {
		t.Fatalf("moved time entry = %+v", it)
	}
}

func TestCarryDiffLinkAcrossMattersAndSchemaLinks(t *testing.T) {
	saved := carryFileData()
	saved["core.files"].Rows = append(saved["core.files"].Rows, []string{"f2", "m2", "B"})
	links := carryTable("core.file_links", []string{"id"}, []string{"id", "from_file_id", "to_file_id"}, "l1\tf1\tf2")
	links.ForeignKeys = []CarryForeignKey{fk("from_file_id", "core.files"), fk("to_file_id", "core.files")}
	saved["core.file_links"] = links
	// core_file_share_links.file_id has no foreign key; carryLinks supplies it.
	saved["core.core_file_share_links"] = carryTable("core.core_file_share_links", []string{"id"}, []string{"id", "file_id"}, "s1\tf2")
	restored := carryFileData()
	restored["core.files"].Rows = append(restored["core.files"].Rows, []string{"f2", "m2", "B"})
	got := carryByRecord(CarryDiff(saved, restored))
	if it := got["core.file_links/l1"]; it.MatterID != "m1" || it.MatterFrom != "m2" {
		t.Fatalf("link across matters = %+v", it)
	}
	if it := got["core.core_file_share_links/s1"]; it.MatterID != "m2" {
		t.Fatalf("share link = %+v", it)
	}
	// The same table name in a module schema gets no schema link.
	mod := CarryData{"mod.core_file_share_links": carryTable("mod.core_file_share_links", []string{"id"}, []string{"id", "file_id"}, "s1\tf2"), "mod.files": carryTable("mod.files", []string{"id"}, []string{"id", "matter_id"}, "f2\tm2")}
	if it := carryByRecord(CarryDiff(mod, CarryData{}))["mod.core_file_share_links/s1"]; it.MatterID != "" {
		t.Fatalf("module table = %+v", it)
	}
}
