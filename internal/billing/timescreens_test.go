package billing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// hx posts a browser form the way htmx does: with the CSRF field and the HX-Request header.
func (a *api) hx(p domain.Principal, path string, v url.Values) (int, string, http.Header) {
	a.f.t.Helper()
	v.Set("csrf", csrfToken)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-Test-User", string(p.UserID))
	req.AddCookie(&http.Cookie{Name: practice.CSRFCookie, Value: csrfToken})
	rec := httptest.NewRecorder()
	a.srv.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

// withUsers gives the service the firm's user list, as the core wires it.
func withUsers(f *fx) {
	f.svc.d.Users = func(ctx context.Context) ([]domain.User, error) {
		var out []domain.User
		for _, p := range []domain.Principal{f.admin, f.attorney, f.staff, f.staff2, f.accountant} {
			u, err := f.pm.User(ctx, p.UserID)
			if err != nil {
				return nil, err
			}
			out = append(out, u)
		}
		return out, nil
	}
}

func rowCount(body string) int { return strings.Count(body, `<tr id="row-`) }

func TestTimerPopoutStartStopSave(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Estate of Timer", "hourly", 0, 0)

	// The popout lists no timer and offers Add timer with the matter by number and name.
	code, body := a.page(f.staff, "/billing/ui/timers")
	if code != 200 || !strings.Contains(body, "No timers running.") || !strings.Contains(body, "Add timer (0 of 3 used)") ||
		!strings.Contains(body, m.Number+" Estate of Timer") || strings.Contains(body, "<html") {
		t.Fatalf("empty popout %d:\n%s", code, body)
	}
	code, body, _ = a.hx(f.staff, "/billing/timers", url.Values{"matter_id": {string(m.ID)}, "description": {"Review will"}})
	if code != 200 || !strings.Contains(body, "Running") || !strings.Contains(body, "Review will") || !strings.Contains(body, "Add timer (1 of 3 used)") ||
		!strings.Contains(body, `data-running="1"`) {
		t.Fatalf("start %d:\n%s", code, body)
	}
	timers, _ := f.svc.Timers(f.ctx, f.staff)
	if len(timers) != 1 || timers[0].Description != "Review will" {
		t.Fatalf("timer not started: %+v", timers)
	}
	id := string(timers[0].ID)

	// Pause, resume and edit the description in place.
	f.now = f.now.Add(10 * time.Minute)
	if _, body, _ := a.hx(f.staff, "/billing/timers/"+id+"/pause", url.Values{}); !strings.Contains(body, "Paused") || !strings.Contains(body, "0:10:00") {
		t.Fatalf("pause:\n%s", body)
	}
	if _, body, _ := a.hx(f.staff, "/billing/timers/"+id+"/resume", url.Values{}); !strings.Contains(body, "Running") {
		t.Fatalf("resume:\n%s", body)
	}
	if code, _, _ := a.hx(f.staff, "/billing/timers/"+id+"/update", url.Values{"matter_id": {string(m.ID)}, "description": {"Review the will"}}); code != 204 {
		t.Fatalf("update %d", code)
	}
	f.now = f.now.Add(10 * time.Minute)

	// Stop and save opens the review with the timer paused at 20 minutes.
	code, body, _ = a.hx(f.staff, "/billing/timers/"+id+"/review", url.Values{"description": {"Review the will"}})
	if code != 200 || !strings.Contains(body, "Save time entry") || !strings.Contains(body, "0:20:00") || !strings.Contains(body, "Back to timer") {
		t.Fatalf("review %d:\n%s", code, body)
	}
	if tm, _ := f.svc.Timer(f.ctx, f.staff, domain.ID(id)); tm.RunningSince != nil || tm.AccumulatedSeconds != 1200 {
		t.Fatalf("review must pause the timer: %+v", tm)
	}
	// Saving without an activity is refused, keeps the review open and writes nothing.
	snap := f.snapshot()
	code, body, _ = a.hx(f.staff, "/billing/timers/"+id+"/save", url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-15"}, "hours": {"0.4"},
		"description": {"Review the will"}, "billable": {"1"}})
	if code != 200 || !strings.Contains(body, "pick an activity type") || !strings.Contains(body, "Save time entry") || f.snapshot() != snap {
		t.Fatalf("save without activity %d:\n%s", code, body)
	}
	code, body, hdr := a.hx(f.staff, "/billing/timers/"+id+"/save", url.Values{"matter_id": {string(m.ID)}, "user_id": {string(f.staff.UserID)},
		"worked_on": {"2026-06-15"}, "hours": {"0.4"}, "activity_type_id": {string(f.activity)}, "description": {"Review the will"}, "billable": {"1"}})
	if code != 200 || !strings.Contains(hdr.Get("HX-Trigger"), "time-saved") || !strings.Contains(body, "No timers running.") {
		t.Fatalf("save %d %v:\n%s", code, hdr, body)
	}
	rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{MatterID: m.ID})
	if len(rows) != 1 || rows[0].Minutes() != 24 || rows[0].Source != "timer" || rows[0].NeedsReview || rows[0].Description != "Review the will" {
		t.Fatalf("saved entry: %+v", rows)
	}
	if tm, err := f.svc.timer(f.ctx, domain.ID(id)); err != nil || tm.StoppedAt == nil || tm.TimeEntryID != rows[0].ID {
		t.Fatalf("timer must stop on its entry: %+v %v", tm, err)
	}
}

