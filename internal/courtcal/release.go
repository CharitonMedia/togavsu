package courtcal

import (
	"context"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// audience is where text from a court document is about to go.
type audience int

const (
	audReview audience = iota
	audCalendar
	audNotice
	audAPI
)

// JobTiming is how the court-date worker waits. The values come from settings.
type JobTiming struct {
	Lease           time.Duration
	Retry           time.Duration
	Poll            time.Duration
	MissingAttempts int
	ExtractAttempts int
}

// releaseText is the only copy of source text onto a calendar record, a
// notification, or an API response. restricted is the source's restriction read
// now. A stored flag is not an input, and confirming the calendar text does not
// lift it. hideTime drops a clock or a courtroom borrowed from a file the caller
// cannot use. A time or courtroom the notice itself states stays.
func releaseText(row Proposal, restricted, hideTime bool, to audience) Proposal {
	out := row
	if hideTime {
		if !out.TimeFrom.IsZero() {
			out.Time, out.EndTime, out.TimeFrom = "", "", ""
		}
		if !out.LocationFrom.IsZero() {
			out.Location, out.LocationFrom = "", ""
		}
		out.Fingerprint = fingerprint(out)
	}
	switch to {
	case audNotice:
		out.Title = "Court dates to review"
		out.Location, out.Excerpt, out.Time, out.EndTime = "", "", "", ""
		return out
	case audCalendar:
		if !restricted {
			return out
		}
		if out.Kind == KindDeadline {
			out.Title = "Deadline"
		} else {
			out.Title = "Court date"
		}
		// The notice's text stays with the file. The date, time and place of a court
		// setting are on the court's docket, so the firm's calendar keeps them.
		out.Excerpt = ""
		out.Fingerprint = fingerprint(out)
	case audAPI, audReview:
		// A reviewer who can read the file still sees its text. A borrowed clock
		// the caller cannot read was already removed.
	}
	return out
}

func (s *Service) sourceRestricted(ctx context.Context, file domain.ID, hinted bool) bool {
	if s.d.Restricted != nil && !file.IsZero() {
		only, err := s.d.Restricted(ctx, file)
		return err != nil || only
	}
	return hinted
}

func (s *Service) rowRestricted(ctx context.Context, row Proposal) bool {
	if s.sourceRestricted(ctx, row.FileID, row.AttorneyOnly) {
		return true
	}
	for _, src := range row.Sources {
		if src.FileID == row.FileID {
			continue
		}
		if s.sourceRestricted(ctx, src.FileID, false) {
			return true
		}
	}
	return false
}

// hideBorrowedTime reports whether the caller is missing a file that lent this
// row its clock or its courtroom.
func (s *Service) hideBorrowedTime(ctx context.Context, caller domain.Principal, row Proposal) bool {
	if s.d.CanRead == nil || caller.UserID.IsZero() {
		return false
	}
	// A firm-only attachment lends its clock and place to the firm; a caller who
	// can't read the attachment doesn't get them.
	for _, from := range []domain.ID{row.TimeFrom, row.LocationFrom} {
		if !from.IsZero() && s.d.CanRead(ctx, caller, from) != nil {
			return true
		}
	}
	return false
}

// matchCalendarEvent is the only comparison of a proposal to an existing event.
// Cancel and reschedule use the prior setting the notice describes: its date,
// clock, court-date kind, and title. A same-day move matches when those clocks
// differ. A reviewer-supplied event goes through the same check.
func matchCalendarEvent(p Proposal, ev calendar.Event, source string, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	if ev.Kind != "" && ev.Kind != calendar.KindCourtDate && ev.Kind != calendar.KindDeadline {
		return false
	}
	if !ev.MatterID.IsZero() && !p.MatterID.IsZero() && ev.MatterID != p.MatterID {
		return false
	}
	day := ev.Start().In(loc).Format("2006-01-02")
	clock := eventClock(ev.Start().In(loc))
	switch p.Kind {
	case KindCancel:
		if ev.Kind == calendar.KindDeadline {
			return false
		}
		if day != p.Date {
			return false
		}
		if p.Time != "" && clock != p.Time {
			return false
		}
		return titleDescribed(source+"\n"+p.Title, ev.Title)
	case KindReschedule:
		if ev.Kind == calendar.KindDeadline {
			return false
		}
		if strings.HasPrefix(p.Anchor, "revised order") {
			if ev.ID != p.TargetEventID {
				return false
			}
			priorTitle := strings.TrimPrefix(p.Anchor, "revised order\n")
			if !titleDescribed(priorTitle, ev.Title) && !titleDescribed(p.Title, ev.Title) {
				return false
			}
			return day != p.Date || (p.Time != "" && clock != p.Time)
		}
		if !priorSetting(source, day) {
			return false
		}
		if !titleDescribed(source+"\n"+p.Title, ev.Title) {
			return false
		}
		old := priorClock(source, day)
		if day == p.Date {
			return old != "" && p.Time != "" && old != p.Time && clock == old
		}
		return old == "" || clock == old
	default:
		if !isSetting(p.Kind) {
			return false
		}
		if ev.Kind == calendar.KindDeadline {
			return false
		}
		if day != p.Date {
			return false
		}
		if p.Time != "" && !ev.AllDay && clock != p.Time {
			return false
		}
		return titleDescribed(p.Title, ev.Title)
	}
}

// titleDescribed reports whether the event title is the setting the notice names.
// An event with no distinctive words does not contradict the notice.
func titleDescribed(notice, eventTitle string) bool {
	if len(significant(eventTitle)) == 0 {
		return true
	}
	return titleAgrees(notice, eventTitle)
}

func (s *Service) jobTiming(ctx context.Context) JobTiming {
	var t JobTiming
	if s.d.Timing != nil {
		t = s.d.Timing(ctx)
	}
	return fillTiming(t)
}

// fillTiming replaces a zero or unset interval with the courtcal setting default.
// A zero poll would panic in time.NewTicker.
func fillTiming(t JobTiming) JobTiming {
	if t.Lease <= 0 {
		t.Lease = 2 * time.Minute
	}
	if t.Retry <= 0 {
		t.Retry = 15 * time.Second
	}
	if t.Poll <= 0 {
		t.Poll = 2 * time.Second
	}
	if t.MissingAttempts <= 0 {
		t.MissingAttempts = 8
	}
	if t.ExtractAttempts <= 0 {
		t.ExtractAttempts = 5
	}
	return t
}
