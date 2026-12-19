package calsync

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// The connected calendars pages are declared with valid ids and unique panels that
// start shown in the main column, in the order the pages drew before they had panels.
func TestSyncLayoutsDeclareEveryPage(t *testing.T) {
	want := map[string]string{
		PageConnected: "accounts,firm,people,mine,more",
		PageDeleted:   "about,events",
		PageLink:      "event,search,matches",
	}
	for _, pg := range Layouts() {
		if !pagelayout.ValidPageID(pg.ID) || pg.Title == "" {
			t.Fatalf("page %+v", pg)
		}
		var ids []string
		for _, p := range pg.Panels {
			if p.Title == "" || p.Side || p.Hidden || p.Tab != "" {
				t.Fatalf("%s panel %+v", pg.ID, p)
			}
			ids = append(ids, p.ID)
		}
		if strings.Join(ids, ",") != want[pg.ID] {
			t.Fatalf("%s panels %v", pg.ID, ids)
		}
		delete(want, pg.ID)
	}
	if len(want) != 0 {
		t.Fatalf("pages not declared: %v", want)
	}
}

// Connected calendars arranges the admin panels only for an admin.
func TestConnectedPageLeavesOutAdminPanels(t *testing.T) {
	ids := func(pg pagelayout.Page) string {
		var out []string
		for _, p := range pg.Panels {
			out = append(out, p.ID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(viewerPage(PageConnected, page{Data: connectedData{Admin: true}})); got != "accounts,firm,people,mine,more" {
		t.Fatalf("admin page %s", got)
	}
	if got := ids(viewerPage(PageConnected, page{Data: connectedData{}})); got != "mine,more" {
		t.Fatalf("staff page %s", got)
	}
	if got := ids(viewerPage(PageDeleted, page{})); got != "about,events" {
		t.Fatalf("deleted page %s", got)
	}
}