func TestTimerLimitResetDiscard(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	var ms []domain.Matter
	for _, n := range []string{"One", "Two", "Three", "Four"} {
		m, _ := f.matter(n, "hourly", 0, 0)
		ms = append(ms, m)
	}
	for _, m := range ms[:3] {
		if _, _, err := f.svc.StartTimer(f.ctx, f.staff, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	_, body := a.page(f.staff, "/billing/ui/timers")
	if !strings.Contains(body, "Add timer (3 of 3 used)") || !strings.Contains(body, "Save or discard one to add another") {
		t.Fatalf("full popout:\n%s", body)
	}
	snap := f.snapshot()
	if _, body, _ := a.hx(f.staff, "/billing/timers", url.Values{"matter_id": {string(ms[3].ID)}}); !strings.Contains(body, "you have 3 timers") || f.snapshot() != snap {
		t.Fatalf("a fourth timer must be refused:\n%s", body)
	}
	timers, _ := f.svc.Timers(f.ctx, f.staff)
	f.now = f.now.Add(15 * time.Minute)
	if _, body, _ := a.hx(f.staff, "/billing/timers/"+string(timers[0].ID)+"/reset", url.Values{}); !strings.Contains(body, "Timer reset to 0:00.") {
		t.Fatalf("reset:\n%s", body)
	}
	if tm, _ := f.svc.Timer(f.ctx, f.staff, timers[0].ID); tm.Seconds(f.now) != 0 {
		t.Fatalf("reset must zero the clock: %d", tm.Seconds(f.now))
	}
	// Moving a timer to a matter that already has one of the caller's timers is refused.
	if _, err := f.svc.UpdateTimer(f.ctx, f.staff, timers[0].ID, TimerInput{MatterID: &timers[1].MatterID}); err == nil {
		t.Fatal("two timers on one matter")
	}
	if _, body, _ := a.hx(f.staff, "/billing/timers/"+string(timers[1].ID)+"/discard", url.Values{}); !strings.Contains(body, "Add timer (2 of 3 used)") {
		t.Fatalf("discard:\n%s", body)
	}
	if rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{}); len(rows) != 0 {
		t.Fatal("discard must not log time")
	}
	// Plain forms go back to the Timers page.
	if code, loc := a.form(f.staff, "/billing/timers/"+string(timers[2].ID)+"/pause", url.Values{}, true); code != 303 || !strings.HasPrefix(loc, "/billing/timers?notice=") {
		t.Fatalf("plain pause %d %s", code, loc)
	}
	if code, body := a.page(f.staff, "/billing/timers?review="+string(timers[2].ID)); code != 200 || !strings.Contains(body, "Save time entry") {
		t.Fatalf("timers page review %d", code)
	}
	// Someone else's timer is not found.
	if _, body, _ := a.hx(f.staff2, "/billing/timers/"+string(timers[2].ID)+"/discard", url.Values{}); !strings.Contains(body, `role="alert"`) {
		t.Fatal("another user's timer must not be discarded")
	}
	if _, err := f.svc.Timer(f.ctx, f.staff, timers[2].ID); err != nil {
		t.Fatal("the timer must survive another user's discard")
	}
}

func TestLogTimePopoutPreselectedMatter(t *testing.T) {
	f := newFx(t)
	withUsers(f)
	a := newAPI(t, f)
	m, _ := f.matter("Preselected estate", "hourly", 0, 0)
	flat, _ := f.matter("Flat estate", "flat", 500_00, 0)
	walled, _ := f.matter("Walled estate", "hourly", 0, 0)
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}

	code, body := a.page(f.staff, "/billing/ui/log-time?matter_id="+string(m.ID))
	if code != 200 || !strings.Contains(body, `value="`+string(m.ID)+`" selected`) || !strings.Contains(body, "on "+m.Number+" Preselected estate") ||
		!strings.Contains(body, `hx-post="/billing/time"`) || !strings.Contains(body, "Rounds up to the next 0.1 (6 minutes).") ||
		!strings.Contains(body, `name="billable" value="1" checked`) || !strings.Contains(body, "Sue Staff") {
		t.Fatalf("log popout %d:\n%s", code, body)
	}
	if _, body := a.page(f.staff, "/billing/ui/log-time?matter_id="+string(flat.ID)); strings.Contains(body, `name="billable" value="1" checked`) ||
		!strings.Contains(body, "Flat-fee matter") {
		t.Fatal("a flat-fee matter starts non-billable")
	}
	if _, body := a.page(f.staff, "/billing/ui/log-time?matter_id="+string(walled.ID)); strings.Contains(body, "Walled estate") || strings.Contains(body, " selected>") && strings.Contains(body, string(walled.ID)) {
		t.Fatal("a walled matter must not be named or chosen")
	}
	if code, body := a.page(f.staff, "/billing/time/log?matter_id="+string(m.ID)); code != 200 || !strings.Contains(body, `value="`+string(m.ID)+`" selected`) ||
		strings.Contains(body, `hx-post="/billing/time"`) {
		t.Fatalf("full log page %d", code)
	}
	if code, _ := a.page(f.accountant, "/billing/time/log"); code != 403 {
		t.Fatalf("accountant log page %d", code)
	}
	if _, body := a.page(f.accountant, "/billing/ui/log-time"); strings.Contains(body, "<form") {
		t.Fatal("accountant must not get the log form")
	}

	// A refusal re-renders the popout with what was typed; success closes it.
	snap := f.snapshot()
	code, body, _ = a.hx(f.staff, "/billing/time", url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-05"}, "hours": {"1.5"},
		"activity_type_id": {string(f.activity)}, "description": {""}, "billable": {"1"}})
	if code != 200 || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="1.5"`) || f.snapshot() != snap {
		t.Fatalf("refused log %d:\n%s", code, body)
	}
	code, _, hdr := a.hx(f.staff, "/billing/time", url.Values{"matter_id": {string(m.ID)}, "user_id": {string(f.staff2.UserID)}, "worked_on": {"2026-06-05"},
		"hours": {"1.5"}, "activity_type_id": {string(f.activity)}, "description": {"Call with client"}, "billable": {"1"}})
	if code != 204 || !strings.Contains(hdr.Get("HX-Trigger"), "time-logged") {
		t.Fatalf("log %d %v", code, hdr)
	}
	rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{MatterID: m.ID})
	if len(rows) != 1 || rows[0].Minutes() != 90 || rows[0].UserID != f.staff2.UserID || rows[0].CreatedBy != f.staff.UserID {
		t.Fatalf("logged entry: %+v", rows)
	}
	// The table names who it was logged for and who entered it.
	if _, body := a.page(f.staff, "/billing/time"); !strings.Contains(body, ">Sue</span><span class=\"row-sub\">entered by Sam</span>") {
		t.Fatalf("staff column:\n%s", body)
	}
}

func TestTimeTableFiltersAndTotals(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m1, _ := f.matter("Alpha estate", "hourly", 0, 0)
	m2, _ := f.matter("Bravo estate", "hourly", 0, 0)
	m3, _ := f.matter("Charlie estate", "hourly", 0, 0)
	f.logTime(f.staff, m1.ID, "2026-06-01", 10, nil) // 1.0 h at 90.00
	f.logTime(f.staff, m1.ID, "2026-06-02", 5, nil)  // 0.5 h
	f.logTime(f.staff, m2.ID, "2026-06-03", 15, nil) // 1.5 h
	nb := f.logTime(f.attorney, m3.ID, "2026-06-04", 2, nil)
	no := false
	if _, err := f.svc.UpdateTime(f.ctx, f.attorney, nb.ID, TimeInput{Billable: &no}); err != nil {
		t.Fatal(err)
	}
	inv := f.sent(m2.ID)

	_, body := a.page(f.staff, "/billing/time")
	if rowCount(body) != 4 || !strings.Contains(body, "All matters. 4 entries in view.") {
		t.Fatalf("all rows:\n%s", body)
	}
	for _, col := range []string{"<th>Date</th>", "<th>Staff</th>", "<th>Matter</th>", "<th>Client</th>", "<th>Activity</th>", "<th>Description</th>",
		`<th class="num">Hrs</th>`, `<th class="num">Rate</th>`, `<th class="num">Value</th>`, "<th>Bill</th>", "<th>Status</th>"} {
		if !strings.Contains(body, col) {
			t.Fatalf("missing column %s", col)
		}
	}
	for _, id := range []string{"time-summary", "time-filters", "time-log", "time-entries", "time-bulk"} {
		if !strings.Contains(body, `id="`+id+`"`) {
			t.Fatalf("missing panel %s", id)
		}
	}
	// Unbilled WIP is billable, unbilled value: 1.5 h at 90.00. Billed and non-billable rows stay out.
	if !strings.Contains(body, `<strong class="stat-value">135.00</strong>`) || !strings.Contains(body, "1.5 hr billable, not yet invoiced") {
		t.Fatalf("WIP:\n%s", body)
	}
	if !strings.Contains(body, "Client Alpha estate") || !strings.Contains(body, `title="Alpha estate">`+m1.Number+"</a>") {
		t.Fatal("client and matter number columns")
	}
	cases := []struct {
		query string
		rows  int
		text  string
	}{
		{"matter_id=" + string(m1.ID), 2, m1.Number + " Alpha estate. 2 entries in view."},
		{"user_id=" + string(f.attorney.UserID), 1, "1 entry in view."},
		{"billable=no", 1, "1 entry in view."},
		{"billable=yes", 3, "3 entries in view."},
		{"status=billed", 1, `href="/billing/invoices/` + string(inv.ID) + `">Billed</a>`},
		{"status=unbilled", 3, "3 entries in view."},
		{"from_date=2026-06-02&to_date=2026-06-03", 2, "2 entries in view."},
	}
	for _, c := range cases {
		_, body := a.page(f.staff, "/billing/time?"+c.query)
		if rowCount(body) != c.rows || !strings.Contains(body, c.text) {
			t.Fatalf("%s: %d rows:\n%s", c.query, rowCount(body), body)
		}
	}
	// The totals row adds the rows in view.
	if _, body := a.page(f.staff, "/billing/time?matter_id="+string(m1.ID)); !strings.Contains(body, `<td class="num">1.5</td><td></td><td class="num">135.00</td>`) {
		t.Fatalf("totals:\n%s", body)
	}
}

func TestBilledTimeLockedOnScreens(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Billed estate", "hourly", 0, 0)
	billed := f.logTime(f.staff, m.ID, "2026-06-01", 5, nil)
	f.sent(m.ID)
	open := f.logTime(f.staff, m.ID, "2026-06-02", 5, nil)

	_, body := a.page(f.staff, "/billing/time")
	billedRow := body[strings.Index(body, `<tr id="row-`+string(billed.ID)):]
	billedRow = billedRow[:strings.Index(billedRow, "</tr>")]
	if !strings.Contains(billedRow, "Locked") || strings.Contains(billedRow, "Delete") || strings.Contains(billedRow, "/edit") {
		t.Fatalf("billed row:\n%s", billedRow)
	}
	snap := f.snapshot()
	if _, loc := a.form(f.staff, "/billing/time/"+string(billed.ID)+"/delete", url.Values{}, true); errOf(loc) == "" || f.snapshot() != snap {
		t.Fatalf("billed delete must be refused: %s", loc)
	}
	if code, _ := a.page(f.staff, "/billing/ui/time/"+string(billed.ID)+"/edit"); code != 409 {
		t.Fatalf("billed inline edit %d", code)
	}
	if code, body, _ := a.hx(f.staff, "/billing/time/"+string(billed.ID), url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-01"}, "hours": {"2"},
		"activity_type_id": {string(f.activity)}, "description": {"x"}}); code != 200 || !strings.Contains(body, "invoice is voided") || f.snapshot() != snap {
		t.Fatalf("billed inline save %d:\n%s", code, body)
	}
	if code, _, _ := a.do(f.staff, "DELETE", "/api/v1/time-entries/"+string(billed.ID), nil); code != 409 {
		t.Fatalf("API billed delete %d", code)
	}

	// The unbilled entry edits inline and deletes.
	code, body := a.page(f.staff, "/billing/ui/time/"+string(open.ID)+"/edit")
	if code != 200 || !strings.Contains(body, `form="edit-`+string(open.ID)+`"`) || !strings.Contains(body, `value="0.5"`) {
		t.Fatalf("inline edit %d:\n%s", code, body)
	}
	code, _, hdr := a.hx(f.staff, "/billing/time/"+string(open.ID), url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-02"}, "hours": {"0.5"},
		"activity_type_id": {string(f.activity)}, "description": {"Revised"}, "billable": {"1"}})
	if code != 200 || hdr.Get("HX-Refresh") != "true" {
		t.Fatalf("inline save %d", code)
	}
	if got, _ := f.svc.TimeEntry(f.ctx, f.staff, open.ID); got.Description != "Revised" || got.Minutes() != 30 {
		t.Fatalf("inline save: %+v", got)
	}
	if code, loc := a.form(f.staff, "/billing/time/"+string(open.ID)+"/delete", url.Values{}, true); code != 303 || errOf(loc) != "" {
		t.Fatalf("delete %d %s", code, loc)
	}
	if _, err := f.svc.TimeEntry(f.ctx, f.staff, open.ID); err == nil {
		t.Fatal("deleted entry still there")
	}
	// The API delete is 204 and the accountant cannot delete.
	other := f.logTime(f.staff, m.ID, "2026-06-03", 5, nil)
	if code, _, _ := a.do(f.accountant, "DELETE", "/api/v1/time-entries/"+string(other.ID), nil); code != 403 {
		t.Fatalf("accountant delete %d", code)
	}
	if code, _, _ := a.do(f.staff, "DELETE", "/api/v1/time-entries/"+string(other.ID), nil); code != 204 {
		t.Fatalf("API delete %d", code)
	}
}

