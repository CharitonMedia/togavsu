package google

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Why a change's history shows no email (PRD 6.5, CAL-05). Each is worded to follow
// "no email is shown because". Google's Events resource names no editor, so the email
// can come only from the Google Workspace audit log, read through the Admin SDK Reports
// API with the optional ReportsScope.
const (
	WhyNoWorkspace  = "Google names who made a change only on a Google Workspace connection with an admin email for domain-wide delegation, and this connection has none"
	WhyNoScope      = "the Google Workspace admin hasn't given Togavsu the optional audit log scope, which Google needs before it names who made a change"
	WhyNotAdmin     = "the admin email on this Google connection can't read the Google Workspace audit log"
	WhyNoActivity   = "the Google Workspace audit log has no record of who made this change yet"
	WhyLookupFailed = "the Google Workspace audit log couldn't be read just now"
)

const (
	// auditSlackSeconds is how far apart the audit log's time for a change and the
	// event's updated time may be and still count as the same change.
	auditSlackSeconds = 2 * 60
	// auditApplication is the Reports API's name for Google Calendar's audit log.
	auditApplication = "calendar"
	// eventIDParameter is the calendar audit log's parameter naming the event.
	eventIDParameter = "event_id"
)

// Editor is who made a change in Google Calendar. Email is empty when Google doesn't say;
// Why then says why in plain words.
type Editor struct {
	Email string
	Why   string
}

// EditorQuery is one change to look up: the event's id and the updated time Google gave
// for the change (Event.UpdatedTime).
type EditorQuery struct {
	EventID string
	Changed time.Time
}

// EditorLookup names who made changes in Google Calendar from the Google Workspace audit
// log (Admin SDK Reports API, calendar activity). It is separate from Sync and never
// fails: when the audit log can't answer, each Editor says why, and calendar sync goes on
// as before. It keeps nothing between calls, so a scope the admin grants later counts on
// the next call. It is safe for concurrent use.
type EditorLookup struct {
	c *Client // signed in as the Workspace admin with ReportsScope; nil with no admin
}

// Editors returns a lookup that reads the audit log as admin, the Workspace admin email
// set for domain-wide delegation. With no admin email (a personal Gmail connection, or
// calendars shared with the service account) every lookup answers WhyNoWorkspace without
// calling Google. The lookup signs in with ReportsScope only, in its own token, so a
// connection that wasn't given that scope keeps syncing with the calendar scope.
func (c *Client) Editors(admin string) *EditorLookup {
	admin = strings.TrimSpace(admin)
	if admin == "" {
		return &EditorLookup{}
	}
	a := *c
	a.subject, a.scope, a.base = admin, ReportsScope, c.reports
	return &EditorLookup{c: &a}
}

// Find looks up each change and returns one Editor per query in the same order. Once
// Google refuses the audit log, the rest of this call's changes answer at once without
// asking again; the next call asks again. It runs only as long as ctx allows and adds no
// time limit of its own.
func (l *EditorLookup) Find(ctx context.Context, qs []EditorQuery) []Editor {
	out := make([]Editor, len(qs))
	var denied string
	for i, q := range qs {
		switch {
		case l.c == nil:
			out[i] = Editor{Why: WhyNoWorkspace}
		case denied != "":
			out[i] = Editor{Why: denied}
		default:
			out[i], denied = l.one(ctx, q)
		}
	}
	return out
}

// one looks up a single change. It returns the reason too when Google refused the audit
// log itself, so asking again in the same call won't help.
func (l *EditorLookup) one(ctx context.Context, q EditorQuery) (Editor, string) {
	email, err := l.c.auditEditor(ctx, q)
	if err != nil {
		why, deny := whyNoEditor(err)
		if deny {
			return Editor{Why: why}, why
		}
		return Editor{Why: why}, ""
	}
	if email == "" {
		return Editor{Why: WhyNoActivity}, ""
	}
	return Editor{Email: email}, ""
}

// whyNoEditor turns a failed audit log read into its reason, and says whether Google
// refused the audit log itself, so asking again in the same lookup won't help.
func whyNoEditor(err error) (string, bool) {
	e, ok := err.(*Error)
	if !ok {
		return WhyLookupFailed, false
	}
	switch e.Kind {
	case KindDelegation:
		if e.Reason == "unauthorized_client" {
			// Delegation works for the calendar scope but not for this one.
			return WhyNoScope, true
		}
		return WhyNotAdmin, true
	case KindScope:
		return WhyNoScope, true
	case KindAuth, KindForbidden:
		return WhyNotAdmin, true
	}
	return WhyLookupFailed, false
}

// activityList is the Reports API's activities.list answer, as far as the lookup needs it.
type activityList struct {
	Items []struct {
		ID struct {
			Time string `json:"time"`
		} `json:"id"`
		Actor struct {
			Email string `json:"email"`
		} `json:"actor"`
		Events []auditEvent `json:"events"`
	} `json:"items"`
	NextPageToken string `json:"nextPageToken"`
}

// auditEvent is one event inside an audit log activity, such as change_event_start_time.
type auditEvent struct {
	Name       string `json:"name"`
	Parameters []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"parameters"`
}

// auditEditor reads the calendar audit log for the event around the change time and
// returns the email of the person whose recorded change is closest to it, or "" when
// none is recorded.
func (c *Client) auditEditor(ctx context.Context, q EditorQuery) (string, error) {
	at := q.Changed.Unix()
	query := url.Values{
		"filters":   {eventIDParameter + "==" + q.EventID},
		"startTime": {time.Unix(at-auditSlackSeconds, unset).UTC().Format(time.RFC3339)},
		"endTime":   {time.Unix(at+auditSlackSeconds, unset).UTC().Format(time.RFC3339)},
	}
	path := "/activity/users/all/applications/" + auditApplication
	var best string
	var bestGap time.Duration
	for {
		var page activityList
		if _, err := c.call(ctx, "activities.list", http.MethodGet, path, query, nil, nil, &page); err != nil {
			return "", err
		}
		for _, item := range page.Items {
			when, err := time.Parse(time.RFC3339Nano, item.ID.Time)
			if err != nil || item.Actor.Email == "" || !namesEvent(item.Events, q.EventID) {
				continue
			}
			gap := when.Sub(q.Changed).Abs()
			if gap.Seconds() > auditSlackSeconds {
				continue
			}
			if best == "" || gap < bestGap {
				best, bestGap = item.Actor.Email, gap
			}
		}
		if page.NextPageToken == "" {
			return best, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// namesEvent reports whether one of an activity's events names eventID.
func namesEvent(events []auditEvent, eventID string) bool {
	for _, ev := range events {
		for _, p := range ev.Parameters {
			if p.Name == eventIDParameter && p.Value == eventID {
				return true
			}
		}
	}
	return false
}
