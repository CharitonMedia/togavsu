package calendar

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ReminderRun summarizes one reminder pass.
type ReminderRun struct {
	Sent    int
	Emailed int
}

// userPrincipal is how a reminder recipient's access is evaluated: the user's own
// roles and client scope as they stand when the reminder is sent.
func userPrincipal(u domain.User) (domain.Principal, bool) {
	roles, err := domain.ParseRoles(u.Roles)
	if err != nil || !u.Active {
		return domain.Principal{}, false
	}
	return domain.Principal{UserID: u.ID, Roles: roles, Source: domain.SourceUI}, true
}

// RunReminders sends every reminder that is due at the current time. It is the
// reminders job: safe to run repeatedly, because each reminder channel is claimed
// once, and a failed delivery releases its claim so the next run retries it.
//
// A deadline reminder for offset N fires from firm-local midnight N days before the
// due date until the due date passes, and only while the deadline is open. When
// several offsets are already due (a deadline entered late), one reminder goes out
// for the nearest offset and the earlier offsets are marked sent.
// An event reminder fires from firm-local midnight N days before the event's date
// until the event ends, for each attendee's own lead times from My settings, or
// calendar.event_reminder_days when they set none. Several due at once send one, for
// the nearest. Rescheduling re-arms it.
//
// The person's Deadline reminders ticks on My settings choose the channels of a deadline
// reminder. Event reminders have no tick: no lead time there means no reminder.
//
// ponytail: ceiling: called by the core job runner; there is no Postgres job queue
// row per reminder yet. Upgrade path: enqueue per-reminder jobs. Trigger: the job queue.
func (s *Service) RunReminders(ctx context.Context) (ReminderRun, error) {
	var run ReminderRun
	var errs []error
	loc := s.Zone(ctx)
	now := s.now()
	today := localDate(now, loc)

	deadlines, err := s.d.Store.Deadlines(ctx)
	if err != nil {
		return run, err
	}
	for _, d := range deadlines {
		if d.Status != StatusOpen {
			continue
		}
		due, err := parseDate(d.DueOn)
		if err != nil || today.After(due) {
			continue
		}
		var eligible []int
		for _, off := range d.Offsets {
			if !addDays(due, -off).After(today) {
				eligible = append(eligible, off)
			}
		}
		if len(eligible) == 0 {
			continue
		}
		sort.Ints(eligible)
		nearest := eligible[0]
		title := "Deadline: " + d.Title
		body := fmt.Sprintf("%s is due %s.", d.Title, longDate(due))
		if due.Equal(today) {
			body = fmt.Sprintf("%s is due today, %s.", d.Title, longDate(due))
		}
		settled := s.deliver(ctx, &run, &errs, deadlineKey(d, nearest), d.ResponsibleUserID, Notice{
			Kind: NoticeDeadline, Title: title, Body: body, Path: "/calendar/deadlines/" + string(d.ID),
			MatterID: d.MatterID, RecordID: d.ID,
		})
		if !settled {
			continue
		}
		// The earlier offsets are superseded only once the nearest one is delivered.
		for _, off := range eligible {
			if off == nearest {
				continue
			}
			if _, err := s.d.Store.ClaimReminder(ctx, deadlineKey(d, off)); err != nil {
				errs = append(errs, err)
			}
		}
	}

	firmLead, err := s.settingInt(ctx, settingEventOffset)
	if err != nil {
		errs = append(errs, err)
		return run, errors.Join(errs...)
	}
	events, err := s.d.Store.Events(ctx)
	if err != nil {
		return run, err
	}
	for _, e := range events {
		over := e.End()
		if over.Before(e.Start()) {
			over = e.Start()
		}
		if !now.Before(over) {
			continue
		}
		for _, user := range e.Attendees {
			leads, err := s.eventLeads(ctx, user, firmLead)
			if err != nil {
				errs = append(errs, fmt.Errorf("reminder for event %s: user %s: %w", e.ID, user, err))
				continue
			}
			var lead int
			due := false
			for _, l := range leads {
				fireAt := dayStart(addDays(localDate(e.Start(), loc), -l), loc)
				if !now.Before(fireAt) && (!due || l < lead) {
					lead, due = l, true
				}
			}
			if !due {
				continue
			}
			key := fmt.Sprintf("event:%s:%d:%d:%s", e.ID, e.StartsAt, lead, user)
			when := e.Start().In(loc).Format("Monday, January 2, 2006 at 3:04 PM MST")
			if e.AllDay {
				when = longDate(localDate(e.Start(), loc))
			}
			s.deliver(ctx, &run, &errs, key, user, Notice{
				Kind: NoticeEvent, Title: "Event: " + e.Title, Body: fmt.Sprintf("%s is on %s.", e.Title, when),
				Path: "/calendar/events/" + string(e.ID), MatterID: e.MatterID, RecordID: e.ID,
			})
		}
	}
	return run, errors.Join(errs...)
}