// AI usage bills as one flat amount (API cost plus 25%); no time screen shows the cost or
// the markup.
func TestTimeScreensHideAIExpenseCost(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("AI estate", "hourly", 0, 0)
	f.logTime(f.staff, m.ID, "2026-06-01", 5, nil)
	date, desc, cost, markup := "2026-06-02", "AI usage", domain.Cents(8_00), 25
	if _, err := f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &m.ID, IncurredOn: &date, Description: &desc, AmountCents: &cost,
		ExpenseTypeID: &f.expType, MarkupPercent: &markup}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/billing/time", "/billing/time?matter_id=" + string(m.ID), "/billing/ui/timers", "/billing/ui/log-time?matter_id=" + string(m.ID), "/billing/time/log"} {
		_, body := a.page(f.staff, path)
		for _, leak := range []string{"AI usage", "8.00", "10.00", "25%", "arkup", "API cost"} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s shows %q", path, leak)
			}
		}
	}
}

func TestTimeScreensKeepWalls(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	open, _ := f.matter("Open estate", "hourly", 0, 0)
	walled, _ := f.matter("Secret estate", "hourly", 0, 0)
	f.logTime(f.attorney, walled.ID, "2026-06-01", 5, nil)
	hidden := f.logTime(f.attorney, walled.ID, "2026-06-02", 5, nil)
	f.logTime(f.staff, open.ID, "2026-06-01", 5, nil)
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	_, body := a.page(f.staff, "/billing/time")
	if strings.Contains(body, "Secret estate") || strings.Contains(body, string(walled.ID)) || rowCount(body) != 1 {
		t.Fatalf("walled matter leaked:\n%s", body)
	}
	if _, body := a.page(f.staff, "/billing/time?matter_id="+string(walled.ID)); rowCount(body) != 0 || strings.Contains(body, "Secret estate") {
		t.Fatal("filtering on a walled matter must show nothing")
	}
	if _, body := a.page(f.attorney, "/billing/time"); rowCount(body) != 3 {
		t.Fatal("the attorney inside the wall sees every entry")
	}
	if code, _ := a.page(f.staff, "/billing/ui/time/"+string(hidden.ID)+"/edit"); code != 404 {
		t.Fatalf("walled inline edit %d", code)
	}
	snap := f.snapshot()
	if _, loc := a.form(f.staff, "/billing/time/"+string(hidden.ID)+"/delete", url.Values{}, true); errOf(loc) == "" || f.snapshot() != snap {
		t.Fatal("walled delete must be refused")
	}
	if _, body, _ := a.hx(f.staff, "/billing/timers", url.Values{"matter_id": {string(walled.ID)}}); !strings.Contains(body, `role="alert"`) || f.snapshot() != snap {
		t.Fatalf("timer on a walled matter must be refused:\n%s", body)
	}
	if _, body := a.page(f.staff, "/billing/ui/timers"); strings.Contains(body, "Secret estate") {
		t.Fatal("timer matter list leaked the walled matter")
	}
}

