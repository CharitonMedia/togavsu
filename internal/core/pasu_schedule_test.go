package core

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestPasuScheduleNext(t *testing.T) {
	zone, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		set   pasuScheduleSet
		after string
		want  string
	}{
		{"later today", pasuScheduleSet{Every: "day", At: "07:30"}, "2027-01-04 07:29", "2027-01-04 07:30"},
		{"never the same minute twice", pasuScheduleSet{Every: "day", At: "07:30"}, "2027-01-04 07:30", "2027-01-05 07:30"},
		{"over a weekend", pasuScheduleSet{Every: "weekday", At: "07:30"}, "2027-01-08 09:00", "2027-01-11 07:30"},
		{"every Sunday", pasuScheduleSet{Every: "week", Weekday: 0, At: "18:00"}, "2027-01-04 09:00", "2027-01-10 18:00"},
		{"the last day of a short month", pasuScheduleSet{Every: "month", Day: 31, At: "08:00"}, "2027-01-31 08:00", "2027-02-28 08:00"},
		{"the last day of a year", pasuScheduleSet{Every: "month", Day: 31, At: "08:00"}, "2026-12-05 08:00", "2026-12-31 08:00"},
		{"by the clock when it changes", pasuScheduleSet{Every: "day", At: "07:30"}, "2027-03-13 08:00", "2027-03-14 07:30"},
	} {
		after, err := time.ParseInLocation("2006-01-02 15:04", c.after, zone)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.set.next(after)
		if err != nil || got.Format("2006-01-02 15:04") != c.want {
			t.Errorf("%s: %v, %v, want %s", c.name, got, err, c.want)
		}
	}
	for _, set := range []pasuScheduleSet{
		{Every: "day", At: "7:30 AM"}, {Every: "hour", At: "07:30"}, {Every: "week", Weekday: 7, At: "07:30"}, {Every: "month", At: "07:30"},
	} {
		if _, err := set.next(time.Now()); err == nil {
			t.Errorf("%+v was taken", set)
		}
	}
}

func TestPasuNothingToReport(t *testing.T) {
	for out, want := range map[string]bool{"Nothing to report": true, "**Nothing to report.**\n": true, "Nothing to report, but call Ann": false, "": false} {
		if got := pasuNothingToReport(pasuBotRunRecord{Quiet: true, Output: out}); got != want {
			t.Errorf("%q: %v", out, got)
		}
	}
	if pasuNothingToReport(pasuBotRunRecord{Output: "Nothing to report"}) {
		t.Error("a job that wasn't asked for it said nothing")
	}
}

