package practice

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A refused Details field save goes back to the matter page with the field open and its
// plain message beside it, not a problem+json body.
func TestMatterFieldErrorShowsBesideField(t *testing.T) {
	f := newContactFixture(t)
	path := "/practice/matters/" + string(f.matter.ID)
	code, location, body := postPage(t, f.svc, f.attorney, path+"/field", url.Values{"field": {"flat_fee"}, "value": {"lots"}})
	if code != http.StatusSeeOther || strings.Contains(body, "problem") {
		t.Fatalf("refused field save: %d %s %s", code, location, body)
	}
	u, err := url.Parse(location)
	if err != nil || u.Path != path || u.Query().Get("field") != "flat_fee" || u.Query().Get("field_error") == "" {
		t.Fatalf("redirect %q", location)
	}
	page := getHTML(t, f.svc, f.attorney, strings.TrimSuffix(location, "#details"))
	row := page[strings.Index(page, `data-field="flat_fee"`):]
	row = row[:strings.Index(row, "</form>")]
	if !strings.Contains(row, `role="alert"`) || !strings.Contains(row, "Enter a dollar amount like 1,500.00.") || !strings.Contains(row, `aria-invalid="true"`) {
		t.Fatalf("field error not beside the field: %s", row)
	}
	if !strings.Contains(row, "<details class=\"field-edit\" open>") {
		t.Fatal("the refused field must stay open")
	}
	// The flat fee saves from the same row.
	code, location, _ = postPage(t, f.svc, f.attorney, path+"/field", url.Values{"field": {"flat_fee"}, "value": {"1,500.00"}})
	if code != http.StatusSeeOther || strings.Contains(location, "field_error") {
		t.Fatalf("flat fee save: %d %s", code, location)
	}
	if m, err := f.svc.GetMatter(t.Context(), f.attorney, f.matter.ID); err != nil || m.Matter.FlatFeeCents != 1500_00 {
		t.Fatalf("flat fee not saved: %+v %v", m.Matter.FlatFeeCents, err)
	}
}

// An accountant posting an SSN gets the app's not-allowed page, with the 403 kept.
func TestIdentifierRefusalIsAPage(t *testing.T) {
	f := newContactFixture(t)
	c, err := f.svc.CreateContact(t.Context(), f.staff, ContactInput{Kind: KindPerson, GivenName: "Open", FamilyName: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	accountant := person(tid(31), domain.RoleAccountant)
	code, _, body := postPage(t, f.svc, accountant, "/practice/contacts/"+string(c.ID)+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}})
	if code != http.StatusForbidden {
		t.Fatalf("accountant set an SSN: %d", code)
	}
	if strings.Contains(body, `"code"`) || !strings.Contains(body, "Your role can't add or replace an SSN or EIN.") || !strings.Contains(body, "Back to the contact") {
		t.Fatalf("refusal is not the not-allowed page: %s", body)
	}
}

// A field error link the app didn't make can't put its own words on the page: it
// shows a fixed line, and a real one moved to another field does the same.
func TestMatterFieldErrorLinkCantBeCrafted(t *testing.T) {
	f := newContactFixture(t)
	path := "/practice/matters/" + string(f.matter.ID)
	_, location, _ := postPage(t, f.svc, f.attorney, path+"/field", url.Values{"field": {"flat_fee"}, "value": {"lots"}})
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	real := u.Query()
	crafted := url.Values{"tab": {"overview"}, "field": {"flat_fee"}, "field_error": {"Your account is locked. Call 555-0100."}, "field_check": {real.Get("field_check")}}
	moved := url.Values{"tab": {"overview"}, "field": {"matter_rate"}, "field_error": {real.Get("field_error")}, "field_check": {real.Get("field_check")}}
	for name, q := range map[string]url.Values{"crafted text": crafted, "moved field": moved} {
		page := getHTML(t, f.svc, f.attorney, path+"?"+q.Encode())
		field := q.Get("field")
		row := page[strings.Index(page, `data-field="`+field+`"`):]
		row = row[:strings.Index(row, "</form>")]
		if strings.Contains(page, "Call 555-0100") || !strings.Contains(row, template.HTMLEscapeString(fieldErrorFallback)) {
			t.Fatalf("%s: %s", name, row)
		}
	}
}
