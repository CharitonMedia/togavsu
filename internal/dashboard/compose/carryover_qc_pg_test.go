package compose

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/core"
)

// The carry-over QC: the Backups tab's Work saved after a restore panel over a small
// fake supervisor, so the visual QC can show the list, press Bring back and Leave out
// through the core, and show the list again once the core came back. Synthetic data
// only.

const (
	qcSupSecret = "synthetic-qc-supervisor-secret"

	// qcSetA is the list the flows act on; qcSetB is an older list, listed only once the
	// core came back, whose bring-back left a core that didn't come back healthy.
	qcSetA     = "carry-20261209T150400Z-00000000000000a1"
	qcRestoreA = "restore-20261209T150400Z-00000000000000a1"
	qcBackupA  = "20261209T020000Z-00000000000000a1"
	qcSafetyA  = "20261209T150300Z-00000000000000a2"
	qcJobA     = "job-20261209T160000Z-00000000000000a3"
	qcSetB     = "carry-20261204T081500Z-00000000000000b1"
	qcRestoreB = "restore-20261204T081500Z-00000000000000b1"
	qcBackupB  = "20261204T020000Z-00000000000000b1"
	qcSafetyB  = "20261204T081400Z-00000000000000b2"
	qcJobB     = "job-20261204T090000Z-00000000000000b3"

	// Items of qcSetA. qcKeyFile needs qcKeyVersion (a file and its new version);
	// qcKeyWalled is on a matter walled from the admin, who still sees and acts on it:
	// carry-over applies no matter walls.
	qcKeyTime    = "a0000000000000000000000000000001"
	qcKeyNote    = "a0000000000000000000000000000002"
	qcKeyFile    = "a0000000000000000000000000000003"
	qcKeyVersion = "a0000000000000000000000000000004"
	qcKeyExpense = "a0000000000000000000000000000005"
	qcKeySignoff = "a0000000000000000000000000000006"
	qcKeySetting = "a0000000000000000000000000000007"
	qcKeyModule  = "a0000000000000000000000000000008"
	qcKeyWalled  = "a0000000000000000000000000000009"
	// Items of qcSetB.
	qcKeyDeadline = "b0000000000000000000000000000001"
	qcKeyPhone    = "b0000000000000000000000000000002"
)

type qcCarryItem struct {
	Key, Table, Kind, Matter, Op, Status, Reason string
	History                                      int
	Needs                                        []string
	prev                                         string
	mark                                         map[string]any
}

type qcCarrySet struct {
	id, restore, backup, safety string
	created                     time.Time
	job                         map[string]any
	items                       []*qcCarryItem
	hidden                      bool
}

// qcSupervisor answers the supervisor routes the Backups tab reads and the carry-over
// routes, keeps the marks and the job the flows make, and records the writes that
// reached it.
type qcSupervisor struct {
	mu      sync.Mutex
	sets    []*qcCarrySet // newest first
	writes  []string
	bodies  []map[string]any
	unknown []string
}

func newQCSupervisor() *qcSupervisor {
	a := &qcCarrySet{id: qcSetA, restore: qcRestoreA, backup: qcBackupA, safety: qcSafetyA, created: time.Date(2026, 12, 9, 15, 4, 0, 0, time.UTC)}
	b := &qcCarrySet{id: qcSetB, restore: qcRestoreB, backup: qcBackupB, safety: qcSafetyB, created: time.Date(2026, 12, 4, 8, 15, 0, 0, time.UTC), hidden: true}
	return &qcSupervisor{sets: []*qcCarrySet{a, b}}
}

