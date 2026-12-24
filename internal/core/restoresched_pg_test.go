package core

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

const heldBackup = "20261112T090000Z-0123456789abcdef"

// countdownSupervisor answers the supervisor routes a countdown restore uses and
// records each restore the core asks for.
type countdownSupervisor struct {
	reservation        string
	enforceReservation bool
	maxImportBytes     int64
	mu                 sync.Mutex
	restores           []string // backup ids POSTed to /v1/restores, in order
	refuse             bool     // POST /v1/restores answers 409
	listErr            bool     // GET /v1/restores answers 500
	list               []map[string]any
	listed             int  // GET /v1/restores calls
	lose               bool // POST /v1/restores takes the restore and lists it, then answers 502
	noList             bool // GET /v1/restores (the whole list) answers 500
	// journalOnly leaves restores out of the whole list, as a ledger that missed
	// their line does; GET /v1/restores?request= still finds them in the journal.
	journalOnly  bool
	releaseStall chan struct{}
	refusalCode  string
	legacyLookup bool          // ignores the request filter and cannot confirm a negative lookup
	byRequest    []string      // the request ids asked for with ?request=
	stall        chan struct{} // GET /v1/restores waits on it before answering
	reqIDs       []string
	askedBy      []string // Togavsu-Restore-By and Togavsu-Restore-Scheduled-At of each POST, joined by "|"
	archive      []byte   // GET /v1/backups/{heldBackup}/archive; nil answers 404
	damaged      bool     // the archive route answers 422 invalid_backup, as a stored file off its checksum does
	// archiveStall, when set, holds the archive route until it is closed; archiveAsked
	// is told each time the route starts.
	archiveStall chan struct{}
	archiveAsked chan struct{}
}

func (f *countdownSupervisor) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/restores/hold", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"hold": false, "request_lookup": !f.legacyLookup, "max_import_bytes": f.maxImportBytes})
	})
	mux.HandleFunc("POST /v1/backups/{id}/reservation", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.enforceReservation {
			var v struct {
				Request string
				Until   time.Time
			}
			if json.NewDecoder(r.Body).Decode(&v) != nil || v.Request == "" || (f.reservation != "" && f.reservation != v.Request) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			f.reservation = v.Request
			if v.Until.IsZero() {
				if f.releaseStall != nil {
					<-f.releaseStall
				}
				f.reservation = ""
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/backups", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"backups": []any{map[string]any{"id": heldBackup, "sha256": heldSum, "bytes": 4}}})
	})
	mux.HandleFunc("GET /v1/backups/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != heldBackup {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no backup"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": heldBackup, "sha256": heldSum, "bytes": 4})
	})
	mux.HandleFunc("GET /v1/backups/{id}/archive", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		archive, damaged, stall, asked := f.archive, f.damaged, f.archiveStall, f.archiveAsked
		f.mu.Unlock()
		if asked != nil {
			asked <- struct{}{}
		}
		if stall != nil {
			<-stall
		}
		if damaged {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "invalid_backup", "message": "backup checksum mismatch"})
			return
		}
		if r.PathValue("id") != heldBackup || archive == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no backup"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(archive)
	})
	mux.HandleFunc("POST /v1/restores", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		req := r.Header.Get("Togavsu-Request-Id")
		f.reqIDs = append(f.reqIDs, req)
		f.askedBy = append(f.askedBy, r.Header.Get("Togavsu-Restore-By")+"|"+r.Header.Get("Togavsu-Restore-Scheduled-At"))
		// A repeat of a request the supervisor already took gets that restore back.
		for _, rec := range f.list {
			if req != "" && rec["request"] == req {
				writeJSON(w, http.StatusAccepted, rec)
				return
			}
		}
		f.restores = append(f.restores, body["backup_id"])
		if f.refusalCode != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": f.refusalCode, "message": "refused"})
			return
		}
		if f.refuse && f.legacyLookup {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "operation_in_progress", "message": "backup running"})
			return
		}
		if f.refuse {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "conflict", "message": "a restore is already running"})
			return
		}
		rec := map[string]any{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": body["backup_id"],
			"status": "accepted", "started": "2026-11-12T09:02:00Z", "request": req, "requested_by": r.Header.Get("Togavsu-Restore-By")}
		if f.lose {
			f.list = append(f.list, rec)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "bad_gateway", "message": "synthetic"})
			return
		}
		writeJSON(w, http.StatusAccepted, rec)
	})
	// One restore by its id: from the list when it's there, else still running.
	mux.HandleFunc("GET /v1/restores/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.listErr {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "boom", "message": "synthetic"})
			return
		}
		for _, rec := range f.list {
			if rec["id"] == r.PathValue("id") {
				writeJSON(w, http.StatusOK, rec)
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": r.PathValue("id"), "backup_id": heldBackup, "status": "running", "started": "2026-11-12T09:02:00Z"})
	})
	mux.HandleFunc("GET /v1/restores", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		stall := f.stall
		f.mu.Unlock()
		if stall != nil {
			select {
			case <-stall:
			case <-r.Context().Done():
				return
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listed++
		if f.listErr || f.noList {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "boom", "message": "synthetic"})
			return
		}
		list := f.list
		if list == nil {
			list = []map[string]any{}
		}
		if q := r.URL.Query(); q.Has("request") && !f.legacyLookup {
			f.byRequest = append(f.byRequest, q.Get("request"))
			var found []map[string]any
			for _, rec := range list {
				if rec["request"] == q.Get("request") {
					found = append(found, rec)
				}
			}
			list = found
		} else if f.journalOnly {
			list = nil
		}
		if list == nil {
			list = []map[string]any{}
		}
		answer := map[string]any{"restores": list}
		if request := r.URL.Query().Get("request"); request != "" && !f.legacyLookup {
			answer["request_lookup"] = request
		}
		writeJSON(w, http.StatusOK, answer)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+supSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (f *countdownSupervisor) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.restores...)
}

// armedCountdown is one countdown the core armed; tests fire it in place of the timer.
type armedCountdown struct {
	d       time.Duration
	fire    func()
	stopped bool
}

type countdownFixture struct {
	app    *App
	srv    *httptest.Server
	sup    *countdownSupervisor
	clk    *testClock
	admin  *client
	staff  *client
	me     string
	mu     sync.Mutex
	armed  []*armedCountdown
	passOK string
	dsn    string
}

func newCountdownFixture(t *testing.T) *countdownFixture {
	t.Helper()
	f := &countdownFixture{sup: &countdownSupervisor{maxImportBytes: supervisor.DefaultMaxImportBytes}, clk: newTestClock(), passOK: "synthetic-backup-passphrase"}
	f.sup.archive = testArchive(t, heldBackup, f.passOK, testDumpSum)
	supSrv := httptest.NewServer(f.sup.handler())
	t.Cleanup(supSrv.Close)
	dsn := testDSN(t)
	app, err := Open(context.Background(), Config{SetupLog: testkit.SetupLog(t), DatabaseURL: dsn, Key: testKey, Domain: "firm.example", DataDir: dataDir(t, dsn),
		SupervisorURL: supSrv.URL, SupervisorSecret: supSecret, NoBackground: true, MailEvery: -1})
	if err != nil {
		t.Fatal(err)
	}
	app.backups.now = f.clk.now
	app.backups.sched.after = func(d time.Duration, fire func()) func() bool {
		a := &armedCountdown{d: d, fire: fire}
		f.mu.Lock()
		f.armed = append(f.armed, a)
		f.mu.Unlock()
		return func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			a.stopped = true
			return true
		}
	}
	f.app, f.dsn = app, dsn
	f.srv = httptest.NewServer(app.Handler())
	t.Cleanup(func() { f.srv.Close(); _ = app.Close() })
	f.admin = firstRun(t, f.srv.URL)
	f.me = str(t, f.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	f.staff, _ = enrollUser(t, app, f.srv.URL, f.admin, "Sam", "sam@firm.example", domain.RoleStaff)
	return f
}

func (f *countdownFixture) last(t *testing.T) *armedCountdown {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.armed) == 0 {
		t.Fatal("no countdown was armed")
	}
	return f.armed[len(f.armed)-1]
}

func (f *countdownFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.armed)
}

func (f *countdownSupervisor) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listed
}

func (f *countdownFixture) notice(t *testing.T, c *client) map[string]any {
	t.Helper()
	return c.must(http.StatusOK, "GET", "/api/v1/restore-notice", nil).json
}

func timeOf(t *testing.T, v any) time.Time {
	t.Helper()
	s, _ := v.(string)
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("not a time: %v", v)
	}
	return at
}

// auditOrder returns the restore audit fields for entity id, oldest first (the
// API reads newest first).
func auditOrder(t *testing.T, admin *client, id string) []string {
	t.Helper()
	body := admin.must(http.StatusOK, "GET", "/api/v1/audit-log?entity_type=restore&entity_id="+id, nil).json
	rows, _ := body["data"].([]any)
	var out []string
	for _, r := range rows {
		row, _ := r.(map[string]any)
		out = append(out, row["field"].(string))
	}
	slices.Reverse(out)
	return out
}

