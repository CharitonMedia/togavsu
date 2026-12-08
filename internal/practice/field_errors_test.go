package practice

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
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

// Staff posting an SSN get the app's not-allowed page, with the 403 kept.
func TestIdentifierRefusalIsAPage(t *testing.T) {
	f := newContactFixture(t)
	c, err := f.svc.CreateContact(t.Context(), f.staff, ContactInput{Kind: KindPerson, GivenName: "Open", FamilyName: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	code, _, body := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(c.ID)+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}})
	if code != http.StatusForbidden {
		t.Fatalf("staff set an SSN: %d", code)
	}
	if strings.Contains(body, `"code"`) || !strings.Contains(body, "Only an attorney can add or replace an SSN or EIN.") || !strings.Contains(body, "Back to the contact") {
		t.Fatalf("refusal is not the not-allowed page: %s", body)
	}
}
