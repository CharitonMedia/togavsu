package google_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/google/googlefake"
)

// CAL-05 on the adapter: a change list marks each change made in Google for the
// engine's lookup only on a connection with a delegated Workspace admin, and
// FindEditors names the person from the audit log or says why it can't. On any other
// connection the change already says why, and nothing asks the audit log. The change
// list itself is the same whatever the audit log answers.
func TestProviderEditorLookup(t *testing.T) {
	cases := []struct {
		name  string
		admin string
		setup func(e *env)
		want  calsync.Editor
		asks  bool
	}{
		{name: "email found", admin: jordan, setup: func(e *env) { workspace(e, true) }, want: calsync.Editor{Email: riley}, asks: true},
		{name: "no Workspace", want: calsync.Editor{Why: google.WhyNoWorkspace}},
		{name: "scope not granted", admin: jordan, setup: func(e *env) { workspace(e, false) }, want: calsync.Editor{Why: google.WhyNoScope}},
		{name: "audit log error", admin: jordan, setup: func(e *env) {
			workspace(e, true)
			e.fake.Fail("activities.list", http.StatusInternalServerError, "backendError", "Backend Error")
		}, want: calsync.Editor{Why: google.WhyLookupFailed}, asks: true},
	}
	var lists []string
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			if c.setup != nil {
				c.setup(e)
			}
			connect := google.Connector(google.Options{HTTP: e.fake.Client(), BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(),
				ReportsURL: e.fake.ReportsURL(), Now: e.fake.Now})
			p, err := connect(ctx, calsync.Account{Provider: calsync.ProviderGoogle, DelegatedAdmin: c.admin}, string(e.key))
			if err != nil {
				t.Fatal(err)
			}
			win := calsync.Window{From: start.AddDate(0, 0, -1), To: start.AddDate(0, 0, 30)}
			first, err := p.ListChanges(ctx, firmCal, "", win)
			if err != nil {
				t.Fatal(err)
			}
			q := movedByRiley(t, e)
			ch, err := p.ListChanges(ctx, firmCal, first.NextToken, win)
			if err != nil {
				t.Fatal(err)
			}
			if len(ch.Events) != 1 || ch.Events[0].ID != q.EventID || !ch.Events[0].Updated.Equal(q.Changed) {
				t.Fatalf("changes %+v", ch.Events)
			}
			r := ch.Events[0]
			if r.ChangedBy != "" {
				t.Fatalf("the change list named %q", r.ChangedBy)
			}
			if c.admin == "" {
				if r.FindEditor || r.ChangedByWhy != google.WhyNoWorkspace {
					t.Fatalf("change %+v", r)
				}
			} else if !r.FindEditor || r.ChangedByWhy != "" {
				t.Fatalf("change %+v", r)
			}
			if e.fake.Count("activities.list") != 0 {
				t.Fatal("the change list read the audit log")
			}
			got := p.(calsync.EditorFinder).FindEditors(ctx, firmCal, []calsync.EditorChange{{EventID: r.ID, Changed: r.Updated}})
			if len(got) != 1 || got[0] != c.want {
				t.Fatalf("editor %+v, want %+v", got, c.want)
			}
			if asked := e.fake.Count("activities.list") > 0; asked != c.asks {
				t.Fatalf("read the audit log %v, want %v", asked, c.asks)
			}
			r.FindEditor, r.ChangedByWhy, r.ID, r.ETag = false, "", "", ""
			lists = append(lists, fmt.Sprintf("%+v", r))
		})
	}
	for _, l := range lists {
		if l != lists[0] {
			t.Fatalf("the change list depends on the audit log:\n%s\n%s", lists[0], l)
		}
	}
}

