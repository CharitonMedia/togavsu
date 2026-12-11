package core

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// carryShownKeys are the item keys of a carry-over detail as the core answered it.
func carryShownKeys(t *testing.T, r resp) []string {
	t.Helper()
	raw, _ := r.json["items"].([]any)
	var out []string
	for _, it := range raw {
		m, _ := it.(map[string]any)
		k, _ := m["key"].(string)
		out = append(out, k)
	}
	return out
}

// TestCarryoverSavedWalls covers the review finding: a matter's wall was the same in the
// safety backup and the restored database, so no wall row is in the list, and staff
// removed that wall after the restore. The supervisor's saved_walls still keep an admin
// outside the saved wall from seeing or acting on the saved work on that matter, while
// an admin inside it can. A list from before saved_walls falls back to the wall now.
func TestCarryoverSavedWalls(t *testing.T) {
	app, base, carry, admin, me, _ := carryApp(t)
	inside, insideID := enrollUser(t, app, base, admin, "Ida", "ida@firm.example", domain.RoleAdmin)
	set := "/api/v1/carryovers/" + carrySetA

	// The wall both backups had: only Ida is let in. It stays the same through the
	// restore, so the list holds no wall row for it.
	admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+carry.open+"/wall", map[string]any{"user_ids": []string{string(insideID)}})
	carry.mu.Lock()
	carry.saved = map[string]any{carry.open: map[string]any{"users": []string{string(insideID)}}}
	carry.mu.Unlock()
	// After the restore Ida takes the wall off the matter.
	inside.must(http.StatusOK, "PUT", "/api/v1/matters/"+carry.open+"/wall", map[string]any{"user_ids": []string{}})
	if walled, _ := app.Practice.WallOn(t.Context(), domain.Principal{UserID: me}, domain.ID(carry.open)); walled {
		t.Fatal("the wall is still on the matter")
	}

	// The admin outside the saved wall sees none of the work on that matter.
	d := admin.must(http.StatusOK, "GET", set, nil)
	if keys := carryShownKeys(t, d); slices.Contains(keys, carryTime) || slices.Contains(keys, carrySign) || d.json["walled_work"] != true {
		t.Fatalf("detail shows work the saved wall kept out: %v", keys)
	}
	if strings.Contains(d.body, "saved_walls") || strings.Contains(d.body, string(insideID)) {
		t.Fatalf("the saved walls left the core: %s", d.body)
	}
	before, _ := carry.seen()
	for _, path := range []string{"/bring-back", "/leave-out"} {
		r := admin.do("POST", set+path, map[string]any{"items": []string{carryTime}})
		ks, _ := r.json["items"].([]any)
		if r.code != http.StatusForbidden || len(ks) != 1 || ks[0] != carryTime {
			t.Errorf("%s: %d %s", path, r.code, r.body)
		}
	}
	after, _ := carry.seen()
	for _, c := range after[len(before):] {
		if strings.HasPrefix(c, "POST") {
			t.Fatalf("a walled request reached the supervisor: %v", after[len(before):])
		}
	}
	// all leaves the work on that matter alone.
	admin.must(http.StatusAccepted, "POST", set+"/bring-back", map[string]any{"all": true})
	_, bodies := carry.seen()
	var skip []string
	for _, k := range bodies[len(bodies)-1]["skip"].([]any) {
		skip = append(skip, k.(string))
	}
	for _, k := range []string{carryTime, carrySign, carryWalled} {
		if !slices.Contains(skip, k) {
			t.Fatalf("all skipped %v, not %s", skip, k)
		}
	}
	// The job view leaves out the item, and the list can't be deleted around it.
	job := admin.must(http.StatusOK, "GET", set+"/jobs/"+carryJobA, nil)
	if ks, _ := job.json["items"].([]any); len(ks) != 0 {
		t.Fatalf("job shows walled work: %s", job.body)
	}
	if r := admin.do("DELETE", set, nil); r.code != http.StatusForbidden {
		t.Fatalf("delete: %d %s", r.code, r.body)
	}
	list := items(t, admin.must(http.StatusOK, "GET", "/api/v1/carryovers", nil))
	if c, _ := list[0]["counts"].(map[string]any); c["pending"] != float64(0) || c["conflict"] != float64(0) {
		t.Fatalf("list counts the walled work: %v", list[0])
	}

	// The admin inside the saved wall sees it and can bring it back.
	if keys := carryShownKeys(t, inside.must(http.StatusOK, "GET", set, nil)); !slices.Contains(keys, carryTime) || !slices.Contains(keys, carrySign) {
		t.Fatalf("detail for an admin on the saved wall: %v", keys)
	}
	inside.must(http.StatusAccepted, "POST", set+"/bring-back", map[string]any{"items": []string{carryTime}})
	inside.must(http.StatusOK, "POST", set+"/leave-out", map[string]any{"items": []string{carrySign}})

	// A matter the saved walls don't list had no wall then: only the wall now applies.
	carry.mu.Lock()
	carry.saved = map[string]any{}
	carry.mu.Unlock()
	if keys := carryShownKeys(t, admin.must(http.StatusOK, "GET", set, nil)); !slices.Contains(keys, carryTime) || slices.Contains(keys, carryWalled) {
		t.Fatalf("detail with no saved walls listed: %v", keys)
	}

	// A list saved before saved_walls falls back to the wall now and the wall rows in
	// the list, which is what let the admin in here before the fix.
	carry.mu.Lock()
	carry.saved = nil
	carry.mu.Unlock()
	if keys := carryShownKeys(t, admin.must(http.StatusOK, "GET", set, nil)); !slices.Contains(keys, carryTime) {
		t.Fatalf("detail of a list from before saved_walls: %v", keys)
	}
}