// A restore set with the default countdown waits backups.restore_warning_minutes,
// tells every signed-in user, blocks a second restore, and is called off on request;
// one that runs to its time starts on the same path an immediate restore takes, once.
func TestRestoreCountdownSchedulesWarnsAndStarts(t *testing.T) {
	f := newCountdownFixture(t)
	admin, staff := f.admin, f.staff

	// Bad requests never schedule anything.
	long := strings.Repeat("x", 301)
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": long}); r.code != http.StatusUnprocessableEntity ||
		r.json["code"] != "validation_failed" || r.json["field"] != "reason" {
		t.Fatalf("301-character reason: %d %s", r.code, r.body)
	}
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 241}); r.code != http.StatusUnprocessableEntity ||
		r.json["field"] != "warning_minutes" {
		t.Fatalf("241-minute warning: %d %s", r.code, r.body)
	}
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": "wrong-passphrase"}); r.code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong passphrase: %d %s", r.code, r.body)
	}
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": "../../etc", "passphrase": f.passOK}); r.code != http.StatusUnprocessableEntity {
		t.Fatalf("bad backup id: %d %s", r.code, r.body)
	}
	// A well-formed id this installation doesn't hold is refused before anyone is warned.
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": "20261101T020000Z-fedcba9876543210", "passphrase": f.passOK}); r.code != http.StatusUnprocessableEntity ||
		r.json["code"] != "validation_failed" {
		t.Fatalf("missing backup: %d %s", r.code, r.body)
	}
	if r := admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusNotFound {
		t.Fatalf("a refused request scheduled a restore: %d %s", r.code, r.body)
	}
	if f.count() != 0 || len(f.sup.asked()) != 0 {
		t.Fatalf("a refused request armed %d countdowns, asked the supervisor %v", f.count(), f.sup.asked())
	}
	// No countdown yet: users see nothing.
	if n := f.notice(t, staff); n["state"] != "none" || n["starts_at"] != nil || n["reason"] != "" {
		t.Fatalf("quiet notice = %v", n)
	}

	// warning_minutes left out: the setting's default, 10.
	set := admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "  Bad import  "})
	j := set.json
	startsAt := timeOf(t, j["starts_at"])
	if j["status"] != "scheduled" || j["warning_minutes"] != float64(10) || j["reason"] != "Bad import" || j["backup_id"] != heldBackup ||
		j["interrupts_users"] != true || j["created_by"] != f.me || j["id"] != nil || j["seconds_left"] != nil ||
		startsAt.Sub(timeOf(t, j["created_at"])) != 10*time.Minute || !strings.HasSuffix(j["starts_at"].(string), "Z") {
		t.Fatalf("scheduled = %s", set.body)
	}
	if a := f.last(t); a.d < 10*time.Minute-time.Second || a.d > 10*time.Minute {
		t.Fatalf("countdown armed for %s", a.d)
	}
	if got := auditOrder(t, admin, heldBackup); strings.Join(got, ",") != "schedule_requested,scheduled" {
		t.Fatalf("audit after scheduling = %v", got)
	}
	if !strings.Contains(auditFields(t, admin, "restore", heldBackup), `"new_value":"backup `+heldBackup+`"`) {
		t.Fatal("scheduled row does not name the backup")
	}
	if len(f.sup.asked()) != 0 {
		t.Fatal("scheduling asked the supervisor to restore")
	}

	// One restore waits at a time, whatever the second asks for.
	want := "A restore is already set to start at " + domain.ShownIn(startsAt, "America/Chicago") + ". Call it off first."
	for _, minutes := range []int{0, 5} {
		r := admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": minutes})
		if r.code != http.StatusConflict || r.json["code"] != "conflict" || r.json["message"] != want {
			t.Fatalf("second restore (%d minutes): %d %s", minutes, r.code, r.body)
		}
	}

	// The admin reads it with seconds_left; staff read the notice and nothing else.
	got := admin.must(http.StatusOK, "GET", "/api/v1/restores/scheduled", nil).json
	if got["seconds_left"] != float64(600) || got["starts_at"] != j["starts_at"] || got["reason"] != "Bad import" || got["status"] != "scheduled" {
		t.Fatalf("scheduled read = %v", got)
	}
	f.clk.advance(90 * time.Second)
	n := f.notice(t, staff)
	if n["state"] != "scheduled" || n["seconds_left"] != float64(510) || n["starts_at"] != j["starts_at"] || n["reason"] != "Bad import" ||
		n["backup_made_at"] != "2026-11-12T09:00:00Z" || n["outcome"] != nil || n["at"] != nil || n["restore_id"] != nil {
		t.Fatalf("staff notice = %v", n)
	}
	for _, call := range [][2]string{{"GET", "/api/v1/restores/scheduled"}, {"DELETE", "/api/v1/restores/scheduled"}, {"POST", "/api/v1/restores"}} {
		if r := staff.do(call[0], call[1], map[string]any{"backup_id": heldBackup, "passphrase": f.passOK}); r.code != http.StatusForbidden {
			t.Fatalf("staff %s %s: %d %s", call[0], call[1], r.code, r.body)
		}
	}

	// Calling it off: 204, the countdown is stopped, users see it called off for ten minutes.
	admin.must(http.StatusNoContent, "DELETE", "/api/v1/restores/scheduled", nil)
	first := f.last(t)
	f.mu.Lock()
	stopped := first.stopped
	f.mu.Unlock()
	if !stopped {
		t.Fatal("calling it off left the countdown armed")
	}
	if r := admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusNotFound || r.json["code"] != "not_found" {
		t.Fatalf("read after calling off: %d %s", r.code, r.body)
	}
	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil); r.code != http.StatusNotFound {
		t.Fatalf("second call-off: %d", r.code)
	}
	if got := auditOrder(t, admin, heldBackup); strings.Join(got, ",") != "schedule_requested,scheduled,cancelled" {
		t.Fatalf("audit after calling off = %v", got)
	}
	n = f.notice(t, staff)
	if n["state"] != "called_off" || n["outcome"] != "cancelled" || n["starts_at"] != j["starts_at"] || n["seconds_left"] != nil || n["at"] == nil {
		t.Fatalf("called-off notice = %v", n)
	}
	// A countdown that fires after it was called off starts nothing.
	first.fire()
	if len(f.sup.asked()) != 0 {
		t.Fatal("a called-off countdown started a restore")
	}
	f.clk.advance(9 * time.Minute)
	if n := f.notice(t, staff); n["state"] != "called_off" {
		t.Fatalf("called off nine minutes ago: %v", n)
	}
	f.clk.advance(time.Minute + time.Second)
	if n := f.notice(t, staff); n["state"] != "none" {
		t.Fatalf("called off over ten minutes ago: %v", n)
	}

	// A countdown that runs out starts the restore once, as the admin who set it.
	set = admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 3})
	if set.json["warning_minutes"] != float64(3) || set.json["reason"] != "" {
		t.Fatalf("3-minute countdown = %s", set.body)
	}
	second := f.last(t)
	if second == first || second.d < 3*time.Minute-time.Second || second.d > 3*time.Minute {
		t.Fatalf("countdown armed for %s", second.d)
	}
	f.clk.advance(3 * time.Minute)
	second.fire()
	second.fire() // a second firing finds nothing waiting
	if got := f.sup.asked(); len(got) != 1 || got[0] != heldBackup {
		t.Fatalf("supervisor asked to restore %v, want %s once", got, heldBackup)
	}
	if got := auditOrder(t, admin, heldBackup); strings.Join(got, ",") != "schedule_requested,scheduled,cancelled,schedule_requested,scheduled,started" {
		t.Fatalf("audit after the countdown ran out = %v", got)
	}
	if !strings.Contains(auditFields(t, admin, "restore", heldBackup), `"actor_id":"`+f.me+`"`) {
		t.Fatalf("the started row is not the scheduling admin's: %s", auditFields(t, admin, "restore", heldBackup))
	}
	if r := admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusNotFound {
		t.Fatalf("a started restore still waits: %d", r.code)
	}
	n = f.notice(t, staff)
	if n["state"] != "running" || n["restore_id"] != "restore-20261112T090200Z-00000000000000bb" || n["seconds_left"] != nil || n["starts_at"] == nil {
		t.Fatalf("running notice = %v", n)
	}

	// The supervisor's newest restore, finished in the last day, is shown as finished.
	finished := f.clk.now().Add(-time.Hour).UTC()
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "completed",
		"started": finished.Add(-time.Minute), "finished": finished}}
	f.sup.mu.Unlock()
	f.clk.advance(noticeCacheFor() + time.Second)
	n = f.notice(t, staff)
	if n["state"] != "finished" || n["outcome"] != "completed" || n["restore_id"] != "restore-20261112T090200Z-00000000000000bb" ||
		!timeOf(t, n["at"]).Equal(finished) || n["backup_made_at"] != "2026-11-12T09:00:00Z" || n["starts_at"] != nil {
		t.Fatalf("finished notice = %v", n)
	}
	// Read once a minute at most; a supervisor that stops answering keeps the last answer.
	listed := f.sup.reads()
	f.sup.mu.Lock()
	f.sup.listErr = true
	f.sup.mu.Unlock()
	f.notice(t, staff)
	if f.sup.reads() != listed {
		t.Fatal("the notice read the supervisor again within a minute")
	}
	f.clk.advance(noticeCacheFor() + time.Second)
	if n := f.notice(t, staff); n["state"] != "finished" || f.sup.reads() != listed+1 {
		t.Fatalf("supervisor down: notice %v after %d reads", n, f.sup.reads()-listed)
	}
	f.sup.mu.Lock()
	f.sup.listErr = false
	f.sup.mu.Unlock()
	f.clk.advance(finishedFor())
	if n := f.notice(t, staff); n["state"] != "none" {
		t.Fatalf("finished over a day ago: %v", n)
	}

	// The supervisor refuses when the countdown runs out: called off, didn't start.
	f.sup.mu.Lock()
	f.sup.refuse = true
	f.sup.mu.Unlock()
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	f.clk.advance(time.Minute)
	f.last(t).fire()
	if got := f.sup.asked(); len(got) != 2 {
		t.Fatalf("supervisor asked %v", got)
	}
	n = f.notice(t, staff)
	if n["state"] != "called_off" || n["outcome"] != "did_not_start" || n["at"] == nil {
		t.Fatalf("refused restore notice = %v", n)
	}
	if got := auditOrder(t, admin, heldBackup); got[len(got)-1] != "did_not_start" || got[len(got)-2] != "started" {
		t.Fatalf("audit after a refused start = %v", got)
	}
	// Nothing waits, so the next restore may be set.
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 2})

	// Shutting down drops a waiting restore: its countdown stops and never starts it.
	waiting := f.last(t)
	f.app.backups.sched.close()
	f.mu.Lock()
	stopped = waiting.stopped
	f.mu.Unlock()
	if !stopped {
		t.Fatal("shutdown left the countdown armed")
	}
	waiting.fire()
	if got := f.sup.asked(); len(got) != 2 {
		t.Fatalf("a dropped restore started: %v", got)
	}
}

// warning_minutes 0 starts at once with today's 201 and Restore record, and also
// waits behind a restore already counting down.
func TestRestoreWithoutCountdownStartsAtOnce(t *testing.T) {
	f := newCountdownFixture(t)
	admin := f.admin
	admin.must(http.StatusOK, "PATCH", "/api/v1/settings/backups.restore_warning_minutes", map[string]any{"value": 0})
	started := admin.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK})
	if started.json["id"] != "restore-20261112T090200Z-00000000000000bb" || started.json["status"] != "running" || started.json["created_by"] != f.me {
		t.Fatalf("immediate restore = %s", started.body)
	}
	if got := f.sup.asked(); len(got) != 1 || f.count() != 0 {
		t.Fatalf("immediate restore: supervisor %v, %d countdowns", got, f.count())
	}
	if got := auditOrder(t, admin, heldBackup); strings.Join(got, ",") != "started" {
		t.Fatalf("immediate audit = %v", got)
	}
	if n := f.notice(t, f.staff); n["state"] != "running" || n["restore_id"] != "restore-20261112T090200Z-00000000000000bb" {
		t.Fatalf("immediate restore notice = %v", n)
	}
}

// The shell polls the notice every 30 seconds. That read proves the session is live
// but doesn't count as activity, so it can't keep an idle screen signed in; any
// other read slides the idle deadline. A token reads it with profile:read.
// The notice names the firm's time zone, so every browser shows the restore window
// in the firm's time; an unset zone is empty.
func TestRestoreNoticeNamesTheFirmTimeZone(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "America/Chicago"})
	if n := f.notice(t, f.staff); n["time_zone"] != "America/Chicago" {
		t.Fatalf("notice time_zone = %v", n["time_zone"])
	}
	f.admin.must(http.StatusOK, "POST", "/api/v1/settings/firm.time_zone/reset", nil)
	if n := f.notice(t, f.staff); n["time_zone"] == nil {
		t.Fatalf("notice has no time_zone: %v", n)
	}
}

func TestRestoreNoticeIsAPassiveRead(t *testing.T) {
	f := newCountdownFixture(t)
	staff := f.staff
	staffID := str(t, staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	idle := func() time.Time {
		t.Helper()
		var at int64
		if err := f.app.Pool.QueryRow(`SELECT idle_expires_at FROM core.sessions WHERE user_id=$1 AND revoked_at IS NULL AND token_hash LIKE 's:%'`, staffID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return time.UnixMicro(at)
	}
	before := idle()
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 3; i++ {
		f.notice(t, staff)
	}
	if got := idle(); !got.Equal(before) {
		t.Fatalf("polling the notice moved idle expiry from %s to %s", before, got)
	}
	time.Sleep(20 * time.Millisecond)
	staff.must(http.StatusOK, "GET", "/api/v1/me", nil)
	if got := idle(); !got.After(before) {
		t.Fatalf("an ordinary read left idle expiry at %s", got)
	}

	if r := newClient(t, f.srv.URL).do("GET", "/api/v1/restore-notice", nil); r.code != http.StatusUnauthorized {
		t.Fatalf("signed-out notice: %d", r.code)
	}
	profile := newClient(t, f.srv.URL)
	profile.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "profile", "owner_user_id": staffID, "scopes": []string{"profile:read"}}).json, "secret")
	if n := profile.must(http.StatusOK, "GET", "/api/v1/restore-notice", nil).json; n["state"] != "none" {
		t.Fatalf("token notice = %v", n)
	}
	matters := newClient(t, f.srv.URL)
	matters.bearer = str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{
		"name": "matters", "owner_user_id": staffID, "scopes": []string{"matters:read"}}).json, "secret")
	if r := matters.do("GET", "/api/v1/restore-notice", nil); r.code != http.StatusForbidden || r.json["code"] != "scope_denied" {
		t.Fatalf("token without profile:read: %d %s", r.code, r.body)
	}
}