// connectAs signs in to the fake through the engine's connector, with admin as the
// delegated Workspace admin (empty for none).
func connectAs(t *testing.T, e *env, admin string) calsync.Provider {
	t.Helper()
	connect := google.Connector(google.Options{HTTP: e.fake.Client(), BaseURL: e.fake.BaseURL(), TokenURL: e.fake.TokenURL(),
		ReportsURL: e.fake.ReportsURL(), Now: e.fake.Now})
	p, err := connect(ctx, calsync.Account{Provider: calsync.ProviderGoogle, DelegatedAdmin: admin}, string(e.key))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// PRD 6.5: an event made in Google that moves past the window's end still reaches the
// engine on the next incremental read, so an event it brought in follows the move.
func TestProviderPassesMovesPastTheWindow(t *testing.T) {
	e := newEnv(t)
	p := connectAs(t, e, "")
	made, err := e.fake.PutEvent(firmCal, fakeTimed("Bar association lunch", start.Add(48*time.Hour), 60), jordan)
	if err != nil {
		t.Fatal(err)
	}
	win := calsync.Window{From: start.AddDate(0, 0, -1), To: start.AddDate(0, 0, 30)}
	first, err := p.ListChanges(ctx, firmCal, "", win)
	if err != nil || len(first.Events) != 1 || first.Events[0].TogavsuID != "" {
		t.Fatalf("full read %+v %v", first.Events, err)
	}
	far := start.AddDate(0, 0, 60)
	if _, err := e.fake.EditEvent(firmCal, made.ID, riley, func(ev *googlefake.Event) {
		ev.Start.DateTime, ev.End.DateTime = far.Format(time.RFC3339), far.Add(time.Hour).Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	ch, err := p.ListChanges(ctx, firmCal, first.NextToken, win)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Full || len(ch.Events) != 1 || ch.Events[0].ID != made.ID || !ch.Events[0].Start.Equal(far) {
		t.Fatalf("changes %+v", ch)
	}
}

// CAL-05: a refusal of the audit log holds for the rest of one lookup only. Once the
// Workspace admin grants the audit log scope, the next lookup names the person, with
// no restart.
func TestProviderEditorLookupAsksAgainAfterARefusal(t *testing.T) {
	e := newEnv(t)
	workspace(e, false)
	p := connectAs(t, e, jordan)
	q := movedByRiley(t, e)
	finder := p.(calsync.EditorFinder)
	change := calsync.EditorChange{EventID: q.EventID, Changed: q.Changed}
	got := finder.FindEditors(ctx, firmCal, []calsync.EditorChange{change, change})
	if len(got) != 2 || got[0].Why != google.WhyNoScope || got[1].Why != google.WhyNoScope {
		t.Fatalf("refused lookup %+v", got)
	}
	e.fake.AllowAuditScope(saEmail)
	got = finder.FindEditors(ctx, firmCal, []calsync.EditorChange{change})
	if len(got) != 1 || got[0].Email != riley {
		t.Fatalf("after the scope was granted %+v", got)
	}
}

func TestProviderRestoresVisibilityWhenReplacingBusyCopy(t *testing.T) {
	e := newEnv(t)
	p := connectAs(t, e, "")
	pay := calsync.Payload{Title: "Busy", Busy: true, Start: start, End: start.Add(time.Hour)}
	busy, err := p.Insert(ctx, firmCal, pay)
	if err != nil {
		t.Fatal(err)
	}
	pay.Title, pay.Busy, pay.RestoreVisibility = "Matter hearing", false, true
	if _, err := p.Patch(ctx, firmCal, busy.ID, pay); err != nil {
		t.Fatal(err)
	}
	if event, _ := e.fake.Event(firmCal, busy.ID); event.Visibility != "default" || event.Summary != pay.Title {
		t.Fatalf("updated Busy copy: %+v", event)
	}
}

func TestProviderRestoresDeletedBusyCopyWithDefaultVisibility(t *testing.T) {
	e := newEnv(t)
	p := connectAs(t, e, "")
	pay := calsync.Payload{Title: "Busy", Busy: true, TogavsuID: "hearing", Start: start, End: start.Add(time.Hour)}
	busy, err := p.Insert(ctx, firmCal, pay)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.fake.RemoveEvent(firmCal, busy.ID); err != nil {
		t.Fatal(err)
	}
	pay.Title, pay.Busy, pay.RestoreVisibility = "Matter hearing", false, true
	restored, err := p.Insert(ctx, firmCal, pay)
	if err != nil || restored.ID != busy.ID {
		t.Fatalf("restored event: %+v %v", restored, err)
	}
	if event, _ := e.fake.Event(firmCal, busy.ID); event.Visibility != "default" || event.Summary != pay.Title {
		t.Fatalf("restored Busy copy: %+v", event)
	}
}