func TestTimerAPIUpdateResetSaveDiscard(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	c := loadContract(t)
	m, _ := f.matter("API timer", "hourly", 0, 0)
	other, _ := f.matter("API other", "hourly", 0, 0)
	code, body, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": m.ID, "description": "Draft"})
	if code != 201 {
		t.Fatalf("start %d %s", code, body)
	}
	tm := decodeMap(t, body)
	c.check(t, "Timer", tm)
	id := tm["id"].(string)
	if tm["description"] != "Draft" {
		t.Fatalf("description: %v", tm)
	}
	code, body, _ = a.do(f.staff, "PATCH", "/api/v1/timers/"+id, map[string]any{"matter_id": other.ID, "description": "Draft motion", "activity_type_id": f.activity})
	if code != 200 {
		t.Fatalf("patch %d %s", code, body)
	}
	tm = decodeMap(t, body)
	c.check(t, "Timer", tm)
	if tm["matter_id"] != string(other.ID) || tm["activity_type_id"] != string(f.activity) {
		t.Fatalf("patch: %v", tm)
	}
	f.now = f.now.Add(7 * time.Minute)
	code, body, _ = a.do(f.staff, "POST", "/api/v1/timers/"+id+"/reset", nil)
	if code != 200 || decodeMap(t, body)["accumulated_seconds"].(float64) != 0 {
		t.Fatalf("reset %d %s", code, body)
	}
	f.now = f.now.Add(13 * time.Minute)
	code, body, _ = a.do(f.staff, "POST", "/api/v1/timers/"+id+"/save", map[string]any{})
	if code != 200 {
		t.Fatalf("save %d %s", code, body)
	}
	res := decodeMap(t, body)
	c.check(t, "TimerStopResult", res)
	entry := res["time_entry"].(map[string]any)
	if entry["increments"].(float64) != 3 || entry["description"] != "Draft motion" || entry["matter_id"] != string(other.ID) {
		t.Fatalf("saved entry: %v", entry)
	}
	code, body, _ = a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": m.ID})
	id = decodeMap(t, body)["id"].(string)
	if code, _, _ := a.do(f.staff, "DELETE", "/api/v1/timers/"+id, nil); code != 204 {
		t.Fatalf("discard %d", code)
	}
	if code, _, _ := a.do(f.staff, "GET", "/api/v1/timers/"+id, nil); code != 404 {
		t.Fatalf("discarded timer %d", code)
	}
}

