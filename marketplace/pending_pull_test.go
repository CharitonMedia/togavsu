package marketplace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
)

func assertPendingUploadPrivate(t *testing.T, e *env, id, version string, pulled bool) {
	t.Helper()
	status, code := 404, "not_found"
	if pulled {
		status, code = 410, "yanked"
	}
	expectCode(t, e.do("GET", "/v1/listings/"+id+"/versions/"+version+"/package", "", nil), status, code)
	if _, err := e.m.Package(id, version); err == nil {
		t.Fatal("pending package served")
	}
	for _, l := range e.m.Search("") {
		if l.ID == id && l.Version == version {
			t.Fatal("pending upload searchable", l)
		}
	}
	for _, path := range []string{"/v1/listings/" + id, "/listings/" + id} {
		r := e.do("GET", path, "", nil)
		if r.code == 200 {
			if path[1:3] == "v1" {
				var l shared.Listing
				r.json(t, &l)
				if l.Version == version {
					t.Fatal("pending upload listed", l)
				}
				for _, v := range l.VersionHistory {
					if v.Version == version {
						t.Fatal("pending history exposed", l)
					}
				}
			} else if strings.Contains(string(r.body), version) {
				t.Fatal("pending version on web listing", string(r.body))
			}
		} else if r.code != 404 {
			t.Fatal("unexpected listing response", r.code, string(r.body))
		}
	}
}

func TestMKT09PulledUploadsRefused(t *testing.T) {
	for _, reason := range []string{"operator", "malware pending", "verified malware after unban"} {
		t.Run(reason, func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
			if reason == "operator" {
				if _, err := e.m.Pull("held", "operator hold"); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := e.m.commit(func(st *State) error { enqueueScan(st, "held", "1.0.0", true, false, e.now); return nil }); err != nil {
					t.Fatal(err)
				}
				scannerFake(t, e, malwareScan)
				scanOne(t, e)
				if reason == "verified malware after unban" {
					recheckScanner(t, e, "27801/new", withDatabase(t, malwareScan, "27801/new"))
					scanOne(t, e)
					if err := e.m.Unban(snapshot(e).Authors[0].ID); err != nil {
						t.Fatal(err)
					}
					// Unban permits login but leaves revoked keys and verified pulls intact.
					var login struct{ Token string }
					r := e.do("POST", "/v1/sessions", "", map[string]string{"email": "author@example.test", "password": "synthetic author password"})
					expectCode(t, r, 201, "")
					r.json(t, &login)
					a.token = login.Token
				}
			}
			current, err := e.m.Author(a.token)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot(e)
			p := pkg(t, "held", "2.0.0")
			if _, err := e.m.Publish(current, Upload{Package: p, Signature: shared.Sign(a.priv, p), KeyID: a.keyID}); !errors.Is(err, ErrUploadPulled) {
				t.Fatal("pulled upload accepted or unclear refusal", err)
			}
			for _, accept := range []string{"application/json", "text/html"} {
				req := httptest.NewRequest("POST", "/v1/authors/me/packages", strings.NewReader(mustJSON(t, e.signedFile(a, p))))
				req.Header.Set("Authorization", "Bearer "+a.token)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", accept)
				s, err := NewServer(e.m, e.m.config(), opToken, e.clock)
				if err != nil {
					t.Fatal(err)
				}
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, req)
				var problem shared.Problem
				if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
					t.Fatal(err)
				}
				if w.Code != 403 || problem.Code != "listing_pulled" || problem.Detail != "This listing is pulled; new versions can't be uploaded until it is restored." {
					t.Fatal(accept, w.Code, w.Body.String())
				}
			}
			if !reflect.DeepEqual(before, snapshot(e)) {
				t.Fatal("refused upload changed marketplace state")
			}
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMKT09BannedAuthorUploadRefused(t *testing.T) {
	for _, pulled := range []bool{false, true} {
		t.Run(fmt.Sprint("pulled=", pulled), func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
			current, err := e.m.Author(a.token)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.m.commit(func(st *State) error {
				st.Authors[0].Banned = true
				st.Listings[0].Pulled = pulled
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before := snapshot(e)
			p := pkg(t, "held", "2.0.0")
			if _, err := e.m.Publish(current, Upload{Package: p, Signature: shared.Sign(a.priv, p), KeyID: a.keyID}); !errors.Is(err, ErrAuthorBanned) {
				t.Fatal(err)
			}
			expectCode(t, e.publish(a, p, nil), 403, "author_banned")
			if !reflect.DeepEqual(before, snapshot(e)) {
				t.Fatal("banned upload changed state")
			}
		})
	}
}

func TestMKT09PendingUploadScansAfterOperatorRestore(t *testing.T) {
	for _, clean := range []bool{true, false} {
		t.Run(fmt.Sprint("clean=", clean), func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
			e.autoScan = false
			expectCode(t, e.publish(a, pkg(t, "held", "2.0.0"), nil), 202, "")
			if _, err := e.m.Pull("held", "operator hold"); err != nil {
				t.Fatal(err)
			}
			before := snapshot(e)
			e.open()
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; io.WriteString(w, cleanScan) }))
			t.Cleanup(srv.Close)
			configure(t, e, func(c *Config) { c.ScannerURL = srv.URL })
			scanOne(t, e)
			if calls != 0 || !reflect.DeepEqual(before.ScanQueue, snapshot(e).ScanQueue) {
				t.Fatal("pulled upload scanned or lost")
			}
			assertPendingUploadPrivate(t, e, "held", "2.0.0", true)
			// A skipped head job must not starve another listing.
			expectCode(t, e.publish(a, pkg(t, "other", "1.0.0"), nil), 202, "")
			scanOne(t, e)
			if calls != 1 || len(snapshot(e).ScanQueue) != 1 {
				t.Fatal("held job blocked another listing")
			}
			if _, err := e.m.Package("other", "1.0.0"); err != nil {
				t.Fatal(err)
			}
			if err := e.m.Restore("held"); err != nil {
				t.Fatal(err)
			}
			assertPendingUploadPrivate(t, e, "held", "2.0.0", false)
			e.open()
			reply := cleanScan
			if !clean {
				reply = `{"verdict":"clean","secrets":[{"where":"image","path":"config","rule":"secret"}],"image":{"available":true,"digest_matches":true}}`
			}
			scannerFake(t, e, reply)
			scanOne(t, e)
			st := snapshot(e)
			want := "passed"
			if !clean {
				want = "rejected"
			}
			if len(st.ScanQueue) != 0 || st.Listings[0].Versions[1].ScanStatus != want || st.Listings[0].Versions[1].LastScanned.IsZero() {
				t.Fatal("restored upload not scanned", st)
			}
			l, err := e.m.Listing("held")
			if err != nil {
				t.Fatal(err)
			}
			wantVersion := "2.0.0"
			if !clean {
				wantVersion = "1.0.0"
			}
			if l.Version != wantVersion {
				t.Fatal("wrong public version after scan", l)
			}
			_, err = e.m.Package("held", "2.0.0")
			if (err == nil) != clean {
				t.Fatal("scan gate bypassed", err)
			}
		})
	}
}