// eventLeads is user's own event reminder lead times, or the firm's one lead time.
func (s *Service) eventLeads(ctx context.Context, user domain.ID, firm int) ([]int, error) {
	if s.d.Leads == nil {
		return []int{firm}, nil
	}
	days, ok, err := s.d.Leads.EventReminderDays(ctx, user)
	if err != nil || !ok {
		return []int{firm}, err
	}
	return days, nil
}

func deadlineKey(d Deadline, off int) string {
	return "deadline:" + string(d.ID) + ":" + d.DueOn + ":" + strconv.Itoa(off)
}

func longDate(d time.Time) string { return d.Format("Monday, January 2, 2006") }

// deliver sends one reminder on each channel: the in-app notice, and with a mailer
// and an address, the email. Each channel is claimed under key+":app" or
// key+":email" before it is attempted and released if the attempt fails, so a
// concurrent run never sends twice and a failed lookup, mail or store write is
// retried by the next run. It reports whether every channel is settled (sent now
// or earlier, or turned off by the recipient). A recipient who cannot currently see the
// matter gets nothing, and the reminder is re-evaluated on the next run.
//
// A notice stored while its email failed keeps Emailed false even after a later
// run delivers the email; the email retry does not add a second in-app notice.
func (s *Service) deliver(ctx context.Context, run *ReminderRun, errs *[]error, key string, userID domain.ID, n Notice) bool {
	u, err := s.d.Users.Get(ctx, userID)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("reminder %s: user %s: %w", key, userID, err))
		return false
	}
	p, ok := userPrincipal(u)
	if !ok {
		return false
	}
	if !s.visible(ctx, p, n.MatterID) {
		return false
	}
	inApp, email, err := s.channels(ctx, userID, n.Kind)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("reminder %s: %w", key, err))
		return false
	}
	settled := true
	if email && s.d.Mailer != nil && u.Email != "" {
		emailed, err := s.attempt(ctx, key+":email", func() error {
			return s.d.Mailer.Send(ctx, u.Email, n.Title, n.Body)
		})
		switch {
		case err != nil:
			*errs = append(*errs, fmt.Errorf("reminder %s: email: %w", key, err))
			settled = false
		case emailed:
			n.Emailed = true
			run.Emailed++
		}
	}
	if !inApp {
		return settled
	}
	stored, err := s.attempt(ctx, key+":app", func() error {
		id, err := s.d.IDs()
		if err != nil {
			return err
		}
		n.ID, n.UserID, n.At = id, userID, s.now()
		return s.d.Store.PutNotice(ctx, n)
	})
	switch {
	case err != nil:
		*errs = append(*errs, fmt.Errorf("reminder %s: notice: %w", key, err))
		settled = false
	case stored:
		run.Sent++
	}
	return settled
}

// channels is where user wants kind. A channel that is off claims nothing, so a tick put
// back while the reminder is still due sends it.
func (s *Service) channels(ctx context.Context, user domain.ID, kind string) (inApp, email bool, err error) {
	if s.d.Wants == nil || kind != NoticeDeadline {
		return true, true, nil
	}
	if inApp, err = s.d.Wants(ctx, user, kind, "in_app"); err != nil {
		return false, false, err
	}
	email, err = s.d.Wants(ctx, user, kind, "email")
	return inApp, email, err
}

// attempt claims key and runs send. It reports false with no error when the key was
// already claimed. When send fails the claim is released so a later run retries.
func (s *Service) attempt(ctx context.Context, key string, send func() error) (bool, error) {
	claimed, err := s.d.Store.ClaimReminder(ctx, key)
	if err != nil || !claimed {
		return false, err
	}
	if err := send(); err != nil {
		if rerr := s.d.Store.ReleaseReminder(ctx, key); rerr != nil {
			return false, errors.Join(err, rerr)
		}
		return false, err
	}
	return true, nil
}

// Notices returns the caller's own reminders, newest first, dropping any whose
// matter the caller can no longer see. This feeds the dashboard and the bell.
func (s *Service) Notices(ctx context.Context, p domain.Principal) ([]Notice, error) {
	if err := s.gate(ctx, p, domain.ActionRead, ""); err != nil {
		return nil, err
	}
	rows, err := s.d.Store.Notices(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	var out []Notice
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].MatterID.IsZero() || s.visible(ctx, p, rows[i].MatterID) {
			out = append(out, rows[i])
		}
	}
	return out, nil
}
