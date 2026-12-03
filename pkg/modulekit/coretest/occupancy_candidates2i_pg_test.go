package coretest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestCoreUpdate2IOccupancyCandidateActiveAssignment(t *testing.T) {
	c := New(t)
	ctx := context.Background()
	start := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	actor := domain.Principal{UserID: domain.ID(c.Attorney.ID), Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	staff, client, attorney := domain.ID(c.Staff.ID), domain.ID(c.Client.ID), domain.ID(c.Attorney.ID)
	for i, in := range []calendar.EventInput{
		{MatterID: domain.ID(c.Walled), Attendees: []domain.ID{staff, client}},
		{MatterID: domain.ID(c.Walled), Attendees: []domain.ID{staff, attorney}},
		{MatterID: domain.ID(c.Walled)},
		{MatterID: domain.ID(c.Open), Attendees: []domain.ID{attorney}},
		{Attendees: []domain.ID{attorney}},
	} {
		in.Title, in.Kind = "Synthetic candidate", calendar.KindBlock
		in.StartsAt = start.Add(time.Duration(i) * time.Hour)
		in.EndsAt = in.StartsAt.Add(time.Hour)
		if _, err := c.app.Calendar.CreateEvent(ctx, actor, in); err != nil {
			t.Fatal(err)
		}
	}
	c.Admin.Must(200, "POST", "/api/v1/users/"+c.Staff.ID+"/deactivate", nil)
	c.Admin.Must(200, "POST", "/api/v1/users/"+c.Client.ID+"/deactivate", nil)

	// Occupancy must use the query's assignment facts, never the service user
	// reader, even with multiple candidates and attendees and a Max cutoff.
	lookups := 0
	store := calendar.NewPostgres(c.app.Pool)
	svc, err := calendar.New(calendar.Deps{
		Store: store, Policy: c.app.Practice.Policy, Matters: calendar.PracticeMatters{Svc: c.app.Practice},
		Users: calendar.UsersFunc(func(context.Context, domain.ID) (domain.User, error) {
			lookups++
			return domain.User{}, errors.New("unexpected per-attendee lookup")
		}),
		Settings: c.app.Settings, Audit: c.app.Audit,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := domain.Principal{ModuleID: "synthetic-booking", Source: domain.SourceService, Roles: []domain.Role{domain.RoleStaff}, Scopes: []string{"calendar:read"}}
	filter := calendar.EventFilter{From: start, To: start.Add(5 * time.Hour)}
	assert := func(offsets ...int) {
		t.Helper()
		want := []calendar.OccupancyBlock{}
		for _, offset := range offsets {
			from := start.Add(time.Duration(offset) * time.Hour)
			want = append(want, calendar.OccupancyBlock{StartsAt: from.Format(time.RFC3339), EndsAt: from.Add(time.Hour).Format(time.RFC3339)})
		}
		got, err := svc.ListOccupancy(ctx, p, filter)
		if err != nil || !reflect.DeepEqual(got, want) || lookups != 0 {
			t.Fatalf("occupancy=%v want=%v err=%v user lookups=%d", got, want, err, lookups)
		}
	}
	assert(0, 2, 3, 4) // All inactive is unassigned; one active remains assigned.
	filter.Max = 2
	assert(0, 2)
	filter.Max = 0
	if _, err := c.app.Pool.ExecContext(ctx, `UPDATE core.users SET active = 1 WHERE id = $1`, c.Staff.ID); err != nil {
		t.Fatal(err)
	}
	assert(2, 3, 4)

	// Failure to read users in the candidate query must fail the whole read.
	err = audit.WithTx(ctx, c.app.Pool, func(ctx context.Context) error {
		if _, err := audit.Conn(ctx, c.app.Pool).ExecContext(ctx, `ALTER TABLE core.users RENAME TO synthetic_unavailable_users`); err != nil {
			t.Fatal(err)
		}
		got, err := svc.ListOccupancy(ctx, p, filter)
		if err == nil || got != nil {
			t.Fatalf("candidate query must fail closed: %v %v", got, err)
		}
		return err // Roll back the synthetic rename.
	})
	if err == nil {
		t.Fatal("missing candidate query error")
	}
}