// setMatters fills in the matters the items are on: open and other with no wall, and
// walled with a wall the admin is outside.
func (f *qcSupervisor) setMatters(open, other, walled string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets[0].items = []*qcCarryItem{
		{Key: qcKeyTime, Table: "core.billing_records", Kind: "time_entry", Matter: open, Op: "added", Status: "pending", History: 2},
		{Key: qcKeyNote, Table: "core.practice_records", Kind: "note", Matter: open, Op: "changed", Status: "pending", History: 1},
		{Key: qcKeyFile, Table: "core.files", Matter: open, Op: "added", Status: "pending", Needs: []string{qcKeyVersion}},
		{Key: qcKeyVersion, Table: "core.file_versions", Matter: open, Op: "added", Status: "pending"},
		{Key: qcKeyExpense, Table: "core.billing_records", Kind: "expense", Matter: other, Op: "added", Status: "pending", History: 1},
		{Key: qcKeySignoff, Table: "core.trust_reconciliation_signoffs", Matter: other, Op: "changed", Status: "conflict",
			Reason: "This record was changed after the restore. Bringing it back would replace that change."},
		{Key: qcKeySetting, Table: "core.settings", Op: "changed", Status: "pending"},
		{Key: qcKeyModule, Table: "intake.intake_forms", Op: "added", Status: "waiting",
			Reason: "This version has no intake.intake_forms table yet. The record waits for an update that adds it."},
		{Key: qcKeyWalled, Table: "core.billing_records", Kind: "expense", Matter: walled, Op: "added", Status: "pending"},
	}
	done := map[string]any{"state": "applied", "at": "2026-12-04T09:01:00Z", "job": qcJobB}
	f.sets[1].items = []*qcCarryItem{
		{Key: qcKeyDeadline, Table: "core.deadlines", Matter: other, Op: "added", Status: "applied", mark: done},
		{Key: qcKeyPhone, Table: "core.practice_records", Kind: "phone", Op: "changed", Status: "applied", mark: done},
	}
	f.sets[1].job = map[string]any{"id": qcJobB, "carryover_id": qcSetB, "status": "completed", "items": []string{qcKeyDeadline, qcKeyPhone},
		"started": "2026-12-04T09:00:00Z", "finished": "2026-12-04T09:01:00Z", "applied": 2, "stopped": []string{"core"}, "restart": true,
		"error": "The core didn't come back healthy. Togavsu keeps trying to start it. Cause: the health check timed out."}
}

// cameBack is what the supervisor does once the cores it stopped are healthy again:
// qcSetA's running job is completed with every item it named written, and the older
// list, whose own bring-back left a core that didn't come back, is listed too.
func (f *qcSupervisor) cameBack() {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.sets[0]
	if a.job != nil && a.job["status"] == "running" {
		keys, _ := a.job["items"].([]string)
		for _, it := range a.items {
			for _, k := range keys {
				if it.Key == k {
					it.Status, it.mark = "applied", map[string]any{"state": "applied", "at": time.Now().UTC().Format(time.RFC3339), "job": qcJobA}
				}
			}
		}
		a.job["status"], a.job["applied"], a.job["finished"] = "completed", len(keys), time.Now().UTC().Format(time.RFC3339)
	}
	f.sets[1].hidden = false
}

func (f *qcSupervisor) seen() ([]string, []map[string]any, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...), append([]map[string]any(nil), f.bodies...), append([]string(nil), f.unknown...)
}

func (f *qcSupervisor) set(id string) *qcCarrySet {
	for _, s := range f.sets {
		if s.id == id && !s.hidden {
			return s
		}
	}
	return nil
}

// detail is the supervisor's CarryDetail for s; f.mu is held.
func (f *qcSupervisor) detail(s *qcCarrySet, items bool) map[string]any {
	counts := map[string]int{"pending": 0, "applied": 0, "waiting": 0, "conflict": 0, "left_out": 0, "refused": 0}
	history := 0
	list := []any{}
	for _, it := range s.items {
		counts[it.Status]++
		history += it.History
		m := map[string]any{"key": it.Key, "table": it.Table, "record_id": "qc-" + it.Key[:8] + it.Key[24:], "op": it.Op,
			"status": it.Status, "history_count": it.History}
		for k, v := range map[string]string{"kind": it.Kind, "matter_id": it.Matter, "reason": it.Reason} {
			if v != "" {
				m[k] = v
			}
		}
		if len(it.Needs) > 0 {
			m["needs"] = it.Needs
		}
		if it.mark != nil {
			m["mark"] = it.mark
		}
		list = append(list, m)
	}
	d := map[string]any{"id": s.id, "restore_id": s.restore, "backup_id": s.backup, "safety_backup_id": s.safety,
		"created_at": s.created.Format(time.RFC3339), "counts": counts, "history": history}
	if s.job != nil {
		d["job"] = s.job
	}
	if items {
		d["items"] = list
	}
	return d
}

func qcJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *qcSupervisor) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/restores/hold", func(w http.ResponseWriter, _ *http.Request) {
		qcJSON(w, http.StatusOK, map[string]bool{"hold": false})
	})
	mux.HandleFunc("GET /v1/backups", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []any
		for _, s := range f.sets {
			if s.hidden {
				continue
			}
			list = append(list,
				map[string]any{"id": s.safety, "created_at": s.created.Add(-time.Minute).Format(time.RFC3339), "reason": "safety", "sha256": strings.Repeat("c", 64), "bytes": 48 << 20, "files": true},
				map[string]any{"id": s.backup, "created_at": s.backup[:4] + "-" + s.backup[4:6] + "-" + s.backup[6:8] + "T02:00:00Z", "reason": "nightly", "sha256": strings.Repeat("d", 64), "bytes": 47 << 20, "files": true})
		}
		qcJSON(w, http.StatusOK, map[string]any{"backups": list})
	})
	mux.HandleFunc("GET /v1/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		qcJSON(w, http.StatusOK, map[string]any{"destinations": []any{}})
	})
	mux.HandleFunc("GET /v1/updates", func(w http.ResponseWriter, _ *http.Request) {
		qcJSON(w, http.StatusOK, map[string]any{"updates": []any{}})
	})
	mux.HandleFunc("GET /v1/restores", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		list := []any{}
		for _, s := range f.sets {
			if !s.hidden {
				list = append(list, map[string]any{"id": s.restore, "backup_id": s.backup, "status": "completed",
					"started": s.created.Add(-2 * time.Minute).Format(time.RFC3339), "finished": s.created.Format(time.RFC3339)})
			}
		}
		qcJSON(w, http.StatusOK, map[string]any{"restores": list})
	})
	mux.HandleFunc("GET /v1/carryovers", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		list := []any{}
		for _, s := range f.sets {
			if !s.hidden {
				list = append(list, f.detail(s, false))
			}
		}
		qcJSON(w, http.StatusOK, map[string]any{"carryovers": list})
	})
	mux.HandleFunc("GET /v1/carryovers/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		s := f.set(r.PathValue("id"))
		if s == nil {
			qcJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such carry-over"})
			return
		}
		qcJSON(w, http.StatusOK, f.detail(s, true))
	})
	mux.HandleFunc("GET /v1/carryovers/{id}/jobs/{job}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		s := f.set(r.PathValue("id"))
		if s == nil || s.job == nil || s.job["id"] != r.PathValue("job") {
			qcJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such job"})
			return
		}
		qcJSON(w, http.StatusOK, s.job)
	})
	mux.HandleFunc("POST /v1/carryovers/{id}/bring-back-protected", func(w http.ResponseWriter, r *http.Request) {
		in, s, ok := f.write(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		if s.job != nil && s.job["status"] == "running" {
			qcJSON(w, http.StatusConflict, map[string]string{"error": "operation_in_progress", "message": "another backup job is running"})
			return
		}
		named := map[string]bool{}
		for _, k := range in.Items {
			named[k] = true
		}
		byKey := map[string]*qcCarryItem{}
		for _, it := range s.items {
			byKey[it.Key] = it
		}
		var take, notReady []string
		if in.All {
			for _, it := range s.items {
				if it.Status == "pending" || in.Force && it.Status == "conflict" {
					take = append(take, it.Key)
				}
			}
		}
		for _, k := range in.Items {
			it := byKey[k]
			if it == nil {
				qcJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "an item is not in this carry-over"})
				return
			}
			if it.Status != "pending" && it.Status != "left_out" && !(in.Force && it.Status == "conflict") {
				notReady = append(notReady, k)
			}
			for _, n := range it.Needs {
				if !named[n] && byKey[n] != nil && byKey[n].Status != "applied" {
					notReady = append(notReady, n)
				}
			}
			take = append(take, k)
		}
		if len(notReady) > 0 || len(take) == 0 {
			qcJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "carryover_not_ready", "message": "these items can't be brought back as asked", "items": notReady})
			return
		}
		s.job = map[string]any{"id": qcJobA, "carryover_id": s.id, "status": "running", "items": take, "force": in.Force, "by": in.By,
			"started": time.Now().UTC().Format(time.RFC3339), "applied": 0}
		qcJSON(w, http.StatusAccepted, s.job)
	})
	mux.HandleFunc("POST /v1/carryovers/{id}/leave-out", func(w http.ResponseWriter, r *http.Request) {
		in, s, ok := f.write(w, r)
		if !ok {
			return
		}
		defer f.mu.Unlock()
		named := map[string]bool{}
		for _, k := range in.Items {
			named[k] = true
		}
		for _, it := range s.items {
			if !named[it.Key] && !in.All {
				continue
			}
			switch {
			case in.Undo && it.Status == "left_out":
				it.Status, it.prev = it.prev, ""
			case !in.Undo && it.Status != "applied" && it.Status != "left_out":
				it.Status, it.prev = "left_out", it.Status
			}
		}
		qcJSON(w, http.StatusOK, f.detail(s, true))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+qcSupSecret {
			qcJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized", "message": "no supervisor token"})
			return
		}
		if _, pattern := mux.Handler(r); pattern == "" {
			f.mu.Lock()
			f.unknown = append(f.unknown, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			qcJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "the QC supervisor has no such route"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type qcCarryWrite struct {
	Items []string `json:"items"`
	All   bool     `json:"all"`
	Force bool     `json:"force"`
	Undo  bool     `json:"undo"`
	By    string   `json:"by"`
}

// write reads a bring-back or leave-out body, records it and finds its list. On true
// f.mu is held for the caller to release.
func (f *qcSupervisor) write(w http.ResponseWriter, r *http.Request) (qcCarryWrite, *qcCarrySet, bool) {
	var in qcCarryWrite
	var raw map[string]any
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&raw); err != nil {
		qcJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "the body is not JSON"})
		return in, nil, false
	}
	b, _ := json.Marshal(raw)
	_ = json.Unmarshal(b, &in)
	f.mu.Lock()
	f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, raw)
	s := f.set(r.PathValue("id"))
	if s == nil {
		f.mu.Unlock()
		qcJSON(w, http.StatusNotFound, map[string]string{"error": "not_found", "message": "no such carry-over"})
		return in, nil, false
	}
	return in, s, true
}

