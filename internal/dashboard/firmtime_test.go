package dashboard

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// "when" on the shell and admin lists shows the firm's time zone, not UTC.
func TestWhenShowsFirmZone(t *testing.T) {
	svc, reg, _ := newTestService(t, nil)
	h, err := NewHandler(svc, nil, nil, nil, nil, os.DirFS("../../web/templates/shell"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 15, 3, 30, 0, 0, time.UTC)
	draw := func() string {
		t.Helper()
		w := httptest.NewRecorder()
		h.render(w, httptest.NewRequest("GET", "/notifications", nil), 200, "notification_list",
			view{Chrome: Chrome{CSRF: "tok"}, Page: []Notification{{ID: "n-1", Title: "Filed", At: at}}})
		return w.Body.String()
	}
	if got := draw(); !strings.Contains(got, "Jan 15, 2026 03:30 UTC") {
		t.Fatalf("no zone should show UTC: %s", got)
	}
	if _, err := reg.Set(context.Background(), "firm.time_zone", "America/Chicago", adminP); err != nil {
		t.Fatal(err)
	}
	if got := draw(); !strings.Contains(got, "Jan 14, 2026 21:30 CST") {
		t.Fatalf("Chicago should show Jan 14, 2026 21:30 CST: %s", got)
	}
}