// As in the staff portal, a timer starts with no matter; the matter is picked at Stop and
// save, and nothing saves as a time entry without one.
func TestTimerStartsWithoutMatter(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	c := loadContract(t)
	m, _ := f.matter("Estate of Later", "hourly", 0, 0)

	code, body, _ := a.hx(f.staff, "/billing/timers", url.Values{"matter_id": {""}, "description": {"Phone call"}})
	if code != 200 || !strings.Contains(body, "Running") || !strings.Contains(body, "No matter yet") || !strings.Contains(body, "Add timer (1 of 3 used)") {
		t.Fatalf("start with no matter %d:\n%s", code, body)
	}
	// A second timer with no matter is its own timer, not a resume of the first.
	if code, body, _ := a.hx(f.staff, "/billing/timers", url.Values{"description": {"Research"}}); code != 200 || !strings.Contains(body, "Add timer (2 of 3 used)") {
		t.Fatalf("second timer %d:\n%s", code, body)
	}
	timers, _ := f.svc.Timers(f.ctx, f.staff)
	if len(timers) != 2 || !timers[0].MatterID.IsZero() || !timers[1].MatterID.IsZero() {
		t.Fatalf("timers: %+v", timers)
	}
	var id string
	for _, tm := range timers {
		if tm.Description == "Phone call" {
			id = string(tm.ID)
		}
	}
	f.now = f.now.Add(12 * time.Minute)

	// The review asks for the matter; saving without one is refused and keeps the timer.
	code, body, _ = a.hx(f.staff, "/billing/timers/"+id+"/review", url.Values{})
	if code != 200 || !strings.Contains(body, "Save time entry") || !strings.Contains(body, `<option value="">Select matter</option>`) {
		t.Fatalf("review %d:\n%s", code, body)
	}
	_, body, _ = a.hx(f.staff, "/billing/timers/"+id+"/save", url.Values{"matter_id": {""}, "worked_on": {"2026-06-15"}, "hours": {"0.2"},
		"activity_type_id": {string(f.activity)}, "description": {"Phone call"}, "billable": {"1"}})
	if !strings.Contains(body, "pick a matter before saving the timer") {
		t.Fatalf("save with no matter must be refused:\n%s", body)
	}
	if tm, err := f.svc.Timer(f.ctx, f.staff, domain.ID(id)); err != nil || tm.StoppedAt != nil {
		t.Fatalf("refused save must keep the timer: %+v %v", tm, err)
	}
	if rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{}); len(rows) != 0 {
		t.Fatalf("no entry may be written: %+v", rows)
	}
	_, _, hdr := a.hx(f.staff, "/billing/timers/"+id+"/save", url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-15"}, "hours": {"0.2"},
		"activity_type_id": {string(f.activity)}, "description": {"Phone call"}, "billable": {"1"}})
	if !strings.Contains(hdr.Get("HX-Trigger"), "time-saved") {
		t.Fatalf("save with a matter: %v", hdr)
	}
	rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{MatterID: m.ID})
	if len(rows) != 1 || rows[0].Description != "Phone call" || rows[0].Minutes() != 12 {
		t.Fatalf("saved entry: %+v", rows)
	}

	// The API starts one with no matter (matter_id null) and refuses stop and save until one is set.
	code, raw, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"description": "Agent work"})
	if code != 201 {
		t.Fatalf("API start %d %s", code, raw)
	}
	tm := decodeMap(t, raw)
	c.check(t, "Timer", tm)
	if tm["matter_id"] != nil {
		t.Fatalf("matter_id must be null: %v", tm)
	}
	apiID := tm["id"].(string)
	if code, raw, _ := a.do(f.staff, "POST", "/api/v1/timers/"+apiID+"/save", map[string]any{"activity_type_id": f.activity}); code != 400 && code != 422 {
		t.Fatalf("API save with no matter %d %s", code, raw)
	}
	if code, raw, _ := a.do(f.staff, "POST", "/api/v1/timers/"+apiID+"/stop", nil); code != 400 && code != 422 {
		t.Fatalf("API stop with no matter %d %s", code, raw)
	}
	code, raw, _ = a.do(f.staff, "POST", "/api/v1/timers/"+apiID+"/save", map[string]any{"matter_id": m.ID, "activity_type_id": f.activity})
	if code != 200 {
		t.Fatalf("API save with a matter %d %s", code, raw)
	}
	if entry := decodeMap(t, raw)["time_entry"].(map[string]any); entry["matter_id"] != string(m.ID) || entry["description"] != "Agent work" {
		t.Fatalf("API saved entry: %v", entry)
	}
}

// Patrick's rule: an AI expense bills the API cost plus 25 percent as one flat amount. The
// expense form, list, page, history, invoice lines and API show only that amount.
func TestAIExpenseBillsOneFlatAmount(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	c := loadContract(t)
	m, _ := f.matter("AI flat estate", "hourly", 0, 0)
	leaks := []string{"8.00", "25%", "arkup", "plus"}

	// An agent posts the API cost with the 25 percent markup.
	code, raw, _ := a.do(f.staff, "POST", "/api/v1/expenses", map[string]any{"matter_id": m.ID, "incurred_on": "2026-06-02",
		"description": "AI drafting", "amount_cents": 8_00, "markup_percent": 25, "expense_type_id": f.expType, "billable": true})
	if code != 201 {
		t.Fatalf("create %d %s", code, raw)
	}
	ex := decodeMap(t, raw)
	c.check(t, "Expense", ex)
	if ex["amount_cents"].(float64) != 10_00 {
		t.Fatalf("amount must be the flat 10.00: %v", ex)
	}
	if _, ok := ex["markup_percent"]; ok {
		t.Fatalf("API must not return a markup: %v", ex)
	}
	id := domain.ID(ex["id"].(string))
	var stored Expense
	if err := f.st.Get(f.ctx, kindExpense, string(id), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.AmountCents != 10_00 || stored.MarkupPercent != 0 {
		t.Fatalf("stored row must hold only the flat amount: %+v", stored)
	}
	// A markup sent without an amount is refused rather than compounded.
	if code, raw, _ := a.do(f.staff, "PATCH", "/api/v1/expenses/"+string(id), map[string]any{"markup_percent": 25}); code != 400 && code != 422 {
		t.Fatalf("markup alone %d %s", code, raw)
	}

	// An older row stored as cost plus markup reads, lists and bills as the flat amount.
	date, desc, cost := "2026-06-03", "AI research", domain.Cents(4_00)
	old, err := f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &m.ID, IncurredOn: &date, Description: &desc, AmountCents: &cost, ExpenseTypeID: &f.expType})
	if err != nil {
		t.Fatal(err)
	}
	old.MarkupPercent = 25
	if err := f.st.Put(f.ctx, kindExpense, string(old.ID), old); err != nil {
		t.Fatal(err)
	}
	code, raw, _ = a.do(f.staff, "GET", "/api/v1/expenses/"+string(old.ID), nil)
	if code != 200 || decodeMap(t, raw)["amount_cents"].(float64) != 5_00 {
		t.Fatalf("older row API %d %s", code, raw)
	}

	for _, path := range []string{"/billing/expenses", "/billing/expenses/" + string(id), "/billing/expenses/" + string(old.ID)} {
		_, body := a.page(f.staff, path)
		if !strings.Contains(body, "10.00") && !strings.Contains(body, "5.00") {
			t.Fatalf("%s must show the flat amount:\n%s", path, body)
		}
		for _, leak := range append(leaks, "4.00") {
			if i := strings.Index(body, leak); i >= 0 {
				t.Fatalf("%s shows %q: ...%s...", path, leak, body[max(0, i-200):min(len(body), i+100)])
			}
		}
		if strings.Contains(body, `name="markup_percent"`) {
			t.Fatalf("%s has a markup field", path)
		}
	}

	// The invoice lines bill 10.00 and 5.00 with no cost or markup in the text.
	invs, err := f.svc.DraftInvoices(f.ctx, f.staff, DraftRequest{MatterID: m.ID})
	if err != nil {
		t.Fatal(err)
	}
	var amounts []domain.Cents
	for _, l := range invs[0].Lines {
		if l.Kind != LineExpense {
			continue
		}
		amounts = append(amounts, l.AmountCents)
		for _, leak := range append(leaks, "4.00") {
			if strings.Contains(l.Description, leak) {
				t.Fatalf("invoice line shows %q: %q", leak, l.Description)
			}
		}
	}
	if len(amounts) != 2 || amounts[0]+amounts[1] != 15_00 {
		t.Fatalf("invoice expense lines: %v", amounts)
	}
	_, body := a.page(f.staff, "/billing/invoices/"+string(invs[0].ID))
	for _, leak := range append(leaks, "4.00") {
		if strings.Contains(body, leak) {
			t.Fatalf("invoice page shows %q", leak)
		}
	}
}

