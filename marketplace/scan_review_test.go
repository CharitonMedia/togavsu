package marketplace

import (
	"context"
	"errors"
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
		_ = e.m.ScanTick(context.Background())
	}
	if len(snapshot(e).Outbox) != 4 {
		t.Fatal("second failure streak was not emailed")
	}
}
func TestMissingListedImageFlagsAndRotates(t *testing.T) {
	e := reviewListing(t)
	reviewRescan(t, e, `{"verdict":"clean","image":{"available":false}}`)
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
