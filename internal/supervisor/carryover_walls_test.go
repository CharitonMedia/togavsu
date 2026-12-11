package supervisor

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// carryWaitJob waits for the running job and returns it as saved.
func carryWaitJob(t *testing.T, c *Carryover, job CarryJob, err error) CarryJob {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The detail names the wall version of every matter its items name, matter_now included.
func TestCarryDetailWallVersions(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryVersionFixture("m2"))
	db.walls = map[string][]string{"m2": {"wall w1 on m2 for u1"}}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if d.WallVersions["m1"] != carryWallVersion(nil) || d.WallVersions["m2"] != carryWallVersion(db.walls["m2"]) || d.WallVersions["m1"] == d.WallVersions["m2"] {
		t.Fatalf("wall versions %v", d.WallVersions)
	}
	if carryWallVersion([]string{"a", "b"}) != carryWallVersion([]string{"b", "a"}) || len(carryWallVersion(nil)) != 16 {
		t.Fatal("a wall version depends on row order or isn't 16 hex digits")
	}
}

// Staff move the parent of a chosen record (a file version's file) to another matter
// after the admin chose it and before the cores stop. The record's row doesn't change,
// but the job follows its parents again and fails with nothing written.
func TestCarryRecheckParentMovedAfterChoosing(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carryVersionFixture("m1"))
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.live["core.files"].Rows[1][1] = "m2"
	}
	job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1", map[string]string{"version": ""})
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Nothing was written") || !strings.Contains(got.Error, "Staff moved 1 of these records to another matter") {
		t.Fatalf("error %q", got.Error)
	}
}

// Staff change the wall of a chosen record's matter after the admin chose it and before
// the cores stop. The job reads the walls again and fails with nothing written.
func TestCarryRecheckWallChangedAfterChoosing(t *testing.T) {
	c, db, rt, _ := testCarryover(t)
	db.walls = map[string][]string{"m1": {"wall w1 on m1 for u1"}}
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.walls["m1"] = []string{"wall w1 on m1 for u1", "wall w2 on m1 for u2"}
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	job, err := c.BringBackGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1", map[string]string{}, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff changed who can see 1 matter these records are on") {
		t.Fatalf("error %q", got.Error)
	}

	// With no expect_walls the job takes the versions it reads when choosing, and a
	// wall deleted before the stop fails it the same way.
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		delete(db.walls, "m1")
	}
	got = carryJobOf(t, c, []string{"pending"}, nil, false, false)
	if got.Status != "failed" || db.applied != nil || !strings.Contains(got.Error, "who can see") {
		t.Fatalf("%+v", got)
	}
}

// The core checked walls on a list whose wall versions are stale: the bring-back is
// refused with the items on the changed matter, and nothing starts. With the versions
// read now it goes ahead and writes.
func TestCarryBringBackRefusesStaleWalls(t *testing.T) {
	c, db, _, order := testCarryover(t)
	db.walls = map[string][]string{"m1": {"wall w1 on m1 for u1"}}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	db.walls["m1"] = nil
	_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"pending", "same"}, nil, false, false, "u1", map[string]string{}, d.WallVersions)
	var refusal *CarryRefusal
	// h1 and h2, the audit rows of pending's record, are on its matter too.
	if got := carryRefused(t, err); strings.Join(got, ",") != "h1,h2,pending,same" {
		t.Fatalf("refused %v", got)
	}
	if !errors.As(err, &refusal) || refusal.Message != "Someone changed who can see these matters since the list was opened. Open the list again before bringing them back." {
		t.Fatalf("message %v", err)
	}
	// A matter the caller has no version for is stale too.
	_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1", map[string]string{}, map[string]string{"m9": "x"})
	if got := carryRefused(t, err); strings.Join(got, ",") != "h1,h2,pending" {
		t.Fatalf("refused %v", got)
	}
	if st, _ := c.Store.State(carryTestSet); len(st.Jobs) != 0 || len(*order) != 0 || db.applied != nil {
		t.Fatalf("a refused bring-back started work: %v", *order)
	}

	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	job, err := c.BringBackGuarded(t.Context(), carryTestSet, []string{"pending", "same"}, nil, false, false, "u1", map[string]string{}, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "completed" || got.Applied != 4 || len(db.applied) != 1 {
		t.Fatalf("%+v %d", got, len(db.applied))
	}
}

// The detail route answers wall_versions, and the bring-back route reads expect_walls.
func TestCarryWallVersionsHTTP(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	db.walls = map[string][]string{"m1": {"wall w1 on m1 for u1"}}
	srv := httptest.NewServer(NewMux("local-token", &Operations{Gate: c.Gate, Carryover: c}, nil))
	defer srv.Close()
	base := "/v1/carryovers/" + carryTestSet
	res, body := authJSON(t, srv.URL, http.MethodGet, base, "")
	var d struct {
		WallVersions map[string]string `json:"wall_versions"`
	}
	if err := json.Unmarshal(body, &d); err != nil || res.StatusCode != http.StatusOK || d.WallVersions["m1"] != carryWallVersion(db.walls["m1"]) {
		t.Fatalf("%d %s %v", res.StatusCode, body, err)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["pending"],"by":"u1","expect":{},"expect_walls":{"m1":"0000000000000000"}}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"items":["h1","h2","pending"]`) || !strings.Contains(string(body), "who can see") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/bring-back", `{"items":["pending"],"by":"u1","expect":{},"expect_walls":{"m1":"`+d.WallVersions["m1"]+`"}}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}
