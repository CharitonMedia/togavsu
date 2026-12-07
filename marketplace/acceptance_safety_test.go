package marketplace

import "testing"

// MKT-11 protects the image for 30 days after a clean report rescan.
// Publishing the same image under another version must not reset that protection.
func TestMKT11CleanReportProtectionFollowsSameImage(t *testing.T) {
	e := newEnv(t)
	a := e.author("Image protection", "image-protection@example.test")
	expectCode(t, e.publish(a, pkg(t, "image-protection", "1.0.0"), nil), 202, "")
	if err := e.m.Report("192.0.2.1", Report{ModuleID: "image-protection", Version: "1.0.0", Reason: "Check this image."}); err != nil {
		t.Fatal(err)
	}
	if !snapshot(e).Listings[0].Hidden {
		t.Fatal("initial report did not hide the listing")
	}
	scanOne(t, e)
	clean := snapshot(e).Listings[0]
	if clean.Hidden || !snapshot(e).Reports[0].Closed || clean.Versions[0].ReportCleanAt.IsZero() {
		t.Fatal("clean report rescan did not restore the listing and close its report")
	}
	expectCode(t, e.publish(a, pkg(t, "image-protection", "2.0.0"), nil), 202, "")
	before := snapshot(e)
	listing := before.Listings[0]
	if len(listing.Versions) != 2 || imageDigest(listing.Versions[0]) == "" || imageDigest(listing.Versions[0]) != imageDigest(listing.Versions[1]) {
		t.Fatal("fixture must publish the same image under both versions")
	}
	if !e.now.Before(clean.Versions[0].ReportCleanAt.AddDate(0, 0, 30)) {
		t.Fatal("fixture is outside the image protection window")
	}
	if err := e.m.Report("192.0.2.2", Report{ModuleID: "image-protection", Version: "2.0.0", Reason: "Report the same image again."}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(e)
	if len(after.Reports) != len(before.Reports)+1 {
		t.Fatal("repeat report was not retained")
	}
	if after.Listings[0].Hidden || len(after.ScanQueue) != len(before.ScanQueue) {
		t.Fatal("a new version with the same image bypassed the 30-day clean-rescan protection: listing hidden and rescans queued")
	}
	if _, err := e.m.Package("image-protection", "2.0.0"); err != nil {
		t.Fatalf("protected image became unavailable: %v", err)
	}
}
