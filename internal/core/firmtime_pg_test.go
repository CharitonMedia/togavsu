package core

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestTimeZoneSettingDrivesLogsAndPages: the zone an admin saves is on the next log line
// and the next page, with no restart, and a restart keeps it.
func TestTimeZoneSettingDrivesLogsAndPages(t *testing.T) {
	f := newFin(t, func(c *Config) { c.NoBackground = true }) // the workers read the clock that check sets
	at := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	check := func(zone, stamp string) {
		t.Helper()
		f.app.now = func() time.Time { return at }
		var buf bytes.Buffer
		log.New(f.app.FirmLog(&buf), "", 0).Printf("backups: saved %d", 3)
		if got := buf.String(); got != stamp+" backups: saved 3\n" {
			t.Fatalf("log line in %s: %q", zone, got)
		}
		if page := f.admin.must(http.StatusOK, "GET", "/admin", nil).body; !strings.Contains(page, `data-time-zone="`+zone+`"`) {
			t.Fatalf("the page does not name %s", zone)
		}
	}
	check("America/Chicago", "2026-12-24T21:00:00-06:00") // set at first run
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/firm.time_zone", map[string]any{"value": "Asia/Tokyo"})
	check("Asia/Tokyo", "2026-12-25T12:00:00+09:00")
	f.restart()
	check("Asia/Tokyo", "2026-12-25T12:00:00+09:00")
}
