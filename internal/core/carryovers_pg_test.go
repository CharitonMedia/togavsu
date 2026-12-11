package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const (
	carrySetA   = "carry-20261112T090200Z-00000000000000bb"
	carryMiss   = "carry-20261101T000000Z-0000000000000000"
	carryJobA   = "job-20261112T100000Z-00000000000000cc"
	carryTime   = "0123456789abcdef0123456789abcdef"
	carrySign   = "1123456789abcdef0123456789abcdef"
	carryWalled = "2123456789abcdef0123456789abcdef" // on the matter walled from the admin
	carryModule = "3123456789abcdef0123456789abcdef"
	carryBusy   = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	carryNotYet = "ffffffffffffffffffffffffffffffff"
)

// fakeCarry answers the supervisor's carry-over routes for one list and records what
// reached it. Its items name the matters set before the first read.
type fakeCarry struct {
	mu       sync.Mutex
	open     string // a matter with no wall
	walled   string // a matter walled to someone else, with the admin outside it
	calls    []string
	bodies   []map[string]any
	deleted  bool
	leftOut  map[string]bool
	jobState string
	extra    []any // more items for the detail
	// locked are more lists, older than carrySetA, that the supervisor can't open with
	// the backup passphrase it reads now: listed, with each detail 409 carryover_unreadable.
	locked []string
}

func (f *fakeCarry) detail() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	status := func(key, def string) string {
		if f.leftOut[key] {
			return "left_out"
		}
		return def
	}
	out := map[string]any{
		"id": carrySetA, "restore_id": "restore-20261112T090200Z-00000000000000bb", "backup_id": "20261112T090000Z-0123456789abcdef",
		"safety_backup_id": "20261112T090100Z-00000000000000aa", "created_at": "2026-11-12T09:02:00Z",
		"counts": map[string]int{"pending": 2, "applied": 0, "waiting": 1, "conflict": 1, "left_out": 0, "refused": 0}, "history": 3,
		"job": map[string]any{"id": carryJobA, "carryover_id": carrySetA, "status": f.jobState, "items": []string{carryTime},
			"started": "2026-11-12T10:00:00Z", "finished": "0001-01-01T00:00:00Z", "applied": 0},
		"items": append([]any{
			map[string]any{"key": carryTime, "table": "core.billing_records", "kind": "time_entry", "record_id": "t-1", "matter_id": f.open,
				"op": "added", "status": status(carryTime, "pending"), "history_count": 2},
			map[string]any{"key": carrySign, "table": "core.trust_reconciliation_signoffs", "record_id": "s-1", "matter_id": f.open,
				"op": "changed", "fields": []string{"signed_at"}, "status": status(carrySign, "conflict"),
				"reason": "This record was changed after the restore. Bringing it back would replace that change.", "history_count": 1},
			map[string]any{"key": carryWalled, "table": "core.billing_records", "kind": "expense", "record_id": "e-1", "matter_id": f.walled,
				"op": "added", "status": status(carryWalled, "pending"), "history_count": 0},
			map[string]any{"key": carryModule, "table": "intake.intake_forms", "record_id": "f-1", "op": "added", "status": "waiting",
				"reason": "This version has no intake.intake_forms table yet. The record waits for an update that adds it.", "history_count": 0},
		}, f.extra...),
	}
	return out
}

