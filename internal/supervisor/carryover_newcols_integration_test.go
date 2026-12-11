//go:build integration

package supervisor

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// An update added columns to tables the restore had loaded without them. Rows reads
// each column a bring-back writes, the restored ones and the added ones, and the
// conflict check holds the added ones to the defaults the live catalog declares.
func TestCarryNewColumnsLiveRows(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_newcols CASCADE;
CREATE SCHEMA carry_test_newcols;
CREATE DOMAIN carry_test_newcols.tag AS text DEFAULT 'dom';
CREATE TABLE carry_test_newcols.docs (id text PRIMARY KEY, body text);
CREATE TABLE carry_test_newcols.loose (a text, b integer);
INSERT INTO carry_test_newcols.docs VALUES ('d1', 'old'), ('d2', 'old'), ('d3', 'old'), ('d4', 'old');
INSERT INTO carry_test_newcols.loose VALUES ('k1', 1);
ALTER TABLE carry_test_newcols.docs
  ADD COLUMN label text NOT NULL DEFAULT 'x',
  ADD COLUMN n numeric(10,2) DEFAULT 0,
  ADD COLUMN at timestamp with time zone DEFAULT now(),
  ADD COLUMN kind carry_test_newcols.tag,
  ADD COLUMN note text;
ALTER TABLE carry_test_newcols.loose ADD COLUMN c text DEFAULT 'y';
UPDATE carry_test_newcols.docs SET label = 'typed' WHERE id = 'd2';
UPDATE carry_test_newcols.docs SET note = E'tab\there' WHERE id = 'd4';`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_newcols CASCADE;") })
	ctx := context.Background()
	dt, lt := "carry_test_newcols.docs", "carry_test_newcols.loose"
	doc := func(key, id string, saved ...string) CarryItem {
		return CarryItem{Key: key, Table: dt, RecordID: id, Op: CarryChanged, KeyColumns: []string{"id"},
			SavedColumns: saved, Saved: carryNewColsSaved(id, saved),
			RestoredColumns: []string{"id", "body"}, Restored: []string{id, "old"}}
	}
	items := []CarryItem{
		doc("at-default", "d1", "id", "body", "label", "n", "kind", "note"),
		doc("staff-label", "d2", "id", "body", "label"),
		doc("volatile", "d3", "id", "body", "at"),
		doc("staff-note", "d4", "id", "body", "note"),
		{Key: "whole", Table: lt, RecordID: "k1", Op: CarryChanged,
			SavedColumns: []string{"a", "b", "c"}, Saved: []string{"k1", "2", "z"},
			RestoredColumns: []string{"a", "b"}, Restored: []string{"k1", "1"}},
	}
	rows, err := c.Rows(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	// The stamp now() wrote, as COPY writes it under the ISO DateStyle Rows sets.
	stamp := carryQuery(t, c, "SET DateStyle = ISO; SELECT at FROM carry_test_newcols.docs WHERE id = 'd3'")
	if len(stamp) == 0 || stamp[len(stamp)-1] == "" {
		t.Fatalf("at %q", stamp)
	}
	stamp = stamp[len(stamp)-1:]
	want := map[string][]string{
		"at-default":  {"d1", "old", "x", "0.00", "dom", CarryNull},
		"staff-label": {"d2", "old", "typed"},
		"volatile":    {"d3", "old", stamp[0]},
		"staff-note":  {"d4", "old", `tab\there`},
		// A row with no key ends with how many live rows read the same.
		"whole": {"k1", "1", "y", "1"},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows %q, want %q", rows, want)
	}
	schema, err := c.Schema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantDefs := CarryDefaults{
		"id":    {known: true, null: true},
		"body":  {known: true, null: true},
		"label": {known: true, val: "x"},
		"n":     {known: true, val: "0", num: true},
		"at":    {},
		"kind":  {known: true, val: "dom"},
		"note":  {known: true, null: true},
	}
	if got := schema[dt].Defaults; !reflect.DeepEqual(got, wantDefs) {
		t.Fatalf("defaults %+v", got)
	}
	reasons := map[string]string{
		"at-default":  "",
		"staff-label": "column label",
		"volatile":    "can't check",
		"staff-note":  "column note",
		"whole":       "",
	}
	for _, it := range items {
		row, found := rows[it.Key]
		got := carryConflict(it, schema[it.Table], row, found)
		if w := reasons[it.Key]; (w == "") != (got == "") || !strings.Contains(got, w) {
			t.Errorf("%s: conflict %q, want %q", it.Key, got, w)
		}
	}
}

// carryNewColsSaved is a saved row for id with a value in each column after id.
func carryNewColsSaved(id string, cols []string) []string {
	out := []string{id}
	for _, c := range cols[1:] {
		out = append(out, "saved "+c)
	}
	return out
}
