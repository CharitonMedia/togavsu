package calendar

import (
	"reflect"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCoreUpdate2GOccupancyMemoryWindow(t *testing.T) {
	f := newFixture(t)
	f.attorney = f.user(2, "Ada Attorney", domain.RoleAttorney, domain.RoleAdmin)
	start := at(t, "2026-11-12 09:00")
	for _, offset := range []time.Duration{-2 * time.Hour, 0, 2 * time.Hour} {
		f.event(f.staff, EventInput{Title: "Synthetic interval", Kind: KindBlock, StartsAt: start.Add(offset), EndsAt: start.Add(offset + time.Hour)})
	}
	m := f.matter("Synthetic matter occupancy")
	f.event(f.attorney, EventInput{Title: "On a matter", Kind: KindBlock, MatterID: m.ID, StartsAt: start, EndsAt: start.Add(time.Hour)})
	p := domain.Principal{Source: domain.SourceService, ModuleID: "occupancy-fixture", Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"calendar:read"}}
	filter := EventFilter{From: start, To: start.Add(time.Hour)}
	rows, err := f.svc.ListOccupancy(f.ctx, p, filter)
	if err != nil || len(rows) != 2 || rows[0].StartsAt != start.UTC().Format(time.RFC3339) {
		t.Fatalf("window: %+v %v", rows, err)
	}
	p.Scopes = nil
	if _, err := f.svc.ListOccupancy(f.ctx, p, filter); code(err) != domain.CodeForbidden {
		t.Fatalf("missing calendar:read: %v", err)
	}
}

// Assigned and unassigned matter events show the same interval shape.
func TestCoreUpdate2HOccupancyMemoryShape(t *testing.T) {
	f := newFixture(t)
	m := f.matter("Synthetic booking")
	start := at(t, "2026-11-21 10:00")
	input := EventInput{Title: "Private", Kind: KindOther, StartsAt: start, EndsAt: start.Add(time.Hour)}
	f.event(f.staff, input)
	input.MatterID = m.ID
	input.Attendees = []domain.ID{f.attorney.UserID}
	f.event(f.attorney, input)
	p := domain.Principal{Source: domain.SourceService, ModuleID: "booking", Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"calendar:read"}}
	rows, err := f.svc.ListOccupancy(f.ctx, p, EventFilter{From: start, To: start.Add(time.Hour)})
	if err != nil || len(rows) != 2 || !reflect.DeepEqual(rows[0], rows[1]) {
		t.Fatalf("occupancy: %v %v", rows, err)
	}
}
