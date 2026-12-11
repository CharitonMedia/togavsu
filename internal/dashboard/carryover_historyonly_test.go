package dashboard

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func TestCarryoverSetHistoryRows(t *testing.T) {
	if got := (CarryoverSet{HistoryReady: 1}).HistoryRows(); got != "1 history row" {
		t.Fatalf("%q", got)
	}
	if got := (CarryoverSet{HistoryReady: 2}).HistoryRows(); got != "2 history rows" {
		t.Fatalf("%q", got)
	}
}

// A list whose only work left is history rows, such as the audit row and timeline event
// a download of an unchanged file leaves, offers Bring back all for them.
func TestCarryoverPanelHistoryOnly(t *testing.T) {
	h, err := NewHandler(nil, nil, nil, nil, nil, os.DirFS("../../web/templates/shell"), os.DirFS("../../web/templates/dashboard"), os.DirFS("../../web/templates/admin"))
	if err != nil {
		t.Fatal(err)
	}
	draw := func(v *BackupsPanel) string {
		t.Helper()
		var b bytes.Buffer
		cell := adminCell{P: pagelayout.Placed{ID: pagelayout.AdminPanelCarryover}, V: adminView{BackupsTab: v}, CSRF: "tok"}
		if err := h.tpl.ExecuteTemplate(&b, "admin-panel-body", cell); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	at := time.Date(2026, 11, 12, 9, 2, 0, 0, time.UTC)
	set := NewCarryoverSet(CarryoverSet{ID: "carry-1", RestoredAt: at, BackupID: "20261112T090000Z-0123456789abcdef", BackupAt: at.Add(-2 * time.Minute), HistoryReady: 2}, nil)
	page := draw(&BackupsPanel{Carryovers: []CarryoverSet{set}})
	for _, want := range []string{
		`action="/admin/backups/carry-bring-back"`, `name="all" value="yes"`, "Bring back 2 history rows",
		"Only history is left to bring back", "Tell staff first", "Togavsu restarts for a moment",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("panel has no %q: %s", want, page)
		}
	}
	// With an item ready too, the button counts the items as before.
	both := NewCarryoverSet(CarryoverSet{ID: "carry-1", RestoredAt: at, BackupID: "20261112T090000Z-0123456789abcdef", HistoryReady: 2},
		[]CarryItemRow{{Key: "k", Label: "time entry", Op: "added", Status: "pending"}})
	if page := draw(&BackupsPanel{Carryovers: []CarryoverSet{both}}); !strings.Contains(page, "Bring back all (1)") || strings.Contains(page, "Only history") {
		t.Fatalf("a list with an item ready: %s", page)
	}
	// Nothing left at all: no Bring back all.
	empty := NewCarryoverSet(CarryoverSet{ID: "carry-1", RestoredAt: at, BackupID: "20261112T090000Z-0123456789abcdef"}, nil)
	if page := draw(&BackupsPanel{Carryovers: []CarryoverSet{empty}}); strings.Contains(page, "carry-bring-back") || strings.Contains(page, "Only history") {
		t.Fatalf("an empty list offers a bring-back: %s", page)
	}
}
