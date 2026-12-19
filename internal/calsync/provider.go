package calsync

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Provider names stored in calendar_accounts.provider.
const (
	ProviderGoogle    = "google"
	ProviderMicrosoft = "microsoft"
)

// ProviderLabel is the plain name of a provider's calendar, as history entries and
// pages say it.
func ProviderLabel(provider string) string {
	switch provider {
	case ProviderGoogle:
		return "Google Calendar"
	case ProviderMicrosoft:
		return "Outlook"
	}
	return provider
}

// Errors a Provider returns.
var (
	// ErrSyncTokenExpired means the sync token or delta link is no longer accepted
	// (Google 410 Gone, Graph syncStateNotFound). The engine starts a full sync with an
	// empty token.
	ErrSyncTokenExpired = errors.New("calsync: sync token expired, resync")
	// ErrNotFound means the event or calendar doesn't exist (404 or 410).
	ErrNotFound = errors.New("calsync: not found")
	// ErrPrecondition means the event changed since the supplied ETag.
	ErrPrecondition = errors.New("calsync: event version changed")
)

// Window bounds a full list and the instances a recurring series is expanded into
// (calendar.sync_window_days ahead and calendar.sync_window_back_days back).
type Window struct {
	From time.Time
	To   time.Time
}

// Contains reports whether an event from start to end overlaps the window.
func (w Window) Contains(start, end time.Time) bool {
	if end.Before(start) {
		end = start
	}
	return start.Before(w.To) && (end.After(w.From) || start.Equal(w.From))
}

// Payload is what Togavsu writes to an outside calendar for one event, already cut to
// calendar.sync_detail (PRD 6.4). TogavsuID goes in Google's private
// extended property or Graph's single-value extended property.
type Payload struct {
	Title       string
	Description string
	Location    string
	Start       time.Time
	End         time.Time
	AllDay      bool
	// Busy shows the time as busy with nothing else (busy_only).
	Busy      bool
	TogavsuID string
	// TimeZone is the firm's IANA zone. An all-day event's dates are its Start and End
	// (exclusive) in this zone.
	TimeZone string
	// IfMatch makes a patch conditional on the last reconciled ETag.
	IfMatch string
	// RestoreVisibility clears the privacy set by a Togavsu Busy copy.
	RestoreVisibility bool
}

// Remote is one event as an outside calendar holds it. An event of a recurring series
// comes as one Remote per instance with its own ID and the SeriesID of its series.
type Remote struct {
	ID       string
	ETag     string
	SeriesID string
	Title    string
	// Description is read for the record only; Togavsu never takes notes from outside.
	Description string
	Location    string
	// Start and End are instants; an all-day event comes as midnight UTC on its dates,
	// with the end date exclusive, and the engine puts it in the firm's zone.
	Start  time.Time
	End    time.Time
	AllDay bool
	// Updated is the outside calendar's last change time for the event.
	Updated time.Time
	// ChangedBy is the email of whoever made the last change, only when the provider
	// reports it; otherwise empty, and the history line names no one (PRD 6.5, CAL-05).
	ChangedBy string
	// TogavsuID is the private property Togavsu set, or empty for an outside-only event.
	TogavsuID string
	// Deleted is set for a cancelled or removed event in a change list.
	Deleted bool
	// ChangedByWhy says in plain words why ChangedBy is empty, worded to follow "no
	// email is shown because", such as Google naming the person only on a Workspace
	// connection that granted the audit log scope. The history line carries it.
	ChangedByWhy string
	// FindEditor is set when the provider's EditorFinder names who made this change
	// after the pull has written it; ChangedBy and ChangedByWhy are then empty.
	FindEditor bool
}

// Changes is one page set of a change list: every event changed since the token, or
// every event in the window for a full list, and the token for the next list.
type Changes struct {
	Events    []Remote
	NextToken string
	// Full is set when the list holds every event in the window, so an event missing
	// from it was deleted.
	Full bool
}

