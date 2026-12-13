package google_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
)

// workspace turns on domain-wide delegation with Jordan as the Workspace admin. audit
// lists the optional audit log scope for the service account too.
func workspace(e *env, audit bool) {
	e.fake.AllowDelegation(saEmail)
	if audit {
		e.fake.AllowAuditScope(saEmail)
	}
	e.fake.MakeAdmin(jordan)
}

// movedByRiley is an event Jordan made an hour before Riley moved it in Google. It returns
// the query for Riley's change, from the event as the client reads it.
func movedByRiley(t *testing.T, e *env) google.EditorQuery {
	t.Helper()
	made, err := e.fake.PutEvent(firmCal, fakeTimed("Motion hearing", start, 60), jordan)
	if err != nil {
		t.Fatal(err)
	}
	e.fake.Advance(time.Hour)
	if _, err := e.fake.EditEvent(firmCal, made.ID, riley, func(ev *googlefake.Event) {
		ev.Start.DateTime = start.Add(24 * time.Hour).Format(time.RFC3339)
		ev.End.DateTime = start.Add(25 * time.Hour).Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := e.c.GetEvent(ctx, firmCal, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := got.UpdatedTime()
	if err != nil {
		t.Fatal(err)
	}
	if got.ChangedBy() != "" || got.Creator.Email != jordan {
		t.Fatalf("the Events resource named an editor: %q creator %v", got.ChangedBy(), got.Creator)
	}
	return google.EditorQuery{EventID: got.ID, Changed: changed}
}

// CAL-05: on a Workspace connection with the audit log scope, the lookup names the person
// who made the change in Google, not the creator, and signs in for it with the audit log
// scope only, as the Workspace admin.
func TestEditorFoundInAuditLog(t *testing.T) {
	e := newEnv(t)
	workspace(e, true)
	q := movedByRiley(t, e)
	other, err := e.fake.PutEvent(firmCal, fakeTimed("Deposition", start, 60), jordan)
	if err != nil {
		t.Fatal(err)
	}
	got := e.c.Editors(jordan).Find(ctx, []google.EditorQuery{q, {EventID: other.ID, Changed: e.fake.Now()}})
	if got[0] != (google.Editor{Email: riley}) || got[1] != (google.Editor{Email: jordan}) {
		t.Fatalf("editors %+v", got)
	}
	filters := map[string]bool{}
	for _, r := range e.fake.Requests() {
		if r.Op != "activities.list" {
			continue
		}
		if r.Principal != jordan || r.Path != "/admin/reports/v1/activity/users/all/applications/calendar" ||
			r.Query.Get("startTime") == "" || r.Query.Get("endTime") == "" {
			t.Fatalf("audit request %+v", r)
		}
		filters[r.Query.Get("filters")] = true
	}
	if len(filters) != 2 || !filters["event_id=="+q.EventID] || !filters["event_id=="+other.ID] {
		t.Fatalf("audit filters %v", filters)
	}
	var auditClaims int
	for _, cl := range e.fake.Claims() {
		if cl["scope"] == google.ReportsScope {
			auditClaims++
			if cl["sub"] != jordan {
				t.Fatalf("audit sign-in acted for %v", cl["sub"])
			}
		}
	}
	if auditClaims != 1 {
		t.Fatalf("audit sign-ins = %d", auditClaims)
	}
}

// CAL-05: the change isn't in the audit log (Google hasn't written it yet): no email, and
// the reason says so.
func TestEditorNoActivity(t *testing.T) {
	e := newEnv(t)
	workspace(e, true)
	q := movedByRiley(t, e)
	e.fake.ForgetActivity()
	got := e.c.Editors(jordan).Find(ctx, []google.EditorQuery{q})
	if got[0] != (google.Editor{Why: google.WhyNoActivity}) {
		t.Fatalf("editor %+v", got[0])
	}
	// A record far from the change time isn't taken for it: Jordan's own create an hour
	// earlier never stands in for Riley's move.
	e2 := newEnv(t)
	workspace(e2, true)
	q2 := movedByRiley(t, e2)
	q2.Changed = q2.Changed.Add(30 * time.Minute)
	if got := e2.c.Editors(jordan).Find(ctx, []google.EditorQuery{q2}); got[0].Email != "" || got[0].Why != google.WhyNoActivity {
		t.Fatalf("editor %+v", got[0])
	}
}

// CAL-05: the Workspace admin hasn't listed the audit log scope. Google refuses the
// sign-in for it; the lookup says why and asks no more for the rest of that call, the
// next call asks once again, and calendar sync keeps working with the calendar scope.
func TestEditorScopeNotGranted(t *testing.T) {
	e := newEnv(t)
	workspace(e, false)
	q := movedByRiley(t, e)
	cal := e.c.As(jordan)
	if _, err := cal.ListEvents(ctx, jordan, google.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	l := e.c.Editors(jordan)
	got := l.Find(ctx, []google.EditorQuery{q, q})
	if got[0] != (google.Editor{Why: google.WhyNoScope}) || got[1] != got[0] {
		t.Fatalf("editors %+v", got)
	}
	tokens := e.fake.Count("token")
	if again := l.Find(ctx, []google.EditorQuery{q, q}); again[0].Why != google.WhyNoScope || again[1] != again[0] || e.fake.Count("token") != tokens+1 {
		t.Fatalf("the next call: %+v, token requests %d then %d", again, tokens, e.fake.Count("token"))
	}
	if e.fake.Count("activities.list") != 0 {
		t.Fatal("read the audit log without its scope")
	}
	if _, err := cal.ListEvents(ctx, jordan, google.ListOptions{}); err != nil {
		t.Fatalf("calendar sync stopped: %v", err)
	}
	if _, err := e.c.Sync(ctx, firmCal, google.SyncRequest{}); err != nil {
		t.Fatalf("calendar sync stopped: %v", err)
	}
}

// The admin email can't read the audit log (not a Workspace admin): Google answers 401,
// and the lookup says the admin email can't read it.
func TestEditorAdminCannotReadAuditLog(t *testing.T) {
	e := newEnv(t)
	e.fake.AllowDelegation(saEmail)
	e.fake.AllowAuditScope(saEmail)
	q := movedByRiley(t, e)
	if got := e.c.Editors(riley).Find(ctx, []google.EditorQuery{q}); got[0] != (google.Editor{Why: google.WhyNotAdmin}) {
		t.Fatalf("editor %+v", got[0])
	}
}

// A personal Gmail connection, or calendars shared with the service account, has no
// admin email: the lookup answers without calling Google.
func TestEditorWithoutWorkspace(t *testing.T) {
	e := newEnv(t)
	q := movedByRiley(t, e)
	calls := len(e.fake.Requests())
	got := e.c.Editors(" ").Find(ctx, []google.EditorQuery{q})
	if got[0] != (google.Editor{Why: google.WhyNoWorkspace}) || len(e.fake.Requests()) != calls {
		t.Fatalf("editor %+v, requests %d then %d", got[0], calls, len(e.fake.Requests()))
	}
}

// An audit log error or a dropped connection gives no email and a plain reason, never an
// error, and the next lookup asks again and finds the person.
func TestEditorAPIError(t *testing.T) {
	e := newEnv(t)
	workspace(e, true)
	q := movedByRiley(t, e)
	l := e.c.Editors(jordan)
	e.fake.Fail("activities.list", http.StatusServiceUnavailable, "backendError", "Backend Error")
	if got := l.Find(ctx, []google.EditorQuery{q}); got[0] != (google.Editor{Why: google.WhyLookupFailed}) {
		t.Fatalf("editor %+v", got[0])
	}
	e.fake.FailNetwork("activities.list")
	if got := l.Find(ctx, []google.EditorQuery{q}); got[0] != (google.Editor{Why: google.WhyLookupFailed}) {
		t.Fatalf("editor %+v", got[0])
	}
	if got := l.Find(ctx, []google.EditorQuery{q}); got[0] != (google.Editor{Email: riley}) {
		t.Fatalf("editor after the failures %+v", got[0])
	}
}
