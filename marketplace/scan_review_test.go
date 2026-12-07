package marketplace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func reviewListing(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	a := e.author("Review", "review@example.test")
	expectCode(t, e.publish(a, pkg(t, "review", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	return e
}
func reviewRescan(t *testing.T, e *env, reply string) {
	t.Helper()
	scannerFake(t, e, reply)
	if err := e.m.commit(func(st *State) error { enqueueScan(st, "review", "1.0.0", true, false, e.now); return nil }); err != nil {
		t.Fatal(err)
	}
	if next := snapshot(e).ScanQueue[0].NextAttempt; next.After(e.now) {
		e.now = next
	}
	scanOne(t, e)
}

const highReviewScan = `{"verdict":"clean","image":{"available":true,"digest_matches":true},"vulnerabilities":[{"id":"CVE-one","severity":"HIGH","package":"lib","installed":"1","fixed":"2"}]}`

func TestListedRescanErrorsFlagAndReset(t *testing.T) {
	e := reviewListing(t)
	scannerFake(t, e, `{"verdict":"error"}`)
	if err := e.m.commit(func(st *State) error { enqueueScan(st, "review", "1.0.0", true, false, e.now); return nil }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if next := snapshot(e).ScanQueue[0].NextAttempt; next.After(e.now) {
			e.now = next
		}
		if e.m.ScanTick(context.Background()) == nil {
			t.Fatal("missing error")
		}
		if i < 2 {
			st := snapshot(e)
			if st.Listings[0].Versions[0].ScanStatus != "passed" || len(st.Outbox) != 0 {
				t.Fatal("flagged before three consecutive errors")
			}
		}
	}
	st := snapshot(e)
	v := st.Listings[0].Versions[0]
	if v.ScanStatus != "flagged" || !v.Flagged || v.FlagNote != "Could not be rescanned" || len(st.Alerts) != 1 || len(st.Outbox) != 2 {
		t.Fatalf("failed rescans: %+v", st)
	}
	reviewRescan(t, e, cleanScan)
	v = snapshot(e).Listings[0].Versions[0]
	if v.ScanErrors != 0 || v.ScanErrorNotified {
		t.Fatalf("successful scan did not reset errors: %+v", v)
	}
	scannerFake(t, e, `{"verdict":"error"}`)
	if err := e.m.commit(func(st *State) error { enqueueScan(st, "review", "1.0.0", true, false, e.now); return nil }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if next := snapshot(e).ScanQueue[0].NextAttempt; next.After(e.now) {
			e.now = next
		}
		_ = e.m.ScanTick(context.Background())
	}
	if len(snapshot(e).Outbox) != 4 {
		t.Fatal("second failure streak was not emailed")
	}
}
func TestMissingListedImageFlagsAndRotates(t *testing.T) {
	e := reviewListing(t)
	e.m.now = func() time.Time { return e.now }
	scannerFake(t, e, `{"verdict":"clean","image":{"available":false}}`)
	if err := e.m.commit(func(st *State) error { enqueueScan(st, "review", "1.0.0", true, false, e.now); return nil }); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		if err := e.m.ScanTick(context.Background()); err == nil {
			t.Fatal("missing image did not count as a scan error")
		}
		st := snapshot(e)
		if len(st.ScanQueue) != 1 || st.ScanQueue[0].Failures != attempt || !st.ScanQueue[0].NextAttempt.Equal(e.now.Add(scanBackoff(attempt))) {
			t.Fatal("missing image did not stay queued with backoff", st.ScanQueue)
		}
		e.now = st.ScanQueue[0].NextAttempt
	}
	st := snapshot(e)
	v := st.Listings[0].Versions[0]
	if v.ScanStatus != "flagged" || !strings.Contains(v.FlagNote, "The module's image is no longer available from its registry") || len(st.Alerts) != 1 || len(st.Outbox) != 2 {
		t.Fatalf("missing listed image: %+v", st)
	}
	e.now = e.now.Add(25 * time.Hour)
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	if len(snapshot(e).ScanQueue) != 1 {
		t.Fatal("unavailable image left rescan rotation")
	}
}

func TestMKT09IncompleteRescanPreservesFindings(t *testing.T) {
	for _, incomplete := range incompleteImageScans {
		t.Run(incomplete.name, func(t *testing.T) {
			e := reviewListing(t)
			reviewRescan(t, e, highReviewScan)
			clearMail(t, e)
			before := snapshot(e).Listings[0].Versions[0]
			e.m.now = func() time.Time { return e.now }
			e.now = e.now.Add(25 * time.Hour)
			if err := e.m.RescanTick(); err != nil {
				t.Fatal(err)
			}
			scannerFake(t, e, incomplete.reply)
			if err := e.m.ScanTick(context.Background()); err == nil {
				t.Fatal("incomplete periodic rescan accepted")
			}
			st := snapshot(e)
			v := st.Listings[0].Versions[0]
			if len(st.ScanQueue) != 1 || st.ScanQueue[0].Failures != 1 || !st.ScanQueue[0].NextAttempt.Equal(e.now.Add(scanBackoff(1))) || !v.LastScanned.Equal(before.LastScanned) || v.ScanStatus != before.ScanStatus || v.FlagNote != before.FlagNote || !v.Flagged || !reflect.DeepEqual(v.ScanReasons, before.ScanReasons) || !reflect.DeepEqual(v.ScanFindingIDs, before.ScanFindingIDs) || len(st.Outbox) != 0 {
				t.Fatal("incomplete rescan lost prior findings or retry", st)
			}
			e.now = st.ScanQueue[0].NextAttempt
			scannerFake(t, e, cleanScan)
			scanOne(t, e)
			st = snapshot(e)
			if len(st.ScanQueue) != 0 || st.Listings[0].Versions[0].ScanErrors != 0 || !st.Listings[0].Versions[0].LastScanned.Equal(e.now) {
				t.Fatal("complete periodic retry did not finish", st)
			}
		})
	}
}
func TestFlagRealertsOnlyForWorseFindingIDs(t *testing.T) {
	e := reviewListing(t)
	reviewRescan(t, e, highReviewScan)
	changedDetails := strings.ReplaceAll(highReviewScan, `"fixed":"2"`, `"fixed":"3"`)
	reviewRescan(t, e, changedDetails)
	if st := snapshot(e); len(st.Alerts) != 1 || len(st.Outbox) != 2 {
		t.Fatalf("same IDs alerted again: alerts=%d mail=%d", len(st.Alerts), len(st.Outbox))
	}
	reviewRescan(t, e, strings.ReplaceAll(highReviewScan, "CVE-one", "CVE-two"))
	if st := snapshot(e); len(st.Alerts) != 2 || len(st.Outbox) != 4 {
		t.Fatal("new finding was not alerted")
	}
	reviewRescan(t, e, strings.ReplaceAll(strings.ReplaceAll(highReviewScan, "CVE-one", "CVE-two"), "HIGH", "CRITICAL"))
	if st := snapshot(e); len(st.Alerts) != 3 || len(st.Outbox) != 6 {
		t.Fatal("increased severity was not alerted")
	}
	reviewRescan(t, e, strings.ReplaceAll(highReviewScan, "CVE-one", "CVE-two"))
	if st := snapshot(e); len(st.Alerts) != 3 || len(st.Outbox) != 6 {
		t.Fatal("reduced severity alerted")
	}
	reviewRescan(t, e, cleanScan)
	if st := snapshot(e); len(st.Alerts) != 3 || len(st.Outbox) != 6 {
		t.Fatal("improvement alerted")
	}
}
func TestEncryptedArchiveFlagsWithoutBan(t *testing.T) {
	e := reviewListing(t)
	reviewRescan(t, e, `{"verdict":"clean","encrypted":[{"where":"package","path":"a.zip","signature":"Heuristics.Encrypted.Zip"}],"image":{"available":true,"digest_matches":true}}`)
	st := snapshot(e)
	if st.Authors[0].Banned || st.Listings[0].Versions[0].ScanStatus != "flagged" || !strings.Contains(st.Listings[0].Versions[0].FlagNote, "encrypted archive") || len(st.Alerts) != 1 || len(st.Outbox) != 2 {
		t.Fatalf("encrypted archive: %+v", st)
	}
}
func TestReportRestoresUnchangedFlagAndLimitsWindow(t *testing.T) {
	e := reviewListing(t)
	reviewRescan(t, e, highReviewScan)
	clearMail(t, e)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	st := snapshot(e)
	if st.Listings[0].Hidden || st.Listings[0].Versions[0].ScanStatus != "flagged" {
		t.Fatal("unchanged flagged listing not restored")
	}
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "again"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("duplicate within window: %v", err)
	}
	e.now = e.now.AddDate(0, 0, 31)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "new window"}); err != nil {
		t.Fatal(err)
	}
}