// An uploaded archive waits on the same countdown. The checks that need the
// supervisor (an unnamed archive must be one it holds) run before scheduling, the
// notice names when the held backup was made, and the upload is used up once the
// restore starts.
func TestRestoreCountdownForAnUpload(t *testing.T) {
	f := newCountdownFixture(t)
	admin := f.admin
	upload := func(body string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", f.srv.URL+"/api/v1/backup-uploads", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-CSRF-Token", admin.csrf)
		res, err := admin.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("upload %d %v", res.StatusCode, out)
		}
		return out["upload_token"].(string)
	}
	foreign := upload("ARCHIVE")
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"upload_token": foreign, "passphrase": f.passOK}); r.code != http.StatusBadRequest || r.json["field"] != "backup_id" {
		t.Fatalf("unnamed archive the supervisor doesn't hold: %d %s", r.code, r.body)
	}
	if f.count() != 0 {
		t.Fatal("an archive that can't be restored was scheduled")
	}
	held := upload("HELD")
	set := admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"upload_token": held, "passphrase": f.passOK, "warning_minutes": 5})
	if set.json["backup_id"] != nil || set.json["status"] != "scheduled" {
		t.Fatalf("scheduled upload = %s", set.body)
	}
	if n := f.notice(t, f.staff); n["state"] != "scheduled" || n["backup_made_at"] != "2026-11-12T09:00:00Z" {
		t.Fatalf("upload notice = %v", n)
	}
	if got := auditOrder(t, admin, held[:32]); strings.Join(got, ",") != "schedule_requested,scheduled" {
		t.Fatalf("upload audit = %v", got)
	}
	f.clk.advance(5 * time.Minute)
	f.last(t).fire()
	if got := f.sup.asked(); len(got) != 1 || got[0] != heldBackup {
		t.Fatalf("supervisor asked %v", got)
	}
	if got := auditOrder(t, admin, held[:32]); strings.Join(got, ",") != "schedule_requested,scheduled,started" {
		t.Fatalf("upload audit after start = %v", got)
	}
	// The restore it started still runs, so a second is refused before its body is read.
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"upload_token": held, "passphrase": f.passOK, "warning_minutes": 0}); r.code != http.StatusConflict {
		t.Fatalf("a used upload was taken again: %d %s", r.code, r.body)
	}
}

// A stored backup's archive renamed to another backup's file name restores as the
// stored backup, so the countdown names that backup's date, not the name's.
func TestRestoreCountdownNamesTheBackupItRestores(t *testing.T) {
	f := newCountdownFixture(t)
	admin := f.admin
	req, _ := http.NewRequest("POST", f.srv.URL+"/api/v1/backup-uploads?backup_id=20261001T080000Z-fedcba9876543210.tgbk", strings.NewReader("HELD"))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-CSRF-Token", admin.csrf)
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("upload %d %v", res.StatusCode, out)
	}
	token := out["upload_token"].(string)
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"upload_token": token, "passphrase": f.passOK, "warning_minutes": 5})
	if n := f.notice(t, f.staff); n["state"] != "scheduled" || n["backup_made_at"] != "2026-11-12T09:00:00Z" {
		t.Fatalf("a renamed archive's notice = %v", n)
	}
	f.clk.advance(5 * time.Minute)
	f.last(t).fire()
	if got := f.sup.asked(); len(got) != 1 || got[0] != heldBackup {
		t.Fatalf("supervisor asked %v", got)
	}
}

// A countdown starts the restore as the admin who set it. If that admin lost the
// admin role or was deactivated while it counted down, the restore doesn't
// start: the supervisor is never asked, staff see it didn't start, and the audit
// log says so.
func TestRestoreCountdownRechecksTheAdminWhoSetIt(t *testing.T) {
	f := newCountdownFixture(t)
	for i, tc := range []struct {
		name, email string
		revoke      func(id domain.ID)
	}{
		{"Ana Admin", "ana@firm.example", func(id domain.ID) {
			f.admin.must(http.StatusOK, "PATCH", "/api/v1/users/"+string(id), map[string]any{"roles": []string{"staff"}})
		}},
		{"Bo Admin", "bo@firm.example", func(id domain.ID) {
			f.admin.must(http.StatusOK, "POST", "/api/v1/users/"+string(id)+"/deactivate", nil)
		}},
	} {
		setter, id := enrollUser(t, f.app, f.srv.URL, f.admin, tc.name, tc.email, domain.RoleAdmin)
		setter.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
		tc.revoke(id)
		f.clk.advance(time.Minute)
		f.last(t).fire()
		if got := f.sup.asked(); len(got) != 0 {
			t.Fatalf("%s: the supervisor was asked %v", tc.name, got)
		}
		n := f.notice(t, f.staff)
		if n["state"] != "called_off" || n["outcome"] != "did_not_start" {
			t.Fatalf("%s: notice = %v", tc.name, n)
		}
		got := auditOrder(t, f.admin, heldBackup)
		if want := 3 * (i + 1); len(got) != want || got[len(got)-2] != "scheduled" || got[len(got)-1] != "did_not_start" {
			t.Fatalf("%s: audit = %v", tc.name, got)
		}
	}
}

// A restore that ended while a newer one was recorded still reads as ended: the core
// checks the restore it started by its own id, not the supervisor's newest.
func TestRestoreRunningEndsByItsOwnID(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	f.clk.advance(time.Minute)
	f.last(t).fire()
	const started = "restore-20261112T090200Z-00000000000000bb"
	if n := f.notice(t, f.staff); n["state"] != "running" || n["restore_id"] != started {
		t.Fatalf("running notice = %v", n)
	}
	ended := f.clk.now().UTC()
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{
		{"id": "restore-20261112T091000Z-00000000000000cc", "backup_id": heldBackup, "status": "failed", "error": "invalid_backup",
			"started": ended, "finished": ended},
		{"id": started, "backup_id": heldBackup, "status": "failed", "error": "invalid_backup", "started": ended.Add(-time.Minute), "finished": ended.Add(-time.Minute)},
	}
	f.sup.mu.Unlock()
	f.clk.advance(noticeCacheFor() + time.Second)
	if n := f.notice(t, f.staff); n["state"] == "running" {
		t.Fatalf("a restore that failed still reads as running behind a newer record: %v", n)
	}
}

// The slot is held while the scheduling is audited: a second restore is refused, but
// nobody is warned and no countdown runs until the audit row commits.
func TestRestoreSlotHeldUntilArmed(t *testing.T) {
	f := newCountdownFixture(t)
	s := f.app.backups.sched
	p := &pendingRestore{src: restoreSource{backup: heldBackup, madeOf: heldBackup}, createdAt: f.clk.now(), startsAt: f.clk.now(), warning: 2}
	if err := s.reserve(p); err != nil {
		t.Fatal(err)
	}
	if f.count() != 0 {
		t.Fatal("reserving armed a countdown")
	}
	if n := f.notice(t, f.staff); n["state"] != "none" {
		t.Fatalf("a reserved restore was shown: %v", n)
	}
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}); r.code != http.StatusConflict {
		t.Fatalf("second restore while one is reserved: %d %s", r.code, r.body)
	}
	f.clk.advance(30 * time.Second)
	if err := s.arm(p, nil); err != nil {
		t.Fatal(err)
	}
	if a := f.last(t); a.d != 2*time.Minute {
		t.Fatalf("countdown armed for %s, want the full warning from arming", a.d)
	}
	if n := f.notice(t, f.staff); n["state"] != "scheduled" || n["seconds_left"] != float64(120) {
		t.Fatalf("armed notice = %v", n)
	}
	q := &pendingRestore{src: restoreSource{backup: heldBackup}, warning: 1}
	if err := s.reserve(q); err == nil {
		t.Fatal("a second restore reserved the slot")
	}
	callOffNow(t, s)
	if err := s.reserve(q); err != nil {
		t.Fatal(err)
	}
	s.release(q)
	if err := s.reserve(q); err != nil {
		t.Fatalf("release kept the slot: %v", err)
	}
}

// An archive the dashboard form uploaded for a waiting restore goes when that restore
// is called off, doesn't start, or the core restarts. An API upload token stays.
func TestFormUploadRemovedWhenRestoreWontStart(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	if err := os.MkdirAll(b.uploads, 0o700); err != nil {
		t.Fatal(err)
	}
	place := func(token string, form bool) {
		t.Helper()
		files := []string{".tgbk", ".id"}
		if form {
			files = append(files, formUploadMark)
		}
		for _, ext := range files {
			if err := os.WriteFile(filepath.Join(b.uploads, token+ext), []byte(heldBackup), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	there := func(token string) bool {
		_, err := os.Stat(filepath.Join(b.uploads, token+".tgbk"))
		return err == nil
	}
	tok := func(c byte) string { return strings.Repeat(string(c), 64) }
	formTok, apiTok, oldTok := tok('a'), tok('b'), tok('c')
	place(formTok, true)
	place(apiTok, false)

	for _, own := range []struct {
		token string
		form  bool
	}{{formTok, true}, {apiTok, false}} {
		p := &pendingRestore{src: restoreSource{upload: own.token, madeOf: heldBackup}, formOwned: own.form, createdAt: f.clk.now(), warning: 1}
		if err := b.sched.reserve(p); err != nil {
			t.Fatal(err)
		}
		if err := b.sched.arm(p, nil); err != nil {
			t.Fatal(err)
		}
		callOffNow(t, b.sched)
	}
	if there(formTok) {
		t.Fatal("calling off left the form's upload")
	}
	if !there(apiTok) {
		t.Fatal("calling off removed an API upload its caller may reuse")
	}

	// A start that fails removes the form's upload too.
	f.sup.mu.Lock()
	f.sup.refuse = true
	f.sup.mu.Unlock()
	place(formTok, true)
	p := &pendingRestore{src: restoreSource{upload: formTok, madeOf: heldBackup}, formOwned: true, createdAt: f.clk.now(), warning: 1}
	if err := b.sched.reserve(p); err != nil {
		t.Fatal(err)
	}
	if err := b.sched.arm(p, nil); err != nil {
		t.Fatal(err)
	}
	f.clk.advance(time.Minute)
	f.last(t).fire()
	if there(formTok) {
		t.Fatal("a restore that didn't start left the form's upload")
	}

	// A core that starts removes form uploads a waiting restore left behind: one whose
	// mark holds no time, and one whose restore can no longer start.
	place(oldTok, true)
	b.sweepFormUploads()
	if there(oldTok) || !there(apiTok) {
		t.Fatalf("sweep: form upload there %v, API upload there %v", there(oldTok), there(apiTok))
	}
	// During an update the core whose restore waits may still be serving: its archive
	// stays until the restore could no longer start, then goes.
	liveTok := tok('d')
	place(liveTok, true)
	due := b.formUploadDeadline(5).UTC().Format(time.RFC3339Nano)
	if err := os.WriteFile(filepath.Join(b.uploads, liveTok+formUploadMark), []byte(due), 0o600); err != nil {
		t.Fatal(err)
	}
	b.sweepHourly(context.Background())
	if !there(liveTok) {
		t.Fatal("a starting core removed the archive of a restore another core still holds")
	}
	f.clk.advance(5*time.Minute + restoreStartTimeout() + 2*time.Minute)
	// The hourly sweep must remove expired form uploads without a restart or new restore request.
	b.sweepHourly(context.Background())
	if there(liveTok) {
		t.Fatal("an archive whose restore can no longer start stayed")
	}
}

// callOffNow calls off s's waiting restore as an audited call-off would.
func callOffNow(t *testing.T, s *restoreSched) {
	t.Helper()
	p, err := s.hold(time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s.callOff(p)
}

// A call-off the audit log can't record calls nothing off: the restore keeps waiting,
// with the time it had left, and the admin gets the error, not a 204.
func TestCallOffWaitsForItsAuditRow(t *testing.T) {
	f := newCountdownFixture(t)
	super, err := db.OpenPostgres(f.dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := super.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 2, "reason": "Moving servers"})
	f.clk.advance(30 * time.Second)
	exec(`CREATE OR REPLACE FUNCTION test_refuse_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.field = 'cancelled' THEN RAISE EXCEPTION 'synthetic audit failure'; END IF; RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_refuse_audit BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION test_refuse_audit()`)
	if r := f.admin.do("DELETE", "/api/v1/restores/scheduled", nil); r.code < 500 {
		t.Fatalf("a call-off the log refused: %d %s", r.code, r.body)
	}
	if n := f.notice(t, f.staff); n["state"] != "scheduled" || n["seconds_left"] != float64(90) {
		t.Fatalf("after a refused call-off the notice reads %v, want the countdown with 90 seconds left", n)
	}
	if a := f.last(t); f.count() != 2 || a.d <= 89*time.Second || a.d > 90*time.Second || a.stopped {
		t.Fatalf("the countdown was not given back its 90 seconds: %d armed, last %v", f.count(), f.last(t).d)
	}
	f.clk.advance(90 * time.Second)
	f.last(t).fire()
	f.sup.mu.Lock()
	got := append([]string(nil), f.sup.restores...)
	f.sup.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the restore whose call-off failed did not start when its time came: %v", got)
	}
	exec(`DROP TRIGGER IF EXISTS test_refuse_audit ON audit_log`)
}

// The answers outlast the core: a restore restarts it, and a retry that comes after
// still gets the first answer instead of setting or calling off a restore again.
func TestRestoreKeysOutlastARestart(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "First"}
	first := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-1")
	if first.code != http.StatusAccepted {
		t.Fatalf("schedule: %d %s", first.code, first.body)
	}
	if r := f.admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-1"); r.code != http.StatusNoContent {
		t.Fatalf("call off: %d %s", r.code, r.body)
	}
	// A new process: nothing waits, and the answers come only from the file.
	b.keys = &restoreKeys{file: b.keys.file}
	again := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-1")
	if again.code != http.StatusAccepted || again.body != first.body {
		t.Fatalf("replay after a restart: %d %s, first %s", again.code, again.body, first.body)
	}
	if f.count() != 1 {
		t.Fatalf("a replay after a restart armed %d countdowns", f.count())
	}
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Second"})
	b.keys = &restoreKeys{file: b.keys.file}
	if r := f.admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-1"); r.code != http.StatusNoContent {
		t.Fatalf("retried call off after a restart: %d %s", r.code, r.body)
	}
	if r := f.admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusOK || r.json["reason"] != "Second" {
		t.Fatalf("a call-off retried after a restart called off the next restore: %d %s", r.code, r.body)
	}
}

