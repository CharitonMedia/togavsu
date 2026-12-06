package marketplace

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestCleanReportRescanClosesAllReportsAndProtectsDigest(t *testing.T) {
	e := reviewListing(t)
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
	// A new version has no inherited protection, even with the same image digest.
	a := e.author("New version", "new-version@example.test")
	e.publish(a, pkg(t, "new-module", "1.0.0"), nil)
	if err := e.m.commit(func(s *State) error {
		v := s.Listings[0].Versions[0]
		v.Version = "2.0.0"
		v.ReportCleanAt = time.Time{}
		v.ReportCleanImageDigest = ""
		s.Listings[0].Versions = append(s.Listings[0].Versions, v)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Report("203.0.113.1", Report{ModuleID: "review", Version: "2.0.0", Reason: "new version"}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("new version inherited protection")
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
		if job.NextAttempt.Sub(e.now) < reportScanBackoff(attempt)-2*time.Second {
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
