package calendar

import (
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Event kinds from PRD section 5.
const (
	KindCourtDate     = "court_date"
	KindClientMeeting = "client_meeting"
	KindDeadline      = "deadline"
	KindBlock         = "block"
	KindOther         = "other"
)

// Deadline statuses.
const (
	StatusOpen   = "open"
	StatusDone   = "done"
	StatusWaived = "waived"
)

// Setting keys this package reads through the registry.
const (
	settingZone            = "firm.time_zone"
	settingDeadlineOffsets = "calendar.deadline_reminder_days"
	settingEventOffset     = "calendar.event_reminder_days"
	settingICal            = "calendar.ical_enabled"
	settingRangeMonths     = "calendar.available_dates_range_months"
	settingPurpose         = "calendar.available_dates_purpose"
	settingTitle           = "calendar.available_dates_title"
)

func validKind(k string) bool {
	switch k {
	case KindCourtDate, KindClientMeeting, KindDeadline, KindBlock, KindOther:
		return true
	}
	return false
}

func validStatus(s string) bool {
	return s == StatusOpen || s == StatusDone || s == StatusWaived
}

// Event is a calendar event with its attendees.
type Event struct {
	domain.CalendarEvent
	Attendees []domain.ID
	// Origin is OriginTogavsu, or OriginExternal for an event that came in from a
	// connected outside calendar (batch 3 PRD 6.6). Empty reads as OriginTogavsu.
	Origin string
	// ExternalOwner is the user whose own outside calendar an external event came from;
	// zero for one from the firm calendar.
	ExternalOwner domain.ID
	// BusyOnly shows the event to everyone but ExternalOwner as busy with no title.
	BusyOnly bool
}

// SupersededPrefix starts the line added to a court date's notes when a newer date
// for that hearing replaces it. The entry stays on the calendar as the record of what
// was set; it sends no reminders and holds no time.
const SupersededPrefix = "Superseded: "

// Superseded reports whether a line of the event's notes marks it replaced by a newer
// date.
func (e Event) Superseded() bool {
	for _, line := range strings.Split(e.Notes, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), SupersededPrefix) {
			return true
		}
	}
	return false
}

// IsExternal reports whether the event came in from an outside calendar and was never
// linked to a matter.
func (e Event) IsExternal() bool { return e.Origin == OriginExternal }

// OccupancyCandidate is internal persistence input to the service's occupancy
// filter, never a response. Only OccupancyBlock may be returned to the caller.
type OccupancyCandidate struct {
	StartsAt          int64
	EndsAt            int64
	MatterID          domain.ID
	AllDay            bool
	HasActiveAttendee bool
}

// Start and End return the stored UTC instants.
func (e Event) Start() time.Time { return domain.FromUnixMicro(e.StartsAt) }
func (e Event) End() time.Time   { return domain.FromUnixMicro(e.EndsAt) }

// EventInput creates an event or, with every field set, replaces one.
type EventInput struct {
	Title         string
	Kind          string
	StartsAt      time.Time
	EndsAt        time.Time
	AllDay        bool
	MatterID      domain.ID
	Location      string
	TravelMinutes int
	Notes         string
	Attendees     []domain.ID
	Video         *domain.CalendarVideo
}

// EventPatch changes only the fields that are set.
type EventPatch struct {
	Title         *string
	Kind          *string
	StartsAt      *time.Time
	EndsAt        *time.Time
	AllDay        *bool
	MatterID      *domain.ID
	Location      *string
	TravelMinutes *int
	Notes         *string
	Attendees     *[]domain.ID
	// Video nil preserves the value; a pointer to nil clears it.
	Video **VideoPatch
}

// EventFilter selects events. From and To bound the overlap window; zero values are open.
type EventFilter struct {
	From     time.Time
	To       time.Time
	MatterID domain.ID
	UserID   domain.ID
	Kind     string
	// Origin keeps only events of that origin (OriginTogavsu or OriginExternal); empty
	// keeps both.
	Origin string
	// Max stops the list after that many readable events; zero lists every one.
	Max int
}

// Deadline is a deadline with its reminder offsets parsed.
type Deadline struct {
	domain.Deadline
	Offsets []int
}

// DeadlineInput creates a deadline.
type DeadlineInput struct {
	MatterID          domain.ID
	Title             string
	DueOn             string
	ResponsibleUserID domain.ID
	Status            string
	Offsets           []int
}

// DeadlinePatch changes only the fields that are set.
type DeadlinePatch struct {
	MatterID          *domain.ID
	Title             *string
	DueOn             *string
	ResponsibleUserID *domain.ID
	Status            *string
	Offsets           *[]int
}

// DeadlineFilter selects deadlines. From and To are inclusive YYYY-MM-DD dates.
// IncludeOverdue adds open deadlines due before From that are also before the
// firm-local today (overdue), which is how the upcoming
// deadlines widget and the deadlines page show overdue items until done or waived.
type DeadlineFilter struct {
	From              string
	To                string
	MatterID          domain.ID
	ResponsibleUserID domain.ID
	Status            string
	IncludeOverdue    bool
	// Before keeps deadlines due before this date.
	Before string
	// Max stops the list after that many readable deadlines; zero lists every one.
	Max int
	// limit caps one store read (ListDeadlines' first read under Max).
	limit int
}

// Feed is one revocable iCal feed. OwnerUserID zero is the firm feed.
// Only the SHA-256 of the secret is kept.
type Feed struct {
	domain.Meta
	OwnerUserID domain.ID
	SecretHash  string
	Revoked     bool
	RevokedAt   time.Time
	RevokedBy   domain.ID
}

// Notice is one reminder delivered to a user, in-app and, when mail is wired, by email.
type Notice struct {
	ID       domain.ID
	UserID   domain.ID
	Kind     string // deadline_reminder or event_reminder
	Title    string
	Body     string
	Path     string
	MatterID domain.ID
	RecordID domain.ID
	At       time.Time
	Emailed  bool
}

// Notice kinds.
const (
	NoticeDeadline = "deadline_reminder"
	NoticeEvent    = "event_reminder"
)