// A keyed call-off doesn't wait while a keyed restore's archive is still being
// checked: the check runs before the restore takes its turn among keyed writes.
func TestKeyedCallOffSkipsASlowArchiveCheck(t *testing.T) {
	f := newCountdownFixture(t)
	stall, asked := make(chan struct{}), make(chan struct{}, 4)
	f.sup.mu.Lock()
	f.sup.archiveStall, f.sup.archiveAsked = stall, asked
	f.sup.mu.Unlock()
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Slow"}
	done := make(chan resp, 1)
	go func() { done <- f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "slow-1") }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the restore never checked its archive")
	}
	off := make(chan resp, 1)
	go func() { off <- f.admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-slow") }()
	select {
	case r := <-off:
		if r.code != http.StatusNotFound {
			t.Fatalf("call-off with nothing set: %d %s", r.code, r.body)
		}
	case <-time.After(5 * time.Second):
		close(stall)
		t.Fatal("a keyed call-off waited behind an archive check")
	}
	f.sup.mu.Lock()
	f.sup.archiveStall, f.sup.archiveAsked = nil, nil
	f.sup.mu.Unlock()
	close(stall)
	if r := <-done; r.code != http.StatusAccepted {
		t.Fatalf("schedule after its check: %d %s", r.code, r.body)
	}
	if f.count() != 1 {
		t.Fatalf("armed %d countdowns", f.count())
	}
}

// A keyed restore sent while another waits still checks its archive before its turn,
// since the one waiting may be called off first: that call-off doesn't wait on the check.
func TestKeyedCallOffSkipsTheCheckOfTheNextRestore(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "First"})
	stall, asked := make(chan struct{}), make(chan struct{}, 4)
	f.sup.mu.Lock()
	f.sup.archiveStall, f.sup.archiveAsked = stall, asked
	f.sup.mu.Unlock()
	next := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Second"}
	done := make(chan resp, 1)
	go func() { done <- f.admin.do("POST", "/api/v1/restores", next, "Idempotency-Key", "next-1") }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		close(stall)
		t.Fatal("a restore sent while another waits never checked its archive")
	}
	off := make(chan resp, 1)
	go func() { off <- f.admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-first") }()
	select {
	case r := <-off:
		if r.code != http.StatusNoContent {
			t.Fatalf("call off the first: %d %s", r.code, r.body)
		}
	case <-time.After(5 * time.Second):
		close(stall)
		t.Fatal("a keyed call-off waited behind the next restore's archive check")
	}
	f.sup.mu.Lock()
	f.sup.archiveStall, f.sup.archiveAsked = nil, nil
	f.sup.mu.Unlock()
	close(stall)
	if r := <-done; r.code != http.StatusAccepted || r.json["reason"] != "Second" {
		t.Fatalf("the next restore after the call-off: %d %s", r.code, r.body)
	}
}

// A retried restore write with the same Idempotency-Key gets its first answer and does
// nothing again: a retried schedule arms no second countdown, and a retried call-off
// never calls off a restore set after it. The same key with another body is refused.
func TestRestoreWritesReplayTheirIdempotencyKey(t *testing.T) {
	f := newCountdownFixture(t)
	admin := f.admin
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "First"}
	first := admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-1")
	if first.code != http.StatusAccepted {
		t.Fatalf("schedule: %d %s", first.code, first.body)
	}
	again := admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-1")
	if again.code != http.StatusAccepted || again.body != first.body {
		t.Fatalf("replay: %d %s, first %s", again.code, again.body, first.body)
	}
	if f.count() != 1 {
		t.Fatalf("a replay armed %d countdowns", f.count())
	}
	// A restore that adopts another computer's field key changes the key core seals
	// with; a replay still matches its first answer, since its digest uses the
	// installation's own key.
	f.app.setupKey = []byte("an adopted field key, 32 bytes!!")
	if r := admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-1"); r.code != http.StatusAccepted || r.body != first.body {
		t.Fatalf("replay after a field key change: %d %s", r.code, r.body)
	}
	if got := auditOrder(t, admin, heldBackup); strings.Join(got, ",") != "schedule_requested,scheduled" {
		t.Fatalf("a replay wrote audit %v", got)
	}
	other := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Other"}
	if r := admin.do("POST", "/api/v1/restores", other, "Idempotency-Key", "set-1"); r.code != http.StatusConflict || r.json["code"] != "idempotency_conflict" {
		t.Fatalf("same key, other body: %d %s", r.code, r.body)
	}
	// A key is at most 200 characters.
	if r := admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", strings.Repeat("k", 201)); r.code != http.StatusBadRequest {
		t.Fatalf("201-character key: %d %s", r.code, r.body)
	}

	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-1"); r.code != http.StatusNoContent {
		t.Fatalf("call off: %d %s", r.code, r.body)
	}
	second := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Second"}
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", second)
	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-1"); r.code != http.StatusNoContent {
		t.Fatalf("retried call off: %d %s", r.code, r.body)
	}
	if r := admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusOK || r.json["reason"] != "Second" {
		t.Fatalf("a retried call off called off the next restore: %d %s", r.code, r.body)
	}
	if f.last(t).stopped {
		t.Fatal("the second countdown was stopped by a replay")
	}
	// A failed write keeps nothing: the key works again once it can succeed.
	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-2"); r.code != http.StatusNoContent {
		t.Fatalf("call off: %d %s", r.code, r.body)
	}
	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-3"); r.code != http.StatusNotFound {
		t.Fatalf("call off with none waiting: %d %s", r.code, r.body)
	}
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", second)
	if r := admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "off-3"); r.code != http.StatusNoContent {
		t.Fatalf("a key whose first try failed: %d %s", r.code, r.body)
	}
}