// Codex review on PR 134: an unchanged review duration saves the timed increments exactly at
// every increment setting, and htmx replies keep the popout variant of the Timers panel.
func TestTimerReviewKeepsDurationAndPopout(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Increment estate", "hourly", 0, 0)
	for _, tc := range []struct {
		inc, timed, want int
	}{{10, 10, 10}, {1, 1, 1}, {6, 12, 12}} {
		restore := overrideSettings(f.svc, settingOverride{"billing.time_increment_minutes": strconv.Itoa(tc.inc)})
		code, body, _ := a.hx(f.staff, "/billing/timers", url.Values{"matter_id": {string(m.ID)}})
		if code != 200 || !strings.Contains(body, "data-popout-close") || !strings.Contains(body, `hx-post="/billing/timers"`) {
			t.Fatalf("add timer must keep the popout variant %d:\n%s", code, body)
		}
		timers, _ := f.svc.Timers(f.ctx, f.staff)
		id := string(timers[0].ID)
		f.now = f.now.Add(time.Duration(tc.timed) * time.Minute)
		_, body, _ = a.hx(f.staff, "/billing/timers/"+id+"/review", url.Values{})
		if !strings.Contains(body, "data-popout-close") {
			t.Fatalf("review must stay in the popout:\n%s", body)
		}
		shown := regexp.MustCompile(`name="hours" value="([^"]+)"`).FindStringSubmatch(body)
		incs := regexp.MustCompile(`name="increments" value="([^"]+)"`).FindStringSubmatch(body)
		if shown == nil || incs == nil {
			t.Fatalf("review has no duration:\n%s", body)
		}
		a.hx(f.staff, "/billing/timers/"+id+"/save", url.Values{"matter_id": {string(m.ID)}, "worked_on": {"2026-06-15"}, "hours": {shown[1]},
			"hours_shown": {shown[1]}, "increments": {incs[1]}, "activity_type_id": {string(f.activity)}, "description": {"Timed work"}, "billable": {"1"}})
		rows, _ := f.svc.TimeEntries(f.ctx, f.staff, TimeFilter{MatterID: m.ID, Newest: true})
		if len(rows) == 0 || rows[0].Minutes() != int64(tc.want) {
			t.Fatalf("increment %d: timed %d min saved %+v", tc.inc, tc.timed, rows)
		}
		if err := f.svc.DeleteTime(f.ctx, f.staff, rows[0].ID); err != nil {
			t.Fatal(err)
		}
		restore()
	}
}

// The timer cap is the firm setting billing.timers_active_max (default 3, as in the staff
// portal), and the 409 names the firm's number. A timer stopped without review is a draft;
// a timer saved through the review form is a reviewed entry.
func TestTimerCapSettingAndReviewPaths(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	restore := overrideSettings(f.svc, settingOverride{"billing.timers_active_max": "2"})
	ms := make([]domain.ID, 3)
	for i := range ms {
		m, _ := f.matter("Cap estate "+strconv.Itoa(i), "hourly", 0, 0)
		ms[i] = m.ID
	}
	for _, m := range ms[:2] {
		if code, body, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": m}); code != 201 {
			t.Fatalf("start %d %s", code, body)
		}
	}
	code, body, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": ms[2]})
	if code != 409 || !strings.Contains(string(body), "you have 2 timers") {
		t.Fatalf("third timer past a cap of 2: %d %s", code, body)
	}
	if _, page := a.page(f.staff, "/billing/ui/timers"); !strings.Contains(page, "Add timer (2 of 2 used)") {
		t.Fatalf("panel must show the firm's cap:\n%s", page)
	}
	restore()
	if code, body, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": ms[2]}); code != 201 {
		t.Fatalf("default cap of 3 allows a third: %d %s", code, body)
	}

	timers, _ := f.svc.Timers(f.ctx, f.staff)
	f.now = f.now.Add(15 * time.Minute)
	// Stopped without review: a draft that needs review.
	_, draft, err := f.svc.StopTimer(f.ctx, f.staff, timers[0].ID)
	if err != nil || !draft.NeedsReview {
		t.Fatalf("stop without review must be a draft: %+v %v", draft, err)
	}
	// Saved through the review form: a reviewed entry.
	desc, act := "Reviewed work", f.activity
	_, done, err := f.svc.SaveTimer(f.ctx, f.staff, timers[1].ID, TimeInput{Description: &desc, ActivityTypeID: &act})
	if err != nil || done.NeedsReview {
		t.Fatalf("save through review must be reviewed: %+v %v", done, err)
	}
}

