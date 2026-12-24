package pagelayout

import (
	"strings"
	"testing"
)

// The document pages declare valid, distinct page and panel ids, and their default
// arrangement is the page as it always looked: every panel shown, one under another
// in the main column, in the order the page drew them.
func TestDocumentPagesRegistry(t *testing.T) {
	want := map[string]string{
		MatterFilesPageID: "upload folders files",
		FileStoragePageID: "backends moves alerts",
		FilePageID:        "file-summary file-details file-actions file-versions file-history",
	}
	seen := map[string]bool{}
	for _, pg := range DocumentPages() {
		if !ValidPageID(pg.ID) || pg.ID == "home" || seen[pg.ID] {
			t.Fatalf("page id %q", pg.ID)
		}
		seen[pg.ID] = true
		if pg.Admin != (pg.ID == FileStoragePageID) {
			t.Fatalf("page %q admin %v", pg.ID, pg.Admin)
		}
		if pg.Title == "" || len(pg.Tabs) != 0 {
			t.Fatalf("page %q: title %q, tabs %v", pg.ID, pg.Title, pg.Tabs)
		}
		ids := map[string]bool{}
		var order []string
		for _, p := range pg.Panels {
			if !ValidPageID(p.ID) || ids[p.ID] || IsModulePanel(p.ID) || p.Title == "" || p.Module != "" {
				t.Fatalf("page %q panel %+v", pg.ID, p)
			}
			ids[p.ID] = true
			order = append(order, p.ID)
		}
		if got := strings.Join(order, " "); got != want[pg.ID] {
			t.Fatalf("page %q panels %q, want %q", pg.ID, got, want[pg.ID])
		}
		a := Default(pg, "/back")
		if len(a.In("", true, false)) != 0 || len(a.HiddenIn("")) != 0 || a.Tools != "" || a.Back != "/back" {
			t.Fatalf("page %q default arrangement %+v", pg.ID, a)
		}
		for i, p := range a.In("", false, false) {
			if p.Order != i || p.ID != order[i] || !a.Visible(p.ID) {
				t.Fatalf("page %q default place %d: %+v", pg.ID, i, p)
			}
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("pages %v", seen)
	}
}
