package doctender

import (
	"net/http/httptest"
	"testing"
)

// The review queue's Opened column shows the firm's time zone, not the stored UTC stamp.
func TestReviewOpenedInFirmZone(t *testing.T) {
	e := newEnv(t)
	h := &Handler{Svc: e.svc}
	opened := func() string {
		t.Helper()
		return h.row(httptest.NewRequest("GET", "/doc-tender/review", nil), e.admin, Exception{CreatedAt: "2026-01-15T03:30:00.000000Z"}).Opened
	}
	e.set("firm.time_zone", "")
	if got := opened(); got != "2026-01-15 03:30 UTC" {
		t.Fatalf("no zone: %q", got)
	}
	e.set("firm.time_zone", "America/Chicago")
	if got := opened(); got != "2026-01-14 21:30 CST" {
		t.Fatalf("Chicago: %q, want 2026-01-14 21:30 CST", got)
	}
}
