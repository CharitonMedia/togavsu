package files

import (
	"reflect"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestSearchFixesPicksMissingAndStaleOnly checks the rebuild's selection without a
// database: a file whose row names its newest Markdown copy is left alone; a missing
// row, a row from an older copy, and a row of a purged file or of a file with no copy
// are each listed once, in file order.
func TestSearchFixesPicksMissingAndStaleOnly(t *testing.T) {
	copies := []searchCopy{
		// fileA is current: its row names copy a2, its newest.
		{File: "fileA", Rendition: "a1", Number: 1, MadeAt: 10},
		{File: "fileA", Rendition: "a2", Number: 2, MadeAt: 20},
		// fileB has no row: a carried copy with nothing written for it.
		{File: "fileB", Rendition: "b1", Number: 1, MadeAt: 10},
		// fileC's row names c1, but c2 came back later with the next number.
		{File: "fileC", Rendition: "c2", Number: 2, MadeAt: 5},
		{File: "fileC", Rendition: "c1", Number: 1, MadeAt: 30},
	}
	held := []searchHeld{
		{File: "fileA", Rendition: "a2"},
		{File: "fileC", Rendition: "c1"},
		// fileD was purged after the backup point; its row came back with the restore.
		{File: "fileD", Rendition: "d1", Purged: true},
		// fileE has no Markdown copy of a live file to keep a row for.
		{File: "fileE", Rendition: "e1"},
	}
	got := searchFixes(copies, held)
	want := []searchFix{
		{File: "fileB", Rendition: "b1"},
		{File: "fileC", Rendition: "c2"},
		{File: "fileD"},
		{File: "fileE"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fixes = %+v, want %+v", got, want)
	}
}

// TestSearchFixesNothingWhenCurrent: a table that matches every newest copy gives no
// work, so a start after a normal day reads no bytes.
func TestSearchFixesNothingWhenCurrent(t *testing.T) {
	copies := []searchCopy{
		{File: "f1", Rendition: "r1", Number: 1},
		{File: "f2", Rendition: "r2", Number: 3},
		{File: "f2", Rendition: "r0", Number: 2},
	}
	held := []searchHeld{{File: "f1", Rendition: "r1"}, {File: "f2", Rendition: "r2"}}
	if got := searchFixes(copies, held); len(got) != 0 {
		t.Fatalf("fixes = %+v, want none", got)
	}
	if got := searchFixes(nil, nil); len(got) != 0 {
		t.Fatalf("fixes on an empty install = %+v", got)
	}
}

// TestNewerCopySettlesTies: the number decides; the time made and then the id only
// settle a tie.
func TestNewerCopySettlesTies(t *testing.T) {
	cases := []struct {
		a, b searchCopy
		want bool
	}{
		{searchCopy{Rendition: "x", Number: 2, MadeAt: 1}, searchCopy{Rendition: "y", Number: 1, MadeAt: 9}, true},
		{searchCopy{Rendition: "x", Number: 1, MadeAt: 9}, searchCopy{Rendition: "y", Number: 2, MadeAt: 1}, false},
		{searchCopy{Rendition: "x", Number: 2, MadeAt: 5}, searchCopy{Rendition: "y", Number: 2, MadeAt: 4}, true},
		{searchCopy{Rendition: "y", Number: 2, MadeAt: 5}, searchCopy{Rendition: "x", Number: 2, MadeAt: 5}, true},
		{searchCopy{Rendition: "x", Number: 2, MadeAt: 5}, searchCopy{Rendition: "y", Number: 2, MadeAt: 5}, false},
	}
	for i, c := range cases {
		if got := newerCopy(c.a, c.b); got != c.want {
			t.Errorf("case %d: newerCopy = %v, want %v", i, got, c.want)
		}
	}
	// The order the rows come in does not change the pick.
	one := []searchCopy{{File: "f", Rendition: domain.ID("r1"), Number: 1}, {File: "f", Rendition: domain.ID("r2"), Number: 2}}
	two := []searchCopy{one[1], one[0]}
	if a, b := searchFixes(one, nil), searchFixes(two, nil); !reflect.DeepEqual(a, b) || a[0].Rendition != "r2" {
		t.Fatalf("picks differ by order: %+v %+v", a, b)
	}
}
