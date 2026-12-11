package supervisor

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// carryTestGuard is the expect and expect_walls the core builds from d: by key, the
// matters_now each item showed, joined by commas, and the detail's wall versions (an
// empty object when it has none).
func carryTestGuard(d CarryDetail) (map[string]string, map[string]string) {
	expect := map[string]string{}
	for _, it := range d.Items {
		if len(it.MattersNow) > 0 {
			expect[it.Key] = strings.Join(it.MattersNow, ",")
		}
	}
	walls := d.WallVersions
	if walls == nil {
		walls = map[string]string{}
	}
	return expect, walls
}

// carryTestGuardJSON is carryTestGuard for the set as it reads now, as the JSON members
// a request body carries.
func carryTestGuardJSON(t *testing.T, c *Carryover) string {
	t.Helper()
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	expect, walls := carryTestGuard(d)
	a, _ := json.Marshal(expect)
	b, _ := json.Marshal(walls)
	return `"expect":` + string(a) + `,"expect_walls":` + string(b)
}

func carryTestDetailGuard(t *testing.T, c *Carryover) (map[string]string, map[string]string) {
	t.Helper()
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	return carryTestGuard(d)
}

// The review finding: a wall changed after the core checked walls for a leave-out. The
// leave-out (and its undo) is refused with the picked item named, and nothing is
// marked. Checked against the versions read now, it goes ahead.
func TestCarryLeaveOutRefusesStaleWalls(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	db.walls = map[string][]string{"m1": {"wall w1 on m1 for u1"}}
	expect, walls := carryTestDetailGuard(t, c)
	db.walls["m1"] = []string{"wall w1 on m1 for u1", "wall w2 on m1 for u2"}
	_, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u2", expect, walls)
	if got := carryRefused(t, err); strings.Join(got, ",") != "pending" {
		t.Fatalf("refused %v", got)
	}
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "Someone changed who can see these matters") || !strings.Contains(refusal.Message, "leave them out") {
		t.Fatalf("message %v", err)
	}
	if st, _ := c.Store.State(carryTestSet); st.Marks["pending"].State != "" {
		t.Fatalf("a refused leave-out marked the item: %+v", st.Marks["pending"])
	}
	// all is refused the same way.
	if _, err := c.LeaveOutGuarded(t.Context(), carryTestSet, nil, nil, true, false, "u2", expect, walls); !errors.As(err, &refusal) {
		t.Fatalf("all: %v", err)
	}
	// An undo of skip, left out in the fixture, is refused too.
	_, err = c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"skip"}, nil, false, true, "u2", expect, walls)
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "put them back on the list") {
		t.Fatalf("undo: %v", err)
	}
	if st, _ := c.Store.State(carryTestSet); st.Marks["skip"].State != CarryLeftOut {
		t.Fatalf("a refused undo took the mark away: %+v", st.Marks["skip"])
	}

	expect, walls = carryTestDetailGuard(t, c)
	d, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u2", expect, walls)
	if err != nil || carryStatuses(d)["pending"].Status != CarryLeftOut {
		t.Fatalf("%v %+v", err, carryStatuses(d)["pending"])
	}
	if _, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"skip"}, nil, false, true, "u2", expect, walls); err != nil {
		t.Fatal(err)
	}
}

// A leave-out picked by the matters the core read is refused when staff moved the
// record's parent (a file version's file) since. Checked against the matters it
// belongs to now, it goes ahead.
func TestCarryLeaveOutRefusesMovedRecord(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryVersionFixture("m1"))
	expect, walls := carryTestDetailGuard(t, c)
	db.mu.Lock()
	db.live["core.files"].Rows[1][1] = "m2"
	db.mu.Unlock()
	_, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1", expect, walls)
	if got := carryRefused(t, err); strings.Join(got, ",") != "version" {
		t.Fatalf("refused %v", got)
	}
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "Staff moved these records to another matter") {
		t.Fatalf("message %v", err)
	}
	if st, _ := c.Store.State(carryTestSet); st.Marks["version"].State != "" {
		t.Fatalf("a refused leave-out marked the item: %+v", st.Marks["version"])
	}
	expect, walls = carryTestDetailGuard(t, c)
	if expect["version"] != "m2" {
		t.Fatalf("expect %v", expect)
	}
	if _, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1", expect, walls); err != nil {
		t.Fatal(err)
	}
}

