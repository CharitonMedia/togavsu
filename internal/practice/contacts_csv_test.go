package practice

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestContactsCSVUsesContactVisibilityAndNeutralizesFormulas(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	link, err := f.svc.CreateField(ctx, f.admin, FieldDef{RecordType: RecordContact, Label: "Related contact", FieldType: FieldContact})
	if err != nil {
		t.Fatal(err)
	}
	otherLink, err := f.svc.CreateField(ctx, f.admin, FieldDef{RecordType: RecordContact, Label: "Other contact", FieldType: FieldContact})
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Other person"})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Walled client"})
	if err != nil {
		t.Fatal(err)
	}
	visible, err := f.svc.CreateContact(ctx, f.staff, ContactInput{
		Kind: KindPerson, FullName: "=Example, Person", Archived: true,
		Custom: []CustomInput{
			{DefinitionID: f.employer.ID, Value: "Example Firm"},
			{DefinitionID: link.ID, Value: string(hidden.ID)},
			{DefinitionID: otherLink.ID, Value: string(other.ID)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddPhone(ctx, f.staff, visible.ID, "work", "+16605550100", "2000-01-01", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddParty(ctx, f.staff, f.matter.ID, PartyInput{ContactID: hidden.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetWall(ctx, f.admin, f.matter.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}

	const download = "/api/v1/contacts?format=csv"
	if page := getHTML(t, f.svc, f.staff, "/practice/contacts"); !strings.Contains(page, `href="`+download+`"`) {
		t.Fatal("Contacts page is missing the CSV download link")
	}
	res := httptest.NewRecorder()
	req := authReq(http.MethodGet, download+"&q=example", nil, f.staff)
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
	cells := map[string]string{}
	for i, column := range rows[0] {
		cells[column] = rows[1][i]
	}
	if got := cells["Employer ["+string(f.employer.ID)+"]"]; got != "Example Firm" {
		t.Fatalf("exported employer = %q", got)
	}
	if got, ok := cells["Related contact ["+string(link.ID)+"]"]; !ok || got != "" {
		t.Fatal("export must include the linked contact column with the walled reference omitted")
	}
	if got := cells["Other contact ["+string(otherLink.ID)+"]"]; got != string(other.ID) {
		t.Fatalf("exported visible contact outside the filter = %q", got)
	}
	if !auditHas(f.db.Audits(), "contact_export", "download") {
		t.Fatal("missing export audit entry")
	}
}