// carryQC is a core on the QC supervisor with the carry-over list's matters seeded.
type carryQC struct {
	e                   *env
	sup                 *qcSupervisor
	open, other, walled string
	openName, otherName string
}

func newCarryQC(t *testing.T) *carryQC {
	t.Helper()
	sup := newQCSupervisor()
	srv := httptest.NewServer(sup.handler())
	t.Cleanup(srv.Close)
	pass := filepath.Join(t.TempDir(), "backup_passphrase")
	if err := os.WriteFile(pass, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.SupervisorURL, c.SupervisorSecret, c.BackupPassphraseFile, c.NoBackground = srv.URL, qcSupSecret, pass, true
	})
	q := &carryQC{e: e, sup: sup}
	var openNumber, otherNumber string
	q.open, openNumber, _ = e.matter("Estate of Fenwick", nil)
	q.other, otherNumber, _ = e.matter("Guardianship of Ostrow", nil)
	q.walled, _, _ = e.matter("Walled Trust of Pell", nil)
	e.wall(q.walled, e.atty.id)
	q.openName, q.otherName = openNumber+" · Estate of Fenwick", otherNumber+" · Guardianship of Ostrow"
	sup.setMatters(q.open, q.other, q.walled)
	return q
}

// checkFlows checks what the browser's (or the test's) Leave out and Bring back forms
// sent through the core: one leave-out of the note, then one bring-back of the file
// with the version it needs, each by the admin, and nothing on a route the fake lacks.
func (q *carryQC) checkFlows(t *testing.T) {
	t.Helper()
	writes, bodies, unknown := q.sup.seen()
	want := []string{"POST /v1/carryovers/" + qcSetA + "/leave-out", "POST /v1/carryovers/" + qcSetA + "/bring-back-protected"}
	if !reflect.DeepEqual(writes, want) {
		t.Fatalf("writes that reached the supervisor: %v, want %v", writes, want)
	}
	items := func(b map[string]any) []string {
		raw, _ := b["items"].([]any)
		out := []string{}
		for _, v := range raw {
			s, _ := v.(string)
			out = append(out, s)
		}
		sort.Strings(out)
		return out
	}
	if got := items(bodies[0]); !reflect.DeepEqual(got, []string{qcKeyNote}) || bodies[0]["by"] != q.e.admin.id || bodies[0]["undo"] != false {
		t.Fatalf("leave-out body: %v", bodies[0])
	}
	if got := items(bodies[1]); !reflect.DeepEqual(got, []string{qcKeyFile, qcKeyVersion}) || bodies[1]["by"] != q.e.admin.id || bodies[1]["all"] != false || bodies[1]["force"] != false {
		t.Fatalf("bring-back body: %v", bodies[1])
	}
	// Carry-over applies no matter walls, so no write carries a wall guard.
	for _, b := range bodies {
		for _, k := range []string{"expect", "expect_walls", "skip"} {
			if _, ok := b[k]; ok {
				t.Fatalf("a write carried %s: %v", k, b)
			}
		}
	}
	if len(unknown) > 0 {
		t.Fatalf("the core called supervisor routes the QC fake lacks: %v", unknown)
	}
}

