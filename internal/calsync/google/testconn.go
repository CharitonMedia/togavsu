package google

import (
	"context"
	"time"
)

// TestTitle is the title of the event the connection test writes and deletes.
const TestTitle = "Togavsu connection test"

// testEventSeconds is how long the test event is; it is deleted right away.
const testEventSeconds = 15 * 60

// TestResult is what the Test button shows. Message is always set, in plain words.
type TestResult struct {
	Read    bool // read one event from the calendar
	Wrote   bool // wrote the test event
	Deleted bool // deleted the test event again
	Message string
}

// TestConnection reads one event, writes one test event and deletes it (PRD 6.3). It
// never reports what the event it read holds. When the test event can't be deleted, the
// message says so, so the admin can remove it by hand.
func (c *Client) TestConnection(ctx context.Context, calendarID string) (TestResult, error) {
	var r TestResult
	if _, err := c.ListEvents(ctx, calendarID, ListOptions{MaxResults: testReadCount}); err != nil {
		r.Message = "Togavsu couldn't read this calendar. " + plain(err)
		return r, err
	}
	r.Read = true
	start := c.now().UTC()
	ev := Event{Summary: TestTitle, Transparency: "transparent", Start: At(start), End: At(time.Unix(start.Unix()+testEventSeconds, 0).UTC()),
		ExtendedProperties: &ExtendedProperties{Private: map[string]string{testProperty: "true"}}}
	id, err := randomToken()
	if err != nil {
		r.Message = "Togavsu couldn't make a test event id. Try the test again."
		return r, err
	}
	ev.ID = id
	if _, err := c.InsertEvent(ctx, calendarID, ev); err != nil {
		r.Message = "Togavsu read this calendar but couldn't write to it. " + plain(err)
		if e, ok := err.(*Error); ok && e.Kind == KindNetwork {
			// The answer may be lost after Google stored the event; the id is ours, so remove it.
			if derr := c.DeleteEvent(ctx, calendarID, id); derr != nil {
				r.Message += " If a \"" + TestTitle + "\" event shows on the calendar, delete it by hand."
			}
		}
		return r, err
	}
	r.Wrote = true
	if err := c.DeleteEvent(ctx, calendarID, id); err != nil {
		r.Message = "Togavsu wrote a test event but couldn't delete it. Delete \"" + TestTitle + "\" from the calendar by hand. " + plain(err)
		return r, err
	}
	r.Deleted = true
	r.Message = "Togavsu read this calendar, wrote a test event and deleted it. The connection works."
	return r, nil
}

const (
	unset         = iota // a count the caller leaves at zero
	testReadCount        // the connection test reads one event
)

func plain(err error) string {
	if e, ok := err.(*Error); ok {
		return e.Error()
	}
	return "Try the test again."
}
