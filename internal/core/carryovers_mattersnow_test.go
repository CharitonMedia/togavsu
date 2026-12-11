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

// The review finding: both files of a saved link moved to two other matters after the
// restore. matter_now names only the first; the second, in matters_now, is walled from
// the admin, so the link is walled, and matters_now never leaves the core.
func TestCarryMattersNowWalled(t *testing.T) {
	b := &backups{app: &App{}}
	p := domain.Principal{UserID: "admin-1"}
	key := strings.Repeat("1", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{{Key: key, Table: "core.file_links", RecordID: "l1", MatterID: "m-a", MatterFrom: "m-b",
			MatterNow: "m-c", MattersNow: []string{"m-c", "m-walled"}, Op: "added", Status: "pending"}},
		SavedWalls: map[string]supSavedWall{"m-walled": {Users: []string{"someone-else"}}},
	}
	if walled := b.carryWalled(t.Context(), p, d); !walled[key] {
		t.Fatalf("a link on a walled matter now isn't walled: %v", walled)
	}
	open := d
	open.SavedWalls = map[string]supSavedWall{}
	open.Items = slices.Clone(d.Items)
	if walled := b.carryWalled(t.Context(), p, open); walled[key] {
		t.Fatalf("a link on open matters is walled: %v", walled)
	}
	shown := b.shownCarry(t.Context(), p, open)
	raw, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "matters_now") || !strings.Contains(string(raw), `"matter_now":"m-c"`) {
		t.Fatalf("shown %s", raw)
	}
}

// carryAllowed sends every matter each item belongs to now back in expect.
func TestCarryAllowedExpectsEveryMatterNow(t *testing.T) {
	k1, k2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{
			{Key: k1, Table: "core.file_links", MatterID: "m-a", MatterNow: "m-d", MattersNow: []string{"m-c", "m-d"}, Op: "added", Status: "pending"},
			{Key: k2, Table: "core.file_versions", MatterID: "m-a", MatterNow: "m-c", Op: "added", Status: "pending"},
		},
		SavedWalls: map[string]supSavedWall{},
	}
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	}))
	defer sup.Close()
	b := &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
	_, _, expect, ok := b.carryAllowed(rec, req, domain.Principal{UserID: "admin-1"}, "carry-x", []string{k1, k2}, false, "bring back")
	if !ok || expect.matters[k1] != "m-c,m-d" || expect.matters[k2] != "m-c" {
		t.Fatalf("ok %v expect %v (%d %s)", ok, expect.matters, rec.Code, rec.Body)
	}
}

// expect carries every matter an item belongs to now, sorted and joined by commas, as
// the supervisor compares them; matter_now alone from a supervisor that sends no list.
func TestCarryNowsOf(t *testing.T) {
	if got := carryNowsOf(supCarryItem{MatterNow: "m-c", MattersNow: []string{"m-z", "m-c"}}); strings.Join(got, ",") != "m-c,m-z" {
		t.Fatalf("%v", got)
	}
	if got := carryNowsOf(supCarryItem{MatterNow: "m-c"}); strings.Join(got, ",") != "m-c" {
		t.Fatalf("%v", got)
	}
	if got := carryNowsOf(supCarryItem{}); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}