// Report comparisons use the findings from before the report, even after restart.
func TestReportRescanComparesFlaggedFindings(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		hidden      bool
	}{
		{"unchanged", highReviewScan, false},
		{"new finding", strings.Replace(highReviewScan, `"vulnerabilities":[`, `"vulnerabilities":[{"id":"CVE-two","severity":"HIGH"},`, 1), true},
		{"increased severity", strings.ReplaceAll(highReviewScan, "HIGH", "CRITICAL"), true},
		{"removed finding", cleanScan, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := reviewListing(t)
			reviewRescan(t, e, highReviewScan)
			clearMail(t, e)
			if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
				t.Fatal(err)
			}
			if !snapshot(e).Listings[0].Hidden {
				t.Fatal("report did not hide listing")
			}
			e.open()
			scannerFake(t, e, tc.reply)
			scanOne(t, e)
			st := snapshot(e)
			l := st.Listings[0]
			if l.Hidden != tc.hidden {
				t.Fatalf("hidden = %v, want %v", l.Hidden, tc.hidden)
			}
			if tc.hidden {
				if len(st.ScanQueue) != 1 || !st.ScanQueue[0].Report || !st.ScanQueue[0].NextAttempt.After(e.now) || st.Reports[0].Closed || !l.Versions[0].Flagged || !strings.Contains(l.Versions[0].FlagNote, "CVE-") {
					t.Fatal("worse report rescan must flag, stay open and retry automatically", st)
				}
			} else if len(st.ScanQueue) != 0 || !st.Reports[0].Closed {
				t.Fatal("not-worse report rescan was not completed")
			}
			if l.Versions[0].ReportCleanAt.IsZero() != tc.hidden {
				t.Fatal("report protection must only follow a clean comparison")
			}
			last := st.Outbox[len(st.Outbox)-1]
			if last.To != "operator@example.test" {
				t.Fatalf("resolution recipient: %s", last.To)
			}
			if tc.hidden {
				if !strings.Contains(last.Subject, "stays hidden") || !strings.Contains(last.Body, "worse") || !strings.Contains(last.Body, "until an automatic rescan clears it") || strings.Contains(last.Body, "operator page") {
					t.Fatalf("missing worse-result operator notice: %+v", last)
				}
				for _, msg := range st.Outbox {
					if strings.Contains(msg.Subject, "rescan clean") {
						t.Fatal("worse rescan sent a clean notice")
					}
				}
			} else if !strings.Contains(last.Subject, "listing restored") {
				t.Fatalf("missing restoration notice: %+v", last)
			}
		})
	}
}