func TestMKT09InFlightUploadScansAfterRestore(t *testing.T) {
	e := newEnv(t)
	a := e.author("Author", "author@example.test")
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-release; io.WriteString(w, cleanScan) }))
	t.Cleanup(srv.Close)
	configure(t, e, func(c *Config) { c.ScannerURL = srv.URL })
	// A fixed clock avoids shared mutable time in the scanner/operator overlap.
	e.m.now = func() time.Time { return e.now }
	done := make(chan error, 1)
	go func() { done <- e.m.ScanTick(context.Background()) }()
	<-entered
	_, pullErr := e.m.Pull("held", "operator hold")
	held := snapshot(e)
	close(release)
	scanErr := <-done
	if pullErr != nil || scanErr != nil {
		t.Fatal(pullErr, scanErr)
	}
	if !reflect.DeepEqual(held, snapshot(e)) {
		t.Fatal("in-flight result changed held state or dropped job")
	}
	assertPendingUploadPrivate(t, e, "held", "1.0.0", true)
	e.open()
	if err := e.m.Restore("held"); err != nil {
		t.Fatal(err)
	}
	assertPendingUploadPrivate(t, e, "held", "1.0.0", false)
	scanOne(t, e)
	if _, err := e.m.Package("held", "1.0.0"); err != nil {
		t.Fatal("fresh scan did not list upload", err)
	}
	if len(snapshot(e).ScanQueue) != 0 {
		t.Fatal("completed upload still queued")
	}
}