// Watch is a push notification registration: a Google watch channel or a Graph
// subscription.
type Watch struct {
	ID         string
	ResourceID string
	Expires    time.Time
}

// Provider is what the sync engine needs from one outside calendar service, signed in
// as one account (a Google service account, or a Microsoft Entra app). Every call names
// the calendar it acts on: a Google calendar id or a Graph user (and calendar) id. It is
// provider-neutral: internal/calsync/google and internal/calsync/msgraph adapt their
// clients to it, and calfake is the in-memory one the tests use.
type Provider interface {
	// ListChanges lists the calendar's events changed since token (a Google syncToken
	// or a Graph deltaLink). An empty token lists every event in window, with recurring
	// series expanded into their instances. ErrSyncTokenExpired means start over with
	// an empty token.
	ListChanges(ctx context.Context, calendarID, token string, window Window) (Changes, error)
	// Insert adds an event carrying p.TogavsuID as its private property.
	Insert(ctx context.Context, calendarID string, p Payload) (Remote, error)
	// Patch replaces the event's fields with p.
	Patch(ctx context.Context, calendarID, eventID string, p Payload) (Remote, error)
	// Delete removes the event. Not found and gone count as success (nil).
	Delete(ctx context.Context, calendarID, eventID string) error
	// Get reads one event; ErrNotFound when it doesn't exist.
	Get(ctx context.Context, calendarID, eventID string) (Remote, error)
	// SetTogavsuID writes the private Togavsu id property on an existing event.
	SetTogavsuID(ctx context.Context, calendarID, eventID, togavsuID string) (Remote, error)
	// TogavsuID reads the private Togavsu id property; empty when it has none.
	TogavsuID(ctx context.Context, calendarID, eventID string) (string, error)
	// Watch starts push notifications for the calendar to address. The provider sends
	// token back with each notice (Google's channel token, Graph's clientState).
	Watch(ctx context.Context, calendarID, address, token string) (Watch, error)
	// StopWatch ends a push registration.
	StopWatch(ctx context.Context, calendarID string, w Watch) error
	// TestConnection signs in and reaches the calendar, without changing anything.
	TestConnection(ctx context.Context, calendarID string) error
}

// Tester is the optional part of a Provider that runs the client's own connection
// test for the Test button: it reads one event, writes one test event and deletes it,
// and says what happened in plain words, on failure too when it can.
type Tester interface {
	Test(ctx context.Context, calendarID string) (string, error)
}

// EditorFinder is the optional part of a Provider that names who made changes outside
// when its change list can't (PRD 6.5, CAL-05), such as Google's audit log. A pull never
// waits for it: once the pull has written its changes, the engine asks in the
// background for each change marked FindEditor and adds a history line with the email,
// or with the reason none is shown. FindEditors returns one Editor per change, in
// order, and never fails: a change it can't name says why.
type EditorFinder interface {
	FindEditors(ctx context.Context, calendarID string, changes []EditorChange) []Editor
}

// EditorChange is one outside change to name: the outside event's id and the time the
// provider gave for the change (Remote.Updated).
type EditorChange struct {
	EventID string
	Changed time.Time
}

// Editor is who made an outside change: an email, or when there is none, why, worded to
// follow "no email is shown because".
type Editor struct {
	Email string
	Why   string
}

// PushReader is the optional part of a Provider that reads its own push notices. It
// returns the token the provider echoes, and for a Graph subscription handshake the
// validation text to send straight back.
type PushReader interface {
	ReadPush(r *http.Request) (token, validation string, err error)
}

// OwnerReader is the optional part of a Provider that says whose calendar one is. It
// lets a user who isn't an admin link a calendar of their own other than the primary
// one at their Togavsu email. CalendarOwner returns the owner's email address, or empty
// when the provider names none.
type OwnerReader interface {
	CalendarOwner(ctx context.Context, calendarID string) (string, error)
}

// Connector signs in to an account's provider with its secret from the sealed store.
// The google and msgraph lanes register theirs; tests register calfake.
type Connector func(ctx context.Context, a Account, secret string) (Provider, error)
