package msgraph_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph/msgraphfake"
)

// PRD 6.3: the Test button reads one event, writes one and deletes it.
func TestConnectionReadsWritesAndDeletes(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)

	res, err := c.TestConnection(ctx, jordan, cal)
	if err != nil || res.ReadEvents != 0 || !strings.Contains(res.Message, "no events to read yet") {
		t.Fatalf("%+v %v", res, err)
	}
	f.OutsideCreate(jordan, cal, msgraphfake.Event{Subject: "Call", Start: f.Now().Add(time.Hour), End: f.Now().Add(2 * time.Hour)})
	res, err = c.TestConnection(ctx, jordan, cal)
	if err != nil || res.ReadEvents != 1 || res.Message != "Connected. Togavsu read an event, then wrote and deleted a test event." {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(f.Events(jordan, cal)); n != 1 {
		t.Fatalf("test event left behind: %d events", n)
	}
	var methods []string
	for _, r := range f.Requests() {
		if r.Host == msgraphfake.GraphHost {
			methods = append(methods, r.Method)
		}
	}
	if strings.Join(methods, ",") != "GET,POST,DELETE,GET,POST,DELETE" {
		t.Fatalf("calls %v", methods)
	}
}

func TestConnectionFailuresSayWhichStep(t *testing.T) {
	f := msgraphfake.New(t)
	c := newClient(t, f)
	ctx := context.Background()
	cal := f.DefaultCalendar(jordan)

	f.SetConsented(false)
	_, err := c.TestConnection(ctx, jordan, cal)
	if !errors.Is(err, msgraph.ErrPermission) || !strings.HasPrefix(err.Error(), "Togavsu couldn't read this calendar.") {
		t.Fatalf("read: %v", err)
	}
	f.SetConsented(true)

	f.Fail(msgraphfake.Fault{Method: "POST", PathContains: "/events", Status: 403, Code: "ErrorAccessDenied", Message: "Access is denied. Check credentials and try again.", Times: 1})
	_, err = c.TestConnection(ctx, jordan, cal)
	if !errors.Is(err, msgraph.ErrPermission) || !strings.HasPrefix(err.Error(), "Togavsu could read this calendar but couldn't write to it.") {
		t.Fatalf("write: %v", err)
	}

	f.Fail(msgraphfake.Fault{Method: "DELETE", Status: 500, Code: "generalException", Message: "General exception while processing.", Times: 1})
	_, err = c.TestConnection(ctx, jordan, cal)
	if err == nil || !strings.Contains(err.Error(), `Delete "Togavsu connection test" in Outlook.`) {
		t.Fatalf("delete: %v", err)
	}

	if _, err := c.TestConnection(ctx, "avery.sample@outlook.com", "cal"); !errors.Is(err, msgraph.ErrPersonalAccount) {
		t.Fatalf("personal: %v", err)
	}
}
