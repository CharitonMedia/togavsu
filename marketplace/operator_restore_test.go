package marketplace

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMKT11OperatorRestorePreservesReportHold(t *testing.T) {
	for _, route := range []string{"web", "API"} {
		for _, worse := range []bool{false, true} {
			for _, pull := range []string{"none", "operator", "ban"} {
				t.Run(fmt.Sprintf("%s/worse=%t/pull=%s", route, worse, pull), func(t *testing.T) {
					e := reviewListing(t)
					// A nonempty pre-report baseline must survive Restore too.
					reviewRescan(t, e, highReviewScan)
					if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
						t.Fatal(err)
					}
					if worse {
						scannerFake(t, e, strings.ReplaceAll(highReviewScan, "HIGH", "CRITICAL"))
						scanOne(t, e)
					}
					switch pull {
					case "operator":
						if _, err := e.m.Pull("review", "operator pull"); err != nil {
							t.Fatal(err)
						}
					case "ban":
						id := snapshot(e).Listings[0].AuthorID
						if err := e.m.commit(func(st *State) error { e.m.ban(st, id, "", "", "operator ban"); return nil }); err != nil {
							t.Fatal(err)
						}
						if err := e.m.Unban(id); err != nil {
							t.Fatal(err)
						}
					}
					e.m.now = func() time.Time { return e.now }
					s, err := NewServer(e.m, e.m.config(), opToken, func() time.Time { return e.now })
					if err != nil {
						t.Fatal(err)
					}
					handler := s.Handler()
					login := httptest.NewRecorder()
					r := httptest.NewRequest("POST", "/operator/login", strings.NewReader(url.Values{"token": {opToken}}.Encode()))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					handler.ServeHTTP(login, r)
					if login.Code != http.StatusSeeOther {
						t.Fatal(login.Code, login.Body.String())
					}
					cookie := login.Result().Cookies()[0]
					csrf := s.sessions[hashToken(cookie.Value)].csrf
					page := func() string {
						t.Helper()
						r := httptest.NewRequest("GET", "/operator", nil)
						r.AddCookie(cookie)
						w := httptest.NewRecorder()
						handler.ServeHTTP(w, r)
						if w.Code != http.StatusOK {
							t.Fatal(w.Code, w.Body.String())
						}
						return w.Body.String()
					}
					assertPage := func(pulled bool) {
						t.Helper()
						body := page()
						if strings.Contains(body, `action="/operator/listings/review/restore"`) != pulled || strings.Contains(body, "Restore listing") != pulled {
							t.Fatal("Restore button does not match pull state", body)
						}
						if !pulled && !strings.Contains(body, "review: Hidden while an automatic rescan runs after a report") {
							t.Fatal("missing automatic-rescan status", body)
						}
					}
					assertPage(pull != "none")
					before := snapshot(e)
					path := "/operator/listings/review/restore"
					if route == "API" {
						path = "/v1" + path
					}
					r = httptest.NewRequest("POST", path, strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					if route == "web" {
						r.AddCookie(cookie)
					} else {
						r.Header.Set("Authorization", "Bearer "+opToken)
					}
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, r)
					want := http.StatusSeeOther
					if route == "API" {
						want = http.StatusOK
					}
					if pull == "none" {
						want = http.StatusBadRequest
						if !strings.Contains(w.Body.String(), "Only a clearing report rescan can end this hold") {
							t.Fatal("unclear report-only refusal", w.Body.String())
						}
					}
					if w.Code != want {
						t.Fatal(w.Code, w.Body.String())
					}
					after := snapshot(e)
					assertReportHoldUnchanged(t, before, after)
					// Only the pull and its note may change. No reports, scan jobs,
					// baselines, flags, clean times or alerts may be changed.
					before.Listings[0].Pulled = false
					before.Listings[0].PullNote = ""
					if !reflect.DeepEqual(before, after) {
						t.Fatal("Restore changed more than the pull", before, after)
					}
					assertPage(false)
					if len(e.m.Search("")) != 0 {
						t.Fatal("held listing searchable after Restore")
					}
					if _, err := e.m.Package("review", "1.0.0"); !errors.Is(err, ErrUnderReview) {
						t.Fatal("held package available after Restore", err)
					}
					e.open()
					if !reflect.DeepEqual(after, snapshot(e)) {
						t.Fatal("hold did not survive reload")
					}
					e.now = after.ScanQueue[0].NextAttempt
					scannerFake(t, e, highReviewScan)
					scanOne(t, e)
					st := snapshot(e)
					l := st.Listings[0]
					if l.Hidden || l.Pulled || l.ReportScanWorse || len(l.ReportScanVersions) != 0 || len(l.ReportScanBefore) != 0 || len(l.ReportScanFindingIDs) != 0 || len(st.ScanQueue) != 0 || !st.Reports[0].Closed || l.Versions[0].ReportCleanAt.IsZero() {
						t.Fatal("clearing rescan did not restore automatically", st)
					}
					if _, err := e.m.Package("review", "1.0.0"); err != nil || len(e.m.Search("")) != 1 {
						t.Fatal("cleared listing unavailable", err)
					}
				})
			}
		}
	}
}
