package compose

import (
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
)

// Codex checkpoint on PR 134 (7b8d9970): a timer started before its matter is picked shows as
// "No matter yet", as in the Timers popout, in the Running timer widget (API and home screen)
// and on /timers, and links to the Timers page rather than an empty matter filter.
func TestUITimerWithNoMatterLabels(t *testing.T) {
	e := newEnv(t)
	e.atty.must(http.StatusCreated, "POST", "/api/v1/timers", map[string]any{"description": "Intake call"})

	w := e.atty.must(http.StatusOK, "GET", "/api/v1/widgets/running-timer", nil)
	rows, _ := w.json["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("widget rows: %s", w.body)
	}
	row := rows[0].(map[string]any)
	if row["title"] != "No matter yet" || row["target_path"] != "/billing/timers" {
		t.Fatalf("widget row: %v", row)
	}

	e.atty.must(http.StatusOK, "PUT", "/api/v1/me/layout", map[string]any{"widgets": widgets(dashboard.LayoutWidget{WidgetID: "running-timer", X: 0, Y: 0, W: 4, H: 2})})
	home := e.atty.must(http.StatusOK, "GET", "/", nil).body
	if !strings.Contains(home, "No matter yet") || strings.Contains(home, "matter_id=\"") || strings.Contains(home, "/billing/time?matter_id=&") || strings.Contains(home, `/billing/time?matter_id="`) {
		t.Fatalf("home widget must label the timer and link to the Timers page:\n%s", home)
	}
	if !strings.Contains(home, `href="/billing/timers"`) {
		t.Fatal("home widget row must link to /billing/timers")
	}
	if page := e.atty.must(http.StatusOK, "GET", "/timers", nil).body; !strings.Contains(page, `<span class="timer-matter">No matter yet</span>`) {
		t.Fatalf("/timers must label the timer:\n%s", page)
	}
}
