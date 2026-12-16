package practice

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestContactsCSVUsesContactVisibilityAndNeutralizesFormulas(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	visible, err := f.svc.CreateContact(ctx, f.staff, ContactInput{
		Kind: KindPerson, FullName: "=Example, Person", Archived: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddPhone(ctx, f.staff, visible.ID, "work", "+16605550100", "2000-01-01", true); err != nil {
		t.Fatal(err)
	}
	hidden, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Walled client"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddParty(ctx, f.staff, f.matter.ID, PartyInput{ContactID: hidden.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetWall(ctx, f.admin, f.matter.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}

	res := httptest.NewRecorder()
	req := authReq(http.MethodGet, "/practice/contacts?format=csv", nil, f.staff)
	testHandler(t, f.svc).Routes().ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Header().Get("Content-Disposition") != `attachment; filename="contacts.csv"` {
		t.Fatalf("download response %d: %s", res.Code, res.Body.String())
	}
	rows, err := csv.NewReader(res.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1][0] != string(visible.ID) || rows[1][2] != "'=Example, Person" ||
		rows[1][8] != "'+16605550100" || rows[1][9] != "true" {
		t.Fatalf("unexpected contact export: %#v", rows)
	}
	if !auditHas(f.db.Audits(), "contact_export", "download") {
		t.Fatal("missing export audit entry")
	}
}