// qcCarryPages is the visual QC plan before the core restarts: the pending list, then
// Leave out on the note and Bring back on the file, each a real form post.
func qcCarryPages() []qcPage {
	row := func(key, action string) string {
		return "#carry-" + key + ` form[action="/admin/backups/` + action + `"] button[type=submit]`
	}
	return []qcPage{
		{Name: "admin-carryover-01-pending", Role: "admin", Path: "/admin?tab=backups", Full: true,
			Texts: []string{"Work saved after a restore", "Bring back all (7)", "Leave out all", "Bring back with 1 more",
				"Estate of Fenwick", "Guardianship of Ostrow", "Walled Trust of Pell", "Not part of a matter", "Changed again since the restore", "Waiting for an update"},
			Absent: []string{"walled from you", "The supervisor didn't answer"}},
		{Name: "admin-carryover-02-leave-out-bring-back", Role: "admin", Path: "/admin?tab=backups", Full: true,
			Steps: []qcStep{
				{Name: "left-out", Click: row(qcKeyNote, "carry-leave-out"), Texts: []string{"Left out. Nothing was deleted", "Undo leave out"}},
				{Name: "bring-back", Click: row(qcKeyFile, "carry-bring-back"), Texts: []string{"Bringing back 2 records", "Bringing records back now"}},
			},
			Texts: []string{"Bringing records back now", "Left out"}},
	}
}

// qcCarryAfterPages is the plan once the core came back: the list with the job
// finished and its records brought back, and the older list whose bring-back left a
// core that didn't come back healthy.
func qcCarryAfterPages() []qcPage {
	return []qcPage{
		{Name: "admin-carryover-03-after-restart", Role: "admin", Path: "/admin?tab=backups", Full: true,
			Texts:  []string{"Last bring-back: Finished. 2 records written.", "Brought back", "Left out", "Bring back all (4)", "keeps trying to start it"},
			Absent: []string{"Bringing records back now"}},
	}
}