func (f *fakeCarry) routes(mux *http.ServeMux) {
	note := func(r *http.Request, body map[string]any) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if body != nil {
			f.bodies = append(f.bodies, body)
		}
		f.mu.Unlock()
	}
	known := func(w http.ResponseWriter, r *http.Request) bool {
		if r.PathValue("id") != carrySetA {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such carry-over"})
			return false
		}
		return true
	}
	mux.HandleFunc("GET /v1/carryovers", func(w http.ResponseWriter, r *http.Request) {
		note(r, nil)
		f.mu.Lock()
		gone := f.deleted
		f.mu.Unlock()
		list := []any{}
		if !gone {
			d := f.detail()
			delete(d, "items")
			list = append(list, d)
		}
		f.mu.Lock()
		for _, id := range f.locked {
			list = append(list, map[string]any{"id": id, "restore_id": "restore-" + strings.TrimPrefix(id, "carry-"),
				"backup_id": "20261001T090000Z-0123456789abcdef", "safety_backup_id": "20261001T090100Z-00000000000000aa",
				"created_at": "2026-10-01T09:02:00Z", "counts": map[string]int{"pending": 5}, "history": 2})
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"carryovers": list})
	})
	mux.HandleFunc("GET /v1/carryovers/{id}", func(w http.ResponseWriter, r *http.Request) {
		note(r, nil)
		f.mu.Lock()
		locked := slices.Contains(f.locked, r.PathValue("id"))
		f.mu.Unlock()
		if locked {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "carryover_unreadable",
				"message": "this carry-over list can't be opened with the current backup passphrase"})
			return
		}
		if known(w, r) {
			writeJSON(w, http.StatusOK, f.detail())
		}
	})
	mux.HandleFunc("GET /v1/carryovers/{id}/jobs/{job}", func(w http.ResponseWriter, r *http.Request) {
		note(r, nil)
		if !known(w, r) {
			return
		}
		if r.PathValue("job") != carryJobA {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such job"})
			return
		}
		writeJSON(w, http.StatusOK, f.detail()["job"])
	})
	mux.HandleFunc("POST /v1/carryovers/{id}/bring-back", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		note(r, body)
		if !known(w, r) {
			return
		}
		items, _ := body["items"].([]any)
		for _, it := range items {
			switch it {
			case carryNotYet:
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "carryover_not_ready", "message": "these items can't be brought back as asked", "items": []string{carryNotYet}})
				return
			case carryBusy:
				writeJSON(w, http.StatusConflict, map[string]string{"error": "operation_in_progress", "message": "another backup job is running"})
				return
			}
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"id": carryJobA, "carryover_id": carrySetA, "status": "running", "items": items,
			"by": body["by"], "started": "2026-11-12T10:00:00Z", "finished": "0001-01-01T00:00:00Z", "applied": 0})
	})
	mux.HandleFunc("POST /v1/carryovers/{id}/leave-out", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		note(r, body)
		if !known(w, r) {
			return
		}
		items, _ := body["items"].([]any)
		f.mu.Lock()
		for _, it := range items {
			f.leftOut[it.(string)] = body["undo"] != true
		}
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, f.detail())
	})
	mux.HandleFunc("DELETE /v1/carryovers/{id}", func(w http.ResponseWriter, r *http.Request) {
		// A delete carries no body; one that came would be recorded.
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		note(r, body)
		if !known(w, r) {
			return
		}
		f.mu.Lock()
		f.deleted = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
}

func (f *fakeCarry) seen() ([]string, []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]map[string]any(nil), f.bodies...)
}

