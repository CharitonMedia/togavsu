package calendar

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCoreUpdate2IVideoMemoryOwnership(t *testing.T) {
	f := newFixture(t)
	start := at(t, "2026-11-24 10:00")
	provider := "synthetic-provider"
	video := &domain.CalendarVideo{Requested: true, Provider: &provider}
	e := f.event(f.staff, EventInput{Title: "Video", Kind: KindClientMeeting, StartsAt: start, EndsAt: start.Add(time.Hour), Video: video})
	provider = "mutated-input"
	*e.Video.Provider = "mutated-result"
	got, err := f.svc.GetEvent(f.ctx, f.staff, e.ID)
	if err != nil || *got.Video.Provider != "synthetic-provider" {
		t.Fatalf("caller mutated stored video: %+v %v", got.Video, err)
	}
	*got.Video.Provider = "mutated-read"
	got, err = f.svc.GetEvent(f.ctx, f.staff, e.ID)
	if err != nil || *got.Video.Provider != "synthetic-provider" {
		t.Fatal("read aliases stored video")
	}
}

// Another user's busy view never carries events they don't attend; firm occupancy
// carries every interval.
func TestCoreUpdate2IBusyExcludesOthersEvents(t *testing.T) {
	f := newFixture(t)
	m := f.matter("Synthetic booking")
	start := at(t, "2026-11-24 10:00")
	f.event(f.attorney, EventInput{Title: "Unassigned", Kind: KindBlock, MatterID: m.ID, StartsAt: start, EndsAt: start.Add(time.Hour)})
	f.event(f.attorney, EventInput{Title: "Inactive attendee", Kind: KindBlock, MatterID: m.ID, StartsAt: start.Add(time.Hour), EndsAt: start.Add(2 * time.Hour), Attendees: []domain.ID{f.attorney.UserID}})
	f.deactivate(f.attorney.UserID)
	filter := EventFilter{From: start, To: start.Add(2 * time.Hour), UserID: f.other.UserID}
	rows, err := f.svc.ListBusy(f.ctx, f.staff, filter)
	if err != nil || len(rows) != 0 {
		t.Fatalf("other events leaked into another user's busy view: %v %v", rows, err)
	}
	filter.UserID = ""
	p := domain.Principal{Source: domain.SourceService, ModuleID: "booking", Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"calendar:read"}}
	occupancy, err := f.svc.ListOccupancy(f.ctx, p, filter)
	if err != nil || len(occupancy) != 2 {
		t.Fatalf("occupancy missing: %v %v", occupancy, err)
	}
}

func TestCoreUpdate2IVideoHostLookupErrorPreserved(t *testing.T) {
	f := newFixture(t)
	start := at(t, "2026-11-24 10:00")
	// User repository faults and field validation errors pass through unchanged.
	for _, failure := range []error{errors.New("synthetic user lookup failure"), domain.Invalid("video.host_user_id", "synthetic invalid user")} {
		f.svc.d.Users = UsersFunc(func(context.Context, domain.ID) (domain.User, error) { return domain.User{}, failure })
		_, err := f.svc.CreateEvent(f.ctx, f.staff, EventInput{
			Title: "Video", Kind: KindClientMeeting, StartsAt: start, EndsAt: start.Add(time.Hour),
			Video: &domain.CalendarVideo{HostUserID: &f.other.UserID},
		})
		if err != failure {
			t.Fatalf("host lookup error was rewritten: got %v want %v", err, failure)
		}
	}
}