// An MCP call of getRestoreNotice is as passive as the REST read: neither the /mcp
// request's own sign-in check nor the call slides the session. Any other tool does.
func TestRestoreNoticeOverMCPIsPassive(t *testing.T) {
	f := newCountdownFixture(t)
	staff := f.staff
	staffID := str(t, staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	idle := func() time.Time {
		t.Helper()
		var at int64
		if err := f.app.Pool.QueryRow(`SELECT idle_expires_at FROM core.sessions WHERE user_id=$1 AND revoked_at IS NULL AND token_hash LIKE 's:%'`, staffID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return time.UnixMicro(at)
	}
	call := func(name string) resp {
		return staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": map[string]any{}}})
	}
	before := idle()
	time.Sleep(20 * time.Millisecond)
	if r := call("getRestoreNotice"); !strings.Contains(r.body, `state`) {
		t.Fatalf("MCP notice: %s", r.body)
	}
	if got := idle(); !got.Equal(before) {
		t.Fatalf("an MCP notice read moved idle expiry from %s to %s", before, got)
	}
	time.Sleep(20 * time.Millisecond)
	call("getMe")
	if got := idle(); !got.After(before) {
		t.Fatalf("an ordinary MCP call left idle expiry at %s", got)
	}
}

// A key whose process stopped before it kept the answer is asked about, not run again
// blindly: a restore the supervisor started since is that request's answer, and with
// none the request runs again.
func TestRestoreRequiresLookupBeforeAdmissionAndCountdownStart(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	for _, warning := range []int{0, 1} {
		var headers []string
		if warning == 0 {
			headers = []string{"Idempotency-Key", "legacy-now"}
		}
		r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": warning}, headers...)
		if r.code != http.StatusConflict || len(f.sup.asked()) != 0 {
			t.Fatalf("legacy supervisor admitted warning %d: %d %s, starts %v", warning, r.code, r.body, f.sup.asked())
		}
	}
	f.sup.mu.Lock()
	f.sup.legacyLookup = false
	f.sup.mu.Unlock()
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	f.sup.mu.Lock()
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	f.last(t).fire()
	if len(f.sup.asked()) != 0 {
		t.Fatalf("countdown started against a downgraded supervisor: %v", f.sup.asked())
	}
	if n := f.notice(t, f.staff); n["outcome"] != "did_not_start" {
		t.Fatalf("countdown did not record failure: %v", n)
	}
}

func TestRestoreKeyPendingAtARestartIsReconciled(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	now := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	first := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "now-1")
	if first.code != http.StatusCreated {
		t.Fatalf("restore now: %d %s", first.code, first.body)
	}
	// The core stopped after the supervisor took the restore and before the answer was
	// kept: the file still holds the key as pending.
	raw, err := os.ReadFile(b.keys.file)
	if err != nil {
		t.Fatal(err)
	}
	var saved []savedKey
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != 1 {
		t.Fatalf("kept keys: %v %s", err, raw)
	}
	saved[0].Pending, saved[0].Status, saved[0].Body = true, 0, nil
	saved[0].At = saved[0].At.Add(-365 * 24 * time.Hour) // unresolved beyond the normal response lifetime
	pending, _ := json.Marshal(saved)
	if err := os.WriteFile(b.keys.file, pending, 0o600); err != nil {
		t.Fatal(err)
	}
	f.sup.mu.Lock()
	// Another admin's restore started since is not this request's; the one the
	// supervisor took under this key's request id is.
	f.sup.list = []map[string]any{
		{"id": "restore-20261112T090300Z-00000000000000cc", "backup_id": heldBackup, "status": "running",
			"started": saved[0].At.Add(2 * time.Second).UTC().Format(time.RFC3339), "request": "someone-else"},
		{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "running",
			"started": saved[0].At.Add(time.Second).UTC().Format(time.RFC3339), "request": saved[0].Req}}
	f.sup.mu.Unlock()
	if saved[0].Req == "" {
		t.Fatalf("the pending key kept no request id: %s", raw)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	b.sched = newRestoreSched(b) // the restart drops what the old process held
	// An older supervisor may have accepted this restore without retaining its request ID.
	// Its empty/unfiltered response is not evidence that the restore never started.
	f.sup.mu.Lock()
	confirmed := f.sup.list
	f.sup.list = nil
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	legacy := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "now-1")
	if legacy.code != http.StatusConflict || len(f.sup.asked()) != 1 {
		t.Fatalf("legacy lookup allowed a retry: %d %s, starts %v", legacy.code, legacy.body, f.sup.asked())
	}
	f.sup.mu.Lock()
	f.sup.list = confirmed
	f.sup.legacyLookup = false
	f.sup.mu.Unlock()
	again := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "now-1")
	if again.code != http.StatusCreated || again.json["id"] != "restore-20261112T090200Z-00000000000000bb" {
		t.Fatalf("retry after the restart: %d %s", again.code, again.body)
	}
	if got := f.sup.asked(); len(got) != 1 {
		t.Fatalf("a retry after the restart restored again: %v", got)
	}

	// Pending, and the supervisor started nothing since: the request runs again.
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "completed",
		"started": "2026-11-12T09:02:00Z", "finished": "2026-11-12T09:03:00Z"}}
	f.sup.mu.Unlock()
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Later"}
	if r := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-9"); r.code != http.StatusAccepted {
		t.Fatalf("schedule: %d %s", r.code, r.body)
	}
	raw, _ = os.ReadFile(b.keys.file)
	saved = nil
	_ = json.Unmarshal(raw, &saved)
	for i := range saved {
		saved[i].Pending, saved[i].Status, saved[i].Body = true, 0, nil
	}
	pending, _ = json.Marshal(saved)
	if err := os.WriteFile(b.keys.file, pending, 0o600); err != nil {
		t.Fatal(err)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	b.sched.close()
	b.sched = newRestoreSched(b)
	armed := f.count()
	b.sched.after = func(d time.Duration, fire func()) func() bool {
		f.mu.Lock()
		f.armed = append(f.armed, &armedCountdown{d: d, fire: fire})
		f.mu.Unlock()
		return func() bool { return true }
	}
	if r := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "set-9"); r.code != http.StatusAccepted || r.json["reason"] != "Later" {
		t.Fatalf("a countdown lost with its process is set again: %d %s", r.code, r.body)
	}
	if f.count() != armed+1 {
		t.Fatalf("the retried countdown armed %d", f.count()-armed)
	}
}

// A restore the supervisor took whose answer never reached the core is not started a
// second time: the core asks by the request id it sent, at once or on the retry.
func TestRestoreAnswerLostIsAskedNotRepeated(t *testing.T) {
	f := newCountdownFixture(t)
	now := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	f.sup.mu.Lock()
	f.sup.lose = true
	f.sup.mu.Unlock()
	r := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "lost-1")
	if r.code != http.StatusCreated || r.json["id"] != "restore-20261112T090200Z-00000000000000bb" {
		t.Fatalf("a restore whose answer was lost: %d %s", r.code, r.body)
	}
	if got := f.sup.asked(); len(got) != 1 {
		t.Fatalf("restores started: %v", got)
	}

	// The answer is lost and the list can't be read either: the request fails, keeps
	// its key, and the retry finds the restore instead of starting another.
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "completed",
		"started": "2026-11-12T09:02:00Z", "finished": "2026-11-12T09:03:00Z", "request": f.sup.reqIDs[0]}}
	f.sup.noList = true
	f.sup.mu.Unlock()
	if r := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "lost-2"); r.code != 502 || !strings.Contains(r.body, "restore_outcome_unknown") || !strings.Contains(r.body, "original Idempotency-Key") {
		t.Fatalf("a restore with no answer and no list: %d %s", r.code, r.body)
	}
	// It may be running, so no other restore can be set; with no word from the
	// supervisor that it runs, nobody's work is blocked.
	if n := f.notice(t, f.staff); n["state"] != "none" {
		t.Fatalf("an unsure immediate restore shows %v", n)
	}
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while an immediate start is unsure: %d %s", r.code, r.body)
	}
	f.sup.mu.Lock()
	f.sup.noList, f.sup.lose = false, false
	sent := f.sup.reqIDs[len(f.sup.reqIDs)-1]
	f.sup.list[len(f.sup.list)-1]["id"] = "restore-20261112T091000Z-00000000000000dd"
	f.sup.mu.Unlock()
	again := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "lost-2")
	if again.code != http.StatusCreated || again.json["id"] != "restore-20261112T091000Z-00000000000000dd" {
		t.Fatalf("the retry: %d %s", again.code, again.body)
	}
	if got := f.sup.asked(); len(got) != 2 {
		t.Fatalf("the retry started another restore: %v", got)
	}
	if sent == f.sup.reqIDs[0] {
		t.Fatal("two keys sent one request id")
	}
	// The restore the retry found holds the slot while it runs.
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while the found restore runs: %d %s", r.code, r.body)
	}
}

// The countdown starts its restore under the request id its Idempotency-Key keeps, so
// when the answer to that start is lost the core finds the restore instead of losing it.
func TestRestoreCountdownStartsUnderItsKeysRequestID(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Bad import"}
	if r := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "cd-1"); r.code != http.StatusAccepted {
		t.Fatalf("schedule: %d %s", r.code, r.body)
	}
	raw, err := os.ReadFile(b.keys.file)
	if err != nil {
		t.Fatal(err)
	}
	var saved []savedKey
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != 1 || saved[0].Req == "" {
		t.Fatalf("kept keys: %v %s", err, raw)
	}
	// The answer is lost and the list can't be read either: the restore may be
	// running, so the slot stays held, but nobody is blocked without the
	// supervisor's word that it runs.
	f.sup.mu.Lock()
	f.sup.lose, f.sup.noList = true, true
	f.sup.mu.Unlock()
	f.last(t).fire()
	f.sup.mu.Lock()
	sent := append([]string(nil), f.sup.reqIDs...)
	who := append([]string(nil), f.sup.askedBy...)
	f.sup.lose = false
	f.sup.mu.Unlock()
	if len(sent) != 1 || sent[0] != saved[0].Req {
		t.Fatalf("the countdown sent request ids %v, the key keeps %q", sent, saved[0].Req)
	}
	// The restore replaces the audit rows, so the supervisor is told who set the
	// countdown and when, to keep in its record.
	if len(who) != 1 || !strings.HasPrefix(who[0], f.me+"|") || len(who[0]) == len(f.me)+1 {
		t.Fatalf("the countdown told the supervisor %v, want %s and when it was set", who, f.me)
	}
	// Read back later, the restore still names the admin who set it.
	if got := f.admin.must(http.StatusOK, "GET", "/api/v1/restores/restore-20261112T090200Z-00000000000000bb", nil).json["created_by"]; got != f.me {
		t.Fatalf("the restore read back names %v, want %s", got, f.me)
	}
	if got := f.sup.asked(); len(got) != 1 {
		t.Fatalf("restores started: %v", got)
	}
	if n := f.notice(t, f.staff); n["state"] != "none" {
		t.Fatalf("an unsure start shows %v", n)
	}
	// A supervisor that stalls on the lookup doesn't hold the notice, which every save
	// waits on: the start stays unsure and blocks nobody.
	stall := make(chan struct{})
	f.sup.mu.Lock()
	f.sup.stall = stall
	f.sup.mu.Unlock()
	began := time.Now()
	n := f.notice(t, f.staff)
	waited := time.Since(began)
	f.sup.mu.Lock()
	f.sup.stall = nil
	f.sup.mu.Unlock()
	close(stall)
	if n["state"] != "none" || waited > 20*time.Second {
		t.Fatalf("a stalled lookup gave %v after %s", n, waited)
	}
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while the start is unsure: %d %s", r.code, r.body)
	}
	if got := auditOrder(t, f.admin, heldBackup); len(got) > 0 && got[len(got)-1] == "did_not_start" {
		t.Fatalf("an unsure start was audited as not started: %v", got)
	}
	// Once the list reads, the restore the supervisor took is the running one.
	f.sup.mu.Lock()
	f.sup.noList = false
	f.sup.mu.Unlock()
	if n := f.notice(t, f.staff); n["state"] != "running" || n["restore_id"] != "restore-20261112T090200Z-00000000000000bb" {
		t.Fatalf("the confirmed restore shows %v", n)
	}

	// It finishes; a second countdown's start is lost and the supervisor never took
	// it: once the list reads without it, the restore is shown as not started.
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "completed",
		"started": "2026-11-12T09:02:00Z", "finished": "2026-11-12T09:03:00Z", "request": saved[0].Req}}
	f.sup.mu.Unlock()
	f.clk.advance(2 * time.Minute)
	if r := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "cd-2"); r.code != http.StatusAccepted {
		t.Fatalf("schedule after the first finished: %d %s", r.code, r.body)
	}
	f.sup.mu.Lock()
	f.sup.lose, f.sup.noList = true, true
	f.sup.mu.Unlock()
	f.last(t).fire()
	f.sup.mu.Lock()
	second := f.sup.reqIDs[len(f.sup.reqIDs)-1]
	kept := f.sup.list[:0]
	for _, rec := range f.sup.list {
		if rec["request"] != second {
			kept = append(kept, rec)
		}
	}
	f.sup.list, f.sup.lose, f.sup.noList = kept, false, false
	f.sup.mu.Unlock()
	if n := f.notice(t, f.staff); n["state"] != "called_off" || n["outcome"] != "did_not_start" {
		t.Fatalf("a start the supervisor never took shows %v", n)
	}
	if got := auditOrder(t, f.admin, heldBackup); len(got) == 0 || got[len(got)-1] != "did_not_start" {
		t.Fatalf("audit after a start the supervisor never took: %v", got)
	}
}

// A keys file that is there but can't be read is not written over: keyed restores
// are refused until it reads, so no retry loses the request id it must ask about.
func TestRestoreKeysUnreadableRefuseKeyedRestores(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	if err := os.MkdirAll(filepath.Dir(b.keys.file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.keys.file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	now := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	if r := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "k-1"); r.code < 500 {
		t.Fatalf("a keyed restore with an unreadable keys file: %d %s", r.code, r.body)
	}
	if got := f.sup.asked(); len(got) != 0 {
		t.Fatalf("restores started: %v", got)
	}
	if raw, _ := os.ReadFile(b.keys.file); string(raw) != "{not json" {
		t.Fatalf("the unreadable keys file was written over: %s", raw)
	}
	if err := os.WriteFile(b.keys.file, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "k-1"); r.code != http.StatusCreated {
		t.Fatalf("a keyed restore once the file reads: %d %s", r.code, r.body)
	}
	// The body holds the passphrase: the file keeps only a keyed digest of it.
	raw, _ := os.ReadFile(b.keys.file)
	body, _ := json.Marshal(now)
	plain := sha256.Sum256(body)
	var saved []savedKey
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != 1 {
		t.Fatalf("kept keys: %v %s", err, raw)
	}
	if saved[0].Hash == hex.EncodeToString(plain[:]) || strings.Contains(string(raw), f.passOK) {
		t.Fatalf("the keys file can test a passphrase: %s", raw)
	}
}

// Shutdown drops a waiting restore before the HTTP server drains, so a countdown that
// runs out while a request finishes starts nothing.
func TestShutdownDisarmsTheCountdownFirst(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	f.app.StopRestores()
	f.clk.advance(time.Minute)
	f.last(t).fire()
	if got := f.sup.asked(); len(got) != 0 {
		t.Fatalf("a countdown that ran out during shutdown started a restore: %v", got)
	}
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a restore set while shutting down: %d %s", r.code, r.body)
	}
}