// carryApp opens a core on a supervisor that answers the backup routes and the
// carry-over routes, and returns the core's URL, the fake, an admin and their user id,
// and a staff user.
func carryApp(t *testing.T) (*App, string, *fakeCarry, *client, domain.ID, *client) {
	t.Helper()
	carry := &fakeCarry{leftOut: map[string]bool{}, jobState: "completed"}
	inner := (&fakeSupervisor{dests: map[string]map[string]any{}}).handler(t)
	carryMux := http.NewServeMux()
	carry.routes(carryMux)
	supSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/carryovers") {
			if r.Header.Get("Authorization") != "Bearer "+supSecret {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			carryMux.ServeHTTP(w, r)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(supSrv.Close)
	dsn := testDSN(t)
	passFile := filepath.Join(t.TempDir(), "backup_passphrase")
	if err := os.WriteFile(passFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		SupervisorURL: supSrv.URL, SupervisorSecret: supSecret, BackupPassphraseFile: passFile, NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() { srv.Close(); _ = app.Close() })
	admin := firstRun(t, srv.URL)
	me := domain.ID(str(t, admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id"))
	staff, _ := enrollUser(t, app, srv.URL, admin, "Uma", "uma@firm.example", domain.RoleStaff)
	_, atty := enrollUser(t, app, srv.URL, admin, "Ann", "ann@firm.example", domain.RoleAttorney)
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Probate", "stages": []string{"Open"}}).json, "id")
	matter := func(name string) string {
		return str(t, admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": name, "practice_area_id": area,
			"billing_type": "hourly", "responsible_attorney_user_id": atty}).json, "id")
	}
	carry.open, carry.walled = matter("Smith estate"), matter("Jones divorce")
	admin.must(http.StatusOK, "PUT", "/api/v1/matters/"+carry.walled+"/wall", map[string]any{"user_ids": []string{string(atty)}})
	if r := admin.do("GET", "/api/v1/matters/"+carry.walled, nil); r.code != http.StatusNotFound {
		t.Fatalf("the walled matter is open to the admin: %d %s", r.code, r.body)
	}
	return app, srv.URL, carry, admin, me, staff
}

// TestCarryoversAPI covers the core's front of the supervisor's carry-over routes: admin
// only with the backups:admin scope, every write audited with the admin as by, each item
// labeled and named by its matter, walled or not, and the supervisor's refusals passed
// through with their status and code.
func TestCarryoversAPI(t *testing.T) {
	_, base, carry, admin, me, staff := carryApp(t)

	// Staff, a token without backups:admin, and anyone signed out never reach the supervisor.
	noScope := newClient(t, base)
	noScope.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "matters", "scopes": []string{"matters:read"}}).json, "secret")
	anon := newClient(t, base)
	for _, who := range []struct {
		name string
		c    *client
		code int
	}{{"staff", staff, http.StatusForbidden}, {"token without scope", noScope, http.StatusForbidden}, {"signed out", anon, http.StatusUnauthorized}} {
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/v1/carryovers", nil},
			{"GET", "/api/v1/carryovers/" + carrySetA, nil},
			{"GET", "/api/v1/carryovers/" + carrySetA + "/jobs/" + carryJobA, nil},
			{"POST", "/api/v1/carryovers/" + carrySetA + "/bring-back", map[string]any{"all": true}},
			{"POST", "/api/v1/carryovers/" + carrySetA + "/leave-out", map[string]any{"all": true}},
			{"DELETE", "/api/v1/carryovers/" + carrySetA, nil},
		} {
			if r := who.c.do(call.method, call.path, call.body); r.code != who.code {
				t.Errorf("%s %s %s: %d %s", who.name, call.method, call.path, r.code, r.body)
			}
		}
	}
	if calls, _ := carry.seen(); len(calls) != 0 {
		t.Fatalf("refused calls reached the supervisor: %v", calls)
	}

	// A token with backups:admin reads the list.
	scoped := newClient(t, base)
	scoped.bearer = str(t, admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "backups", "scopes": []string{"backups:admin"}}).json, "secret")
	list := items(t, scoped.must(http.StatusOK, "GET", "/api/v1/carryovers", nil))
	if len(list) != 1 || list[0]["id"] != carrySetA || list[0]["safety_backup_id"] != "20261112T090100Z-00000000000000aa" {
		t.Fatalf("list: %v", list)
	}
	if job, _ := list[0]["job"].(map[string]any); job == nil || job["finished"] != nil || job["status"] != "completed" {
		t.Fatalf("list job: %v", list[0]["job"])
	}

	// The detail keeps the supervisor's shape and adds a label and the matter's name,
	// for the matter walled from the admin too.
	d := admin.must(http.StatusOK, "GET", "/api/v1/carryovers/"+carrySetA, nil)
	got := map[string]map[string]any{}
	for _, it := range d.json["items"].([]any) {
		m := it.(map[string]any)
		got[m["key"].(string)] = m
	}
	for key, want := range map[string][2]string{
		carryTime: {"time entry", "Smith estate"}, carrySign: {"trust sign-off", "Smith estate"},
		carryWalled: {"expense", "Jones divorce"}, carryModule: {"record in intake forms", ""},
	} {
		it := got[key]
		if it == nil || it["label"] != want[0] {
			t.Errorf("item %s label: %v", key, it)
			continue
		}
		name, _ := it["matter_name"].(string)
		if name != want[1] {
			t.Errorf("item %s matter_name %q, want %q", key, name, want[1])
		}
	}
	if _, ok := d.json["walled_work"]; ok {
		t.Fatalf("the detail still says walled_work: %s", d.body)
	}
	if got[carrySign]["reason"] == "" || got[carryTime]["history_count"] != float64(2) || got[carryTime]["op"] != "added" {
		t.Fatalf("supervisor fields lost: %v", got)
	}

	// Ids that aren't the supervisor's names are not found without a supervisor call.
	before, _ := carry.seen()
	for _, path := range []string{"/api/v1/carryovers/restore-20261112T090200Z-00000000000000bb", "/api/v1/carryovers/" + carrySetA + "/jobs/12"} {
		if r := admin.do("GET", path, nil); r.code != http.StatusNotFound {
			t.Errorf("GET %s: %d", path, r.code)
		}
	}
	if after, _ := carry.seen(); len(after) != len(before) {
		t.Fatalf("a bad id reached the supervisor: %v", after[len(before):])
	}
	// The supervisor's 404 passes through.
	if r := admin.do("GET", "/api/v1/carryovers/"+carryMiss, nil); r.code != http.StatusNotFound {
		t.Fatalf("unknown list: %d %s", r.code, r.body)
	}
	job := admin.must(http.StatusOK, "GET", "/api/v1/carryovers/"+carrySetA+"/jobs/"+carryJobA, nil)
	if job.json["id"] != carryJobA || job.json["finished"] != nil {
		t.Fatalf("job: %s", job.body)
	}

	// Bring back: 202 with the job, the admin as by, and an audit row.
	r := admin.must(http.StatusAccepted, "POST", "/api/v1/carryovers/"+carrySetA+"/bring-back", map[string]any{"items": []string{carryTime}})
	if r.json["id"] != carryJobA || r.json["status"] != "running" {
		t.Fatalf("bring back: %s", r.body)
	}
	_, bodies := carry.seen()
	last := bodies[len(bodies)-1]
	if last["by"] != string(me) || last["all"] != false || last["force"] != false {
		t.Fatalf("bring-back body: %v", last)
	}
	if a := auditFields(t, admin, "carryover", carrySetA); !strings.Contains(a, `"field":"bring_back"`) || !strings.Contains(a, carryJobA+": "+carryTime) {
		t.Fatalf("bring back not audited: %s", a)
	}
	admin.must(http.StatusAccepted, "POST", "/api/v1/carryovers/"+carrySetA+"/bring-back", map[string]any{"items": []string{carrySign}, "force": true})
	_, bodies = carry.seen()
	if last = bodies[len(bodies)-1]; last["force"] != true {
		t.Fatalf("force did not reach the supervisor: %v", last)
	}

	// The bring-back body carries no wall guard.
	for _, k := range []string{"expect", "expect_walls", "skip"} {
		if _, ok := last[k]; ok {
			t.Fatalf("bring-back body has %s: %v", k, last)
		}
	}

	// Refusals: a body naming nothing, a bad key or an unknown field never reaches the
	// supervisor; the supervisor's 422 keeps its code and items, and its 409 its code.
	before, _ = carry.seen()
	for _, body := range []map[string]any{{}, {"items": []string{"nope"}}, {"items": []string{carryTime}, "by": "someone"}} {
		if r := admin.do("POST", "/api/v1/carryovers/"+carrySetA+"/bring-back", body); r.code != http.StatusUnprocessableEntity && r.code != http.StatusBadRequest {
			t.Errorf("bring back %v: %d %s", body, r.code, r.body)
		}
	}
	if after, _ := carry.seen(); len(after) != len(before) {
		t.Fatalf("a refused body reached the supervisor: %v", after[len(before):])
	}
	r = admin.do("POST", "/api/v1/carryovers/"+carrySetA+"/bring-back", map[string]any{"items": []string{carryNotYet}})
	if r.code != http.StatusUnprocessableEntity || r.json["code"] != "carryover_not_ready" || r.json["status"] != float64(422) {
		t.Fatalf("not ready: %d %s", r.code, r.body)
	}
	if ks, _ := r.json["items"].([]any); len(ks) != 1 || ks[0] != carryNotYet {
		t.Fatalf("not ready items: %s", r.body)
	}
	r = admin.do("POST", "/api/v1/carryovers/"+carrySetA+"/bring-back", map[string]any{"items": []string{carryBusy}})
	if r.code != http.StatusConflict || r.json["code"] != "operation_in_progress" {
		t.Fatalf("busy: %d %s", r.code, r.body)
	}
	if r := admin.do("POST", "/api/v1/carryovers/"+carryMiss+"/bring-back", map[string]any{"all": true}); r.code != http.StatusNotFound {
		t.Fatalf("bring back unknown list: %d %s", r.code, r.body)
	}

	// Leave out and undo: the detail comes back enriched, and each is audited.
	r = admin.must(http.StatusOK, "POST", "/api/v1/carryovers/"+carrySetA+"/leave-out", map[string]any{"items": []string{carryTime}})
	for _, it := range r.json["items"].([]any) {
		m := it.(map[string]any)
		if m["key"] == carryTime && (m["status"] != "left_out" || m["label"] != "time entry") {
			t.Fatalf("left out item: %v", m)
		}
	}
	admin.must(http.StatusOK, "POST", "/api/v1/carryovers/"+carrySetA+"/leave-out", map[string]any{"items": []string{carryTime}, "undo": true})
	_, bodies = carry.seen()
	if last = bodies[len(bodies)-1]; last["undo"] != true || last["by"] != string(me) {
		t.Fatalf("undo body: %v", last)
	}
	// A leave-out carries no wall guard either.
	for _, k := range []string{"expect", "expect_walls", "skip"} {
		if _, ok := last[k]; ok {
			t.Fatalf("leave-out body has %s: %v", k, last)
		}
	}
	a := auditFields(t, admin, "carryover", carrySetA)
	if !strings.Contains(a, `"field":"left_out"`) || !strings.Contains(a, `"field":"kept"`) {
		t.Fatalf("leave out not audited: %s", a)
	}

	// Delete: 204 with work on the walled matter still open, audited, with no body to
	// the supervisor, and the list is empty after.
	_, bodiesBefore := carry.seen()
	admin.must(http.StatusNoContent, "DELETE", "/api/v1/carryovers/"+carrySetA, nil)
	if calls, bodiesAfter := carry.seen(); len(bodiesAfter) != len(bodiesBefore) || calls[len(calls)-1] != "DELETE /v1/carryovers/"+carrySetA {
		t.Fatalf("delete: calls %v, bodies %v", calls, bodiesAfter[len(bodiesBefore):])
	}
	if a := auditFields(t, admin, "carryover", carrySetA); !strings.Contains(a, `"field":"deleted"`) {
		t.Fatalf("delete not audited: %s", a)
	}
	if list := items(t, admin.must(http.StatusOK, "GET", "/api/v1/carryovers", nil)); len(list) != 0 {
		t.Fatalf("list after delete: %v", list)
	}

	// The same routes are MCP tools.
	call := mcpCall(admin, "listCarryover", map[string]any{})
	if result, _ := call.json["result"].(map[string]any); call.code != http.StatusOK || result["isError"] != false {
		t.Fatalf("MCP listCarryover: %d %s", call.code, call.body)
	}
}

