package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// carryGuardOf decodes a supervisor request body as the supervisor reads it and returns
// its expect and expect_walls; a member that is absent or null decodes as nil.
func carryGuardOf(t *testing.T, body map[string]any) (map[string]string, map[string]string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Expect      map[string]string `json:"expect"`
		ExpectWalls map[string]string `json:"expect_walls"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got.Expect, got.ExpectWalls
}

// The review finding: a leave-out sends the matters and wall versions the core checked
// walls against, as a bring-back does, so the supervisor refuses it when a record moved
// or a wall changed after the check.
func TestCarryLeaveOutRequestCarriesGuard(t *testing.T) {
	k1, k2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{
			{Key: k1, Table: "core.file_links", MatterID: "m-a", MatterNow: "m-d", MattersNow: []string{"m-c", "m-d"}, Op: "added", Status: "pending"},
			{Key: k2, Table: "core.notes", MatterID: "m-a", Op: "added", Status: "pending"},
		},
		WallVersions: map[string]string{"m-a": "v-a", "m-c": "v-c", "m-d": "v-d"},
		SavedWalls:   map[string]supSavedWall{},
	}
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d)
	}))
	defer sup.Close()
	b := &backups{app: &App{}, url: sup.URL, secret: "s", client: sup.Client()}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/carryovers/carry-x/leave-out", nil)
	skip, _, expect, ok := b.carryAllowed(rec, req, domain.Principal{UserID: "admin-1"}, "carry-x", []string{k1, k2}, false, "leave out")
	if !ok {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := carryLeaveOutRequest([]string{k1, k2}, skip, false, true, "admin-1", expect)
	if body["undo"] != true || body["by"] != "admin-1" {
		t.Fatalf("body %v", body)
	}
	matters, walls := carryGuardOf(t, body)
	if len(matters) != 1 || matters[k1] != "m-c,m-d" {
		t.Fatalf("expect %v", matters)
	}
	if len(walls) != 3 || walls["m-a"] != "v-a" || walls["m-c"] != "v-c" || walls["m-d"] != "v-d" {
		t.Fatalf("expect_walls %v", walls)
	}

	// A list whose detail names no wall versions still sends both, empty, since the
	// supervisor refuses a leave-out without them.
	matters, walls = carryGuardOf(t, carryLeaveOutRequest(nil, nil, true, false, "admin-1", carryExpect{}))
	if matters == nil || walls == nil || len(matters) != 0 || len(walls) != 0 {
		t.Fatalf("empty guard: expect %v expect_walls %v", matters, walls)
	}
}

// A delete sends the guard built from the list the core checked walls on, covering
// every item on it, left out ones included.
func TestCarryDeleteRequestCarriesGuard(t *testing.T) {
	k1, k2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{
			{Key: k1, Table: "core.file_versions", MatterID: "m-a", MatterNow: "m-b", MattersNow: []string{"m-b"}, Op: "added", Status: "left_out"},
			{Key: k2, Table: "core.notes", MatterID: "m-a", Op: "added", Status: "pending"},
		},
		WallVersions: map[string]string{"m-a": "v-a", "m-b": "v-b"},
	}
	matters, walls := carryGuardOf(t, carryDeleteRequest(d))
	if len(matters) != 1 || matters[k1] != "m-b" {
		t.Fatalf("expect %v", matters)
	}
	if len(walls) != 2 || walls["m-a"] != "v-a" || walls["m-b"] != "v-b" {
		t.Fatalf("expect_walls %v", walls)
	}
	matters, walls = carryGuardOf(t, carryDeleteRequest(supCarryDetail{supCarry: supCarry{ID: "carry-x"}}))
	if matters == nil || walls == nil {
		t.Fatalf("empty guard: expect %v expect_walls %v", matters, walls)
	}
}