// Codex checkpoint on PR 134 (06bc2902): a saved timer points at its entry's matter, deleting
// a timer's entry clears the timer's link, and the expense form applies the firm's default
// markup once on create, as the API does, while showing only the flat amount.
func TestTimerSavedMatterDeleteLinkAndExpenseDefault(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	c := loadContract(t)
	m, _ := f.matter("Saved matter estate", "hourly", 0, 0)
	other, _ := f.matter("Other saved estate", "hourly", 0, 0)

	// Started with no matter, saved on m: the stopped timer carries m.
	code, raw, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"description": "Intake call"})
	if code != 201 {
		t.Fatalf("start %d %s", code, raw)
	}
	noMatter := decodeMap(t, raw)["id"].(string)
	f.now = f.now.Add(12 * time.Minute)
	code, raw, _ = a.do(f.staff, "POST", "/api/v1/timers/"+noMatter+"/save", map[string]any{"matter_id": m.ID, "activity_type_id": f.activity})
	if code != 200 {
		t.Fatalf("save %d %s", code, raw)
	}
	res := decodeMap(t, raw)
	c.check(t, "TimerStopResult", res)
	if tm := res["timer"].(map[string]any); tm["matter_id"] != string(m.ID) {
		t.Fatalf("saved timer matter: %v", tm)
	}

	// Started on m, saved on other: the timer follows its entry to other.
	code, raw, _ = a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": m.ID, "description": "Letter"})
	if code != 201 {
		t.Fatalf("start %d %s", code, raw)
	}
	moved := decodeMap(t, raw)["id"].(string)
	f.now = f.now.Add(6 * time.Minute)
	code, raw, _ = a.do(f.staff, "POST", "/api/v1/timers/"+moved+"/save", map[string]any{"matter_id": other.ID, "activity_type_id": f.activity})
	if code != 200 {
		t.Fatalf("save on other %d %s", code, raw)
	}
	res = decodeMap(t, raw)
	c.check(t, "TimerStopResult", res)
	entry := res["time_entry"].(map[string]any)
	if res["timer"].(map[string]any)["matter_id"] != string(other.ID) || entry["matter_id"] != string(other.ID) {
		t.Fatalf("timer and entry must share a matter: %v", res)
	}

	// Deleting the timer's entry clears the timer's link to it.
	entryID := entry["id"].(string)
	if code, raw, _ := a.do(f.staff, "DELETE", "/api/v1/time-entries/"+entryID, nil); code != 204 {
		t.Fatalf("delete entry %d %s", code, raw)
	}
	var stopped Timer
	if err := f.st.Get(f.ctx, kindTimer, moved, &stopped); err != nil {
		t.Fatal(err)
	}
	if !stopped.TimeEntryID.IsZero() || stopped.MatterID != other.ID {
		t.Fatalf("timer after its entry was deleted: %+v", stopped)
	}

	// A firm default markup of 10 percent: the form and the API both bill 110.00 for 100.00.
	restore := overrideSettings(f.svc, settingOverride{"billing.expense_markup_percent": "10"})
	defer restore()
	code, loc := a.form(f.staff, "/billing/expenses", url.Values{"matter_id": {string(m.ID)}, "incurred_on": {"2026-06-03"}, "amount": {"100.00"},
		"expense_type_id": {string(f.expType)}, "description": {"Filing fee"}, "billable": {"1"}}, true)
	if code != 303 || errOf(loc) != "" {
		t.Fatalf("form create %d %s", code, loc)
	}
	code, raw, _ = a.do(f.staff, "POST", "/api/v1/expenses", map[string]any{"matter_id": other.ID, "incurred_on": "2026-06-03",
		"description": "Filing fee", "amount_cents": 100_00, "expense_type_id": f.expType, "billable": true})
	if code != 201 || decodeMap(t, raw)["amount_cents"].(float64) != 110_00 {
		t.Fatalf("API create %d %s", code, raw)
	}
	rows, _ := f.svc.Expenses(f.ctx, f.staff, ExpenseFilter{MatterID: m.ID})
	if len(rows) != 1 || rows[0].AmountCents != 110_00 || rows[0].MarkupPercent != 0 {
		t.Fatalf("form expense must store the flat 110.00: %+v", rows)
	}
	// An edit keeps the amount as typed; the default is not added again.
	code, loc = a.form(f.staff, "/billing/expenses/"+string(rows[0].ID), url.Values{"matter_id": {string(m.ID)}, "incurred_on": {"2026-06-03"}, "amount": {"110.00"},
		"expense_type_id": {string(f.expType)}, "description": {"Filing fee"}, "billable": {"1"}}, true)
	if code != 303 || errOf(loc) != "" {
		t.Fatalf("form edit %d %s", code, loc)
	}
	if e, err := f.svc.Expense(f.ctx, f.staff, rows[0].ID); err != nil || e.AmountCents != 110_00 {
		t.Fatalf("edited expense %+v %v", e, err)
	}
	_, body := a.page(f.staff, "/billing/expenses/"+string(rows[0].ID))
	if !strings.Contains(body, "110.00") || strings.Contains(body, "100.00") || strings.Contains(body, "10%") {
		t.Fatalf("expense page must show only the flat amount:\n%s", body)
	}
}

// Codex checkpoint on PR 134 (79944642): PATCH matter_id null clears a timer's matter, as the
// contract documents; an empty string is refused.
func TestTimerPatchClearsMatterWithNull(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	c := loadContract(t)
	m, _ := f.matter("Patch null estate", "hourly", 0, 0)
	code, raw, _ := a.do(f.staff, "POST", "/api/v1/timers", map[string]any{"matter_id": m.ID, "description": "Call"})
	if code != 201 {
		t.Fatalf("start %d %s", code, raw)
	}
	id := decodeMap(t, raw)["id"].(string)
	code, raw, _ = a.do(f.staff, "PATCH", "/api/v1/timers/"+id, map[string]any{"matter_id": nil})
	if code != 200 {
		t.Fatalf("clear %d %s", code, raw)
	}
	tm := decodeMap(t, raw)
	c.check(t, "Timer", tm)
	if tm["matter_id"] != nil {
		t.Fatalf("matter must be cleared: %v", tm)
	}
	if code, raw, _ := a.do(f.staff, "PATCH", "/api/v1/timers/"+id, map[string]any{"matter_id": ""}); code != 400 && code != 422 {
		t.Fatalf("empty matter_id %d %s", code, raw)
	}
	code, raw, _ = a.do(f.staff, "PATCH", "/api/v1/timers/"+id, map[string]any{"description": "Call back"})
	if tm := decodeMap(t, raw); code != 200 || tm["matter_id"] != nil || tm["description"] != "Call back" {
		t.Fatalf("omitted matter must stay cleared %d %v", code, tm)
	}
	code, raw, _ = a.do(f.staff, "PATCH", "/api/v1/timers/"+id, map[string]any{"matter_id": m.ID})
	if tm := decodeMap(t, raw); code != 200 || tm["matter_id"] != string(m.ID) {
		t.Fatalf("set matter again %d %v", code, tm)
	}
}