// The slot stays taken while the supervisor runs a restore, so no countdown can take
// over the notice while the first restore is taking Togavsu offline.
func TestNoNewRestoreWhileOneRuns(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0})
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 5}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while a restore runs: %d %s", r.code, r.body)
	}
	if n := f.notice(t, f.staff); n["state"] != "running" {
		t.Fatalf("notice while the restore runs: %v", n)
	}
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "completed",
		"started": "2026-11-12T09:02:00Z", "finished": "2026-11-12T09:03:00Z"}}
	f.sup.mu.Unlock()
	f.clk.advance(noticeCacheFor() + time.Second)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 5})
}

// A call-off names the restore its page showed: a page left open never calls off a
// restore set after it.
func TestStaleCallOffLeavesANewerRestore(t *testing.T) {
	f := newCountdownFixture(t)
	first := f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "First"})
	old := str(t, first.json, "created_at")
	f.admin.must(http.StatusNoContent, "DELETE", "/api/v1/restores/scheduled?created_at="+url.QueryEscape(old), nil)
	second := f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Second"})
	if r := f.admin.do("DELETE", "/api/v1/restores/scheduled?created_at="+url.QueryEscape(old), nil); r.code != http.StatusConflict {
		t.Fatalf("a stale call-off: %d %s", r.code, r.body)
	}
	if r := f.admin.do("GET", "/api/v1/restores/scheduled", nil); r.code != http.StatusOK || r.json["reason"] != "Second" {
		t.Fatalf("the newer restore after a stale call-off: %d %s", r.code, r.body)
	}
	if r := f.admin.do("DELETE", "/api/v1/restores/scheduled?created_at=yesterday", nil); r.code != http.StatusBadRequest {
		t.Fatalf("a created_at that is no time: %d %s", r.code, r.body)
	}
	f.admin.must(http.StatusNoContent, "DELETE", "/api/v1/restores/scheduled?created_at="+url.QueryEscape(str(t, second.json, "created_at")), nil)
}

// Clients see the countdown and not the admin's reason; the firm's people see both.
func TestClientsSeeTheCountdownWithoutTheReason(t *testing.T) {
	f := newCountdownFixture(t)
	cli, _ := enrollUser(t, f.app, f.srv.URL, f.admin, "Cleo Client", "cleo@client.example", domain.RoleClient)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Smith matter import went wrong"})
	if n := f.notice(t, cli); n["state"] != "scheduled" || n["reason"] != "" {
		t.Fatalf("client notice: %v", n)
	}
	if n := f.notice(t, f.staff); n["reason"] != "Smith matter import went wrong" {
		t.Fatalf("staff notice: %v", n)
	}
}

// Two cores on the same uploads folder, as an old and a new one during an update,
// share the Idempotency-Key answers: a retry the new core takes while the old one's
// first request runs waits for it and gets its answer, and starts nothing again.
func TestRestoreKeysHoldAcrossCores(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	oldCore := &restoreKeys{file: b.keys.file}
	newCore := &restoreKeys{file: b.keys.file}
	p := domain.Principal{UserID: domain.ID(f.me)}
	body := []byte(`{"backup_id":"x"}`)
	ran := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan int, 1)
	go func() {
		status, _, err := oldCore.do(context.Background(), b, p, "createRestore", "k-handoff", body, func(string) (int, any, error) {
			close(ran)
			<-release
			return http.StatusAccepted, map[string]any{"id": "restore-1"}, nil
		}, func(string) (int, any, bool, error) { return 0, nil, false, nil })
		if err != nil {
			t.Errorf("first request: %v", err)
		}
		firstDone <- status
	}()
	<-ran
	second := make(chan int, 1)
	var again atomic.Int32
	go func() {
		status, _, err := newCore.do(context.Background(), b, p, "createRestore", "k-handoff", body, func(string) (int, any, error) {
			again.Add(1)
			return http.StatusAccepted, map[string]any{"id": "restore-2"}, nil
		}, func(string) (int, any, bool, error) {
			again.Add(1)
			return 0, nil, false, nil
		})
		if err != nil {
			t.Errorf("retry: %v", err)
		}
		second <- status
	}()
	select {
	case <-second:
		t.Fatal("the retry answered while the first request still ran")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if got := <-firstDone; got != http.StatusAccepted {
		t.Fatalf("first request answered %d", got)
	}
	if got := <-second; got != http.StatusAccepted || again.Load() != 0 {
		t.Fatalf("retry answered %d, ran again %d times", got, again.Load())
	}
}

// A core that restarted while the supervisor still runs a restore knows nothing of
// it in memory: a new countdown gets 409 and every user sees the restore running.
func TestRestoreRunningBeforeARestartHoldsTheSlot(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000cc", "backup_id": heldBackup, "status": "running",
		"started": "2026-11-12T09:02:00Z"}}
	f.sup.mu.Unlock()
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while the supervisor runs a restore: %d %s", r.code, r.body)
	}
	if n := f.notice(t, f.staff); n["state"] != "running" || n["restore_id"] != "restore-20261112T090200Z-00000000000000cc" {
		t.Fatalf("a restore running before the restart shows %v", n)
	}
	if got := f.sup.asked(); len(got) != 0 {
		t.Fatalf("restores started: %v", got)
	}
}

// A countdown set when its answer can't be written down still answers a retry in
// this process with that first answer, runs nothing again, and is written down once
// the file takes writes again.
func TestRestoreKeyAnswerKeptWhenTheFileFails(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	keys := &restoreKeys{file: b.keys.file}
	p := domain.Principal{UserID: domain.ID(f.me)}
	body := []byte(`{"backup_id":"x"}`)
	block := keys.file + ".tmp"
	status, _, err := keys.do(context.Background(), b, p, "createRestore", "k-unsaved", body, func(string) (int, any, error) {
		// The pending mark is down; now the file stops taking writes.
		if err := os.MkdirAll(filepath.Join(block, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return http.StatusAccepted, map[string]any{"id": "restore-1"}, nil
	}, func(string) (int, any, bool, error) { return 0, nil, false, nil })
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("first request: %d %v", status, err)
	}
	var again atomic.Int32
	retry := func(k *restoreKeys) (int, any) {
		status, out, err := k.do(context.Background(), b, p, "createRestore", "k-unsaved", body, func(string) (int, any, error) {
			again.Add(1)
			return http.StatusConflict, nil, domain.Conflict("a restore is already set")
		}, func(string) (int, any, bool, error) {
			again.Add(1)
			return 0, nil, false, nil
		})
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		return status, out
	}
	if got, out := retry(keys); got != http.StatusAccepted || out.(map[string]any)["id"] != "restore-1" || again.Load() != 0 {
		t.Fatalf("retry while the file fails: %d %v, ran again %d times", got, out, again.Load())
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	if got, _ := retry(keys); got != http.StatusAccepted || again.Load() != 0 {
		t.Fatalf("retry once the file takes writes: %d, ran again %d times", got, again.Load())
	}
	// A new process reads the answer from the file.
	if got, _ := retry(&restoreKeys{file: keys.file}); got != http.StatusAccepted || again.Load() != 0 {
		t.Fatalf("retry after a restart: %d, ran again %d times", got, again.Load())
	}
}

// An upload the supervisor doesn't hold must open with this installation's
// passphrase before anyone is warned: a damaged or foreign file is refused, and a
// good one is set.
func TestRestoreCountdownChecksAnUploadFirst(t *testing.T) {
	f := newCountdownFixture(t)
	admin := f.admin
	upload := func(body []byte) string {
		t.Helper()
		req, _ := http.NewRequest("POST", f.srv.URL+"/api/v1/backup-uploads?backup_id=20261001T080000Z-0123456789abcdef.tgbk", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-CSRF-Token", admin.csrf)
		res, err := admin.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("upload %d %v", res.StatusCode, out)
		}
		return out["upload_token"].(string)
	}
	archive := func(id, pass, sum string) []byte { return testArchive(t, id, pass, sum) }
	dumpSum := testDumpSum
	conflict := upload(archive(heldBackup, f.passOK, dumpSum))
	if err := os.WriteFile(filepath.Join(f.app.backups.uploads, conflict+".id"), []byte(heldBackup), 0600); err != nil {
		t.Fatal(err)
	}
	if r := admin.do("POST", "/api/v1/restores", map[string]any{"upload_token": conflict, "passphrase": f.passOK, "warning_minutes": 5}); r.code != 409 || f.count() != 0 {
		t.Fatalf("conflicting upload %d %s", r.code, r.body)
	}
	good := archive("20261001T080000Z-0123456789abcdef", f.passOK, dumpSum)
	damaged := append([]byte(nil), good...)
	damaged[len(damaged)-10] ^= 0xff
	cases := map[string][]byte{
		"missing exported file":   testArchivePayload(t, "20261001T080000Z-0123456789abcdef", f.passOK, dumpSum, incompleteFileExport(t)),
		"not an archive":          []byte("ARCHIVE"),
		"damaged":                 damaged,
		"another installation's":  archive("20261001T080000Z-0123456789abcdef", "another installation's passphrase", dumpSum),
		"misnamed":                archive("20250101T080000Z-0123456789abcdef", f.passOK, dumpSum),
		"dump checksum missing":   archive("20261001T080000Z-0123456789abcdef", f.passOK, ""),
		"dump checksum off":       archive("20261001T080000Z-0123456789abcdef", f.passOK, strings.Repeat("0", 64)),
		"files listed one by one": testArchiveWithFiles(t, "20261001T080000Z-0123456789abcdef", f.passOK, dumpSum, []byte("a letter")),
	}
	for name, body := range cases {
		token := upload(body)
		r := admin.do("POST", "/api/v1/restores", map[string]any{"upload_token": token, "passphrase": f.passOK, "warning_minutes": 5})
		if r.code != http.StatusBadRequest || r.json["field"] != "upload_token" {
			t.Fatalf("%s upload: %d %s", name, r.code, r.body)
		}
	}
	if f.count() != 0 {
		t.Fatal("an upload that can't be restored was scheduled")
	}
	f.sup.mu.Lock()
	f.sup.maxImportBytes = int64(len(good) - 1)
	f.sup.mu.Unlock()
	admin.must(http.StatusBadRequest, "POST", "/api/v1/restores", map[string]any{"upload_token": upload(good), "passphrase": f.passOK, "warning_minutes": 5})
	if f.count() != 0 {
		t.Fatal("oversized archive armed a countdown")
	}
	f.sup.mu.Lock()
	f.sup.maxImportBytes = int64(len(good))
	f.sup.mu.Unlock()
	admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"upload_token": upload(good), "passphrase": f.passOK, "warning_minutes": 5})
	if f.count() != 1 {
		t.Fatalf("a good upload armed %d countdowns", f.count())
	}
}

