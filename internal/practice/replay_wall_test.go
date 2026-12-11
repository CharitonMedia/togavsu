package practice

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A saved answer to a repeated Idempotency-Key goes through the matter wall again:
// someone walled out after the first request gets not_found, an admin off the wall gets
// the answer, and someone still on the wall gets it too.
func TestIdempotentReplayChecksTheWall(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, admin, "Avery Admin")
	putUser(t, db, attorney, "Ada Attorney")
	putUser(t, db, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")
	create := func(p domain.Principal, key string) (domain.Matter, error) {
		return svc.CreateMatter(ctx, p, MatterInput{Name: "Synthetic replay " + key, PracticeAreaID: area, BillingType: BillingHourly, IdempotencyKey: key})
	}
	first := map[string]domain.Matter{}
	for key, p := range map[string]domain.Principal{"staff-key": staff, "admin-key": admin, "attorney-key": attorney} {
		m, err := create(p, key)
		if err != nil {
			t.Fatal(key, err)
		}
		first[key] = m
	}
	for _, key := range []string{"staff-key", "admin-key", "attorney-key"} {
		if err := svc.SetWall(ctx, admin, first[key].ID, []domain.ID{attorney.UserID}); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := create(staff, "staff-key"); !isCode(err, domain.CodeNotFound) || m.ID != "" {
		t.Fatalf("staff walled out after the first request got the saved answer: %+v %v", m, err)
	}
	if m, err := create(admin, "admin-key"); err != nil || m.ID != first["admin-key"].ID {
		t.Fatalf("admin off the wall: %+v %v", m, err)
	}
	if m, err := create(attorney, "attorney-key"); err != nil || m.ID != first["attorney-key"].ID {
		t.Fatalf("attorney on the wall: %+v %v", m, err)
	}
	if n := len(db.Matters()); n != 3 {
		t.Fatalf("a replay wrote: %d matters", n)
	}

	// A contact on a walled matter: its saved answer names no matter, but staff walled
	// out of the contact's only matter don't get it again; an admin does.
	walledMatter := first["staff-key"].ID
	contacts := map[string]domain.Contact{}
	for key, p := range map[string]domain.Principal{"staff-contact": staff, "admin-contact": admin} {
		c, err := svc.CreateContact(ctx, p, ContactInput{Kind: "person", GivenName: "Synthetic", FamilyName: "Replay " + key, IdempotencyKey: key})
		if err != nil {
			t.Fatal(key, err)
		}
		if _, err := svc.AddParty(ctx, attorney, walledMatter, PartyInput{ContactID: c.ID, Role: "client"}); err != nil {
			t.Fatal(key, err)
		}
		contacts[key] = c
	}
	recreate := func(p domain.Principal, key string) (domain.Contact, error) {
		return svc.CreateContact(ctx, p, ContactInput{Kind: "person", GivenName: "Synthetic", FamilyName: "Replay " + key, IdempotencyKey: key})
	}
	if c, err := recreate(staff, "staff-contact"); !isCode(err, domain.CodeNotFound) || c.ID != "" {
		t.Fatalf("staff walled out of the contact's matter got the saved contact: %+v %v", c, err)
	}
	if c, err := recreate(admin, "admin-contact"); err != nil || c.ID != contacts["admin-contact"].ID {
		t.Fatalf("admin replay of a walled contact: %+v %v", c, err)
	}
}
