package practice

import (
	"context"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestCreatesReplayByIdempotencyKey: a retried phone, email, party, note or conflict
// record create makes one row and answers it again; the same key with another body conflicts; and one key
// sent to two routes is two saved requests.
func TestCreatesReplayByIdempotencyKey(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	area := makeArea(t, svc, admin, "Probate")
	matter := makeMatter(t, svc, staff, area, "Replay estate", "")
	contact, err := svc.CreateContact(ctx, staff, ContactInput{Kind: KindPerson, GivenName: "Pat", FamilyName: "Lee"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path  string
		body, other map[string]any
	}{
		{"phone", "/api/v1/contact-phones", map[string]any{"contact_id": contact.ID, "label": "mobile", "phone": "+16605550101"}, map[string]any{"contact_id": contact.ID, "label": "mobile", "phone": "+16605550102"}},
		{"email", "/api/v1/contact-emails", map[string]any{"contact_id": contact.ID, "label": "home", "email": "pat.lee@client.example"}, map[string]any{"contact_id": contact.ID, "label": "home", "email": "pat.other@client.example"}},
		{"party", "/api/v1/matter-parties", map[string]any{"matter_id": matter.ID, "contact_id": contact.ID, "role": "client", "primary": true}, map[string]any{"matter_id": matter.ID, "contact_id": contact.ID, "role": "client", "primary": false}},
		{"note", "/api/v1/notes", map[string]any{"matter_id": matter.ID, "title": "Intake call", "body": "Called about the estate."}, map[string]any{"matter_id": matter.ID, "title": "Another call", "body": "Called again."}},
		{"conflict record", "/api/v1/conflict-records", map[string]any{"name": "Riley Opponent", "relationship": "opposing party", "matter_id": matter.ID}, map[string]any{"name": "Rowan Opponent", "relationship": "opposing party", "matter_id": matter.ID}},
	}
	for _, tc := range cases {
		// One key for every route: each route keeps its own saved request.
		code, first := postJSON(t, svc, staff, tc.path, tc.body, "one-key")
		if code != http.StatusCreated {
			t.Fatalf("%s create: %d %s", tc.name, code, first)
		}
		if code, again := postJSON(t, svc, staff, tc.path, tc.body, "one-key"); code != http.StatusCreated || again != first {
			t.Fatalf("%s retry: %d %s, first %s", tc.name, code, again, first)
		}
		if code, body := postJSON(t, svc, staff, tc.path, tc.other, "one-key"); code != http.StatusConflict {
			t.Fatalf("%s different body: %d %s", tc.name, code, body)
		}
		if code, body := postJSON(t, svc, attorney, tc.path, tc.body, "one-key"); code != http.StatusConflict {
			t.Fatalf("%s another person: %d %s", tc.name, code, body)
		}
	}
	if n := len(db.Phones(contact.ID)); n != 1 {
		t.Fatalf("%d phones, want 1", n)
	}
	if n := len(db.Emails(contact.ID)); n != 1 {
		t.Fatalf("%d emails, want 1", n)
	}
	if n := len(db.ConflictRecords()); n != 1 {
		t.Fatalf("%d conflict records, want 1", n)
	}
}

// TestHandOverIdem: the saved requests move from one person to another together or not
// at all, and a second call changes nothing.
func TestHandOverIdem(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	admin := person(tid(1), domain.RoleAdmin)
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	const module = "intake-a"
	staff.ModuleID, attorney.ModuleID, admin.ModuleID = module, module, module

	in := ContactInput{Kind: KindPerson, GivenName: "Pat", FamilyName: "Lee", IdempotencyKey: "k:contact"}
	contact, err := svc.CreateContact(ctx, staff, in)
	if err != nil {
		t.Fatal(err)
	}
	phone, err := svc.AddPhoneOnce(ctx, staff, "k:phone", contact.ID, "mobile", "+16605550101", "", false)
	if err != nil {
		t.Fatal(err)
	}
	address := domain.ContactAddress{ContactID: contact.ID, Line1: "1 Main St", City: "Kirksville"}
	if _, err := svc.AddAddressOnce(ctx, staff, address, "k:address"); err != nil {
		t.Fatal(err)
	}
	item := func(path, key, mod string) IdemHandover {
		t.Helper()
		h, ok := IdemHandoverFor(http.MethodPost, path, key, mod)
		if !ok {
			t.Fatalf("%s keeps no saved request", path)
		}
		return h
	}
	items := []IdemHandover{
		item("/api/v1/contacts", "k:contact", module),
		item("/api/v1/contact-phones", "k:phone", module),
		item("/api/v1/contact-addresses", "k:address", module),
		item("/api/v1/notes", "k:never-sent", module),
	}
	if _, ok := IdemHandoverFor(http.MethodPatch, "/api/v1/matters/"+string(tid(9)), "k", module); ok {
		t.Fatal("a matter update keeps no saved request")
	}

	// Another person's key, another module's key and a running request each refuse the
	// whole list and move nothing.
	if _, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, GivenName: "Sam", FamilyName: "Roe", IdempotencyKey: "k:admin"}); err != nil {
		t.Fatal(err)
	}
	stillStaff := func(what string) {
		t.Helper()
		for _, key := range []string{"k:contact", idemScoped(opCreatePhone, "k:phone"), "k:address"} {
			if rec, ok := db.IdemGet(key); !ok || rec.Actor != staff.UserID {
				t.Fatalf("%s: %s moved to %s", what, key, rec.Actor)
			}
		}
	}
	if _, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, append(items[:3:3], item("/api/v1/contacts", "k:admin", module))); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("another person's key: %v", err)
	}
	stillStaff("another person's key")
	if _, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, append(items[:2:2], item("/api/v1/contact-addresses", "k:address", "intake-b"))); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("another module's key: %v", err)
	}
	stillStaff("another module's key")
	running := idemRecord{Actor: staff.UserID, Op: "create_matter", Fingerprint: "x"}
	if _, _, err := db.IdemClaim(ctx, "k:matter", running); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, append(items[:3:3], item("/api/v1/matters", "k:matter", module))); !isCode(err, domain.CodeRequestRunning) {
		t.Fatalf("a running request: %v", err)
	}
	stillStaff("a running request")
	db.IdemAbort("k:matter", running)

	check, err := svc.IdemHandoverCheck(ctx, staff.UserID, attorney.UserID, items)
	if err != nil {
		t.Fatal(err)
	}
	stillStaff("a check")
	moved, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, items)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, true, true, false} {
		if moved[i].Found != want || moved[i].Moved != want || check[i].Moved != want {
			t.Fatalf("item %d: moved %+v, check %+v", i, moved[i], check[i])
		}
	}
	if len(moved[0].Contacts) != 1 || moved[0].Contacts[0] != contact.ID || len(moved[1].Contacts) != 1 || moved[1].Contacts[0] != contact.ID {
		t.Fatalf("the answers name %v and %v, want the contact", moved[0].Contacts, moved[1].Contacts)
	}

	// The new person's repeat answers the first rows; the first person's is refused.
	if again, err := svc.CreateContact(ctx, attorney, in); err != nil || again.ID != contact.ID {
		t.Fatalf("new person's contact repeat: %v %v", again.ID, err)
	}
	if again, err := svc.AddPhoneOnce(ctx, attorney, "k:phone", contact.ID, "mobile", "+16605550101", "", false); err != nil || again.ID != phone.ID {
		t.Fatalf("new person's phone repeat: %v %v", again.ID, err)
	}
	if _, err := svc.AddPhoneOnce(ctx, attorney, "k:phone", contact.ID, "mobile", "+16605550109", "", false); !isCode(err, domain.CodeConflict) {
		t.Fatalf("new person's changed phone: %v", err)
	}
	if _, err := svc.CreateContact(ctx, staff, in); !isCode(err, domain.CodeConflict) {
		t.Fatalf("first person's contact repeat: %v", err)
	}
	if _, err := svc.AddAddressOnce(ctx, staff, address, "k:address"); !isCode(err, domain.CodeConflict) {
		t.Fatalf("first person's address repeat: %v", err)
	}
	if n := len(db.Phones(contact.ID)); n != 1 {
		t.Fatalf("%d phones, want 1", n)
	}
	if n := len(svc.db.Addresses(contact.ID)); n != 1 {
		t.Fatalf("%d addresses, want 1", n)
	}
	if contact, err := svc.GetContact(ctx, admin, contact.ID); err != nil || contact.CreatedBy != staff.UserID {
		t.Fatalf("the contact's creator changed: %v %v", contact.CreatedBy, err)
	}

	// The same call again finds them with the new person and changes nothing.
	again, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, items)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, true, true, false} {
		if again[i].Found != want || again[i].Moved {
			t.Fatalf("second call, item %d: %+v", i, again[i])
		}
	}
}

