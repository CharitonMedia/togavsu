package practice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestClientRefusedStaffPracticeScreens(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(1), domain.RoleAdmin)
	staff := person(tid(3), domain.RoleStaff)
	client := person(tid(4), domain.RoleClient)
	putUser(t, db, admin, "Ann Admin")
	putUser(t, db, staff, "Sam Staff")
	contact, err := svc.CreateContact(context.Background(), staff, ContactInput{Kind: "person", GivenName: "Cora", FamilyName: "Client"})
	if err != nil {
		t.Fatal(err)
	}
	roles, _ := domain.MarshalRoles(client.Roles)
	if err := db.PutUser(context.Background(), domain.User{Meta: domain.Meta{ID: client.UserID}, Name: "Cora Client", Roles: roles, Active: true, ContactID: contact.ID}); err != nil {
		t.Fatal(err)
	}
	area := makeArea(t, svc, admin, "Probate")
	matter := makeMatter(t, svc, staff, area, "Estate of Hale", staff.UserID)
	if _, err := svc.AddParty(context.Background(), staff, matter.ID, PartyInput{ContactID: contact.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}

	h := testHandler(t, svc)
	get := func(p domain.Principal, path string) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		h.Routes().ServeHTTP(res, authReq(http.MethodGet, path, nil, p))
		return res
	}

	for _, path := range []string{"/practice/matters", "/practice/areas", "/practice/contacts", "/practice/contacts/new", "/practice/notes"} {
		res := get(client, path)
		if res.Code != http.StatusNotFound {
			t.Errorf("client GET %s: %d %s", path, res.Code, res.Body.String())
		}
		if strings.Contains(res.Body.String(), "Estate of Hale") || strings.Contains(res.Body.String(), "New person") {
			t.Errorf("client GET %s leaked staff content", path)
		}
		if staffRes := get(staff, path); staffRes.Code != http.StatusOK {
			t.Errorf("staff GET %s: %d", path, staffRes.Code)
		}
		if adminRes := get(admin, path); adminRes.Code != http.StatusOK {
			t.Errorf("admin GET %s: %d", path, adminRes.Code)
		}
	}
}
