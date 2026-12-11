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

// carryHistoryOnlyDetail is a list with no item, only history rows the supervisor marks
// ready: a download event and its audit row on a matter the saved wall kept the caller
// out of, an audit row on an open matter, and one on no matter. A row that isn't ready
// (its record stays held) is not counted.
func carryHistoryOnlyDetail() supCarryDetail {
	key := func(c string) string { return strings.Repeat(c, 32) }
	return supCarryDetail{
		supCarry:   supCarry{ID: "carry-x", History: 5},
		Items:      []supCarryItem{},
		SavedWalls: map[string]supSavedWall{"m-walled": {Users: []string{"someone-else"}}},
		HistoryRows: []supCarryHistory{
			{Key: key("a"), Table: "core.events", Matters: []string{"m-walled"}, Status: "pending", Ready: true},
			{Key: key("b"), Table: "core.audit_log", Matters: []string{"m-walled"}, Status: "pending", Ready: true},
			{Key: key("c"), Table: "core.audit_log", Matters: []string{"m-open"}, Status: "pending", Ready: true},
			{Key: key("d"), Table: "core.audit_log", Status: "pending", Ready: true},
			{Key: key("e"), Table: "core.audit_log", Matters: []string{"m-open"}, Status: "pending"},
		},
	}
}

// history_ready counts the ready rows not walled from the caller, so the page can offer
// Bring back all for a list of history rows alone; the rows themselves never leave the
// core.
func TestCarryShownHistoryReady(t *testing.T) {
	b := &backups{app: &App{}}
	p := domain.Principal{UserID: "admin-1"}
	shown := b.shownCarry(t.Context(), p, carryHistoryOnlyDetail())
	if shown.HistoryReady != 2 || shown.History != 3 || !shown.WalledWork {
		t.Fatalf("history ready %d history %d walled %v", shown.HistoryReady, shown.History, shown.WalledWork)
	}
	raw, err := json.Marshal(shown.supCarry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"history_ready":2`) || strings.Contains(string(raw), "m-walled") {
		t.Fatalf("shown %s", raw)
	}
	// A caller every wall lets in sees every ready row.
	open := carryHistoryOnlyDetail()
	open.SavedWalls = map[string]supSavedWall{}
	if got := b.shownCarry(t.Context(), p, open); got.HistoryReady != 4 || got.WalledWork {
		t.Fatalf("open: history ready %d walled %v", got.HistoryReady, got.WalledWork)
	}
}

// Bring back all on a list of history rows alone goes to the supervisor with the walled
// rows in skip, as it does beside items.
func TestCarryAllowedHistoryOnlySkipsWalled(t *testing.T) {
	d := carryHistoryOnlyDetail()
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	}))
	defer sup.Close()
	b := &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
	skip, _, expect, ok := b.carryAllowed(rec, req, domain.Principal{UserID: "admin-1"}, "carry-x", nil, true, "bring back")
	if !ok || !slices.Equal(skip, []string{d.HistoryRows[0].Key, d.HistoryRows[1].Key}) || len(expect.matters) != 0 {
		t.Fatalf("ok %v skip %v expect %v (%d %s)", ok, skip, expect.matters, rec.Code, rec.Body)
	}
}

// A module extension names open matter m-open, and a file it points at moved to a
// walled matter after the restore; the supervisor names that matter in matters_now. The
// extension is walled, and naming it is refused.
func TestCarryOwnMatterItemWalledByMatterNow(t *testing.T) {
	key := strings.Repeat("1", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{{Key: key, Table: "mod_intake.extensions", RecordID: "x1", MatterID: "m-open",
			Matters: []string{"m-open"}, MatterNow: "m-walled", MattersNow: []string{"m-walled"}, Op: "added", Status: "pending"}},
		SavedWalls: map[string]supSavedWall{"m-walled": {Users: []string{"someone-else"}}},
	}
	b := &backups{app: &App{}}
	p := domain.Principal{UserID: "admin-1"}
	if walled := b.carryWalled(t.Context(), p, d); !walled[key] {
		t.Fatalf("an extension on a walled matter now isn't walled: %v", walled)
	}
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	}))
	defer sup.Close()
	b = &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
	if _, _, _, ok := b.carryAllowed(rec, req, p, "carry-x", []string{key}, false, "bring back"); ok || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), key) {
		t.Fatalf("named walled extension: %v %d %s", ok, rec.Code, rec.Body)
	}
	// Bring back all skips it.
	rec = httptest.NewRecorder()
	skip, _, _, ok := b.carryAllowed(rec, req, p, "carry-x", nil, true, "bring back")
	if !ok || !slices.Equal(skip, []string{key}) {
		t.Fatalf("all: ok %v skip %v", ok, skip)
	}
}
