package calendar

import (
	"context"
	"errors"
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
