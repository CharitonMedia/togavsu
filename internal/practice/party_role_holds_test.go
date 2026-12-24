package practice

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Changing a client to another role runs the money checks Remove runs. Otherwise a client
// who holds trust money, or the only client on an unpaid invoice, could be made a witness
// and then removed.
func TestUpdatePartyOutOfClientRoleChecksMoney(t *testing.T) {
	ctx := context.Background()
	svc, _ := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(3), domain.RoleStaff)
	area := makeArea(t, svc, admin, "Probate")
	client := func(family string) domain.ID {
		t.Helper()
		c, err := svc.CreateContact(ctx, staff, ContactInput{Kind: KindPerson, GivenName: "Pat", FamilyName: family})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	link := func(matter, contact domain.ID, role string) domain.MatterParty {
		t.Helper()
		row, err := svc.AddParty(ctx, staff, matter, PartyInput{ContactID: contact, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	role := func(party domain.MatterParty, role string) error {
		_, err := svc.UpdateParty(ctx, staff, party.ID, PartyInput{ContactID: party.ContactID, Role: role, Notes: "edited"})
		return err
	}
	refused := func(err error, words ...string) {
		t.Helper()
		if !isCode(err, domain.CodeConflict) {
			t.Fatalf("want a conflict, got %v", err)
		}
		for _, word := range words {
			if !strings.Contains(err.Error(), word) {
				t.Fatalf("the refusal lacks %q: %v", word, err)
			}
		}
	}

	// Trust money: the holds trust and billing report keep the client link.
	held := map[domain.ID]bool{}
	svc.SetPartyHolds(func(_ context.Context, _, contact domain.ID) ([]string, error) {
		if held[contact] {
			return []string{"a trust balance of $500.00"}, nil
		}
		return nil, nil
	}, nil)
	trusted := makeMatter(t, svc, staff, area, "Trusted", "").ID
	holder := client("Holder")
	party := link(trusted, holder, "client")
	held[holder] = true
	refused(role(party, "witness"), "Pat Holder can't stop being a client on this matter", "a trust balance of $500.00", "Settle that first.")
	if got, err := svc.db.Party(ctx, party.ID); err != nil || got.Role != "client" || got.Notes != "" {
		t.Fatalf("a refused edit changed the party: %+v %v", got, err)
	}
	// An edit that keeps the client role isn't checked.
	if err := role(party, "client"); err != nil {
		t.Fatal(err)
	}
	// A second client link for the same person carries the money, so the first may change.
	link(trusted, holder, "client")
	if err := role(party, "witness"); err != nil {
		t.Fatal(err)
	}

	// The only client on an unpaid invoice.
	billed := makeMatter(t, svc, staff, area, "Billed", "").ID
	only := link(billed, client("Only"), "client")
	if err := svc.db.PutInvoice(ctx, domain.Invoice{Meta: domain.Meta{ID: tid(900)}, MatterID: billed, Number: "INV-900", Status: "sent", BalanceDueCents: 250_00}); err != nil {
		t.Fatal(err)
	}
	refused(role(only, "witness"), "Pat Only can't stop being a client", "an unpaid invoice on this matter, which has no other client")
	link(billed, client("Second"), "client")
	if err := role(only, "witness"); err != nil {
		t.Fatal(err)
	}

	// Someone with no money on the matter changes role freely, and a witness becomes a
	// client with no check.
	free := makeMatter(t, svc, staff, area, "Free", "").ID
	plain := link(free, client("Plain"), "client")
	if err := role(plain, "witness"); err != nil {
		t.Fatal(err)
	}
	held[plain.ContactID] = true
	if err := role(plain, "client"); err != nil {
		t.Fatal(err)
	}
}
