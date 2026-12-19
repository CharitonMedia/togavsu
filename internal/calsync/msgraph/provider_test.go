package msgraph_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

func newProvider(t *testing.T, f *msgraphfake.Server) calsync.Provider {
	t.Helper()
	a := calsync.Account{Provider: calsync.ProviderMicrosoft, Settings: calsync.AccountSettings{TenantID: msgraphfake.TenantID, ClientID: msgraphfake.ClientID}}
	p, err := msgraph.Connector(msgraph.Options{HTTPClient: f.Client(), Now: f.Now})(context.Background(), a, msgraphfake.ClientSecret)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// CAL-08 (PRD 6.3): the adapter says whose calendar one is from the owner Graph lists,
// so a user who isn't an admin can link another calendar of their own.
func TestProviderCalendarOwner(t *testing.T) {
	f := msgraphfake.New(t)
	other := f.AddCalendar(jordan, "Court dates")
	r, ok := newProvider(t, f).(calsync.OwnerReader)
	if !ok {
		t.Fatal("the Microsoft provider doesn't read calendar owners")
	}
	ctx := context.Background()
	for _, linked := range []string{jordan, jordan + "/" + other} {
		got, err := r.CalendarOwner(ctx, linked)
		if err != nil || got != jordan {
			t.Fatalf("%s: owner %q, %v", linked, got, err)
		}
	}
	if _, err := r.CalendarOwner(ctx, jordan+"/no-such-calendar"); !errors.Is(err, calsync.ErrNotFound) {
		t.Fatalf("missing calendar: %v", err)
	}
}

// CAL-05 (PRD 6.5): Graph's event names no last editor, so a change read from Outlook
// carries no email for the history line, even when the event has an organizer.
func TestProviderChangeNamesNoEditor(t *testing.T) {
	f := msgraphfake.New(t)
	cal := f.DefaultCalendar(jordan)
	f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Organizer: riley, Start: f.Now().Add(time.Hour), End: f.Now().Add(2 * time.Hour)})
	p := newProvider(t, f)
	ch, err := p.ListChanges(context.Background(), jordan, "", calsync.Window{From: f.Now().Add(-time.Hour), To: f.Now().Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Events) != 1 || ch.Events[0].Title != "Call" {
		t.Fatalf("changes %+v", ch.Events)
	}
	if ch.Events[0].ChangedBy != "" {
		t.Fatalf("ChangedBy %q, want none", ch.Events[0].ChangedBy)
	}
}
