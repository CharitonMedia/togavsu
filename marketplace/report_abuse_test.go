package marketplace

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCleanReportRescanClosesAllReportsAndProtectsDigest(t *testing.T) {
	e := newEnv(t)
	a := e.author("Report protection", "protection@example.test")
	expectCode(t, e.publish(a, pkg(t, "review", "1.0.0"), nil), 202, "")
	clearMail(t, e)
	for i := 1; i <= 8; i++ {
		if err := e.m.Report(fmt.Sprintf("192.0.2.%d", i), Report{ModuleID: "review", Reason: "check"}); err != nil {
			t.Fatal(err)
		}
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("first reports must hide listing")
	}
	scanOne(t, e)
	st := snapshot(e)
	if st.Listings[0].Hidden || len(st.ScanQueue) != 0 {
		t.Fatal("clean scan did not restore listing")
	}
	for _, r := range st.Reports {
		if !r.Closed {
			t.Fatal("report left open")
		}
	}
	cleanAt := st.Listings[0].Versions[0].ReportCleanAt
	clearMail(t, e)
	// The protection and once-only notification survive a state reload.
	e.open()
	for i := 1; i <= 5; i++ {
		if err := e.m.Report(fmt.Sprintf("198.51.100.%d", i), Report{ModuleID: "review", Reason: "again"}); err != nil {
			t.Fatal(err)
		}
		st = snapshot(e)
		wantMail := 0
		if i >= 3 {
			wantMail = 1
		}
		if st.Listings[0].Hidden || len(st.ScanQueue) != 0 || len(st.Outbox) != wantMail {
			t.Fatalf("repeat %d: hidden=%t jobs=%d mail=%d", i, st.Listings[0].Hidden, len(st.ScanQueue), len(st.Outbox))
		}
		if i == 3 {
			e.open()
		}
	}
	if len(st.Reports) != 13 || !strings.Contains(st.Outbox[0].Subject, "repeated reports") {
		t.Fatal("repeated reports not retained or wrong notice")
	}
	// The clean image stays protected when published under another version.
	expectCode(t, e.publish(a, pkg(t, "review", "2.0.0"), nil), 202, "")
	if err := e.m.Report("203.0.113.1", Report{ModuleID: "review", Version: "2.0.0", Reason: "new version"}); err != nil {
		t.Fatal(err)
	}
	if snapshot(e).Listings[0].Hidden || len(snapshot(e).ScanQueue) != 0 {
		t.Fatal("same image lost its clean-rescan protection under a new version")
	}
	scanOne(t, e)
	scanOne(t, e)
	// After 30 days the original version can hide the listing again.
	e.now = cleanAt.Add(30*24*time.Hour + time.Minute)
	if err := e.m.Report("203.0.113.2", Report{ModuleID: "review", Version: "1.0.0", Reason: "after protection"}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("protection never expired")
	}
}