// A countdown is never set while its Idempotency-Key answer can't be written down,
// so a restart can't leave a retry to set a second one.
func TestRestoreCountdownCrashBeforeArm(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	p := domain.Principal{UserID: domain.ID(f.me)}
	body := []byte(`{"warning_minutes":1}`)
	snapshot := filepath.Join(t.TempDir(), "before-arm")
	did := func(string) (int, any, bool, error) { return 0, nil, false, nil }
	_, _, err := b.keys.do(context.Background(), b, p, "createRestore", "crash", body, func(req string) (int, any, error) {
		if err := b.keys.prepareCountdown(req); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(b.keys.file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(snapshot, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return http.StatusAccepted, "original", nil
	}, did)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &restoreKeys{file: snapshot}
	asked := false
	_, out, err := restarted.do(context.Background(), b, p, "createRestore", "crash", body,
		func(string) (int, any, error) { return http.StatusAccepted, "retry", nil },
		func(string) (int, any, bool, error) { asked = true; return 0, nil, false, nil })
	if err != nil || !asked || out != "retry" {
		t.Fatalf("reconcile=%v result=%v err=%v", asked, out, err)
	}
}

func TestRestoreCountdownNotSetWhenItsAnswerCantBeKept(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	p := domain.Principal{UserID: domain.ID(f.me)}
	body := []byte(`{"backup_id":"x"}`)
	block := b.keys.file + ".tmp"
	_, _, err := b.keys.do(context.Background(), b, p, "createRestore", "k-keep", body, func(req string) (int, any, error) {
		if err := os.MkdirAll(filepath.Join(block, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := b.keys.prepareCountdown(req); err == nil {
			t.Fatal("the answer was kept though the file takes no writes")
		}
		return 0, nil, errors.New("not kept")
	}, func(string) (int, any, bool, error) { return 0, nil, false, nil })
	if err == nil {
		t.Fatal("the write went ahead")
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	// A new process asks about the pending key, hears nothing was taken, and runs it.
	ran := false
	status, _, err := (&restoreKeys{file: b.keys.file}).do(context.Background(), b, p, "createRestore", "k-keep", body, func(req string) (int, any, error) {
		ran = true
		return http.StatusAccepted, map[string]any{"status": "scheduled"}, nil
	}, func(string) (int, any, bool, error) { return 0, nil, false, nil })
	if err != nil || status != http.StatusAccepted || !ran {
		t.Fatalf("retry after a restart: %d %v ran %v", status, err, ran)
	}
	// The API returns only after the armed countdown answer is on file.
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "reason": "Kept"}
	first := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "kept-1")
	if first.code != http.StatusAccepted {
		t.Fatalf("schedule: %d %s", first.code, first.body)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	if again := f.admin.do("POST", "/api/v1/restores", set, "Idempotency-Key", "kept-1"); again.code != http.StatusAccepted || again.body != first.body || f.count() != 1 {
		t.Fatalf("replay after a restart: %d %s, first %s, countdowns %d", again.code, again.body, first.body, f.count())
	}
}

// A countdown taken back because its answer couldn't be kept stops and leaves no
// notice, and a second restore set while the first waits is refused before its body
// is checked.
func TestRestoreWithdrawnAndRefusedEarly(t *testing.T) {
	f := newCountdownFixture(t)
	s := f.app.backups.sched
	p := &pendingRestore{src: restoreSource{backup: heldBackup, madeOf: heldBackup}, warning: 2}
	if err := s.reserve(p); err != nil {
		t.Fatal(err)
	}
	if err := s.arm(p, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"upload_token": "not-even-a-token", "passphrase": "wrong", "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a restore set while one waits: %d %s", r.code, r.body)
	}
	s.withdraw(p)
	if !f.last(t).stopped {
		t.Fatal("the withdrawn countdown still runs")
	}
	if n := f.notice(t, f.staff); n["state"] != "none" {
		t.Fatalf("notice after a withdrawal = %v", n)
	}
}

// testDump is the database dump inside testArchive's archives.
var testDump = []byte("-- dump")

var testDumpSum = fmt.Sprintf("%x", sha256.Sum256(testDump))

// testArchive is an encrypted backup archive of id under pass whose manifest gives
// the dump checksum sum.
func testArchive(t *testing.T, id, pass, sum string) []byte {
	t.Helper()
	return testArchiveWithFiles(t, id, pass, sum)
}

// testArchiveWithFiles is testArchive with stored files listed one by one in the
// manifest, the older layout a restore refuses even when every checksum holds.
func testArchiveWithFiles(t *testing.T, id, pass, sum string, files ...[]byte) []byte {
	t.Helper()
	return testArchivePayload(t, id, pass, sum, nil, files...)
}

func testArchivePayload(t *testing.T, id, pass, sum string, export []byte, files ...[]byte) []byte {
	var plain, out bytes.Buffer
	tw := tar.NewWriter(&plain)
	m := supervisor.Manifest{Format: "togavsu-backup-v1", ID: id, DumpSHA256: sum}
	type entry struct {
		name string
		body []byte
	}
	var stored []entry
	if export != nil {
		m.FileBytes = &supervisor.ManifestFileBytes{Name: "files/bytes.tar", SHA256: fmt.Sprintf("%x", sha256.Sum256(export)), Bytes: int64(len(export))}
		stored = append(stored, entry{m.FileBytes.Name, export})
	}
	for _, body := range files {
		fs := fmt.Sprintf("%x", sha256.Sum256(body))
		m.Files = append(m.Files, supervisor.ManifestFile{Name: "doc-" + fs[:8], SHA256: fs})
		stored = append(stored, entry{"files/" + fs, body})
	}
	man, _ := json.Marshal(m)
	for _, e := range append([]entry{{"manifest.json", man}, {"db/dump.sql", testDump}}, stored...) {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Encrypt(&out, &plain, pass); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// A stored backup whose archive is missing or won't pass the restore checks is
// refused before anyone is warned.
func TestRestoreCountdownChecksAStoredBackupFirst(t *testing.T) {
	f := newCountdownFixture(t)
	set := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 5}
	damaged := testArchive(t, heldBackup, f.passOK, testDumpSum)
	damaged[len(damaged)-10] ^= 0xff
	for name, archive := range map[string][]byte{
		"missing exported file":   testArchivePayload(t, heldBackup, f.passOK, testDumpSum, incompleteFileExport(t)),
		"missing":                 nil,
		"damaged":                 damaged,
		"dump checksum off":       testArchive(t, heldBackup, f.passOK, strings.Repeat("0", 64)),
		"another installation's":  testArchive(t, heldBackup, "another installation's passphrase", testDumpSum),
		"files listed one by one": testArchiveWithFiles(t, heldBackup, f.passOK, testDumpSum, []byte("a letter")),
	} {
		f.sup.mu.Lock()
		f.sup.archive = archive
		f.sup.mu.Unlock()
		if r := f.admin.do("POST", "/api/v1/restores", set); r.code != http.StatusBadRequest || r.json["field"] != "backup_id" {
			t.Fatalf("%s archive: %d %s", name, r.code, r.body)
		}
	}
	// The supervisor refuses to hand over a stored file that fails its checksum.
	f.sup.mu.Lock()
	f.sup.damaged = true
	f.sup.mu.Unlock()
	if r := f.admin.do("POST", "/api/v1/restores", set); r.code != http.StatusBadRequest || r.json["field"] != "backup_id" {
		t.Fatalf("archive the supervisor calls damaged: %d %s", r.code, r.body)
	}
	if f.count() != 0 {
		t.Fatal("a backup that can't be restored was scheduled")
	}
	f.sup.mu.Lock()
	f.sup.damaged = false
	f.sup.archive = testArchive(t, heldBackup, f.passOK, testDumpSum)
	f.sup.mu.Unlock()
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", set)
}

// A restore the supervisor took whose answer was lost, and whose ledger line was
// never written, is still found: the core asks by request id, which the supervisor
// answers from its journal too.
func TestRestoreAnswerLostIsFoundInTheJournal(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.lose, f.sup.journalOnly = true, true
	f.sup.mu.Unlock()
	now := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	r := f.admin.do("POST", "/api/v1/restores", now, "Idempotency-Key", "journal-1")
	if r.code != http.StatusCreated || r.json["id"] != "restore-20261112T090200Z-00000000000000bb" {
		t.Fatalf("a restore found only in the journal: %d %s", r.code, r.body)
	}
	f.sup.mu.Lock()
	sent, asked := append([]string(nil), f.sup.reqIDs...), append([]string(nil), f.sup.byRequest...)
	f.sup.mu.Unlock()
	if len(sent) != 1 || len(asked) == 0 || asked[0] != sent[0] {
		t.Fatalf("the lookup asked for %v; the restore was sent as %v", asked, sent)
	}
	if got := f.sup.asked(); len(got) != 1 {
		t.Fatalf("restores started: %v", got)
	}
	// The found restore holds the slot, so no countdown can be set over it.
	if r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}); r.code != http.StatusConflict {
		t.Fatalf("a countdown set while the found restore runs: %d %s", r.code, r.body)
	}
}

// A restore the supervisor let go of with its ending not written, left for its
// recovery, holds nobody: this core answers, so staff can work and a new restore
// goes to the supervisor to decide.
func TestRestoreLeftForRecoveryHoldsNobody(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	f.clk.advance(time.Minute)
	f.last(t).fire()
	const started = "restore-20261112T090200Z-00000000000000bb"
	if n := f.notice(t, f.staff); n["state"] != "running" {
		t.Fatalf("running notice = %v", n)
	}
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": started, "backup_id": heldBackup, "status": "running", "recovery": "journal_unpersisted",
		"started": f.clk.now().UTC().Add(-time.Minute)}}
	f.sup.mu.Unlock()
	f.clk.advance(noticeCacheFor() + time.Second)
	if n := f.notice(t, f.staff); n["state"] != "recovery_pending" {
		t.Fatalf("a restore left for recovery reads as running: %v", n)
	}
	before := len(f.sup.asked())
	f.admin.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0})
	if got := f.sup.asked(); len(got) != before+1 {
		t.Fatalf("a new restore did not reach the supervisor: %v", got)
	}
}

// The same holds for one this core doesn't track, as after a restart.
func TestRestoreLeftForRecoveryBeforeARestartHoldsNobody(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"id": "restore-20261112T090200Z-00000000000000cc", "backup_id": heldBackup, "status": "running",
		"recovery": "journal_unpersisted", "started": "2026-11-12T09:02:00Z"}}
	f.sup.mu.Unlock()
	if n := f.notice(t, f.staff); n["state"] != "recovery_pending" {
		t.Fatalf("a restore left for recovery shows %v", n)
	}
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
}

// A core-only automatic update must remain ready with an older supervisor.
func TestLegacySupervisorBusyThenAvailable(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.legacyLookup, f.sup.refuse = true, true
	f.sup.mu.Unlock()
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	f.admin.must(http.StatusConflict, "POST", "/api/v1/restores", body)
	f.sup.mu.Lock()
	f.sup.refuse = false
	f.sup.refusalCode = "file_restore_unsupported"
	f.sup.mu.Unlock()
	f.admin.must(http.StatusConflict, "POST", "/api/v1/restores", body)
	f.sup.mu.Lock()
	f.sup.refusalCode = ""
	f.sup.mu.Unlock()
	f.admin.must(http.StatusCreated, "POST", "/api/v1/restores", body)
	if len(f.sup.asked()) != 3 {
		t.Fatal("expected two refusals and one admission")
	}
}

func TestLostDashboardRestoreAnswerDoesNotInviteRetry(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.lose, f.sup.noList = true, true
	f.sup.mu.Unlock()
	r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0})
	rec := httptest.NewRecorder()
	rec.WriteHeader(r.code)
	rec.Body.WriteString(r.body)
	err := apiFailure(rec)
	if r.code != http.StatusBadGateway || !strings.Contains(err.Error(), "Check restore history") || strings.Contains(err.Error(), "Try again") || len(f.sup.asked()) != 1 {
		t.Fatalf("uncertain restore: %d %s %v", r.code, r.body, err)
	}
}

func TestLegacySupervisorImmediateRestore(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	f.admin.must(http.StatusCreated, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0})
	if len(f.sup.asked()) != 1 || f.count() != 0 {
		t.Fatal("expected one immediate restore without a countdown")
	}
}

