package calendar

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// fixedLeads is My settings' event reminder lead times by user.
type fixedLeads map[domain.ID][]int

func (l fixedLeads) EventReminderDays(_ context.Context, user domain.ID) ([]int, bool, error) {
	days, ok := l[user]
	return days, ok, nil
}

func (fixedLeads) DeadlineReminderDays(context.Context, domain.ID) ([]int, bool, error) {
	return nil, false, nil
}

// deadlineLeads is My settings' deadline reminder lead times by user.
type deadlineLeads map[domain.ID][]int

func (deadlineLeads) EventReminderDays(context.Context, domain.ID) ([]int, bool, error) {
	return nil, false, nil
}

func (l deadlineLeads) DeadlineReminderDays(_ context.Context, user domain.ID) ([]int, bool, error) {
	days, ok := l[user]
	return days, ok, nil
}

// TestNewDeadlinesUseTheResponsibleUsersDays: a deadline with no reminder days of its
// own takes the responsible user's days from My settings; a user who set none gets the
// firm's 7 and 1; a user who cleared theirs gets none; days given on the deadline win.
func TestNewDeadlinesUseTheResponsibleUsersDays(t *testing.T) {
	f := newFixture(t)
	f.rewire(func(d *Deps) {
		d.Leads = deadlineLeads{f.staff.UserID: {3}, f.admin.UserID: {}}
	})
	m := f.matter("Reminder days")
	offsets := func(d Deadline) string {
		t.Helper()
		parts := make([]string, len(d.Offsets))
		for i, n := range d.Offsets {
			parts[i] = strconv.Itoa(n)
		}
		return strings.Join(parts, ",")
	}
	in := func(user domain.ID) DeadlineInput {
		return DeadlineInput{MatterID: m.ID, Title: "Answer due", DueOn: "2026-12-01", ResponsibleUserID: user}
	}
	if got := offsets(f.deadline(f.staff, in(f.staff.UserID))); got != "3" {
		t.Fatalf("own days: got %q, want 3", got)
	}
	if got := offsets(f.deadline(f.staff, in(f.attorney.UserID))); got != "7,1" {
		t.Fatalf("firm days: got %q, want 7,1", got)
	}
	if got := offsets(f.deadline(f.staff, in(f.admin.UserID))); got != "" {
		t.Fatalf("cleared days: got %q, want none", got)
	}
	given := in(f.staff.UserID)
	given.Offsets = []int{10}
	if got := offsets(f.deadline(f.staff, given)); got != "10" {
		t.Fatalf("given days: got %q, want 10", got)
	}
	bulk, err := f.svc.BulkDeadlines(f.ctx, f.staff, []DeadlineInput{in(f.staff.UserID), in(f.attorney.UserID)})
	if err != nil {
		t.Fatal(err)
	}
	if offsets(bulk[0]) != "3" || offsets(bulk[1]) != "7,1" {
		t.Fatalf("bulk: got %q and %q, want 3 and 7,1", offsets(bulk[0]), offsets(bulk[1]))
	}
}

// TestEventRemindersUseEachUsersLeadTime: an attendee with their own lead times gets
// the event reminder on their schedule; one without gets the firm default (1 day).
func TestEventRemindersUseEachUsersLeadTime(t *testing.T) {
	f := newFixture(t)
	f.rewire(func(d *Deps) {
		d.Leads = fixedLeads{f.staff.UserID: {3}, f.admin.UserID: {}}
	})
	// Today is Tue 2026-11-10 (Chicago). The event is Fri Nov 13.
	ev := f.event(f.staff, EventInput{Title: "Hearing", Kind: KindOther, StartsAt: at(t, "2026-11-13 09:00"), EndsAt: at(t, "2026-11-13 10:00"),
		Attendees: []domain.ID{f.staff.UserID, f.attorney.UserID, f.admin.UserID}})
	got := func(p domain.Principal) int {
		t.Helper()
		ns, err := f.svc.Notices(f.ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return countKind(ns, ev.ID)
	}
	// Three days ahead: only staff, who asked for 3 days, hears about it.
	if _, err := f.svc.RunReminders(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got(f.staff) != 1 || got(f.attorney) != 0 || got(f.admin) != 0 {
		t.Fatalf("Nov 10: staff %d attorney %d admin %d", got(f.staff), got(f.attorney), got(f.admin))
	}
	// One day ahead: the attorney gets the firm default. Staff gets nothing new, and
	// the admin, who cleared their lead times, gets none.
	f.clock.Set(at(t, "2026-11-12 08:00"))
	if _, err := f.svc.RunReminders(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got(f.staff) != 1 || got(f.attorney) != 1 || got(f.admin) != 0 {
		t.Fatalf("Nov 12: staff %d attorney %d admin %d", got(f.staff), got(f.attorney), got(f.admin))
	}
}

// zoneDown is a settings store whose firm time zone can't be read.
type zoneDown struct{ settings.Store }

func (z zoneDown) Get(ctx context.Context, key string) (string, bool, error) {
	if key == settingZone {
		return "", false, errors.New("settings store unavailable")
	}
	return z.Store.Get(ctx, key)
}

// TestICalDownloadReportsASettingsReadError: a feed isn't drawn in UTC when the firm's
// time zone can't be read; the error comes back instead.
func TestICalDownloadReportsASettingsReadError(t *testing.T) {
	f := newFixture(t)
	_, link, err := f.svc.CreateFeed(f.ctx, f.staff, f.staff.UserID)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(zoneDown{settings.NewMemory()}, quiet{})
	if err != nil {
		t.Fatal(err)
	}
	f.rewire(func(d *Deps) { d.Settings = reg })
	if b, err := f.svc.Download(f.ctx, secretOf(t, link)); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("download = %q %v", b, err)
	}
}