func TestMKT09PendingUploadsSurviveMalwareAndBanPulls(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(fmt.Sprint("verified=", verified), func(t *testing.T) {
			e := newEnv(t)
			a := e.author("Author", "author@example.test")
			expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
			if err := e.m.commit(func(st *State) error { enqueueScan(st, "held", "1.0.0", true, false, e.now); return nil }); err != nil {
				t.Fatal(err)
			}
			e.autoScan = false
			expectCode(t, e.publish(a, pkg(t, "held", "2.0.0"), nil), 202, "")
			scannerFake(t, e, malwareScan)
			scanOne(t, e)
			// Pending upload precedes verification. It must be skipped, preserving
			// both the upload and verification's ability to clear or confirm the pull.
			if q := snapshot(e).ScanQueue; len(q) != 2 || q[0].Version != "2.0.0" || !q[1].Verification {
				t.Fatal(q)
			}
			assertPendingUploadPrivate(t, e, "held", "2.0.0", true)
			e.open()
			reply := cleanScan
			if verified {
				reply = malwareScan
			}
			recheckScanner(t, e, "27801/new", withDatabase(t, reply, "27801/new"))
			scanOne(t, e)
			st := snapshot(e)
			if len(st.ScanQueue) != 1 || st.ScanQueue[0].Version != "2.0.0" || st.Listings[0].Versions[1].ScanStatus != "pending" {
				t.Fatal("pending upload lost during verification", st)
			}
			e.open()
			if verified {
				if !st.Authors[0].Banned || !st.Listings[0].VerifiedMalwarePull {
					t.Fatal("verification failed", st)
				}
				if err := e.m.Unban(st.Authors[0].ID); err != nil {
					t.Fatal(err)
				}
				if err := e.m.Restore("held"); err == nil {
					t.Fatal("permanent malware pull restored")
				}
				before := snapshot(e)
				scanOne(t, e)
				if !reflect.DeepEqual(before, snapshot(e)) {
					t.Fatal("permanently pulled job processed")
				}
				assertPendingUploadPrivate(t, e, "held", "2.0.0", true)
			} else {
				if st.Listings[0].Pulled || st.Listings[0].MalwarePending {
					t.Fatal("clean recheck did not restore", st)
				}
				assertPendingUploadPrivate(t, e, "held", "2.0.0", false)
				scanOne(t, e)
				if _, err := e.m.Package("held", "2.0.0"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMKT09PendingUploadAfterManualUnbanAndRestore(t *testing.T) {
	e := newEnv(t)
	a := e.author("Author", "author@example.test")
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
	id := snapshot(e).Authors[0].ID
	if err := e.m.commit(func(st *State) error { e.m.ban(st, id, "", "", "manual ban"); return nil }); err != nil {
		t.Fatal(err)
	}
	before := snapshot(e)
	scanOne(t, e)
	if !reflect.DeepEqual(before, snapshot(e)) {
		t.Fatal("ban dropped pending job")
	}
	if err := e.m.Unban(id); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	assertPendingUploadPrivate(t, e, "held", "1.0.0", true)
	if err := e.m.Restore("held"); err != nil {
		t.Fatal(err)
	}
	e.open()
	assertPendingUploadPrivate(t, e, "held", "1.0.0", false)
	scanOne(t, e)
	if _, err := e.m.Package("held", "1.0.0"); err != nil {
		t.Fatal(err)
	}
}

func TestMKT09UploadDuringReportHoldKeepsHold(t *testing.T) {
	e := newEnv(t)
	a := e.author("Author", "author@example.test")
	expectCode(t, e.publish(a, pkg(t, "held", "1.0.0"), nil), 202, "")
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "held", "2.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "held", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	before := snapshot(e)
	// Uploads remain allowed during a report hold, including after it starts.
	expectCode(t, e.publish(a, pkg(t, "held", "3.0.0"), nil), 202, "")
	scanOne(t, e) // 2.0.0 upload predates the hold, so it is ahead of the report job.
	assertReportHoldUnchanged(t, before, snapshot(e))
	// Move the later upload ahead of the report rescan to prove that it too
	// clears only its scan gate, without changing the report hold or baseline.
	if err := e.m.commit(func(st *State) error { q := st.ScanQueue; st.ScanQueue = append(q[1:], q[0]); return nil }); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	assertReportHoldUnchanged(t, before, snapshot(e))
	if v := snapshot(e).Listings[0].Versions[2]; v.ScanStatus != "passed" {
		t.Fatal(v)
	}
	if _, err := e.m.Package("held", "3.0.0"); !errors.Is(err, ErrUnderReview) {
		t.Fatal("upload cleared report hold", err)
	}
}