// runCarryQC runs the carry-over QC in headless Chrome: the pending list and the two
// forms, then the core restarts on the same database (as it does when a bring-back
// finishes) and the list shows the finished job.
func runCarryQC(t *testing.T, out, mods string) {
	q := newCarryQC(t)
	before := filepath.Join(out, "carryover")
	runQCPlan(t, q.e, qcCarryPages(), before, mods, map[string]*client{"admin": q.e.admin})
	q.checkFlows(t)
	q.sup.cameBack()
	q.e.restart(q.e.admin)
	runQCPlan(t, q.e, qcCarryAfterPages(), filepath.Join(out, "carryover-after-restart"), mods, map[string]*client{"admin": q.e.admin})
	if _, _, unknown := q.sup.seen(); len(unknown) > 0 {
		t.Fatalf("the core called supervisor routes the QC fake lacks: %v", unknown)
	}
}

// TestQCCarryover drives the carry-over QC's flows over HTTP without a browser: the
// fake supervisor wired into the core, the panel it renders, the Leave out and Bring
// back forms through the core to the fake, and the panel after the core restarts.
func TestQCCarryover(t *testing.T) {
	q := newCarryQC(t)
	e := q.e
	page := func() string {
		t.Helper()
		return e.admin.must(http.StatusOK, "GET", "/admin?tab=backups", nil).body
	}
	has := func(body string, texts []string, absent []string) {
		t.Helper()
		plain := strings.NewReplacer("&#39;", "'", "&amp;", "&").Replace(body)
		for _, s := range texts {
			if !strings.Contains(plain, s) {
				t.Errorf("the Backups tab lacks %q", s)
			}
		}
		for _, s := range absent {
			if strings.Contains(plain, s) {
				t.Errorf("the Backups tab shows %q", s)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	pending := qcCarryPages()[0]
	body := page()
	has(body, append(pending.Texts, q.openName, q.otherName, `id="carry-`+qcKeyNote+`"`, `id="carry-`+qcKeyFile+`"`, `id="carry-`+qcKeyWalled+`"`), pending.Absent)
	// The file's Bring back form carries the version it needs.
	row := body[strings.Index(body, `id="carry-`+qcKeyFile+`"`):]
	row = row[:strings.Index(row, "</tr>")]
	if !strings.Contains(row, `name="item" value="`+qcKeyVersion+`"`) {
		t.Fatalf("the file's Bring back form lacks the version it needs: %s", row)
	}
	// The forms, as the browser posts them.
	notice := func(r resp, want string) {
		t.Helper()
		u, err := url.Parse(r.loc)
		if err != nil || u.Query().Get("error") != "" || !strings.Contains(u.Query().Get("notice"), want) {
			t.Fatalf("form answered %s, want a notice with %q", r.loc, want)
		}
	}
	// Each lands back on the tab, which shows the notice the browser QC looks for.
	steps := qcCarryPages()[1].Steps
	r := e.admin.form("/admin/backups/carry-leave-out", url.Values{"carryover_id": {qcSetA}, "item": {qcKeyNote}})
	notice(r, "Left out. Nothing was deleted")
	has(e.admin.must(http.StatusOK, "GET", r.loc, nil).body, append(steps[0].Texts, "Bring back all (6)"), nil)
	r = e.admin.form("/admin/backups/carry-bring-back", url.Values{"carryover_id": {qcSetA}, "item": {qcKeyFile, qcKeyVersion}})
	notice(r, "Bringing back 2 records")
	q.checkFlows(t)
	has(e.admin.must(http.StatusOK, "GET", r.loc, nil).body, append(steps[1].Texts, "Last bring-back: Bringing records back now", "Left out"),
		[]string{"Bring back all (", "Leave out all", "Delete this list"})
	// The core restarts once the records are in; the list shows the finished job.
	q.sup.cameBack()
	e.restart(e.admin)
	after := qcCarryAfterPages()[0]
	body = page()
	has(body, after.Texts, after.Absent)
	for _, id := range []string{qcSetA, qcSetB} {
		if !strings.Contains(body, `id="carryover-`+id+`"`) {
			t.Fatalf("the Backups tab lacks list %s", id)
		}
	}
	if _, _, unknown := q.sup.seen(); len(unknown) > 0 {
		t.Fatalf("the core called supervisor routes the QC fake lacks: %v", unknown)
	}
}
