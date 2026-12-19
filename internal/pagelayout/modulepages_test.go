package pagelayout

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Module page ids can't collide with core pages or with another module's pages, and
// the longest one still validates.
func TestModulePageIDs(t *testing.T) {
	longMod := "a" + strings.Repeat("b", 40) + "c"
	longPage := "p" + strings.Repeat("q", domain.ModuleLayoutIDMaxLen-1)
	id := ModulePageID(longMod, longPage)
	if !ValidPageID(id) || !IsModulePage(id) {
		t.Fatalf("longest module page id refused: %s", id)
	}
	if mod, page, ok := SplitModulePage(ModulePageID("a-b", "c")); !ok || mod != "a-b" || page != "c" {
		t.Fatalf("split: %s %s %v", mod, page, ok)
	}
	if ModulePageID("a-b", "c") == ModulePageID("a", "b-c") {
		t.Fatal("two modules' pages share an id")
	}
	for _, bad := range []string{"m.", "m.x", "m.ab.", "m.ab.c.d", "m.AB.c", "m.ab.C", "m.ab." + longPage + "x", "matter.x"} {
		if IsModulePage(bad) || ValidPageID(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
	if !ValidPageID("matter") || IsModulePage("matter") {
		t.Fatal("core page ids keep their rule")
	}
}