// TestHandOverConflictRecord: a conflict record's saved request is handed over like the
// others. The new person's repeat answers the first record, the first person's is
// refused, and there is one record.
func TestHandOverConflictRecord(t *testing.T) {
	svc, db := newSvc(t)
	ctx := context.Background()
	attorney := person(tid(2), domain.RoleAttorney)
	staff := person(tid(3), domain.RoleStaff)
	putUser(t, db, attorney, "Ada Attorney")
	const module = "intake-a"
	staff.ModuleID, attorney.ModuleID = module, module
	in := ConflictInput{Name: "Riley Opponent", Relationship: "opposing party"}
	first, err := svc.CreateConflictOnce(ctx, staff, "k:conflict", in)
	if err != nil {
		t.Fatal(err)
	}
	item, ok := IdemHandoverFor(http.MethodPost, "/api/v1/conflict-records", "k:conflict", module)
	if !ok {
		t.Fatal("a conflict record create keeps no saved request")
	}
	if _, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, []IdemHandover{{Key: item.Key, Op: item.Op, Module: "intake-b"}}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("another module's hand-over: %v", err)
	}
	moved, err := svc.HandOverIdem(ctx, staff.UserID, attorney.UserID, []IdemHandover{item})
	if err != nil || !moved[0].Moved {
		t.Fatalf("hand-over: %+v %v", moved, err)
	}
	if again, err := svc.CreateConflictOnce(ctx, attorney, "k:conflict", in); err != nil || again.ID != first.ID {
		t.Fatalf("the new person's repeat: %+v %v, want record %s", again, err, first.ID)
	}
	if _, err := svc.CreateConflictOnce(ctx, staff, "k:conflict", in); !isCode(err, domain.CodeConflict) {
		t.Fatalf("the first person's repeat after the hand-over: %v", err)
	}
	if n := len(db.ConflictRecords()); n != 1 {
		t.Fatalf("%d conflict records, want 1", n)
	}
}
