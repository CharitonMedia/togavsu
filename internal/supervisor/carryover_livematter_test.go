package supervisor

import "testing"

var (
	carryFileCols    = []string{"id", "matter_id", "name"}
	carryVersionCols = []string{"id", "file_id", "name"}
)

// carryLinksFor gives the links the dump side follows, in the same order.
func TestCarryLinksForMatchesGraph(t *testing.T) {
	tbl := &CarryTable{Name: "core.invoice_lines", Columns: []string{"id", "b_id", "a_id", "time_entry_id"},
		ForeignKeys: []CarryForeignKey{
			{Columns: []string{"a_id"}, RefTable: "core.a", RefColumns: []string{"id"}},
			{Columns: []string{"b_id"}, RefTable: "core.b", RefColumns: []string{"id"}},
			{Columns: []string{"a_id", "b_id"}, RefTable: "core.ab", RefColumns: []string{"a", "b"}},
		}}
	g := newCarryGraph(CarryData{tbl.Name: tbl}, CarryData{})
	got := carryLinksFor(tbl.Name, tbl.Columns, tbl.ForeignKeys)
	want := g.linksOf(tbl.Name)
	if len(got) != 4 || len(got) != len(want) {
		t.Fatalf("%v %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%v %v", got, want)
		}
	}
	if got[0].col != "b_id" || got[2].parent != "core.time_entries" {
		t.Fatalf("%v", got)
	}
}