// Codex checkpoint on PR 134 (d483e7b2): an older expense stored as cost plus a markup
// percent is rewritten once as its flat amount, and its history never shows the cost or the
// markup: not in the create record, not in an older amount change, and not in the rewrite.
func TestOlderExpenseHistoryShowsOnlyFlatAmounts(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, _ := f.matter("Older flat estate", "hourly", 0, 0)
	date, desc, cost := "2026-06-04", "AI review", domain.Cents(8_00)
	created, err := f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &m.ID, IncurredOn: &date, Description: &desc, AmountCents: &cost, ExpenseTypeID: &f.expType})
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild it as the old code stored it: create and edit rows carrying the cost and markup.
	id := domain.ID("01a1c38b-0000-7000-8000-0000000000e1")
	older := created
	older.ID, older.AmountCents, older.MarkupPercent = id, 8_00, 25
	if err := f.svc.write(f.ctx, f.staff, func(t *txn) error {
		if err := t.put(kindExpense, id, older); err != nil {
			return err
		}
		return t.created("expense", id, older, "")
	}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)
	edited := older
	edited.AmountCents = 9_00
	if err := f.svc.write(f.ctx, f.staff, func(t *txn) error {
		if err := t.put(kindExpense, id, edited); err != nil {
			return err
		}
		return t.diff("expense", id, older, edited, "")
	}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(time.Hour)

	if err := f.svc.Resync(f.ctx); err != nil {
		t.Fatal(err)
	}
	var stored Expense
	if err := f.st.Get(f.ctx, kindExpense, string(id), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.AmountCents != 11_25 || stored.MarkupPercent != 0 {
		t.Fatalf("older row must be stored flat: %+v", stored)
	}
	// A second start finds nothing to rewrite.
	before, _ := f.svc.d.Audit.ForEntity(f.ctx, "expense", id)
	if err := f.svc.Resync(f.ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.svc.d.Audit.ForEntity(f.ctx, "expense", id); len(again) != len(before) {
		t.Fatalf("second start rewrote the expense: %d rows, was %d", len(again), len(before))
	}

	rows, err := f.svc.History(f.ctx, f.staff, "expense", id)
	if err != nil {
		t.Fatal(err)
	}
	var amounts []string
	for _, r := range rows {
		for _, v := range []string{r.Field, r.OldValue, r.NewValue} {
			if strings.Contains(strings.ToLower(v), "markup") || strings.Contains(v, ":800") || strings.Contains(v, ":900") || v == "800" || v == "900" {
				t.Fatalf("history shows the cost or markup: %+v", r)
			}
		}
		if r.Field == "AmountCents" {
			amounts = append(amounts, r.OldValue+"->"+r.NewValue)
		}
		if r.Field == "create" && !strings.Contains(r.NewValue, `"AmountCents":1000`) {
			t.Fatalf("create record must show the flat 10.00: %s", r.NewValue)
		}
	}
	if len(amounts) != 1 || amounts[0] != "1000->1125" {
		t.Fatalf("amount changes: %v", amounts)
	}
	code, raw, _ := a.do(f.staff, "GET", "/api/v1/expenses/"+string(id)+"/history", nil)
	if code != 200 || strings.Contains(strings.ToLower(string(raw)), "markup") || strings.Contains(string(raw), `"800"`) || strings.Contains(string(raw), `"900"`) || strings.Contains(string(raw), `AmountCents\":800`) {
		t.Fatalf("API history %d %s", code, raw)
	}
	_, body := a.page(f.staff, "/billing/expenses/"+string(id))
	for _, leak := range []string{"8.00", "9.00", "arkup", "25%"} {
		if i := strings.Index(body, leak); i >= 0 {
			t.Fatalf("expense page shows %q: ...%s...", leak, body[max(0, i-60):min(len(body), i+60)])
		}
	}
}

// Codex checkpoint on PR 134 (4ddeee3b): a timer on a matter later walled from its owner is
// hidden from them, so it does not count toward billing.timers_active_max; they can still
// start timers up to the cap, and the popout's count matches.
func TestTimerCapIgnoresWalledTimers(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	restore := overrideSettings(f.svc, settingOverride{"billing.timers_active_max": "2"})
	defer restore()
	walled, _ := f.matter("Walled timer estate", "hourly", 0, 0)
	one, _ := f.matter("Open timer one", "hourly", 0, 0)
	two, _ := f.matter("Open timer two", "hourly", 0, 0)
	three, _ := f.matter("Open timer three", "hourly", 0, 0)
	if _, _, err := f.svc.StartTimer(f.ctx, f.staff, walled.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.ps.SetWall(f.ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := f.svc.Timers(f.ctx, f.staff); len(rows) != 0 {
		t.Fatalf("walled timer must be hidden: %+v", rows)
	}
	for _, m := range []domain.ID{one.ID, two.ID} {
		if _, _, err := f.svc.StartTimer(f.ctx, f.staff, m); err != nil {
			t.Fatalf("start up to the cap: %v", err)
		}
	}
	if _, _, err := f.svc.StartTimer(f.ctx, f.staff, three.ID); err == nil || !strings.Contains(err.Error(), "you have 2 timers") {
		t.Fatalf("past the cap must be refused: %v", err)
	}
	if _, body := a.page(f.staff, "/billing/ui/timers"); !strings.Contains(body, "2 of 2 used") {
		t.Fatalf("popout count:\n%s", body)
	}
}