// A delete checked against stale walls is refused, naming no keys, and the list stays.
// The check covers left-out work too, since a delete removes it. Checked against the
// versions read now, the delete goes ahead.
func TestCarryDeleteRefusesStaleWalls(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	db.walls = map[string][]string{"m1": {"wall w1 on m1 for u1"}}
	expect, walls := carryTestDetailGuard(t, c)
	delete(db.walls, "m1")
	err := c.DeleteGuarded(t.Context(), carryTestSet, expect, walls)
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || len(refusal.Items) != 0 || !strings.Contains(refusal.Message, "Someone changed who can see matters on this list") {
		t.Fatalf("%v", err)
	}
	if _, err := c.Store.Meta(carryTestSet); err != nil {
		t.Fatalf("a refused delete removed the list: %v", err)
	}
	// A matter the core had no version for is stale too.
	if err := c.DeleteGuarded(t.Context(), carryTestSet, expect, map[string]string{}); !errors.As(err, &refusal) {
		t.Fatalf("no versions: %v", err)
	}
	expect, walls = carryTestDetailGuard(t, c)
	if err := c.DeleteGuarded(t.Context(), carryTestSet, expect, walls); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store.Meta(carryTestSet); !errors.Is(err, ErrNotFound) {
		t.Fatalf("list still there: %v", err)
	}
}

// A delete is refused when staff moved a record on the list since the core checked
// walls, also when that record's item was left out, which the delete would remove.
func TestCarryDeleteRefusesMovedRecord(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryVersionFixture("m1"))
	if err := c.Store.Mark(carryTestSet, []string{"version"}, CarryMark{State: CarryLeftOut, By: "u1"}); err != nil {
		t.Fatal(err)
	}
	expect, walls := carryTestDetailGuard(t, c)
	db.mu.Lock()
	db.live["core.files"].Rows[1][1] = "m2"
	db.mu.Unlock()
	err := c.DeleteGuarded(t.Context(), carryTestSet, expect, walls)
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || len(refusal.Items) != 0 || !strings.Contains(refusal.Message, "Staff moved records on this list") {
		t.Fatalf("%v", err)
	}
	if _, err := c.Store.Meta(carryTestSet); err != nil {
		t.Fatalf("a refused delete removed the list: %v", err)
	}
	expect, walls = carryTestDetailGuard(t, c)
	if err := c.DeleteGuarded(t.Context(), carryTestSet, expect, walls); err != nil {
		t.Fatal(err)
	}
}

// A leave-out or delete without the guard is refused, not run unchecked.
func TestCarryMarkGuardRequired(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	expect, walls := carryTestDetailGuard(t, c)
	if _, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1", nil, walls); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("leave-out without expect: %v", err)
	}
	if _, err := c.LeaveOutGuarded(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1", expect, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("leave-out without expect_walls: %v", err)
	}
	if err := c.DeleteGuarded(t.Context(), carryTestSet, expect, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("delete without expect_walls: %v", err)
	}
	if st, _ := c.Store.State(carryTestSet); st.Marks["pending"].State != "" {
		t.Fatalf("an unguarded leave-out marked the item: %+v", st.Marks["pending"])
	}

	srv := httptest.NewServer(NewMux("local-token", &Operations{Gate: c.Gate, Carryover: c}, nil))
	defer srv.Close()
	base := "/v1/carryovers/" + carryTestSet
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, base + "/leave-out", `{"items":["pending"],"by":"u1"}`},
		{http.MethodPost, base + "/leave-out", `{"items":["pending"],"by":"u1","expect":{}}`},
		{http.MethodDelete, base, ""},
		{http.MethodDelete, base, `{"expect":{}}`},
	} {
		res, body := authJSON(t, srv.URL, req.method, req.path, req.body)
		if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "expect_walls") {
			t.Fatalf("%s %s %s: %d %s", req.method, req.path, req.body, res.StatusCode, body)
		}
	}
	if _, err := c.Store.Meta(carryTestSet); err != nil {
		t.Fatalf("an unguarded delete removed the list: %v", err)
	}
	// The routes answer a stale guard with 422 carryover_not_ready, as a bring-back does.
	res, body := authJSON(t, srv.URL, http.MethodDelete, base, `{"expect":{},"expect_walls":{}}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "carryover_not_ready") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/leave-out", `{"items":["pending"],"by":"u1","expect":{},"expect_walls":{}}`)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"items":["pending"]`) {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	res, body = authJSON(t, srv.URL, http.MethodPost, base+"/leave-out", `{"items":["pending"],"by":"u1",`+carryTestGuardJSON(t, c)+`}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}
