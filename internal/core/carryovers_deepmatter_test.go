package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A note with no matter whose parent is on open matter m-a and points at a file on
// walled matter m-b: the supervisor lists m-b in matters (saved side) or matters_now
// (live side). Either way an admin outside m-b's wall is refused the bring-back.
func TestCarryAllowedRefusesMatterPastParent(t *testing.T) {
	key := strings.Repeat("4", 32)
	for name, it := range map[string]supCarryItem{
		"matters":     {Key: key, Table: "mod_x.notes", RecordID: "n1", MatterID: "m-a", Matters: []string{"m-a", "m-b"}, Op: "added", Status: "pending"},
		"matters_now": {Key: key, Table: "mod_x.notes", RecordID: "n1", MatterID: "m-a", MatterNow: "m-b", MattersNow: []string{"m-b"}, Op: "added", Status: "pending"},
	} {
		d := supCarryDetail{
			supCarry:   supCarry{ID: "carry-x"},
			Items:      []supCarryItem{it},
			SavedWalls: map[string]supSavedWall{"m-b": {Users: []string{"someone-else"}}},
		}
		sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(d)
		}))
		b := &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/bring-back", nil)
		_, _, _, ok := b.carryAllowed(rec, req, domain.Principal{UserID: "admin-1"}, "carry-x", []string{key}, false, "bring back")
		sup.Close()
		if ok || rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("%s: ok %v (%d %s)", name, ok, rec.Code, rec.Body)
		}
	}
}