func TestRestoreUpgradeHealthWithLegacySupervisor(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.mu.Lock()
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	if r := f.admin.do("GET", "/healthz", nil); r.code != http.StatusOK {
		t.Fatalf("legacy supervisor prevented core readiness: %d %s", r.code, r.body)
	}
	for _, warning := range []int{0, 1} {
		var headers []string
		if warning == 0 {
			headers = []string{"Idempotency-Key", "legacy-now"}
		}
		r := f.admin.do("POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": warning}, headers...)
		if r.code != http.StatusConflict || len(f.sup.asked()) != 0 || f.count() != 0 {
			t.Fatalf("legacy supervisor admitted a restore: %d %s", r.code, r.body)
		}
	}
	f.sup.mu.Lock()
	f.sup.legacyLookup = false
	f.sup.mu.Unlock()
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
}

// Exercise the actual scheduling path while the durable response file becomes
// unwritable after the pending key was already saved.
func TestRestoreCountdownNeverArmedOnDurableAnswerFailure(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	p := domain.Principal{UserID: domain.ID(f.me), Roles: []domain.Role{domain.RoleAdmin}}
	body, err := json.Marshal(map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1})
	if err != nil {
		t.Fatal(err)
	}
	block := b.keys.file + ".tmp"
	did := func(string) (int, any, bool, error) { return 0, nil, false, nil }
	makeRestore := func(req string) (int, any, error) {
		r := httptest.NewRequest("POST", "/api/v1/restores", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		return b.makeRestore(r, p, req, nil)
	}
	_, _, err = b.keys.do(context.Background(), b, p, "createRestore", "blocked-answer", body, func(req string) (int, any, error) {
		if err := os.MkdirAll(filepath.Join(block, "blocked"), 0o700); err != nil {
			t.Fatal(err)
		}
		return makeRestore(req)
	}, did)
	if err == nil || f.count() != 0 || len(f.sup.asked()) != 0 {
		t.Fatalf("unwritable answer armed a countdown: err %v, timers %d, starts %v", err, f.count(), f.sup.asked())
	}
	if n := f.notice(t, f.staff); n["state"] != "none" {
		t.Fatalf("failed countdown was visible: %v", n)
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	if status, _, err := b.keys.do(context.Background(), b, p, "createRestore", "blocked-answer", body, makeRestore, did); err != nil || status != http.StatusAccepted || f.count() != 1 {
		t.Fatalf("retry after fixing storage: %d %v, timers %d", status, err, f.count())
	}
}

func TestRestoreReplaySkipsArchiveValidation(t *testing.T) {
	f := newCountdownFixture(t)
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}
	post := func() resp { return f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "no-read") }
	first := post()
	if first.code != http.StatusAccepted {
		t.Fatal(first.body)
	}
	asked := make(chan struct{}, 4)
	f.sup.mu.Lock()
	f.sup.archiveAsked = asked
	f.sup.mu.Unlock()
	if r := post(); r.code != first.code || r.body != first.body {
		t.Fatal(r.body)
	}
	body["warning_minutes"] = 2
	if r := post(); r.code != http.StatusConflict {
		t.Fatal(r.body)
	}
	if len(asked) != 0 {
		t.Fatal("replay or conflict revalidated the archive")
	}
}

func TestLegacyRestoreHistoryRequiresFreshTerminalMatch(t *testing.T) {
	f := newCountdownFixture(t)
	p := &pendingRestore{unkeyed: true, createdAt: f.clk.now(), src: restoreSource{backup: heldBackup}}
	f.sup.mu.Lock()
	f.sup.legacyLookup = true
	f.sup.mu.Unlock()
	if _, ok, err := f.app.backups.lookupSubmission(context.Background(), "legacy", p); ok || err == nil {
		t.Fatal("empty history was conclusive")
	}
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"backup_id": heldBackup, "id": "restore-20261112T090200Z-00000000000000bb", "status": "completed", "started": p.createdAt.Add(time.Minute), "finished": p.createdAt.Add(2 * time.Minute)}}
	f.sup.mu.Unlock()
	if _, ok, err := f.app.backups.lookupSubmission(context.Background(), "legacy", p); !ok || err != nil {
		t.Fatalf("completed history: %v %v", ok, err)
	}
}

func TestRestoreFinalWriteFailureCancelsTimer(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	after := b.sched.after
	block := b.keys.file + ".tmp"
	b.sched.after = func(d time.Duration, fire func()) func() bool {
		if err := os.MkdirAll(filepath.Join(block, "blocked"), 0700); err != nil {
			panic(err)
		}
		return after(d, fire)
	}
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}
	post := func() resp { return f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "final-write") }
	if r := post(); r.code < 500 {
		t.Fatalf("final write failure returned %d", r.code)
	}
	timer := f.last(t)
	timer.fire()
	if got := auditOrder(t, f.admin, heldBackup); strings.Join(got, ",") != "schedule_requested,schedule_failed" {
		t.Fatalf("refused schedule audit: %v", got)
	}
	if !timer.stopped || b.sched.peek() != nil || len(f.sup.asked()) != 0 {
		t.Fatal("uncommitted countdown escaped")
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	b.sched.after = after
	if r := post(); r.code != http.StatusAccepted || f.count() != 2 {
		t.Fatalf("retry: %d %s", r.code, r.body)
	}
}

func TestReconciledUploadConsumedAfterRestart(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	token := strings.Repeat("c", 64)
	body := map[string]any{"upload_token": token, "passphrase": f.passOK, "warning_minutes": 0}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	p := domain.Principal{UserID: domain.ID(f.me)}
	var request string
	_, _, err = b.keys.do(context.Background(), b, p, "createRestore", "upload-restart", raw, func(req string) (int, any, error) {
		request = req
		return 0, nil, errUnsettled{errors.New("lost response")}
	}, nil)
	if err == nil || request == "" {
		t.Fatal("missing uncertain restore")
	}
	archive := filepath.Join(b.uploads, token+uploadedArchiveSuffix)
	if err := os.WriteFile(archive, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	f.sup.mu.Lock()
	f.sup.list = []map[string]any{{"request": request, "id": "restore-20261112T090200Z-00000000000000bb", "backup_id": heldBackup, "status": "running", "started": f.clk.now()}}
	f.sup.mu.Unlock()
	b.keys = &restoreKeys{file: b.keys.file}
	if r := f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "upload-restart"); r.code != http.StatusCreated {
		t.Fatalf("reconcile upload: %d %s", r.code, r.body)
	}
	if _, err := os.Stat(archive); !errors.Is(err, os.ErrNotExist) || len(f.sup.asked()) != 0 {
		t.Fatalf("recovered upload still reusable or repeated: %v", err)
	}
}

func TestLateCountdownCommitCannotReplayAccepted(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	after := b.sched.after
	b.sched.after = func(d time.Duration, fire func()) func() bool {
		f.clk.advance(2 * time.Second)
		return after(d, fire)
	}
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 1}
	post := func() resp { return f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "late-commit") }
	if r := post(); r.code != http.StatusConflict || b.sched.peek() != nil {
		t.Fatalf("late write: %d %s", r.code, r.body)
	}
	b.sched.after = after
	b.keys = &restoreKeys{file: b.keys.file}
	if r := post(); r.code != http.StatusAccepted || f.count() != 2 || b.sched.peek() == nil {
		t.Fatalf("retry replayed a stale response: %d %s", r.code, r.body)
	}
}

func TestRestoreShutdownReleasesReservation(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.enforceReservation = true
	b := f.app.backups
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 5}
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", body)
	if f.sup.reservation == "" {
		t.Fatal("missing reservation")
	}
	b.sched.close()
	b.sched = newRestoreSched(b)
	f.admin.must(http.StatusAccepted, "POST", "/api/v1/restores", body)
	b.sched.close()
}

func TestRestoreInterruptedCancellationNeverConfirms(t *testing.T) {
	f := newCountdownFixture(t)
	b := f.app.backups
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK}
	f.admin.must(202, "POST", "/api/v1/restores", body)
	cancel := func() int {
		return f.admin.do("DELETE", "/api/v1/restores/scheduled", nil, "Idempotency-Key", "interrupted").code
	}
	if cancel() != 204 {
		t.Fatal("initial cancellation")
	}
	raw, err := os.ReadFile(b.keys.file)
	var saved []savedKey
	if err != nil || json.Unmarshal(raw, &saved) != nil || len(saved) != 1 {
		t.Fatal("missing key")
	}
	saved[0].Pending, saved[0].Status = true, 0
	data, _ := json.Marshal(saved)
	if err := os.WriteFile(b.keys.file, data, 0600); err != nil {
		t.Fatal(err)
	}
	b.keys = &restoreKeys{file: b.keys.file}
	f.admin.must(202, "POST", "/api/v1/restores", body)
	if cancel() != 409 || b.sched.peek() == nil {
		t.Fatal("unconfirmed cancellation replay")
	}
}

func TestRestoreStaleDeferredDeleteCannotEraseReconciledKey(t *testing.T) {
	now := time.Now()
	for _, result := range []*restoreKeyed{nil, {req: "old"}} {
		accepted := &restoreKeyed{req: "same", hash: "body", at: now, ok: true, status: 202}
		k := restoreKeys{seen: map[string]*restoreKeyed{"key": accepted}, unsaved: map[string]deferredRestore{"key": {req: "same", hash: "body", at: now, result: result}}}
		k.overlay()
		if k.seen["key"] != accepted || len(k.unsaved) != 0 {
			t.Fatal("overwrote another process's accepted response")
		}
	}
}

func TestRestoreLongWarningOutlastsKeyLifetime(t *testing.T) {
	f := newCountdownFixture(t)
	f.admin.must(200, "PATCH", "/api/v1/settings/api.idempotency_retention_hours", map[string]any{"value": 1})
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 240}
	post := func() int {
		return f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "long-warning").code
	}
	if post() != 202 {
		t.Fatal("schedule failed")
	}
	f.clk.advance(4 * time.Hour)
	f.last(t).fire()
	b := f.app.backups
	b.keys = &restoreKeys{file: b.keys.file}
	b.sched = newRestoreSched(b)
	if post() != 202 || b.sched.peek() != nil || len(f.sup.asked()) != 1 {
		t.Fatal("lost 202 armed another restore")
	}
}
func TestRestoreKeyedRefusalKeepsSupervisorStatus(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.refusalCode = "operation_in_progress"
	body := map[string]any{"backup_id": heldBackup, "passphrase": f.passOK, "warning_minutes": 0}
	r := f.admin.do("POST", "/api/v1/restores", body, "Idempotency-Key", "busy-admission")
	if r.code != 409 || !strings.Contains(r.body, "operation_in_progress") {
		t.Fatalf("refusal: %d %s", r.code, r.body)
	}
	f.sup.mu.Lock()
	f.sup.refusalCode = ""
	f.sup.mu.Unlock()
	f.admin.must(201, "POST", "/api/v1/restores", body)
}
func TestRestoreShutdownDoesNotBlockHTTPDrain(t *testing.T) {
	f := newCountdownFixture(t)
	f.sup.enforceReservation = true
	stall := make(chan struct{})
	f.sup.releaseStall = stall
	defer close(stall)
	f.admin.must(202, "POST", "/api/v1/restores", map[string]any{"backup_id": heldBackup, "passphrase": f.passOK})
	done := make(chan struct{})
	go func() { f.app.StopRestores(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("HTTP drain blocked by supervisor")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.app.WaitRestores(ctx)
}

func incompleteFileExport(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	raw := []byte(fmt.Sprintf(`[{"object_id":"missing","size_bytes":1,"sha256":"%s"}]`, strings.Repeat("a", 64)))
	if err := tw.WriteHeader(&tar.Header{Name: "files-manifest.json", Typeflag: tar.TypeReg, Size: int64(len(raw))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
