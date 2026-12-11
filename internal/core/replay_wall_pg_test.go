package core

import (
	"net/http"
	"strings"
	"testing"
)

// A saved answer to a repeated Idempotency-Key goes through the matter wall again
// (domain.Policy.ReplayBlocked): staff walled out after the first request gets
// not_found and nothing of the matter, an admin off the wall gets the saved answer,
// and an attorney on the wall gets it too.
func TestIdempotentReplayChecksTheWall(t *testing.T) {
	f := newFin(t)
	matter, _ := f.matter("Synthetic replay matter", "", nil)
	body := map[string]any{"action": "note.synthetic_replay", "record_type": "matter", "record_id": matter, "matter_id": matter, "summary": "Synthetic replay note"}
	post := func(c *client, key string) resp {
		t.Helper()
		return c.do("POST", "/api/v1/events", body, "Idempotency-Key", key)
	}
	first := map[string]resp{}
	for key, c := range map[string]*client{"staff-key": f.staff, "admin-key": f.admin, "attorney-key": f.atty} {
		r := post(c, key)
		if r.code != http.StatusCreated {
			t.Fatalf("%s: %d %s", key, r.code, r.body)
		}
		first[key] = r
	}
	f.admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{f.attyID}})
	if r := post(f.staff, "staff-key"); r.code != http.StatusNotFound || strings.Contains(r.body, "Synthetic replay") || strings.Contains(r.body, matter) {
		t.Fatalf("staff walled out after the first request: %d %s", r.code, r.body)
	}
	for _, tc := range []struct {
		name string
		c    *client
		key  string
	}{{"admin off the wall", f.admin, "admin-key"}, {"attorney on the wall", f.atty, "attorney-key"}} {
		r := post(tc.c, tc.key)
		if r.code != http.StatusCreated || str(t, r.json, "id") != str(t, first[tc.key].json, "id") {
			t.Fatalf("%s: %d %s", tc.name, r.code, r.body)
		}
	}
	var n int
	if err := f.app.Pool.QueryRow(`SELECT COUNT(*) FROM core.events WHERE action = 'note.synthetic_replay'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("a replay wrote: %d %v", n, err)
	}
}
