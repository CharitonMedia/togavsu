package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// carryHistoryDetail is a list with one item on an open matter and history rows the
// supervisor sends beside it: hw and hm (a mirror row) on a matter the saved wall kept
// the caller out of, whose record isn't listed (a download event for a file that didn't
// change); ho on the open matter; hn on no matter. hw and hm were written by job-1.
func carryHistoryDetail() supCarryDetail {
	key := func(c string) string { return strings.Repeat(c, 32) }
	applied := &supCarryMark{State: "applied", Job: "job-1"}
	return supCarryDetail{
		supCarry: supCarry{ID: "carry-x", History: 3},
		Items:    []supCarryItem{{Key: key("1"), Table: "core.practice_records", Kind: "time", MatterID: "m-open", Status: "applied", Mark: applied}},
		SavedWalls: map[string]supSavedWall{
			"m-walled": {Users: []string{"someone-else"}},
		},
		HistoryRows: []supCarryHistory{
			{Key: key("a"), Table: "core.events", Matters: []string{"m-walled"}, Status: "applied", Mark: applied},
			{Key: key("b"), Table: "core.matters", Mirror: true, Matters: []string{"m-walled"}, Status: "applied", Mark: applied},
			{Key: key("c"), Table: "core.audit_log", Matters: []string{"m-open"}, Status: "pending"},
			{Key: key("d"), Table: "core.audit_log", Status: "pending"},
		},
	}
}

// A history or mirror row is walled by the matters it is on, whether or not its record is
// listed: it is left out of the history count and the job's keys and count, and the
// rows never leave the core.
func TestCarryHistoryRowsWalled(t *testing.T) {
	b := &backups{app: &App{}}
	p := domain.Principal{UserID: "admin-1"}
	d := carryHistoryDetail()
	hw, hm, ho, hn := d.HistoryRows[0].Key, d.HistoryRows[1].Key, d.HistoryRows[2].Key, d.HistoryRows[3].Key

	walled := b.carryWalled(t.Context(), p, d)
	if !walled[hw] || !walled[hm] || walled[ho] || walled[hn] || walled[d.Items[0].Key] {
		t.Fatalf("walled %v", walled)
	}

	job := supCarryJob{ID: "job-1", Items: []string{d.Items[0].Key, hw, hm}, Applied: 3}
	shownJob := carryJobShown(job, d, walled)
	if !slices.Equal(shownJob.Items, []string{d.Items[0].Key}) || shownJob.Applied != 1 {
		t.Fatalf("job shown %+v", shownJob)
	}

	d.Job = &job
	shown := b.shownCarry(t.Context(), p, d)
	if shown.History != 2 || !shown.WalledWork || shown.HistoryRows != nil || shown.Job.Applied != 1 {
		t.Fatalf("shown history %d walled %v rows %v job %+v", shown.History, shown.WalledWork, shown.HistoryRows, shown.Job)
	}
	out, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "history_rows") || strings.Contains(string(out), "m-walled") {
		t.Fatalf("history rows left the core: %s", out)
	}
}

// A bring-back names the walled history rows in skip, for all and for named items.
func TestCarryAllowedSkipsWalledHistoryRows(t *testing.T) {
	d := carryHistoryDetail()
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	}))
	defer sup.Close()
	b := &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
	p := domain.Principal{UserID: "admin-1"}
	want := []string{d.HistoryRows[0].Key, d.HistoryRows[1].Key}
	for _, all := range []bool{true, false} {
		var items []string
		if !all {
			items = []string{d.Items[0].Key}
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
		skip, _, _, ok := b.carryAllowed(rec, req, p, "carry-x", items, all, "bring back")
		if !ok || !slices.Equal(skip, want) {
			t.Fatalf("all %v: ok %v skip %v (%d %s)", all, ok, skip, rec.Code, rec.Body)
		}
	}
	// A walled history row named as an item is refused with its key.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
	if _, _, _, ok := b.carryAllowed(rec, req, p, "carry-x", []string{want[0]}, false, "bring back"); ok || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want[0]) {
		t.Fatalf("named walled row: %v %d %s", ok, rec.Code, rec.Body)
	}
}
