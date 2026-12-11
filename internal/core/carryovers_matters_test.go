package core

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A link whose saved row reaches a third matter beyond matter_id and matter_from is
// walled when that matter is, and matters never leaves the core.
func TestCarryMattersWalled(t *testing.T) {
	b := &backups{app: &App{}}
	p := domain.Principal{UserID: "admin-1"}
	key := strings.Repeat("3", 32)
	d := supCarryDetail{
		supCarry: supCarry{ID: "carry-x"},
		Items: []supCarryItem{{Key: key, Table: "core.file_links", RecordID: "l1", MatterID: "m-a", MatterFrom: "m-b",
			Matters: []string{"m-a", "m-b", "m-walled"}, Op: "added", Status: "pending"}},
		SavedWalls: map[string]supSavedWall{"m-walled": {Users: []string{"someone-else"}}},
	}
	if walled := b.carryWalled(t.Context(), p, d); !walled[key] {
		t.Fatalf("a link reaching a walled matter isn't walled: %v", walled)
	}
	open := d
	open.SavedWalls = map[string]supSavedWall{}
	open.Items = slices.Clone(d.Items)
	if walled := b.carryWalled(t.Context(), p, open); walled[key] {
		t.Fatalf("a link on open matters is walled: %v", walled)
	}
	raw, err := json.Marshal(b.shownCarry(t.Context(), p, open))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"matters"`) || !strings.Contains(string(raw), `"matter_from":"m-b"`) {
		t.Fatalf("shown %s", raw)
	}
}
