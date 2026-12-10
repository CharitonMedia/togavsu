package msgraph

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// TestEventSubject names the event TestConnection writes and deletes.
const TestEventSubject = "Togavsu connection test"

// TestResult is what the Test button shows.
type TestResult struct {
	// ReadEvents is how many events the read returned: 0 or 1.
	ReadEvents int
	// Message says in plain words what happened.
	Message string
}

// TestConnection reads one event, then writes one test event and deletes it
// (PRD 6.3). On failure the error says which step failed and what to do.
func (c *Client) TestConnection(ctx context.Context, userID, calendarID string) (TestResult, error) {
	p, err := calendarPath(userID, calendarID)
	if err != nil {
		return TestResult{}, err
	}
	var page struct {
		Value []eventRead `json:"value"`
	}
	q := url.Values{"$top": {"1"}, "$select": {"id,subject"}}
	if _, err := c.do(ctx, http.MethodGet, p+"/events?"+q.Encode(), readHeader(), nil, &page); err != nil {
		return TestResult{}, step(err, "Togavsu couldn't read this calendar.")
	}
	res := TestResult{ReadEvents: len(page.Value)}
	start := c.now().UTC().Truncate(time.Hour).Add(time.Hour)
	created, err := c.CreateEvent(ctx, userID, calendarID, EventInput{
		Subject: TestEventSubject,
		Notes:   "Togavsu wrote this event to test the connection and deletes it right away.",
		Start:   start,
		End:     start.Add(15 * time.Minute),
		ShowAs:  "free",
	})
	if err != nil {
		return res, step(err, "Togavsu could read this calendar but couldn't write to it.")
	}
	if err := c.DeleteEvent(ctx, userID, calendarID, created.ID); err != nil {
		return res, step(err, fmt.Sprintf("Togavsu wrote a test event but couldn't delete it. Delete %q in Outlook.", TestEventSubject))
	}
	if res.ReadEvents == 0 {
		res.Message = "Connected. The calendar has no events to read yet, and Togavsu wrote and deleted a test event."
	} else {
		res.Message = "Connected. Togavsu read an event, then wrote and deleted a test event."
	}
	return res, nil
}

// step puts what was being tried in front of the error's plain words.
func step(err error, what string) error {
	if e, ok := err.(*Error); ok {
		cp := *e
		cp.Plain = what + " " + e.Plain
		return &cp
	}
	return err
}