// TestCarryoverPanel covers the Work saved after a restore panel on the Backups tab:
// the list grouped by matter with counts, each item's status, and the forms, which run
// the carry-over API as the signed-in admin.
func TestCarryoverPanel(t *testing.T) {
	_, _, carry, admin, me, staff := carryApp(t)
	carry.mu.Lock()
	carry.jobState = "failed"
	carry.mu.Unlock()

	page := admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	for _, want := range []string{
		"Work saved after a restore", `id="carryover-` + carrySetA + `"`,
		"Smith estate: 1 time entry, 1 trust sign-off",
		"Jones divorce: 1 expense",
		"Not part of a matter: 1 record in intake forms",
		"Changed again since the restore", "Bring back anyway", "Waiting for an update", "An update is needed first",
		"Bring back all (2)", "Togavsu restarts for a moment", "Delete this list", "still holds this work",
		"Last bring-back: Failed",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Backups tab has no %q", want)
		}
	}
	if strings.Contains(page, "walled from you") {
		t.Fatal("the panel still says work is walled from the admin")
	}
	if body := staff.do("GET", "/admin?tab=backups", nil).body; strings.Contains(body, "Work saved after a restore") {
		t.Fatal("staff see the panel")
	}

	form := func(action string, v url.Values) (string, string) {
		t.Helper()
		v.Set("csrf", admin.csrf)
		return formOutcome(t, admin.do("POST", "/admin/backups/"+action, v))
	}
	// Bring back one record, then all, which asks for the box first.
	n, e := form("carry-bring-back", url.Values{"carryover_id": {carrySetA}, "item": {carryTime}})
	if e != "" || !strings.Contains(n, "Bringing back 1 record") {
		t.Fatalf("bring back one: %q %q", n, e)
	}
	if _, e = form("carry-bring-back", url.Values{"carryover_id": {carrySetA}, "all": {"yes"}}); !strings.Contains(e, "Tick the box") {
		t.Fatalf("bring back all without the box: %q", e)
	}
	n, e = form("carry-bring-back", url.Values{"carryover_id": {carrySetA}, "all": {"yes"}, "confirm": {"yes"}})
	if e != "" || !strings.Contains(n, "every record that's ready") {
		t.Fatalf("bring back all: %q %q", n, e)
	}
	n, e = form("carry-bring-back", url.Values{"carryover_id": {carrySetA}, "item": {carrySign}, "force": {"yes"}})
	if e != "" || n == "" {
		t.Fatalf("bring back anyway: %q %q", n, e)
	}
	_, bodies := carry.seen()
	if len(bodies) != 3 || bodies[0]["by"] != string(me) || bodies[1]["all"] != true || bodies[2]["force"] != true {
		t.Fatalf("bring-back bodies: %v", bodies)
	}
	// The supervisor's refusal shows as the form's error.
	if _, e = form("carry-bring-back", url.Values{"carryover_id": {carrySetA}, "item": {carryNotYet}}); !strings.Contains(e, "brought back as asked") {
		t.Fatalf("not ready on the tab: %q", e)
	}
	// Leave out and undo, the walled matter's work included.
	if n, e = form("carry-leave-out", url.Values{"carryover_id": {carrySetA}, "item": {carryWalled}}); e != "" || !strings.Contains(n, "Left out") {
		t.Fatalf("leave out walled work: %q %q", n, e)
	}
	n, e = form("carry-leave-out", url.Values{"carryover_id": {carrySetA}, "item": {carryTime}})
	if e != "" || !strings.Contains(n, "Left out") {
		t.Fatalf("leave out: %q %q", n, e)
	}
	if page = admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body; !strings.Contains(page, "Undo leave out") {
		t.Fatal("no Undo leave out after leaving a record out")
	}
	n, e = form("carry-leave-out", url.Values{"carryover_id": {carrySetA}, "item": {carryTime}, "undo": {"yes"}})
	if e != "" || !strings.Contains(n, "back on the list") {
		t.Fatalf("undo leave out: %q %q", n, e)
	}
	// Delete asks for the box, then removes the list.
	if _, e = form("carry-delete", url.Values{"carryover_id": {carrySetA}}); !strings.Contains(e, "Tick the box") {
		t.Fatalf("delete without the box: %q", e)
	}
	n, e = form("carry-delete", url.Values{"carryover_id": {carrySetA}, "confirm": {"yes"}})
	if e != "" || !strings.Contains(n, "safety backup") {
		t.Fatalf("delete: %q %q", n, e)
	}
	if page = admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body; !strings.Contains(page, "Nothing waiting") {
		t.Fatal("the panel still lists a deleted list")
	}
	// A staff form never reaches the supervisor.
	before, _ := carry.seen()
	staff.do("POST", "/admin/backups/carry-delete", url.Values{"csrf": {staff.csrf}, "carryover_id": {carrySetA}, "confirm": {"yes"}})
	if after, _ := carry.seen(); len(after) != len(before) {
		t.Fatalf("a staff form reached the supervisor: %v", after[len(before):])
	}
}