func TestReportProtectionRequiresSameImageDigest(t *testing.T) {
	e := reviewListing(t)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scanOne(t, e)
	if err := e.m.commit(func(s *State) error {
		s.Listings[0].Versions[0].Manifest["container"].(map[string]any)["digest"] = "sha256:" + strings.Repeat("b", 64)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Report("192.0.2.2", Report{ModuleID: "review", Reason: "changed image"}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden || len(snapshot(e).ScanQueue) != 1 {
		t.Fatal("different image inherited protection")
	}
}

func TestReportScanFailuresBackOffNotifyOnceAndKeepRetrying(t *testing.T) {
	e := reviewListing(t)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	clearMail(t, e)
	scannerFake(t, e, `{"verdict":"error"}`)
	for attempt := 1; attempt <= 5; attempt++ {
		if err := e.m.ScanTick(context.Background()); err == nil {
			t.Fatal("missing scan error")
		}
		st := snapshot(e)
		v := st.Listings[0].Versions[0]
		job := st.ScanQueue[0]
		wantMail := 0
		if attempt >= 3 {
			wantMail = 1
		}
		if !st.Listings[0].Hidden || len(st.Outbox) != wantMail || v.ScanStatus != "passed" || v.Flagged || job.Failures != attempt {
			t.Fatalf("attempt %d: %+v", attempt, st)
		}
		if job.NextAttempt.Sub(e.now) < scanBackoff(attempt)-2*time.Second {
			t.Fatal("missing backoff")
		}
		if err := e.m.ScanTick(context.Background()); err != nil {
			t.Fatal("scan ran during backoff", err)
		}
		if snapshot(e).ScanQueue[0].Failures != attempt {
			t.Fatal("attempt advanced during backoff")
		}
		e.open()
		scannerFake(t, e, `{"verdict":"error"}`)
		e.now = job.NextAttempt
	}
	st := snapshot(e)
	if !strings.Contains(st.Outbox[0].Body, "still hidden") || !strings.Contains(st.Outbox[0].Body, "cannot run") || !strings.Contains(st.Outbox[0].Body, "Retries continue") {
		t.Fatal(st.Outbox)
	}
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	st = snapshot(e)
	if st.Listings[0].Hidden || len(st.ScanQueue) != 0 || !st.Reports[0].Closed || len(st.Outbox) != 2 {
		t.Fatal("retry did not eventually restore", st)
	}
}

func TestMKT11IncompleteImageCannotClearReportHold(t *testing.T) {
	for _, incomplete := range incompleteImageScans {
		for _, prior := range []struct{ name, reply string }{
			{"clean", cleanScan},
			{"flagged", highReviewScan},
			{"same incomplete finding", incomplete.reply},
		} {
			t.Run(incomplete.name+"/"+prior.name, func(t *testing.T) {
				e := reviewListing(t)
				if prior.name == "same incomplete finding" {
					// A legacy rescan could flag this finding and then treat the
					// same incomplete report rescan as an unchanged clean result.
					var result ScanResult
					if err := json.Unmarshal([]byte(prior.reply), &result); err != nil {
						t.Fatal(err)
					}
					if err := e.m.commit(func(st *State) error {
						v := &st.Listings[0].Versions[0]
						v.ScanStatus, v.Flagged = "flagged", true
						v.ScanFindingIDs = scanRiskIDs(e.m.cfg, *v, result)
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					reviewRescan(t, e, prior.reply)
				}
				if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
					t.Fatal(err)
				}
				clearMail(t, e)
				before := snapshot(e)
				scannerFake(t, e, incomplete.reply)
				if err := e.m.ScanTick(context.Background()); err == nil {
					t.Fatal("incomplete report scan accepted")
				}
				st := snapshot(e)
				l, old := st.Listings[0], before.Listings[0]
				v := l.Versions[0]
				if !l.Hidden || st.Reports[0].Closed || len(st.ScanQueue) != 1 || st.ScanQueue[0].Failures != 1 || !st.ScanQueue[0].NextAttempt.Equal(e.now.Add(scanBackoff(1))) || len(st.Outbox) != 0 || v.ScanErrors != 1 || v.ScanStatus != old.Versions[0].ScanStatus || !v.LastScanned.Equal(old.Versions[0].LastScanned) || !v.ReportCleanAt.IsZero() || !reflect.DeepEqual(v.ScanFindingIDs, old.Versions[0].ScanFindingIDs) || !reflect.DeepEqual(l.ReportScanBefore, old.ReportScanBefore) || !reflect.DeepEqual(l.ReportScanFindingIDs, old.ReportScanFindingIDs) {
					t.Fatal("incomplete report scan changed hold or findings", st)
				}
				if _, err := e.m.Package("review", "1.0.0"); err != ErrUnderReview {
					t.Fatal("incomplete report scan served hidden package", err)
				}
				e.open()
				e.now = st.ScanQueue[0].NextAttempt
				scannerFake(t, e, cleanScan)
				scanOne(t, e)
				st = snapshot(e)
				if st.Listings[0].Hidden || !st.Reports[0].Closed || len(st.ScanQueue) != 0 || st.Listings[0].Versions[0].ReportCleanAt.IsZero() {
					t.Fatal("complete clean report retry did not restore", st)
				}
			})
		}
	}
}

func TestMKT11WorseReportRescanRetriesUntilOriginalFindingsClear(t *testing.T) {
	for _, baseline := range []string{cleanScan, highReviewScan} {
		t.Run(baseline, func(t *testing.T) {
			e := reviewListing(t)
			reviewRescan(t, e, baseline)
			e.m.now = func() time.Time { return e.now }
			if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
				t.Fatal(err)
			}
			original := snapshot(e).Listings[0]
			worse := strings.ReplaceAll(highReviewScan, "HIGH", "CRITICAL")
			scannerFake(t, e, worse)
			for attempt := 0; attempt < 3; attempt++ {
				scanOne(t, e)
				st := snapshot(e)
				l := st.Listings[0]
				if !l.Hidden || !l.ReportScanWorse || st.Reports[0].Closed || !l.Versions[0].Flagged || !strings.Contains(l.Versions[0].FlagNote, "CRITICAL CVE-one") || len(st.ScanQueue) != 1 || !st.ScanQueue[0].Report || !st.ScanQueue[0].Rescan || !st.ScanQueue[0].NextAttempt.Equal(e.now.Add(dur("h", e.m.cfg.RescanHours))) || !l.Versions[0].ReportCleanAt.IsZero() {
					t.Fatal("worse result lost automatic hold/retry", st)
				}
				if !reflect.DeepEqual(l.ReportScanFindingIDs, original.ReportScanFindingIDs) || !reflect.DeepEqual(l.ReportScanBefore, original.ReportScanBefore) {
					t.Fatal("retry replaced pre-report baseline", l)
				}
				// Reload, then tick before due: no scanner call or state change.
				e.open()
				e.m.now = func() time.Time { return e.now }
				e.now = st.ScanQueue[0].NextAttempt.Add(-time.Nanosecond)
				scannerFake(t, e, `{"verdict":"error"}`)
				scanOne(t, e)
				if !reflect.DeepEqual(st, snapshot(e)) {
					t.Fatal("report retried before cadence")
				}
				e.now = st.ScanQueue[0].NextAttempt
				scannerFake(t, e, worse)
			}
			// No operator call. Return to exactly the original findings.
			scannerFake(t, e, baseline)
			scanOne(t, e)
			st := snapshot(e)
			l, v := st.Listings[0], st.Listings[0].Versions[0]
			if l.Hidden || l.ReportScanWorse || !st.Reports[0].Closed || len(st.ScanQueue) != 0 || len(l.ReportScanVersions) != 0 || v.ReportCleanAt.IsZero() || strings.Contains(v.FlagNote, "CRITICAL") || v.Flagged != (baseline == highReviewScan) {
				t.Fatal("later not-worse scan did not restore with current flags", st)
			}
			if _, err := e.m.Package("review", "1.0.0"); err != nil {
				t.Fatal("restored package unavailable", err)
			}
		})
	}
}

func TestMKT11PeriodicRescanRecoversReportHold(t *testing.T) {
	e := reviewListing(t)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scannerFake(t, e, highReviewScan)
	scanOne(t, e)
	// Exercise the periodic scheduling path independently of the immediate retry.
	if err := e.m.commit(func(st *State) error { st.ScanQueue = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	e.open()
	e.now = e.now.Add(dur("h", e.m.cfg.RescanHours) + time.Minute)
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	st := snapshot(e)
	if len(st.ScanQueue) != 1 || !st.ScanQueue[0].Report || !st.Listings[0].Hidden || st.Reports[0].Closed {
		t.Fatal("periodic rescan lost report context", st)
	}
	// Repeated periodic ticks must not duplicate queued jobs or reset baselines.
	if err := e.m.RescanTick(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st, snapshot(e)) {
		t.Fatal("periodic tick changed pending report scan")
	}
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	st = snapshot(e)
	if st.Listings[0].Hidden || !st.Reports[0].Closed || st.Listings[0].Versions[0].Flagged || st.Listings[0].Versions[0].FlagNote != "" || len(st.ScanQueue) != 0 {
		t.Fatal("periodic path stranded hidden listing or stale flag", st)
	}
}

func TestMKT11NewPassingVersionLiftsWorseReportHold(t *testing.T) {
	e := newEnv(t)
	a := e.author("Report retry", "retry@example.test")
	expectCode(t, e.publish(a, pkg(t, "review", "1.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scannerFake(t, e, highReviewScan)
	scanOne(t, e)
	e.autoScan = false
	expectCode(t, e.publish(a, pkg(t, "review", "2.0.0"), nil), 202, "")
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("upload lifted hold before scan")
	}
	// A rejected upload cannot lift the hold either.
	scannerFake(t, e, strings.ReplaceAll(highReviewScan, "HIGH", "CRITICAL"))
	scanOne(t, e)
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("rejected new version lifted hold")
	}
	expectCode(t, e.publish(a, pkg(t, "review", "3.0.0"), nil), 202, "")
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	st := snapshot(e)
	if st.Listings[0].Hidden || st.Listings[0].ReportScanWorse || !st.Reports[0].Closed || len(st.Listings[0].ReportScanVersions) != 0 {
		t.Fatal("passing new version did not lift report hold", st)
	}
	for _, job := range st.ScanQueue {
		if job.Report {
			t.Fatal("old report job still holds new version", job)
		}
	}
	if _, err := e.m.Package("review", "3.0.0"); err != nil {
		t.Fatal(err)
	}
}

func TestMKT11ReportHoldWordingTracksRescanState(t *testing.T) {
	e := reviewListing(t)
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	for _, worse := range []bool{false, true} {
		if worse {
			scannerFake(t, e, highReviewScan)
			scanOne(t, e)
			e.open()
		}
		want := reportHoldMessage(worse)
		page := e.do("GET", "/listings/review", "", nil)
		if page.code != 200 || !strings.Contains(string(page.body), want) {
			t.Fatalf("worse=%v page=%s", worse, page.body)
		}
		refusal := e.do("GET", "/v1/listings/review/versions/1.0.0/package", "", nil)
		expectCode(t, refusal, 410, "under_review")
		var problem struct{ Detail string }
		refusal.json(t, &problem)
		if problem.Detail != want {
			t.Fatalf("worse=%v detail=%q want=%q", worse, problem.Detail, want)
		}
		if worse && strings.Contains(string(page.body), reportHoldMessage(false)) {
			t.Fatal("worse result still claims first scan is running")
		}
	}
}

func TestMKT11ReportAPIAnswersHiddenOrProtected(t *testing.T) {
	e := reviewListing(t)
	configure(t, e, func(c *Config) { c.ReportWindowDays = 1 })
	for _, protected := range []bool{false, true} {
		if protected {
			scanOne(t, e)
			e.now = e.now.Add(2 * 24 * time.Hour)
		}
		r := e.do("POST", "/v1/reports", "", map[string]string{"module_id": "review", "reason": "check"})
		expectCode(t, r, 202, "")
		var answer reportResult
		r.json(t, &answer)
		want := "rescan_queued"
		if protected {
			want = "received_protected"
		}
		st := snapshot(e)
		if answer.Hidden == protected || answer.Status != want || st.Listings[0].Hidden != answer.Hidden || (len(st.ScanQueue) > 0) == protected {
			t.Fatalf("protected=%v answer=%+v state=%+v", protected, answer, st)
		}
	}
}

func TestMKT11WorseReportStateWhileOtherVersionsPending(t *testing.T) {
	e := newEnv(t)
	a := e.author("Multiple versions", "versions@example.test")
	expectCode(t, e.publish(a, pkg(t, "review", "1.0.0"), nil), 202, "")
	expectCode(t, e.publish(a, pkg(t, "review", "2.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	clearMail(t, e)
	scannerFake(t, e, highReviewScan)
	scanOne(t, e)
	st := snapshot(e)
	if !st.Listings[0].Hidden || !st.Listings[0].ReportScanWorse || st.Reports[0].Closed || len(st.ScanQueue) != 2 || st.ScanQueue[0].Version != "2.0.0" || st.ScanQueue[1].Version != "1.0.0" || !st.ScanQueue[1].Report || !st.ScanQueue[1].NextAttempt.After(e.now) {
		t.Fatal("first worse result not persisted while other version pending", st)
	}
	e.open()
	page := e.do("GET", "/listings/review", "", nil)
	if !strings.Contains(string(page.body), reportHoldMessage(true)) {
		t.Fatal("pending second version hid the worse-result message", string(page.body))
	}
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	st = snapshot(e)
	if !st.Listings[0].Hidden || st.Reports[0].Closed || len(st.ScanQueue) != 1 || st.ScanQueue[0].Version != "1.0.0" || !st.ScanQueue[0].Report {
		t.Fatal("another version's clean scan released worse version or lost retry", st)
	}
	e.now = st.ScanQueue[0].NextAttempt
	scanOne(t, e)
	st = snapshot(e)
	if st.Listings[0].Hidden || !st.Reports[0].Closed || len(st.ScanQueue) != 0 {
		t.Fatal("last not-worse scan did not restore all versions", st)
	}
}

func TestMKT11ReportRetriesIndependentlyOfOtherVersionErrors(t *testing.T) {
	e := newEnv(t)
	a := e.author("Independent retries", "independent@example.test")
	expectCode(t, e.publish(a, pkg(t, "review", "1.0.0"), nil), 202, "")
	expectCode(t, e.publish(a, pkg(t, "review", "2.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "review", Reason: "check"}); err != nil {
		t.Fatal(err)
	}
	scannerFake(t, e, highReviewScan)
	scanOne(t, e)
	st := snapshot(e)
	if len(st.ScanQueue) != 2 {
		t.Fatal("worse version must retry while other version is pending", st.ScanQueue)
	}
	retryAt := st.ScanQueue[1].NextAttempt
	scannerFake(t, e, `{"verdict":"error"}`)
	if err := e.m.ScanTick(context.Background()); err == nil {
		t.Fatal("expected second version scan error")
	}
	st = snapshot(e)
	if len(st.ScanQueue) != 2 || st.ScanQueue[0].Version != "1.0.0" || !st.ScanQueue[0].NextAttempt.Equal(retryAt) || st.ScanQueue[1].Failures != 1 {
		t.Fatal("another version's error suspended the worse version retry", st.ScanQueue)
	}
	e.open()
	e.now = retryAt
	scannerFake(t, e, cleanScan)
	scanOne(t, e)
	st = snapshot(e)
	if !st.Listings[0].Hidden || st.Listings[0].ReportScanWorse || st.Reports[0].Closed || st.Listings[0].Versions[0].Flagged || len(st.ScanQueue) != 1 || st.ScanQueue[0].Version != "2.0.0" {
		t.Fatal("cleared worse finding must leave only the pending version's hold", st)
	}
	page := e.do("GET", "/listings/review", "", nil)
	if !strings.Contains(string(page.body), reportHoldMessage(false)) || strings.Contains(string(page.body), reportHoldMessage(true)) {
		t.Fatal("cleared finding left stale worse-result wording")
	}
	scanOne(t, e)
	st = snapshot(e)
	if st.Listings[0].Hidden || !st.Reports[0].Closed || len(st.ScanQueue) != 0 {
		t.Fatal("last pending scan did not restore automatically", st)
	}
}
