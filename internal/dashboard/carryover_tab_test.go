package dashboard

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

func TestCarryCount(t *testing.T) {
	for in, want := range map[[2]any]string{
		{1, "time entry"}:               "1 time entry",
		{2, "time entry"}:               "2 time entries",
		{3, "expense"}:                  "3 expenses",
		{2, "trust sign-off"}:           "2 trust sign-offs",
		{2, "record in intake forms"}:   "2 records in intake forms",
		{0, "record"}:                   "0 records",
		{2, "day"}:                      "2 days",
		{2, "approval batch"}:           "2 approval batches",
		{2, "contact address"}:          "2 contact addresses",
		{4, "matter"}:                   "4 matters",
		{2, "record in client portals"}: "2 records in client portals",
	} {
		if got := CarryCount(in[0].(int), in[1].(string)); got != want {
			t.Errorf("CarryCount(%v, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestNewCarryoverSetGroupsByMatter(t *testing.T) {
	s := NewCarryoverSet(CarryoverSet{ID: "carry-1"}, []CarryItemRow{
		{Key: "a", Label: "time entry", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "added", Status: "pending"},
		{Key: "b", Label: "record in intake forms", Op: "added", Status: "waiting"},
		{Key: "c", Label: "trust sign-off", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "changed", Status: "conflict"},
		{Key: "d", Label: "time entry", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "added", Status: "left_out"},
		{Key: "e", Label: "matter", MatterID: "m-9", Op: "added", Status: "pending"},
		{Key: "f", Label: "expense", MatterID: "m-9", Op: "added", Status: "applied"},
		{Key: "g", Label: "expense", MatterID: "m-5", Op: "deleted", Status: "pending"},
		{Key: "h", Label: "time entry", MatterID: "m-1", MatterName: "2026-0001 · Adams trust", Op: "added", Status: "pending"},
	})
	var titles []string
	for _, g := range s.Groups {
		titles = append(titles, g.Title+": "+g.Summary)
	}
	want := []string{
		"2026-0001 · Adams trust: 1 time entry",
		"2026-0002 · Smith estate: 2 time entries, 1 trust sign-off",
		"A matter added after the backup: 1 matter, 1 expense",
		"A matter no longer in Togavsu: 1 expense",
		"Not part of a matter: 1 record in intake forms",
	}
	if strings.Join(titles, "\n") != strings.Join(want, "\n") {
		t.Fatalf("groups:\n%s\nwant:\n%s", strings.Join(titles, "\n"), strings.Join(want, "\n"))
	}
	if s.Total != 8 || s.Ready != 4 || s.Conflicts != 1 || s.Open != 6 || s.Saved() != "8 records" || s.Running() {
		t.Fatalf("counts: total %d ready %d conflicts %d open %d", s.Total, s.Ready, s.Conflicts, s.Open)
	}
}

// The Work saved after a restore panel lists each record with the buttons its status
// allows, hides every button while a bring-back runs, and says so when nothing waits.
func TestCarryoverPanelRenders(t *testing.T) {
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
	set := NewCarryoverSet(CarryoverSet{ID: "carry-1", RestoredAt: at, BackupID: "20261112T090000Z-0123456789abcdef", BackupAt: at.Add(-2 * time.Minute)}, []CarryItemRow{
		{Key: "k-pending", Label: "time entry", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "added", Status: "pending", History: 2},
		{Key: "k-conflict", Label: "trust sign-off", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "changed", Status: "conflict",
			Reason: "This record was changed after the restore."},
		{Key: "k-left", Label: "expense", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "added", Status: "left_out"},
		{Key: "k-wait", Label: "record in intake forms", Op: "added", Status: "waiting"},
		{Key: "k-done", Label: "time entry", MatterID: "m-2", MatterName: "2026-0002 · Smith estate", Op: "added", Status: "applied"},
	})
	page := draw(&BackupsPanel{Carryovers: []CarryoverSet{set}})
	row := func(key string) string {
		t.Helper()
		_, after, ok := strings.Cut(page, `<tr id="carry-`+key+`">`)
		if !ok {
			t.Fatalf("no row for %s: %s", key, page)
		}
		row, _, _ := strings.Cut(after, "</tr>")
		return row
	}
	for _, want := range []string{
		"Togavsu keeps every record staff saved after that backup", "Saved after that backup: 5 records.",
		"2026-0002 · Smith estate: 2 time entries, 1 trust sign-off, 1 expense",
		"Not part of a matter: 1 record in intake forms",
		`name="csrf" value="tok"`, "Bring back all (1)", "Leave out all", "Delete this list", "Tell staff first",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("panel has no %q", want)
		}
	}
	for key, want := range map[string][]string{
		"k-pending":  {"Not brought back yet", "with 2 history rows", ">Bring back<", ">Leave out<"},
		"k-conflict": {"Changed again since the restore", "This record was changed after the restore.", "Bring back anyway", `name="force" value="yes"`, ">Leave out<"},
		"k-left":     {"Left out", ">Bring back<", "Undo leave out"},
		"k-wait":     {"Waiting for an update", "An update is needed first", ">Leave out<"},
		"k-done":     {"Brought back"},
	} {
		r := row(key)
		for _, w := range want {
			if !strings.Contains(r, w) {
				t.Errorf("row %s has no %q: %s", key, w, r)
			}
		}
	}
	for key, not := range map[string][]string{
		"k-pending":  {"Bring back anyway", "Undo leave out"},
		"k-conflict": {">Bring back<"},
		"k-left":     {">Leave out<"},
		"k-wait":     {"Bring back"},
		"k-done":     {"<form"},
	} {
		r := row(key)
		for _, w := range not {
			if strings.Contains(r, w) {
				t.Errorf("row %s has %q: %s", key, w, r)
			}
		}
	}

	set.Job = &CarryJobRow{ID: "job-1", Status: "running"}
	running := draw(&BackupsPanel{Carryovers: []CarryoverSet{set}})
	if strings.Contains(running, "<form") || !strings.Contains(running, "Bringing records back now") {
		t.Fatalf("running list still offers forms: %s", running)
	}
	set.Job = &CarryJobRow{ID: "job-1", Status: "failed", Error: "The database refused a record."}
	if failed := draw(&BackupsPanel{Carryovers: []CarryoverSet{set}}); !strings.Contains(failed, `class="warning" role="status">Last bring-back: Failed, and nothing was written: The database refused a record.`) {
		t.Fatalf("failed job: %s", failed)
	}

	if empty := draw(&BackupsPanel{}); !strings.Contains(empty, "Nothing waiting.") {
		t.Fatalf("empty panel: %s", empty)
	}
	if broken := draw(&BackupsPanel{CarryError: "The supervisor didn't answer."}); strings.Contains(broken, "Nothing waiting.") || !strings.Contains(broken, "The supervisor didn&#39;t answer.") {
		t.Fatalf("error panel: %s", broken)
	}
}

// A record that needs other new work, such as a file and its new version, says so, and
// its Bring back form sends that work with it.
func TestCarryoverPanelBringsBackWhatARecordNeeds(t *testing.T) {
	h, err := NewHandler(nil, nil, nil, nil, nil, os.DirFS("../../web/templates/shell"), os.DirFS("../../web/templates/dashboard"), os.DirFS("../../web/templates/admin"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 12, 9, 2, 0, 0, time.UTC)
	set := NewCarryoverSet(CarryoverSet{ID: "carry-1", RestoredAt: at, BackupID: "20261112T090000Z-0123456789abcdef"}, []CarryItemRow{
		{Key: "k-file", Label: "file", MatterID: "m-2", Op: "added", Status: "pending", Needs: []string{"k-store", "k-version"}},
		{Key: "k-version", Label: "file version", MatterID: "m-2", Op: "added", Status: "pending"},
		{Key: "k-store", Label: "stored file", MatterID: "m-2", Op: "added", Status: "pending"},
	})
	var b bytes.Buffer
	cell := adminCell{P: pagelayout.Placed{ID: pagelayout.AdminPanelCarryover}, V: adminView{BackupsTab: &BackupsPanel{Carryovers: []CarryoverSet{set}}}, CSRF: "tok"}
	if err := h.tpl.ExecuteTemplate(&b, "admin-panel-body", cell); err != nil {
		t.Fatal(err)
	}
	_, row, _ := strings.Cut(b.String(), `<tr id="carry-k-file">`)
	row, _, _ = strings.Cut(row, "</tr>")
	for _, want := range []string{"It needs 2 other new records", ">Bring back with 2 more<",
		`name="item" value="k-file"`, `name="item" value="k-store"`, `name="item" value="k-version"`} {
		if !strings.Contains(row, want) {
			t.Errorf("file row has no %q: %s", want, row)
		}
	}
}
