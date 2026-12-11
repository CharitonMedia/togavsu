//go:build integration

package supervisor

import (
	"context"
	"reflect"
	"testing"
)

// Lookup reads a parent's live row by the raw value a child holds, and the walk reaches
// the matter the parent has now.
func TestCarryLookupReadsLiveParents(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_live CASCADE;
CREATE SCHEMA carry_test_live;
CREATE TABLE carry_test_live.folders (id uuid PRIMARY KEY, matter_id text);
CREATE TABLE carry_test_live.files (id text PRIMARY KEY, folder_id uuid REFERENCES carry_test_live.folders, name text);
CREATE TABLE carry_test_live.versions (id integer PRIMARY KEY, file_id text REFERENCES carry_test_live.files, n integer);
INSERT INTO carry_test_live.folders VALUES ('6f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b', 'm1'), ('7f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b', 'm2');
INSERT INTO carry_test_live.files VALUES (E'f\\1', '6f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b', 'a'), ('f2', NULL, E'tab\there');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_live CASCADE;") })
	ctx := context.Background()

	first, err := c.Lookup(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []CarryForeignKey{{Columns: []string{"file_id"}, RefTable: "carry_test_live.files", RefColumns: []string{"id"}}}
	if got := first.ForeignKeys["carry_test_live.versions"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("versions foreign keys %+v", got)
	}
	if len(first.Found) != 0 {
		t.Fatalf("found %+v", first.Found)
	}

	res, err := c.Lookup(ctx, []CarryLookup{
		{Table: "carry_test_live.files", Column: "id", Values: []string{`f\\1`, "f2", "nope"}},
		// A value the column's type can't read matches nothing and is no error.
		{Table: "carry_test_live.folders", Column: "id", Values: []string{"not-a-uuid", "7f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b"}},
		{Table: "carry_test_live.missing", Column: "id", Values: []string{"x"}},
		{Table: "carry_test_live.files", Column: "no_column", Values: []string{"x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Found) != 4 || res.ForeignKeys["carry_test_live.files"] == nil {
		t.Fatalf("%+v", res)
	}
	files := res.Found[0]
	if !reflect.DeepEqual(files.Columns, []string{"id", "folder_id", "name"}) || len(files.Rows) != 2 {
		t.Fatalf("files %+v", files)
	}
	if got := files.Rows[`f\\1`]; !reflect.DeepEqual(got, []string{`f\\1`, "6f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b", "a"}) {
		t.Fatalf("f1 %q", got)
	}
	if got := files.Rows["f2"]; !reflect.DeepEqual(got, []string{"f2", CarryNull, `tab\there`}) {
		t.Fatalf("f2 %q", got)
	}
	if folders := res.Found[1]; len(folders.Rows) != 1 || folders.Rows["7f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b"][1] != "m2" {
		t.Fatalf("folders %+v", folders)
	}
	if len(res.Found[2].Rows) != 0 || len(res.Found[3].Rows) != 0 {
		t.Fatalf("missing %+v", res.Found[2:])
	}

	// A version saved with file f\1, whose folder is on m1. Staff move the folder's
	// file to the folder on m2.
	schema, err := c.Schema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := []carryLiveStart{{"carry_test_live.versions", []string{"id", "file_id", "n"}, []string{"1", `f\\1`, "3"}}}
	ms, err := carryLiveMatters(ctx, c, schema, start)
	if err != nil || !reflect.DeepEqual(ms, [][]string{{"m1"}}) {
		t.Fatalf("%q %v", ms, err)
	}
	exec(`UPDATE carry_test_live.files SET folder_id = '7f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b' WHERE id = E'f\\1';`)
	ms, err = carryLiveMatters(ctx, c, schema, start)
	if err != nil || !reflect.DeepEqual(ms, [][]string{{"m2"}}) {
		t.Fatalf("%q %v", ms, err)
	}
}