// TestPGPasuRegularJobs holds that a regular job runs once each time it is due, as the person
// who set it up and with the same checks, tells them what came of it, and stops by itself when
// it can't go on.
func TestPGPasuRegularJobs(t *testing.T) {
	model := newChatModel(t)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model.Server))
	pasuChatFileModels(t, d, model.Server)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	const bots, schedules = "/api/v1/pasu/bots", "/api/v1/pasu/schedules"
	rows, err := d.app.pasuBotRows()
	if err != nil {
		t.Fatal(err)
	}
	// It is due when the minute tick comes by.
	tick := func(id string) {
		t.Helper()
		if _, err := rows.changeSchedule(t.Context(), domain.ID(id), func(s *pasuSchedule) error {
			s.NextAt = domain.UnixMicroUTC(time.Now().Add(-time.Minute))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d.app.runPasuSchedules(t.Context())
	}
	runs := func() []any {
		return d.staff.must(http.StatusOK, "GET", bots+"/runs", nil).json["runs"].([]any)
	}
	settled := func(state string) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
			if run := runs()[0].(map[string]any); run["state"] == state {
				d.app.runPasuSchedules(t.Context()) // the next minute
				return run
			}
		}
		t.Fatalf("the job never was %s: %v", state, runs()[0])
		return nil
	}
	bell := func() []string {
		var out []string
		for _, n := range items(t, d.staff.must(http.StatusOK, "GET", "/api/v1/notifications", nil)) {
			if n["kind"] == pasuScheduleNoticeKind {
				out = append(out, str(t, n, "title"))
			}
		}
		return out
	}
	one := func() map[string]any {
		t.Helper()
		return d.staff.must(http.StatusOK, "GET", schedules, nil).json["schedules"].([]any)[0].(map[string]any)
	}

	bot := d.staff.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Quill"}).json["bot"].(map[string]any)
	at := bots + "/" + str(t, bot, "id")
	job := map[string]any{"bot_id": bot["id"], "input": "What is due?", "sees_days": 7, "connection_id": "files-no", "connection_revision": 1, "model": "refresh-model", "every": "day", "at": "07:30"}

	// The firm allows it first, then whoever the bot belongs to.
	d.staff.must(http.StatusForbidden, "PATCH", at, map[string]any{"version": bot["version"], "background_grant": true})
	policy := d.admin.must(http.StatusOK, "GET", bots+"/runtime", nil).json["policy"].(map[string]any)
	policy["expected_version"], policy["allow_background"] = policy["version"], true
	delete(policy, "version")
	delete(policy, "updated_at")
	d.admin.must(http.StatusOK, "PUT", bots+"/policy", policy)
	d.staff.must(http.StatusForbidden, "POST", schedules, job)
	bot = d.staff.must(http.StatusOK, "PATCH", at, map[string]any{"version": bot["version"], "background_grant": true}).json

	// Tasks and dates name clients, so they go only where client files may.
	if got := d.staff.must(http.StatusConflict, "POST", schedules, job).body; !strings.Contains(got, "may not read client files") {
		t.Fatalf("the refusal: %s", got)
	}
	job["connection_id"] = "files-yes"
	program := d.token(map[string]any{"name": "Regular", "scopes": []string{"pasu_bots:read", "pasu_bots:write"}})
	program.must(http.StatusForbidden, "POST", schedules, job)
	program.must(http.StatusForbidden, "POST", at+"/runs", map[string]any{"input": "What is due?", "sees_days": 7, "connection_id": "files-yes", "connection_revision": 1, "model": "refresh-model"})
	id := str(t, d.staff.must(http.StatusCreated, "POST", schedules, job).json, "id")
	if others := d.admin.must(http.StatusOK, "GET", schedules, nil).json["schedules"].([]any); len(others) != 0 {
		t.Fatalf("somebody else sees it: %v", others)
	}
	d.admin.must(http.StatusNotFound, "POST", schedules+"/"+id+"/run", nil)
	d.admin.must(http.StatusNotFound, "DELETE", schedules+"/"+id, nil)

	// It sees the person's own work and not somebody else's.
	matter, _ := d.matter("Synthetic QUINCE matter", "", nil)
	// The firm's own date: in the evening the test computer's can already be tomorrow's.
	day := func(n int) string {
		return d.app.firmTime(t.Context(), time.Now()).AddDate(0, 0, n).Format(time.DateOnly)
	}
	for title, of := range map[string][]any{"File the PEACH answer": {d.staffID, 3}, "Late PLUM reply": {d.staffID, -3}, "Far FIG date": {d.staffID, 20}, "The LEMON of another": {d.attyID, 3}} {
		d.staff.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{"matter_id": matter, "title": title, "due_on": day(of[1].(int)), "responsible_user_id": of[0]})
	}
	d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/tasks", map[string]any{"title": "Order the CHERRY copies", "assignee_id": d.staffID, "due_on": day(2)})
	d.staff.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Meet about GRAPE", "kind": "other", "starts_at": time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339), "ends_at": time.Now().Add(49 * time.Hour).UTC().Format(time.RFC3339), "attendee_user_ids": []any{d.staffID}})
	d.staff.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "The KIWI trial", "kind": "other", "all_day": true, "starts_at": day(-2) + "T00:00:00Z", "ends_at": day(2) + "T00:00:00Z", "attendee_user_ids": []any{d.staffID}})
	model.answer("One answer is due.")
	tick(id)
	done := settled("complete")
	asked := model.last()
	if shown, _ := done["shown"].(string); !strings.Contains(shown, "File the PEACH answer") || !strings.Contains(asked, `"temperature":0`) {
		t.Errorf("the person can't check the answer: %q, %s", shown, asked)
	}
	for _, want := range []string{"(in 3 days) | File the PEACH answer | matter: Synthetic QUINCE matter", "(overdue by 3 days) | Late PLUM reply", "Order the CHERRY copies", "Meet about GRAPE", "going on now, up to and with "} {
		if !strings.Contains(asked, want) {
			t.Errorf("the bot wasn't shown %q: %s", want, asked)
		}
	}
	if strings.Contains(asked, "FIG") || strings.Contains(asked, "LEMON") {
		t.Errorf("the bot was shown too much: %s", asked)
	}
	if got := bell(); !slices.Equal(got, []string{"Quill finished a regular job"}) {
		t.Fatalf("the bell: %v", got)
	}
	d.app.runPasuSchedules(t.Context())
	if len(runs()) != 1 || len(bell()) != 1 {
		t.Fatalf("it ran or told twice: %d, %v", len(runs()), bell())
	}
	if next, err := time.Parse(time.RFC3339, str(t, one(), "next_at")); err != nil || !next.After(time.Now()) {
		t.Fatalf("the next time: %v, %v", one(), err)
	}

	// With a new key the connection has a new revision, and the regular job goes on with it.
	store, err := d.app.inferenceStore()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := store.Current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := aiConnection(registry, "files-yes")
	if err != nil {
		t.Fatal(err)
	}
	admin := domain.Principal{UserID: domain.ID(d.adminID), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	if _, err := d.app.saveAIConnection(t.Context(), admin, aiNew{id: "files-yes", name: "Files", replace: "files-yes", conn: registry.Connections[conn],
		list: inference.Listing{IDs: []string{"refresh-model"}, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	tick(id)
	settled("complete")
	if got := bell(); len(runs()) != 2 || len(got) != 2 {
		t.Fatalf("after a new key: %d jobs, %v, %v", len(runs()), got, one()["problem"])
	}

	// Asked to stay quiet, it does, and saves nothing either.
	job["version"], job["tell"] = 1, "needed"
	job["requested_action"], job["action_namespace"], job["action_path"] = "icm_write", "user", "outputs/due.md"
	d.staff.must(http.StatusOK, "PUT", schedules+"/"+id, job)
	d.staff.must(http.StatusConflict, "PUT", schedules+"/"+id, job)
	model.answer("Nothing to report.")
	tick(id)
	settled("complete")
	if len(runs()) != 3 || len(bell()) != 2 || !strings.Contains(model.last(), "answer with only these words") {
		t.Fatalf("with nothing to report: %d jobs, %v", len(runs()), bell())
	}

	// What it would save waits for a yes, and the next time waits with it.
	model.answer("Two answers are due.")
	tick(id)
	settled("awaiting_approval")
	if got := bell(); len(got) != 3 || !slices.Contains(got, "Quill needs your yes for a regular job") {
		t.Fatalf("the bell: %v", got)
	}
	tick(id)
	if why := one()["problem"]; len(runs()) != 4 || why != "It was skipped, because the last one isn't finished." {
		t.Fatalf("a job started over one that waits: %d, %v", len(runs()), why)
	}
	d.staff.must(http.StatusOK, "POST", bots+"/runs/"+str(t, runs()[0].(map[string]any), "id")+"/approve", map[string]any{"decision": "approve"})

	// What can't run says so, and stops after a few times in a row.
	d.staff.must(http.StatusOK, "PATCH", at, map[string]any{"version": bot["version"], "enabled": false})
	for range domain.PasuScheduleFails {
		tick(id)
	}
	if got := bell(); len(got) != 6 || !slices.Contains(got, "Quill couldn't do a regular job a few times in a row, so it stopped") {
		t.Fatalf("the bell: %v", got)
	}
	if got := one(); got["paused"] != true || got["next_at"] != nil || got["problem"] == nil {
		t.Fatalf("after it failed: %v", got)
	}
	tick(id)
	if len(runs()) != 4 || len(bell()) != 6 {
		t.Fatal("it went on after it stopped")
	}
	d.staff.must(http.StatusOK, "DELETE", schedules+"/"+id, nil)
	d.app.runPasuSchedules(t.Context())
	if left := d.staff.must(http.StatusOK, "GET", schedules, nil).json["schedules"].([]any); len(left) != 0 {
		t.Fatalf("still there: %v", left)
	}

	// What a firm bot wrote from a person's calendar stays with that person, and so does the yes.
	firm := d.admin.must(http.StatusCreated, "POST", bots, map[string]any{"name": "Ledger", "kind": "firm", "published": true,
		"allowed_tools": []string{"icm.read", "icm.write", "task.read"}, "allowed_scopes": []string{"user", "matter"}}).json["bot"].(map[string]any)
	model.answer("Meet about GRAPE on Thursday.")
	d.staff.must(http.StatusCreated, "POST", bots+"/"+str(t, firm, "id")+"/runs", map[string]any{"input": "What is on?", "sees_days": 7, "connection_id": "files-yes", "connection_revision": 2, "model": "refresh-model",
		"requested_action": "icm_write", "action_namespace": "user", "action_path": "outputs/week.md"})
	mine := settled("awaiting_approval")
	if mine["output"] != "Meet about GRAPE on Thursday." {
		t.Fatalf("the person's own view: %v", mine)
	}
	for _, other := range []*client{d.admin, program} {
		if got := other.must(http.StatusOK, "GET", bots+"/runs", nil).body; strings.Contains(got, "GRAPE") || !strings.Contains(got, str(t, mine, "id")) {
			t.Fatalf("somebody else's view: %s", got)
		}
		other.must(http.StatusForbidden, "POST", bots+"/runs/"+str(t, mine, "id")+"/approve", map[string]any{"decision": "approve"})
	}
}