// TestCarryoverAdminOutsideWall covers the owner's decision of 2026-12-11
// (docs/decisions/2026-12-11-carryover-admin-walls.md): carry-over is admin-only and
// applies no matter walls. An admin outside a matter's wall lists the work saved on it,
// sees it in the detail with the matter's name, brings it back and leaves it out, and
// the requests the core sends the supervisor carry no wall guard.
func TestCarryoverAdminOutsideWall(t *testing.T) {
	app, base, carry, admin, me, _ := carryApp(t)
	_, attyID := enrollUser(t, app, base, admin, "Wes", "wes@firm.example", domain.RoleAttorney)
	area := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/practice-areas", map[string]any{"name": "Adoption", "stages": []string{"Open"}}).json, "id")
	sealed := str(t, admin.must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Sealed adoption", "practice_area_id": area,
		"billing_type": "hourly", "responsible_attorney_user_id": attyID}).json, "id")
	adminP := domain.Principal{UserID: me, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	if err := app.Practice.SetWall(t.Context(), adminP, domain.ID(sealed), []domain.ID{attyID}); err != nil {
		t.Fatal(err)
	}
	if walled, allows := app.Practice.WallOn(t.Context(), adminP, domain.ID(sealed)); !walled || allows {
		t.Fatalf("wall: walled %v allows %v", walled, allows)
	}
	if r := admin.do("GET", "/api/v1/matters/"+sealed, nil); r.code != http.StatusNotFound {
		t.Fatalf("the walled matter is open to the admin: %d %s", r.code, r.body)
	}
	const (
		sealedNote = "5123456789abcdef0123456789abcdef"
		sealedTime = "6123456789abcdef0123456789abcdef"
	)
	carryTimeNamed := func(body map[string]any) bool {
		ks, _ := body["items"].([]any)
		return len(ks) == 1 && ks[0] == sealedTime
	}
	carry.mu.Lock()
	carry.extra = []any{
		map[string]any{"key": sealedNote, "table": "core.practice_records", "kind": "note", "record_id": "n-9", "matter_id": sealed,
			"op": "added", "status": "pending", "history_count": 1},
		map[string]any{"key": sealedTime, "table": "core.billing_records", "kind": "time_entry", "record_id": "t-9", "matter_id": sealed,
			"matter_from": carry.open, "op": "changed", "status": "pending", "history_count": 0},
	}
	carry.mu.Unlock()
	set := "/api/v1/carryovers/" + carrySetA

	// The list keeps the supervisor's counts; nothing is taken out for the wall.
	list := items(t, admin.must(http.StatusOK, "GET", "/api/v1/carryovers", nil))
	if c, _ := list[0]["counts"].(map[string]any); len(list) != 1 || c["pending"] != float64(2) || c["conflict"] != float64(1) || list[0]["walled_work"] != nil {
		t.Fatalf("list: %v", list)
	}

	// The detail lists the walled matter's records with its name.
	d := admin.must(http.StatusOK, "GET", set, nil)
	got := map[string]map[string]any{}
	for _, it := range d.json["items"].([]any) {
		m := it.(map[string]any)
		got[m["key"].(string)] = m
	}
	for key, label := range map[string]string{sealedNote: "note", sealedTime: "time entry", carryWalled: "expense"} {
		it := got[key]
		if it == nil || it["label"] != label {
			t.Fatalf("item %s: %v", key, it)
		}
		if want := map[bool]string{true: "Sealed adoption", false: "Jones divorce"}[key != carryWalled]; it["matter_name"] != want {
			t.Fatalf("item %s matter_name %v, want %q", key, it["matter_name"], want)
		}
	}
	if got[sealedTime]["matter_from"] != carry.open {
		t.Fatalf("matter_from lost: %v", got[sealedTime])
	}
	if page := admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body; !strings.Contains(page, "Sealed adoption: 1 note, 1 time entry") || strings.Contains(page, "walled from you") {
		t.Fatal("the Backups tab doesn't show the walled matter's work by name")
	}

	// Bring back and leave out the walled matter's work, named and all.
	noGuard := func(what string, body map[string]any) {
		t.Helper()
		for _, k := range []string{"expect", "expect_walls", "skip"} {
			if _, ok := body[k]; ok {
				t.Fatalf("%s body has %s: %v", what, k, body)
			}
		}
	}
	last := func() map[string]any {
		_, bodies := carry.seen()
		return bodies[len(bodies)-1]
	}
	admin.must(http.StatusAccepted, "POST", set+"/bring-back", map[string]any{"items": []string{sealedNote, carryWalled}})
	b := last()
	if ks, _ := b["items"].([]any); len(ks) != 2 || ks[0] != sealedNote || ks[1] != carryWalled || b["by"] != string(me) || b["all"] != false {
		t.Fatalf("bring-back body: %v", b)
	}
	noGuard("bring-back", b)
	admin.must(http.StatusAccepted, "POST", set+"/bring-back", map[string]any{"all": true})
	if b = last(); b["all"] != true {
		t.Fatalf("bring back all body: %v", b)
	}
	noGuard("bring back all", b)
	left := admin.must(http.StatusOK, "POST", set+"/leave-out", map[string]any{"items": []string{sealedTime}})
	if b = last(); b["by"] != string(me) || !carryTimeNamed(b) {
		t.Fatalf("leave-out body: %v", b)
	}
	noGuard("leave-out", b)
	for _, it := range left.json["items"].([]any) {
		if m := it.(map[string]any); m["key"] == sealedTime && m["matter_name"] != "Sealed adoption" {
			t.Fatalf("left out item: %v", m)
		}
	}
	admin.must(http.StatusOK, "POST", set+"/leave-out", map[string]any{"items": []string{sealedTime}, "undo": true})
	if b = last(); b["undo"] != true {
		t.Fatalf("undo body: %v", b)
	}
	noGuard("undo leave out", b)
	admin.must(http.StatusOK, "POST", set+"/leave-out", map[string]any{"all": true})
	noGuard("leave out all", last())
}