func TestLegacyFlagDoesNotRealertSameFinding(t *testing.T) {
	e := reviewListing(t)
	if err := e.m.commit(func(st *State) error {
		v := &st.Listings[0].Versions[0]
		v.ScanFindingIDs = nil
		v.Flagged = true
		v.ScanStatus = "flagged"
		v.ScanReasons = []string{"HIGH CVE-one in lib; installed 1; fixed 2"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reviewRescan(t, e, highReviewScan)
	if st := snapshot(e); len(st.Alerts) != 0 || len(st.Outbox) != 0 {
		t.Fatal("legacy flag re-alerted unchanged finding")
	}
}
func TestPlatformFindingIsShownInMarketplace(t *testing.T) {
	e := reviewListing(t)
	reviewRescan(t, e, strings.Replace(highReviewScan, `"severity":"HIGH"`, `"severity":"HIGH","where":"image linux/arm64"`, 1))
	v := snapshot(e).Listings[0].Versions[0]
	if v.ScanStatus != "flagged" || !strings.Contains(v.FlagNote, "image linux/arm64") {
		t.Fatalf("platform lost: %+v", v)
	}
}

func TestUploadAndRescanBackoffCapsAndDoesNotRewriteWhileWaiting(t *testing.T) {
	for _, rescan := range []bool{false, true} {
		t.Run(fmt.Sprint("rescan=", rescan), func(t *testing.T) {
			e := reviewListing(t)
			if err := e.m.commit(func(st *State) error { enqueueScan(st, "review", "1.0.0", rescan, false, e.now); return nil }); err != nil {
				t.Fatal(err)
			}
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				http.Error(w, "scanner offline", http.StatusServiceUnavailable)
			}))
			defer server.Close()
			configure(t, e, func(c *Config) { c.ScannerURL = server.URL })
			now := e.now
			e.m.now = func() time.Time { return now }
			for attempt, delay := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour, time.Hour} {
				if err := e.m.ScanTick(context.Background()); err == nil {
					t.Fatal("missing scanner error")
				}
				job := snapshot(e).ScanQueue[0]
				if calls != attempt+1 || job.Failures != attempt+1 || !job.NextAttempt.Equal(now.Add(delay)) {
					t.Fatalf("attempt=%d calls=%d job=%+v", attempt+1, calls, job)
				}
				before, err := os.Stat(filepath.Join(e.dir, stateName))
				if err != nil {
					t.Fatal(err)
				}
				now = job.NextAttempt.Add(-time.Nanosecond)
				for i := 0; i < 20; i++ {
					if err := e.m.ScanTick(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				after, err := os.Stat(filepath.Join(e.dir, stateName))
				if err != nil {
					t.Fatal(err)
				}
				if calls != attempt+1 || !os.SameFile(before, after) {
					t.Fatal("waiting job retried or rewrote durable state")
				}
				now = job.NextAttempt
			}
		})
	}
	if got := scanBackoff(int(^uint(0) >> 1)); got != time.Hour {
		t.Fatalf("backoff overflowed: %v", got)
	}
}