// TestCarryoverUnreadableList covers a list the supervisor can't open with the current
// backup passphrase: the API list and the Backups tab still show the readable list,
// and say plainly why the other can't be opened instead of failing.
func TestCarryoverUnreadableList(t *testing.T) {
	_, _, carry, admin, _, _ := carryApp(t)
	const locked = "carry-20261001T090200Z-00000000000000dd"
	carry.mu.Lock()
	carry.locked = []string{locked}
	carry.mu.Unlock()

	list := items(t, admin.must(http.StatusOK, "GET", "/api/v1/carryovers", nil))
	if len(list) != 2 || list[0]["id"] != carrySetA || list[0]["unreadable"] != nil {
		t.Fatalf("readable list: %v", list)
	}
	if list[1]["id"] != locked || list[1]["unreadable"] != true || list[1]["problem"] != carryUnreadableMsg {
		t.Fatalf("unreadable list: %v", list[1])
	}
	if c, ok := list[1]["counts"].(map[string]any); !ok || c["pending"] != float64(0) || list[1]["history"] != float64(0) || list[1]["job"] != nil {
		t.Fatalf("unreadable list shows counts it couldn't read: %v", list[1])
	}
	if r := admin.do("GET", "/api/v1/carryovers/"+locked, nil); r.code != http.StatusConflict || r.json["code"] != "carryover_unreadable" {
		t.Fatalf("detail: %d %s", r.code, r.body)
	}

	page := admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	for _, want := range []string{`id="carryover-` + carrySetA + `"`, "Smith estate: 1 time entry",
		"Togavsu can&#39;t open 1 list of work saved after a restore with the current Backup passphrase setting"} {
		if !strings.Contains(page, want) {
			t.Errorf("Backups tab has no %q", want)
		}
	}
	if strings.Contains(page, `id="carryover-`+locked+`"`) || strings.Contains(page, "Nothing waiting") {
		t.Fatal("the tab shows the unreadable list as a list, or as nothing waiting")
	}
}
