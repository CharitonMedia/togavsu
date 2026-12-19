package practice

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// postPage posts a form and returns the status, the redirect target and the body.
func postPage(t *testing.T, svc *Service, p domain.Principal, path string, form url.Values) (int, string, string) {
	t.Helper()
	code, location, body, _ := postPageWithCSRF(t, svc, p, path, form)
	return code, location, body
}

// postPageWithCSRF is postPage that also returns the CSRF token sent with the
// request, which the server reuses on any page it renders in response.
func postPageWithCSRF(t *testing.T, svc *Service, p domain.Principal, path string, form url.Values) (int, string, string, string) {
	t.Helper()
	token, _ := csrf(t, svc, p, "/practice/contacts")
	form.Set("csrf", token)
	h := testHandler(t, svc)
	req := authReq(http.MethodPost, path, strings.NewReader(form.Encode()), p)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, req)
	return res.Code, res.Header().Get("Location"), res.Body.String(), token
}

func getCode(t *testing.T, svc *Service, p domain.Principal, path string) int {
	t.Helper()
	res := httptest.NewRecorder()
	testHandler(t, svc).Routes().ServeHTTP(res, authReq(http.MethodGet, path, nil, p))
	return res.Code
}

func createdContact(t *testing.T, svc *Service, location string) domain.ID {
	t.Helper()
	id, ok := strings.CutPrefix(location, "/practice/contacts/")
	if !ok || id == "" || strings.ContainsAny(id, "?#/") {
		t.Fatalf("redirect %q", location)
	}
	return domain.ID(id)
}

type contactFixture struct {
	svc                    *Service
	db                     *Memory
	admin, attorney, staff domain.Principal
	area                   domain.ID
	matter, other          domain.Matter
	// The contact custom fields the fixture defines: details such as
	// gender, marital status, citizenship and employer are not core contact columns.
	gender, marital, citizen, employer FieldDef
}

func newContactFixture(t *testing.T) contactFixture {
	t.Helper()
	svc, db := newSvc(t)
	f := contactFixture{
		svc: svc, db: db, admin: person(tid(1), domain.RoleAdmin),
		attorney: person(tid(2), domain.RoleAttorney), staff: person(tid(3), domain.RoleStaff),
	}
	putUser(t, db, f.attorney, "Ada Attorney")
	putUser(t, db, f.admin, "Abe Admin")
	f.area = makeArea(t, svc, f.admin, "Probate")
	for _, def := range []struct {
		to *FieldDef
		in FieldDef
	}{
		{&f.gender, FieldDef{Label: "Gender", FieldType: FieldPickList, Options: []string{"Male", "Female"}, SortOrder: 1}},
		{&f.marital, FieldDef{Label: "Marital status", FieldType: FieldPickList, Options: []string{"Single", "Married", "Widowed"}, SortOrder: 2}},
		{&f.citizen, FieldDef{Label: "US citizen", FieldType: FieldBoolean, SortOrder: 3}},
		{&f.employer, FieldDef{Label: "Employer", FieldType: FieldText, SortOrder: 4}},
	} {
		def.in.RecordType = RecordContact
		made, err := svc.CreateField(context.Background(), f.admin, def.in)
		if err != nil {
			t.Fatal(err)
		}
		*def.to = made
	}
	f.matter = makeMatter(t, svc, f.attorney, f.area, "Estate of Vale", "")
	f.other = makeMatter(t, svc, f.attorney, f.area, "Guardianship of Reyes", "")
	return f
}

func cf(def FieldDef) string { return "cf_" + string(def.ID) }

// customValue is a contact's stored value for one custom field.
func customValue(t *testing.T, svc *Service, p domain.Principal, contact domain.ID, def FieldDef) string {
	t.Helper()
	fields, err := svc.CustomFields(context.Background(), p, RecordContact, contact, domain.ID(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fields {
		if f.DefinitionID == def.ID {
			return f.Value
		}
	}
	t.Fatalf("custom field %s not shown", def.Label)
	return ""
}

func TestNewContactFormCreatesPersonWithDetails(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	const secret = "123-45-6789"
	form := getHTML(t, f.svc, f.attorney, "/practice/contacts/new")
	identity := form[strings.Index(form, `id="contact-new-identity"`):strings.Index(form, `id="contact-new-info"`)]
	for _, want := range []string{"Gender", "Marital status", "US citizen", "Employer", `name="` + cf(f.marital) + `"`, `name="` + cf(f.citizen) + `"`, "Widowed"} {
		if !strings.Contains(identity, want) {
			t.Fatalf("new person form's identity section lacks custom field %q", want)
		}
	}
	for _, want := range []string{"Create person", "Prefix", "Middle name", `name="ssn_ein"`, "Attach to a matter with a role", "Estate of Vale"} {
		if !strings.Contains(form, want) {
			t.Fatalf("new person form lacks %q", want)
		}
	}
	for _, gone := range []string{`name="county_id"`, `name="gender"`, `name="marital_status"`, `name="employer"`} {
		if strings.Contains(form, gone) {
			t.Fatalf("new person form still has core field %q", gone)
		}
	}
	if staffForm := getHTML(t, f.svc, f.staff, "/practice/contacts/new"); !strings.Contains(staffForm, `name="ssn_ein"`) {
		t.Fatal("staff form doesn't offer the SSN")
	}
	code, location, body := postPage(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"person"}, "prefix": {"Ms."}, "given_name": {"Ida"}, "middle_name": {"June"}, "family_name": {"Vale"},
		"suffix": {"Jr."}, "preferred_name": {"Junie"}, "also_known_as": {"Ida Marsh"}, "date_of_birth": {"1961-03-04"},
		cf(f.gender): {"Female"}, cf(f.marital): {"Widowed"}, cf(f.citizen): {"true"}, cf(f.employer): {"Kirksville Schools"},
		"ssn_ein": {secret}, "email": {"ida@example.com"},
		"phone_1": {"(660) 555-0101"}, "phone_1_label": {"cell"}, "phone_2": {"660 555 0102"}, "phone_2_label": {"work"},
		"primary_phone": {"2"}, "line1": {"9 Oak St"}, "city": {"Kirksville"},
		"region": {"MO"}, "postal_code": {"63501"}, "matter": {"Estate of Vale"}, "role": {"client"},
	})
	if code != http.StatusSeeOther {
		t.Fatalf("create %d %s", code, body)
	}
	id := createdContact(t, f.svc, location)
	stored, err := f.svc.db.Contact(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FullName != "Ms. Ida June Vale Jr." || stored.PreferredName != "Junie" || stored.AlsoKnownAs != "Ida Marsh" ||
		stored.DateOfBirth != "1961-03-04" {
		t.Fatalf("%+v", stored)
	}
	for def, want := range map[*FieldDef]string{&f.gender: "Female", &f.marital: "Widowed", &f.citizen: "true", &f.employer: "Kirksville Schools"} {
		if got := customValue(t, f.svc, f.attorney, id, *def); got != want {
			t.Fatalf("%s = %q, want %q", def.Label, got, want)
		}
	}
	if !strings.HasPrefix(stored.SSNEINCiphertext, sealPrefix) || strings.Contains(stored.SSNEINCiphertext, secret) {
		t.Fatalf("SSN not sealed: %q", stored.SSNEINCiphertext)
	}
	phones, _ := f.svc.CurrentPhones(ctx, f.attorney, id)
	if len(phones) != 2 || phones[0].PhoneE164 != "+16605550102" || !phones[0].Primary || phones[0].Label != "work" || phones[1].Primary {
		t.Fatalf("%+v", phones)
	}
	emails, _ := f.svc.CurrentEmails(ctx, f.attorney, id)
	addresses, _ := f.svc.CurrentAddresses(ctx, f.attorney, id)
	if len(emails) != 1 || emails[0].Email != "ida@example.com" || !emails[0].Primary ||
		len(addresses) != 1 || addresses[0].City != "Kirksville" || !addresses[0].Primary {
		t.Fatalf("%+v %+v", emails, addresses)
	}
	parties, err := f.svc.ListParties(ctx, f.attorney, f.matter.ID, id)
	if err != nil || len(parties) != 1 || parties[0].Role != "client" {
		t.Fatal(err, parties)
	}
	page := getHTML(t, f.svc, f.attorney, "/practice/contacts/"+string(id))
	for _, want := range []string{`data-panel="contact.identity"`, `data-panel="contact.info"`, `data-panel="contact.matters"`,
		`data-panel="contact.custom_fields"`, `data-panel="contact.history"`, "Goes by Junie",
		"***-**-6789", "Estate of Vale", "(660) 555-0102", "(660) 555-0101", "tel:&#43;16605550102", "ida@example.com", "Save contact", "Archive contact", "Edit history"} {
		if !strings.Contains(page, want) {
			t.Fatalf("contact page lacks %q", want)
		}
	}
	idPanel := page[strings.Index(page, `id="panel-contact-identity"`):strings.Index(page, `id="panel-contact-info"`)]
	for _, want := range []string{"Details", "Gender", "Female", "Marital status", "Widowed", "US citizen", "Yes", "Kirksville Schools", `name="panel" value="identity"`} {
		if !strings.Contains(idPanel, want) {
			t.Fatalf("identity panel lacks custom field %q", want)
		}
	}
	if strings.Contains(page, `name="county_id"`) || strings.Contains(page, " County") {
		t.Fatal("contact page still offers an address county")
	}
	// Attorneys, staff and admins see the SSN masked to its last four, with Show.
	for _, who := range []domain.Principal{f.attorney, f.staff, f.admin} {
		shown := getHTML(t, f.svc, who, "/practice/contacts/"+string(id))
		if strings.Contains(shown, secret) || !strings.Contains(shown, "***-**-6789") || !strings.Contains(shown, `/identifier/show"`) {
			t.Fatalf("%v page: SSN not masked with Show", who.Roles)
		}
	}
	// Show draws the full number for staff and logs the view in the contact's history.
	code, _, shownPage := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(id)+"/identifier/show", url.Values{})
	if code != http.StatusOK || !strings.Contains(shownPage, secret) {
		t.Fatalf("staff Show %d: full SSN not shown", code)
	}
	history, err := f.svc.History(ctx, f.attorney, "contact", id)
	if err != nil {
		t.Fatal(err)
	}
	viewed := false
	for _, h := range history {
		if h.Field == "ssn_ein_viewed" && h.New == "SSN viewed" {
			viewed = true
		}
	}
	if !viewed {
		t.Fatalf("Show left no history row: %+v", history)
	}
	if after := getHTML(t, f.svc, f.staff, "/practice/contacts/"+string(id)); strings.Contains(after, secret) {
		t.Fatal("the full SSN stayed on the page after Show")
	}
	status, api := getAPI(t, f.svc, f.attorney, "/api/v1/contacts/"+string(id))
	if status != 200 || !strings.Contains(api, `"value":"Widowed"`) || !strings.Contains(api, `"value":"Kirksville Schools"`) || !strings.Contains(api, `"prefix":"Ms."`) ||
		strings.Contains(api, `"marital_status":"`) || strings.Contains(api, `"employer":"`) {
		t.Fatalf("api %d %s", status, api)
	}
}

func TestNewContactFormCreatesOrganization(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	const secret = "12-3456789"
	form := getHTML(t, f.svc, f.attorney, "/practice/contacts/new?kind=organization")
	for _, want := range []string{"Create organization", "Legal name", "Entity type", "Formation state", "Formation date", "DBA", "EIN"} {
		if !strings.Contains(form, want) {
			t.Fatalf("organization form lacks %q", want)
		}
	}
	code, location, body := postPage(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"organization"}, "organization_name": {"Vale Holdings LLC"}, "entity_type": {"LLC"},
		"also_known_as": {"Vale Farms"}, "formation_state": {"MO"}, "formation_date": {"2015-04-01"}, "ssn_ein": {secret},
		"email": {"office@valefarms.example"}, "phone_1": {"+1 660 555 0199"}, "line1": {"1 Mill Rd"}, "city": {"Novinger"},
		"region": {"MO"}, "postal_code": {"63559"},
	})
	if code != http.StatusSeeOther {
		t.Fatalf("create %d %s", code, body)
	}
	id := createdContact(t, f.svc, location)
	stored, err := f.svc.db.Contact(ctx, id)
	if err != nil || stored.Kind != KindOrganization || stored.FullName != "Vale Holdings LLC" || stored.EntityType != "LLC" ||
		stored.AlsoKnownAs != "Vale Farms" || stored.FormationState != "MO" || stored.FormationDate != "2015-04-01" ||
		!strings.HasPrefix(stored.SSNEINCiphertext, sealPrefix) {
		t.Fatal(err, stored)
	}
	phones, _ := f.svc.CurrentPhones(ctx, f.attorney, id)
	if len(phones) != 1 || phones[0].PhoneE164 != "+16605550199" {
		t.Fatalf("%+v", phones)
	}
	page, token := getHTMLWithCSRF(t, f.svc, f.attorney, "/practice/contacts/"+string(id))
	for _, want := range []string{"Organization · LLC", "DBA Vale Farms", "Formed MO 2015-04-01", "EIN", "**-***6789", "office@valefarms.example"} {
		if !strings.Contains(page, want) {
			t.Fatalf("organization page lacks %q", want)
		}
	}
	if strings.Contains(page, secret) || pageShows(page, token, "3456789") {
		t.Fatal("page shows the EIN")
	}
}

func TestNewContactFormRefusalKeepsValuesButNeverTheSSN(t *testing.T) {
	f := newContactFixture(t)
	const secret = "987-65-4321"
	code, _, body, token := postPageWithCSRF(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"person"}, "given_name": {"Rhoda"}, "family_name": {"Quill"}, "ssn_ein": {secret}, "phone_1": {"12"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `value="Rhoda"`) || !strings.Contains(body, "Enter a phone number") {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, secret) || pageShows(body, token, "4321") {
		t.Fatal("refused form echoes the SSN")
	}
	for _, row := range f.svc.db.Contacts() {
		if row.FullName == "Rhoda Quill" {
			t.Fatal("refused form left a contact behind")
		}
	}
	// A custom field value the field does not take is refused the same way, before the
	// contact exists, and the form keeps what was typed.
	code, _, body = postPage(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"person"}, "given_name": {"Rhoda"}, "family_name": {"Quill"}, cf(f.employer): {"Quill Press"}, cf(f.marital): {"Eloped"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Marital status is not an option") ||
		!strings.Contains(body, `value="Quill Press"`) || !strings.Contains(body, "<option selected>Eloped</option>") {
		t.Fatalf("%d %s", code, body)
	}
	for _, row := range f.svc.db.Contacts() {
		if row.FullName == "Rhoda Quill" {
			t.Fatal("refused custom field left a contact behind")
		}
	}
	code, _, body = postPage(t, f.svc, f.staff, "/practice/contacts", url.Values{
		"kind": {"person"}, "given_name": {"Rhoda"}, "family_name": {"Quill"}, "ssn_ein": {secret},
	})
	if code != http.StatusSeeOther || strings.Contains(body, secret) {
		t.Fatalf("staff couldn't set an SSN: %d %s", code, body)
	}
}

func TestContactPageEditsPhonesEmailsAndAddresses(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Otto", FamilyName: "Brand"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	post := func(path string, form url.Values) {
		t.Helper()
		code, location, body := postPage(t, f.svc, f.staff, base+path, form)
		if code != http.StatusSeeOther || strings.Contains(location, "error=") {
			t.Fatalf("%s %d %s %s", path, code, location, body)
		}
	}

	post("/emails", url.Values{"email": {"otto@example.com"}, "label": {"home"}, "primary": {"1"}})
	post("/emails", url.Values{"email": {"otto@work.example"}, "label": {"work"}})
	emails, _ := f.svc.CurrentEmails(ctx, f.staff, row.ID)
	if len(emails) != 2 || emails[0].Email != "otto@example.com" || !emails[0].Primary {
		t.Fatalf("%+v", emails)
	}
	work := emails[1].ID
	post("/emails/"+string(work), url.Values{"email": {"o.brand@work.example"}, "label": {"work"}, "primary": {"1"}})
	emails, _ = f.svc.CurrentEmails(ctx, f.staff, row.ID)
	if len(emails) != 2 || emails[0].Email != "o.brand@work.example" || !emails[0].Primary || emails[1].Primary {
		t.Fatalf("edit did not move primary: %+v", emails)
	}
	post("/emails/"+string(emails[1].ID)+"/remove", url.Values{})
	emails, _ = f.svc.CurrentEmails(ctx, f.staff, row.ID)
	if len(emails) != 1 || emails[0].Email != "o.brand@work.example" {
		t.Fatalf("remove: %+v", emails)
	}

	post("/addresses", url.Values{"line1": {"4 Elm St"}, "city": {"Kirksville"}, "region": {"MO"}, "postal_code": {"63501"}})
	addresses, _ := f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(addresses) != 1 || addresses[0].Line1 != "4 Elm St" {
		t.Fatalf("%+v", addresses)
	}
	post("/addresses/"+string(addresses[0].ID), url.Values{"line1": {"40 Elm St"}, "line2": {"Apt 2"}, "city": {"Kirksville"}, "region": {"MO"}, "postal_code": {"63501"}, "primary": {"1"}})
	addresses, _ = f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(addresses) != 1 || addresses[0].Line1 != "40 Elm St" || addresses[0].Line2 != "Apt 2" || !addresses[0].Primary {
		t.Fatalf("edit: %+v", addresses)
	}
	page := getHTML(t, f.svc, f.staff, base)
	if !strings.Contains(page, "40 Elm St") || !strings.Contains(page, "o.brand@work.example") {
		t.Fatal(page)
	}
	post("/addresses/"+string(addresses[0].ID)+"/remove", url.Values{})
	if addresses, _ = f.svc.CurrentAddresses(ctx, f.staff, row.ID); len(addresses) != 0 {
		t.Fatalf("remove: %+v", addresses)
	}

	post("/phones", url.Values{"phone": {"660-555-0123"}, "label": {"cell"}, "primary": {"1"}})
	phones, _ := f.svc.CurrentPhones(ctx, f.staff, row.ID)
	if len(phones) != 1 || phones[0].PhoneE164 != "+16605550123" {
		t.Fatalf("%+v", phones)
	}
	post("/phones/"+string(phones[0].ID), url.Values{"phone": {"(660) 555-0124"}, "label": {"home"}, "primary": {"1"}})
	phones, _ = f.svc.CurrentPhones(ctx, f.staff, row.ID)
	if len(phones) != 1 || phones[0].PhoneE164 != "+16605550124" || phones[0].Label != "home" || !phones[0].Primary {
		t.Fatalf("edit: %+v", phones)
	}
	post("/phones/"+string(phones[0].ID)+"/remove", url.Values{})
	if phones, _ = f.svc.CurrentPhones(ctx, f.staff, row.ID); len(phones) != 0 {
		t.Fatalf("remove: %+v", phones)
	}

	// Inline edits post only their own field and leave the rest.
	post("", url.Values{"date_of_birth": {"1970-01-02"}})
	got, err := f.svc.GetContact(ctx, f.staff, row.ID)
	if err != nil || got.DateOfBirth != "1970-01-02" || got.FullName != "Otto Brand" {
		t.Fatal(err, got)
	}
	// A custom field's inline edit in the Identity panel saves through the custom field
	// service, goes back to the panel, and leaves the other custom fields alone.
	post("/custom-fields", url.Values{cf(f.employer): {"Brand Mills"}})
	code, location, _ := postPage(t, f.svc, f.staff, base+"/custom-fields", url.Values{"panel": {"identity"}, cf(f.marital): {"Married"}})
	if code != http.StatusSeeOther || location != base+"#panel-contact-identity" {
		t.Fatalf("inline custom field edit %d %s", code, location)
	}
	if customValue(t, f.svc, f.staff, row.ID, f.marital) != "Married" || customValue(t, f.svc, f.staff, row.ID, f.employer) != "Brand Mills" {
		t.Fatal("inline custom field edit did not save, or cleared another field")
	}
	code, location, _ = postPage(t, f.svc, f.staff, base+"/custom-fields", url.Values{"panel": {"identity"}, cf(f.citizen): {"maybe"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") || !strings.HasSuffix(location, "#panel-contact-identity") {
		t.Fatalf("bad custom value %d %s", code, location)
	}
	code, location, _ = postPage(t, f.svc, f.staff, base, url.Values{"date_of_birth": {"02/01/1970"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") {
		t.Fatalf("bad date %d %s", code, location)
	}

	history := getHTML(t, f.svc, f.staff, base)
	page = history[strings.Index(history, `id="panel-contact-info"`):strings.Index(history, `id="panel-contact-custom-fields"`)]
	if strings.Contains(page, "40 Elm St") || strings.Contains(page, "otto@example.com") || strings.Contains(page, "16605550124") {
		t.Fatal("removed rows still listed as current")
	}
	if !strings.Contains(history, "40 Elm St") || !strings.Contains(history, "effective_to") {
		t.Fatal("removals left no history")
	}
}

// The person identity panel shows the date of death and edits it inline, like the date of birth.
func TestContactPageEditsDateOfDeathInline(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ivo", FamilyName: "Lark", DateOfBirth: "1940-05-06"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	identity := func() string {
		page := getHTML(t, f.svc, f.staff, base)
		start := strings.Index(page, `id="panel-contact-identity"`)
		end := strings.Index(page, `id="panel-contact-info"`)
		if start < 0 || end < start {
			t.Fatal("identity panel not found")
		}
		return page[start:end]
	}
	panel := identity()
	if !strings.Contains(panel, "<dt>Date of death</dt>") || !strings.Contains(panel, `name="date_of_death"`) ||
		!strings.Contains(panel, `<span class="sr-only"> date of death</span>`) {
		t.Fatal("no date of death row with an inline edit:\n" + panel)
	}
	code, location, body := postPage(t, f.svc, f.staff, base, url.Values{"date_of_death": {"2025-11-30"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s %s", code, location, body)
	}
	got, err := f.svc.GetContact(ctx, f.staff, row.ID)
	if err != nil || got.DateOfDeath != "2025-11-30" || got.DateOfBirth != "1940-05-06" || got.FullName != "Ivo Lark" {
		t.Fatal(err, got)
	}
	if panel = identity(); !strings.Contains(panel, "2025-11-30") || !strings.Contains(panel, `value="2025-11-30"`) {
		t.Fatal("saved date of death not shown:\n" + panel)
	}
	if page := getHTML(t, f.svc, f.staff, base); !strings.Contains(page, "Died at 85") || strings.Contains(page, "Age 8") {
		t.Fatal("header still shows a living age after a date of death")
	}
	code, location, _ = postPage(t, f.svc, f.staff, base, url.Values{"date_of_death": {"11/30/2025"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") {
		t.Fatalf("bad date %d %s", code, location)
	}
}

func TestContactPageLinksMatterWithRole(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Wynn", FamilyName: "Ash"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	page := getHTML(t, f.svc, f.staff, base)
	if !strings.Contains(page, "Link to matter") || !strings.Contains(page, "Guardianship of Reyes") {
		t.Fatal(page)
	}
	code, location, body := postPage(t, f.svc, f.staff, base+"/matters", url.Values{"matter": {"Guardianship of Reyes"}, "role": {"witness"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s %s", code, location, body)
	}
	parties, err := f.svc.ListParties(ctx, f.staff, f.other.ID, row.ID)
	if err != nil || len(parties) != 1 || parties[0].Role != "witness" {
		t.Fatal(err, parties)
	}
	page = getHTML(t, f.svc, f.staff, base)
	matters := page[strings.Index(page, `id="panel-contact-matters"`):]
	if !strings.Contains(matters, "Guardianship of Reyes") || !strings.Contains(matters, "witness") {
		t.Fatal(matters)
	}
	code, location, _ = postPage(t, f.svc, f.staff, base+"/matters", url.Values{"matter": {"No such matter"}, "role": {"witness"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") {
		t.Fatalf("unknown matter %d %s", code, location)
	}
	code, location, _ = postPage(t, f.svc, f.staff, base+"/matters", url.Values{"matter": {"Estate of Vale"}, "role": {"bystander"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") {
		t.Fatalf("unknown role %d %s", code, location)
	}
}

// The synthetic identifier must not be displayed in any format. Complete
// UUIDs, bare in form actions or prefixed in field names such as cf_<id>, are
// record identifiers rather than identifier disclosures, so they are removed
// before any check. Each is replaced with a space so that digits next to an
// identifier still count as a disclosure.
var fixtureUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// hasFixtureSSN reports whether a rendered page shows the fixture SSN, its
// compact form or its last four anywhere once record UUIDs and the request's
// own CSRF token are removed. token is the value the server set in the CSRF
// cookie for this response, never a value read from the page, so an SSN
// rendered into a field labeled csrf is still caught.
func hasFixtureSSN(page, token string) bool {
	// The full and compact SSN both end in 3333, so this covers all three.
	return pageShows(page, token, "3333")
}

// pageShows reports whether digits appear on a rendered page once record UUIDs
// and the response's CSRF token are removed. Both are random hex, so they can
// hold any run of digits by chance. token must come from the response cookie
// or the request, never from the page.
func pageShows(page, token, digits string) bool {
	page = html.UnescapeString(page)
	if token != "" {
		page = strings.ReplaceAll(page, token, " ")
	}
	page = fixtureUUID.ReplaceAllString(page, " ")
	return strings.Contains(page, digits)
}

// getHTMLWithCSRF renders path for p and returns the page with the CSRF token
// the server issued in the response cookie.
func getHTMLWithCSRF(t *testing.T, svc *Service, p domain.Principal, path string) (string, string) {
	t.Helper()
	h := testHandler(t, svc)
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, authReq(http.MethodGet, path, nil, p))
	if res.Code != http.StatusOK {
		t.Fatalf("%s %d %s", path, res.Code, res.Body.String())
	}
	var token string
	for _, cookie := range res.Result().Cookies() {
		if cookie.Name == csrfCookie {
			token = cookie.Value
		}
	}
	if token == "" {
		t.Fatal("csrf cookie missing")
	}
	return res.Body.String(), token
}

func TestFixtureSSNDetection(t *testing.T) {
	const token = "9f2c4111122333307b3a8e6f15c2d9e0"
	for _, tc := range []struct {
		page string
		leak bool
	}{
		{`<form action="/practice/contacts/019b76da-3333-7000-8000-000000003333">`, false},
		{`<form action="/practice/contacts/019b76da-1234-7000-8000-000111223333">`, false},
		{`<input name="cf_019b76da-3333-7000-8000-000000000001" value="nephew">`, false},
		{`<label for="cf_019b76da-3333-7000-8000-000000000001">Relation</label><span>***-**-3333</span>`, true},
		{`<input name="cf_019b76da-1234-7000-8000-000111223333"><input value="111223333">`, true},
		{`<input value="019b76da-3333-7000-8000-000000003333"><span>3333</span>`, true},
		{`<input value="111-22-3333">`, true},
		{`<input value="111223333">`, true},
		{`<span>***-**-3333</span>`, true},
		{`<span>XXXXX3333</span>`, true},
		{`<span>SSN3333</span>`, true},
		{`<label>SSN</label>3333`, true},
		{`<input name="ssn_ein" value="ssn3333x">`, true},
		{`<meta name="csrf-token" content="` + token + `"><input type="hidden" name="csrf" value="` + token + `">`, false},
		{`<input type="hidden" name="csrf" value="` + token + `"><span>0000000000003333</span>`, true},
		{`<input type="hidden" name="csrf" value="111223333">`, true},
		{`<input type="hidden" name="csrf" value="9f2c41d07b3333a8e6f15c2d9e0b7a4c">`, true},
		{`<span>00000000000000003333</span>`, true},
		{`<span>On file</span>`, false},
	} {
		if got := hasFixtureSSN(tc.page, token); got != tc.leak {
			t.Errorf("fixture %q: got %v, want %v", tc.page, got, tc.leak)
		}
	}
}

func TestContactPageKeepsWallsAndIdentifierRights(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	hidden, err := f.svc.CreateContact(ctx, f.attorney, ContactInput{Kind: KindPerson, GivenName: "Hidden", FamilyName: "Heir"})
	if err != nil {
		t.Fatal(err)
	}
	walled := makeMatter(t, f.svc, f.attorney, f.area, "Walled estate of Quist", "")
	if _, err := f.svc.AddParty(ctx, f.attorney, walled.ID, PartyInput{ContactID: hidden.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetWall(ctx, f.admin, walled.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	path := "/practice/contacts/" + string(hidden.ID)
	if code := getCode(t, f.svc, f.staff, path); code != http.StatusNotFound {
		t.Fatalf("staff opened a walled contact: %d", code)
	}
	if code, _, _ := postPage(t, f.svc, f.staff, path+"/emails", url.Values{"email": {"x@example.com"}}); code != http.StatusNotFound {
		t.Fatalf("staff wrote to a walled contact: %d", code)
	}
	if page := getHTML(t, f.svc, f.attorney, path); !strings.Contains(page, "Walled estate of Quist") {
		t.Fatal("attorney on the wall lost the matter")
	}
	if form := getHTML(t, f.svc, f.staff, "/practice/contacts/new"); strings.Contains(form, "Walled estate of Quist") {
		t.Fatal("matter picker offers a walled matter")
	}
	code, location, _ := postPage(t, f.svc, f.staff, "/practice/contacts", url.Values{"given_name": {"Sly"}, "family_name": {"Fox"}, "matter": {"Walled estate of Quist"}, "role": {"client"}})
	if code != http.StatusUnprocessableEntity || location != "" {
		t.Fatalf("staff attached to a walled matter: %d %s", code, location)
	}

	open, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Open", FamilyName: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	openPath := "/practice/contacts/" + string(open.ID)
	if code, location, _ := postPage(t, f.svc, f.staff, openPath+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}}); code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("staff couldn't set an SSN: %d %s", code, location)
	}
	code, location, _ = postPage(t, f.svc, f.attorney, openPath+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("attorney set %d %s", code, location)
	}
	for _, p := range []domain.Principal{f.attorney, f.admin, f.staff} {
		page, token := getHTMLWithCSRF(t, f.svc, p, openPath)
		if pageShows(page, token, "111223333") || strings.Contains(page, "111-22-3333") {
			t.Fatalf("%v page shows the full SSN before Show", p.Roles)
		}
	}
	if page := getHTML(t, f.svc, f.attorney, openPath); !strings.Contains(page, "***-**-3333") || !strings.Contains(page, "Replace") {
		t.Fatal("attorney page lacks the SSN status")
	}
	client := person(tid(9), domain.RoleClient)
	if code := getCode(t, f.svc, client, openPath); code == http.StatusOK {
		t.Fatal("client opened a contact")
	}
}

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"(660) 555-0100": "+16605550100", "660.555.0100": "+16605550100", "1 660 555 0100": "+16605550100",
		"+44 20 7946 0958": "+442079460958",
	} {
		if got, err := NormalizePhone(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "555-0100", "abc"} {
		if _, err := NormalizePhone(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPhoneDisplay(t *testing.T) {
	for in, want := range map[string]string{
		"+16605550101": "(660) 555-0101", "+442079460958": "+442079460958", "+1555": "+1555", "": "",
	} {
		if got := PhoneDisplay(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestContactPageShowsUSPhonesReadably(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Dot", FamilyName: "Lane"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddPhone(ctx, f.staff, row.ID, "cell", "+16605550177", "2026-01-01", true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddPhone(ctx, f.staff, row.ID, "work", "+442079460958", "2026-01-01", false); err != nil {
		t.Fatal(err)
	}
	page := getHTML(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID))
	info := page[strings.Index(page, `id="panel-contact-info"`):strings.Index(page, `id="panel-contact-custom-fields"`)]
	for _, want := range []string{">(660) 555-0177</a>", `href="tel:&#43;16605550177"`, `value="(660) 555-0177"`, ">&#43;442079460958</a>"} {
		if !strings.Contains(info, want) {
			t.Fatalf("contact info lacks %q:\n%s", want, info)
		}
	}
	if strings.Contains(info, ">&#43;16605550177<") {
		t.Fatal("US phone shown raw")
	}
}

func TestContactAddressKeepsRegionNotInList(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Nell", FamilyName: "Fraser"})
	if err != nil {
		t.Fatal(err)
	}
	addr, err := f.svc.AddAddress(ctx, f.staff, domain.ContactAddress{ContactID: row.ID, Line1: "1 King St", City: "Toronto", Region: "ON", PostalCode: "M5H 1A1", Country: "CA", Primary: true, EffectiveFrom: "2026-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	page := getHTML(t, f.svc, f.staff, base)
	if !strings.Contains(page, "<option selected>ON</option>") {
		t.Fatal("edit form drops a region the list does not offer")
	}
	code, location, _ := postPage(t, f.svc, f.staff, base+"/addresses/"+string(addr.ID), url.Values{
		"line1": {"2 King St"}, "city": {"Toronto"}, "region": {"ON"}, "postal_code": {"M5H 1A1"}, "primary": {"1"},
	})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s", code, location)
	}
	got, _ := f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(got) != 1 || got[0].Region != "ON" || got[0].Line1 != "2 King St" {
		t.Fatalf("%+v", got)
	}
	org, err := f.svc.CreateContact(ctx, f.attorney, ContactInput{Kind: KindOrganization, FullName: "Maple Trading Ltd", EntityType: "Corporation", FormationState: "ON"})
	if err != nil {
		t.Fatal(err)
	}
	orgPage := getHTML(t, f.svc, f.attorney, "/practice/contacts/"+string(org.ID))
	if !strings.Contains(orgPage, "<option selected>Corporation</option>") || !strings.Contains(orgPage, "<option selected>ON</option>") {
		t.Fatal("identity selects drop stored values the list does not offer")
	}
}

func TestPhoneWithExtensionIsRefused(t *testing.T) {
	for _, in := range []string{"660-555-0100 x123", "(660) 555-0100 ext. 5", "660 555 0100 #12", "660-555-0100X9"} {
		if got, err := NormalizePhone(in); err == nil || !strings.Contains(err.Error(), "extension") {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ezra", FamilyName: "Kell"})
	if err != nil {
		t.Fatal(err)
	}
	code, location, _ := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID)+"/phones", url.Values{"phone": {"660-555-0100 ext 123"}})
	if code != http.StatusSeeOther || !strings.Contains(location, "error=") || !strings.Contains(location, "extension") {
		t.Fatalf("%d %s", code, location)
	}
	if phones, _ := f.svc.CurrentPhones(ctx, f.staff, row.ID); len(phones) != 0 {
		t.Fatalf("extension folded into a number: %+v", phones)
	}
	code, _, body := postPage(t, f.svc, f.staff, "/practice/contacts", url.Values{"given_name": {"Ezra"}, "family_name": {"Two"}, "phone_1": {"660-555-0100 x7"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "without an extension") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestFutureRowsAreNotCurrent(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Lark", FamilyName: "Moss"})
	if err != nil {
		t.Fatal(err)
	}
	const later = "2099-01-01"
	if _, err := f.svc.AddPhone(ctx, f.staff, row.ID, "cell", "+16605550188", later, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddEmail(ctx, f.staff, row.ID, "", "later@example.com", later, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddAddress(ctx, f.staff, domain.ContactAddress{ContactID: row.ID, Line1: "77 Future Rd", City: "Kirksville", Region: "MO", Country: "US", EffectiveFrom: later}); err != nil {
		t.Fatal(err)
	}
	phones, _ := f.svc.CurrentPhones(ctx, f.staff, row.ID)
	emails, _ := f.svc.CurrentEmails(ctx, f.staff, row.ID)
	addresses, _ := f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(phones)+len(emails)+len(addresses) != 0 {
		t.Fatalf("future rows listed as current: %+v %+v %+v", phones, emails, addresses)
	}
	page := getHTML(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID))
	info := page[strings.Index(page, `id="panel-contact-info"`):strings.Index(page, `id="panel-contact-custom-fields"`)]
	if strings.Contains(info, "555-0188") || strings.Contains(info, "later@example.com") || strings.Contains(info, "77 Future Rd") {
		t.Fatal("contact info shows rows that start later")
	}
}

func TestAgeOnUsesMonthAndDay(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, c := range []struct {
		dob, on string
		want    int
	}{
		{"1960-03-04", "2026-03-04", 66},
		{"1961-03-04", "2028-03-03", 66},
		{"1961-03-04", "2028-03-04", 67},
		{"1960-02-29", "2027-02-28", 66},
		{"1960-02-29", "2027-03-01", 67},
	} {
		if got := ageOn(day(c.dob), day(c.on)); got != c.want {
			t.Errorf("born %s on %s: %d, want %d", c.dob, c.on, got, c.want)
		}
	}
	if got := contactSubline(domain.Contact{Kind: KindPerson, DateOfBirth: "1961-03-04"}, "", day("2028-03-03")); got != "Age 66" {
		t.Fatalf("subline %q", got)
	}
	// A person who has died shows their age at death, which stays put.
	for _, c := range []struct {
		dob, dod, want string
	}{
		{"1940-05-06", "2025-11-30", "Died at 85 · Kirksville, MO"},
		{"1940-05-06", "2025-05-05", "Died at 84 · Kirksville, MO"},
		{"", "2025-11-30", "Deceased · Kirksville, MO"},
		{"1940-05-06", "2030-01-01", "Age 86 · Kirksville, MO"},
	} {
		got := contactSubline(domain.Contact{Kind: KindPerson, DateOfBirth: c.dob, DateOfDeath: c.dod}, "Kirksville, MO", day("2026-12-08"))
		if got != c.want {
			t.Errorf("born %q died %q: %q, want %q", c.dob, c.dod, got, c.want)
		}
	}
}

func TestRemovedRowsCannotBeEdited(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Gus", FamilyName: "Penn"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	phone, err := f.svc.AddPhone(ctx, f.staff, row.ID, "cell", "+16605550150", "2026-01-01", false)
	if err != nil {
		t.Fatal(err)
	}
	email, err := f.svc.AddEmail(ctx, f.staff, row.ID, "", "gus@example.com", "2026-01-01", false)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := f.svc.AddAddress(ctx, f.staff, domain.ContactAddress{ContactID: row.ID, Line1: "5 Pine St", City: "Kirksville", Region: "MO", Country: "US", EffectiveFrom: "2026-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	ended, err := f.svc.EndPhone(ctx, f.staff, phone.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.EndEmail(ctx, f.staff, email.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.EndAddress(ctx, f.staff, addr.ID); err != nil {
		t.Fatal(err)
	}
	refused := func(path string, form url.Values) {
		t.Helper()
		code, location, body := postPage(t, f.svc, f.staff, base+path, form)
		if code != http.StatusSeeOther || !strings.Contains(location, "error=") || !strings.Contains(location, "removed") {
			t.Fatalf("%s %d %s %s", path, code, location, body)
		}
	}
	refused("/phones/"+string(phone.ID), url.Values{"phone": {"(660) 555-0150"}, "primary": {"1"}})
	refused("/phones/"+string(phone.ID)+"/remove", url.Values{})
	refused("/emails/"+string(email.ID), url.Values{"email": {"gus@example.com"}, "primary": {"1"}})
	refused("/emails/"+string(email.ID)+"/remove", url.Values{})
	refused("/addresses/"+string(addr.ID), url.Values{"line1": {"5 Pine St"}, "primary": {"1"}})
	refused("/addresses/"+string(addr.ID)+"/remove", url.Values{})
	if _, err := f.svc.EditPhone(ctx, f.staff, phone.ID, "(660) 555-0151", "cell", true); err == nil {
		t.Fatal("service edited a removed phone")
	}
	if _, err := f.svc.EditEmail(ctx, f.staff, email.ID, "gus@example.com", "", true); err == nil {
		t.Fatal("service edited a removed email")
	}
	if _, err := f.svc.EditAddress(ctx, f.staff, addr.ID, domain.ContactAddress{Line1: "5 Pine St", Primary: true}); err == nil {
		t.Fatal("service edited a removed address")
	}
	gotPhone, _ := f.svc.GetPhone(ctx, f.staff, phone.ID)
	gotEmail, _ := f.svc.GetEmail(ctx, f.staff, email.ID)
	gotAddr, _ := f.svc.GetAddress(ctx, f.staff, addr.ID)
	if gotPhone.Primary || gotPhone.EffectiveTo != ended.EffectiveTo || gotPhone.PhoneE164 != "+16605550150" ||
		gotEmail.Primary || gotEmail.EffectiveTo != ended.EffectiveTo || gotAddr.Primary || gotAddr.EffectiveTo != ended.EffectiveTo {
		t.Fatalf("removed rows changed: %+v %+v %+v", gotPhone, gotEmail, gotAddr)
	}
	if phones, _ := f.svc.CurrentPhones(ctx, f.staff, row.ID); len(phones) != 0 {
		t.Fatalf("%+v", phones)
	}
}

func TestClearingEmailLabelFromPage(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ida", FamilyName: "Rowe"})
	if err != nil {
		t.Fatal(err)
	}
	email, err := f.svc.AddEmail(ctx, f.staff, row.ID, "Work", "ida@example.com", "2026-01-01", true)
	if err != nil {
		t.Fatal(err)
	}
	code, location, body := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID)+"/emails/"+string(email.ID),
		url.Values{"email": {"ida@example.com"}, "label": {"  "}, "primary": {"1"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s %s", code, location, body)
	}
	got, err := f.svc.GetEmail(ctx, f.staff, email.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Label != "" || !got.Primary || got.Email != "ida@example.com" {
		t.Fatalf("label not cleared: %+v", got)
	}
	history, err := f.svc.History(ctx, f.staff, "contact", row.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, h := range history {
		if h.EntityID == email.ID && h.Field == "label" && h.Old == "Work" && h.New == "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no history row for the cleared label: %+v", history)
	}
	// Clearing it again changes nothing and adds no history.
	if _, err := f.svc.EditEmail(ctx, f.staff, email.ID, "ida@example.com", "", true); err != nil {
		t.Fatal(err)
	}
	again, _ := f.svc.History(ctx, f.staff, "contact", row.ID)
	if len(again) != len(history) {
		t.Fatalf("history grew from %d to %d", len(history), len(again))
	}
}

// A new email ends the old row today and adds a current row with the label and primary
// flag, so the history keeps both (PRD 5). A label change alone edits the row in place.
func TestEditEmailVersionsTheRow(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Lia", FamilyName: "Moss"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.svc.AddEmail(ctx, f.staff, row.ID, "home", "lia@old.example", "2020-01-01", true)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.svc.AddEmail(ctx, f.staff, row.ID, "work", "lia@work.example", "2020-01-01", false)
	if err != nil {
		t.Fatal(err)
	}
	today := f.svc.today(ctx)
	code, location, body := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID)+"/emails/"+string(old.ID),
		url.Values{"email": {"lia@new.example"}, "label": {"home"}, "primary": {"1"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s %s", code, location, body)
	}
	ended, err := f.svc.GetEmail(ctx, f.staff, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Email != "lia@old.example" || ended.EffectiveFrom != "2020-01-01" || ended.EffectiveTo != today || ended.Primary {
		t.Fatalf("old row not ended as it was: %+v", ended)
	}
	emails, err := f.svc.CurrentEmails(ctx, f.staff, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 2 || emails[0].ID == old.ID || emails[0].Email != "lia@new.example" || emails[0].Label != "home" ||
		!emails[0].Primary || emails[0].EffectiveFrom != today || emails[0].EffectiveTo != "" || emails[1].ID != other.ID || emails[1].Primary {
		t.Fatalf("no new current primary row: %+v", emails)
	}
	if page := getHTML(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID)); !strings.Contains(page, "lia@new.example") {
		t.Fatal("contact page lacks the new email")
	}

	// A new email on the non-primary row moves the primary flag to its new row.
	moved, err := f.svc.EditEmail(ctx, f.staff, other.ID, "lia@job.example", "work", true)
	if err != nil {
		t.Fatal(err)
	}
	emails, _ = f.svc.CurrentEmails(ctx, f.staff, row.ID)
	if len(emails) != 2 || emails[0].ID != moved.ID || !emails[0].Primary || emails[1].Email != "lia@new.example" || emails[1].Primary {
		t.Fatalf("primary did not move to the new row: %+v", emails)
	}

	// A label change alone keeps the row.
	relabeled, err := f.svc.EditEmail(ctx, f.staff, moved.ID, "lia@job.example", "office", true)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := f.svc.ListEmails(ctx, f.staff, row.ID)
	if relabeled.ID != moved.ID || relabeled.Label != "office" || relabeled.EffectiveTo != "" || !relabeled.Primary || len(all) != 4 {
		t.Fatalf("label edit did not stay in place: %+v of %d rows", relabeled, len(all))
	}
}

// A changed address ends the old row today and adds a current row, so the contact is not
// shown as living at the new address since the old one's start. A label or primary
// change alone edits the row in place.
func TestEditAddressVersionsTheRow(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Rex", FamilyName: "Dale"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := f.svc.AddAddress(ctx, f.staff, domain.ContactAddress{ContactID: row.ID, Label: "home", Line1: "4 Elm St", City: "Kirksville",
		Region: "MO", PostalCode: "63501", Country: "US", Primary: true, EffectiveFrom: "2020-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	office, err := f.svc.AddAddress(ctx, f.staff, domain.ContactAddress{ContactID: row.ID, Label: "office", Line1: "1 Main St", City: "Macon",
		Region: "MO", PostalCode: "63552", Country: "US", EffectiveFrom: "2020-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	today := f.svc.today(ctx)
	code, location, body := postPage(t, f.svc, f.staff, "/practice/contacts/"+string(row.ID)+"/addresses/"+string(old.ID),
		url.Values{"address_label": {"home"}, "line1": {"9 Oak St"}, "city": {"Kirksville"}, "region": {"MO"}, "postal_code": {"63501"}, "primary": {"1"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("%d %s %s", code, location, body)
	}
	ended, err := f.svc.GetAddress(ctx, f.staff, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Line1 != "4 Elm St" || ended.EffectiveFrom != "2020-01-01" || ended.EffectiveTo != today || ended.Primary {
		t.Fatalf("old row not ended as it was: %+v", ended)
	}
	addresses, err := f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(addresses) != 2 || addresses[0].ID == old.ID || addresses[0].Line1 != "9 Oak St" || addresses[0].Label != "home" ||
		addresses[0].Country != "US" || !addresses[0].Primary || addresses[0].EffectiveFrom != today || addresses[0].EffectiveTo != "" ||
		addresses[1].ID != office.ID || addresses[1].Primary {
		t.Fatalf("no new current primary row: %+v", addresses)
	}
	current := addresses[0]
	history, err := f.svc.History(ctx, f.staff, "contact", row.ID)
	if err != nil {
		t.Fatal(err)
	}
	endedSeen := false
	for _, h := range history {
		if h.EntityID == old.ID && h.Field == "effective_to" && h.New == today {
			endedSeen = true
		}
	}
	if !endedSeen {
		t.Fatalf("no history row ends the old address: %+v", history)
	}

	// Only the ZIP changes: still a new row.
	zip, err := f.svc.EditAddress(ctx, f.staff, office.ID, domain.ContactAddress{Label: "office", Line1: "1 Main St", City: "Macon", Region: "MO", PostalCode: "63553"})
	if err != nil {
		t.Fatal(err)
	}
	if zip.ID == office.ID || zip.PostalCode != "63553" || zip.Country != "US" {
		t.Fatalf("ZIP change edited in place: %+v", zip)
	}

	// The label and primary flag alone keep the row, and the primary flag moves.
	moved, err := f.svc.EditAddress(ctx, f.staff, zip.ID, domain.ContactAddress{Label: "work", Line1: "1 Main St", City: "Macon", Region: "MO", PostalCode: "63553", Primary: true})
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != zip.ID || moved.Label != "work" || !moved.Primary || moved.EffectiveTo != "" {
		t.Fatalf("label edit did not stay in place: %+v", moved)
	}
	addresses, _ = f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	all, _ := f.svc.ListAddresses(ctx, f.staff, row.ID)
	if len(addresses) != 2 || addresses[0].ID != zip.ID || addresses[1].ID != current.ID || addresses[1].Primary || len(all) != 4 {
		t.Fatalf("primary did not move in place: %+v of %d rows", addresses, len(all))
	}
}

// Matter picker suggestions go only to a user who may write contacts, stop at
// api.max_page_size, and a matter past the cap still links when typed in full.
func TestMatterChoicesAreGatedAndBounded(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	accountant := person(tid(4), domain.RoleAccountant)
	putUser(t, f.db, accountant, "Al Accountant")
	if got, err := f.svc.MatterChoices(ctx, accountant); err != nil || len(got) != 0 {
		t.Fatalf("a user who may not write contacts got matter choices: %+v %v", got, err)
	}
	if form := getHTML(t, f.svc, accountant, "/practice/contacts/new"); strings.Contains(form, "contact-matter-choices") {
		t.Fatal("new contact form offers a matter picker to a user who may not write contacts")
	}
	if got, _ := f.svc.MatterChoices(ctx, f.staff); len(got) != 2 {
		t.Fatalf("staff choices: %+v", got)
	}
	if _, err := f.svc.settings.Set(ctx, "api.max_page_size", "1", f.admin); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.MatterChoices(ctx, f.staff)
	if err != nil || len(got) != 1 {
		t.Fatalf("cap not applied: %+v %v", got, err)
	}
	past := f.matter
	if got[0].ID == f.matter.ID {
		past = f.other
	}
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Tess", FamilyName: "Hale"})
	if err != nil {
		t.Fatal(err)
	}
	base := "/practice/contacts/" + string(row.ID)
	if page := getHTML(t, f.svc, f.staff, base); strings.Contains(page, `<option value="`+matterLabel(past)) {
		t.Fatal("picker suggests a matter past the cap")
	}
	code, location, body := postPage(t, f.svc, f.staff, base+"/matters", url.Values{"matter": {past.Name}, "role": {"witness"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("matter past the cap did not link: %d %s %s", code, location, body)
	}
	if parties, err := f.svc.ListParties(ctx, f.staff, past.ID, row.ID); err != nil || len(parties) != 1 {
		t.Fatal(err, parties)
	}
}

// The service's refusals for a name, a date or the kind reach the new contact form in
// the form's own wording.
func TestNewContactFormShowsCurrentWording(t *testing.T) {
	f := newContactFixture(t)
	for _, c := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"kind": {"person"}}, "Enter the person's name."},
		{url.Values{"kind": {"organization"}}, "Enter the organization's name."},
		{url.Values{"kind": {"person"}, "given_name": {"Rhoda"}, "date_of_birth": {"3/14/1950"}}, "Enter the date of birth as YYYY-MM-DD, like 2026-03-14."},
		{url.Values{"kind": {"organization"}, "organization_name": {"Quill Press"}, "formation_date": {"1999"}}, "Enter the formation date as YYYY-MM-DD"},
		{url.Values{"kind": {"robot"}, "given_name": {"Rhoda"}}, "Choose person or organization."},
	} {
		code, _, body := postPage(t, f.svc, f.attorney, "/practice/contacts", c.form)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, html.EscapeString(c.want)) ||
			strings.Contains(body, "is required") || strings.Contains(body, "Use YYYY-MM-DD") {
			t.Fatalf("%v: %d %s", c.form, code, body)
		}
	}
}

// The phone, start date and tag refusals read as plain instructions and keep the
// validation code and field an API caller matches on.
func TestContactRefusalsUsePlainWording(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	row, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Nell", FamilyName: "Gray"})
	if err != nil {
		t.Fatal(err)
	}
	_, phoneErr := f.svc.AddPhone(ctx, f.staff, row.ID, "", "660-555-0100", "2026-03-14", true)
	_, dateErr := f.svc.AddPhone(ctx, f.staff, row.ID, "", "+16605550100", "3/14/2026", true)
	_, tagErr := f.svc.AddContactTag(ctx, f.staff, row.ID, "  ")
	for _, c := range []struct {
		err          error
		field, words string
	}{
		{phoneErr, "phone", "enter the phone number with its country code and no spaces or dashes, like +16605550100"},
		{dateErr, "effective_from", "enter the start date as YYYY-MM-DD, like 2026-03-14"},
		{tagErr, "tag", "enter a tag"},
	} {
		var api *domain.APIError
		if !errors.As(c.err, &api) || api.Code != domain.CodeValidation || api.Field != c.field || api.Message != c.words {
			t.Fatalf("want %s %q, got %v", c.field, c.words, c.err)
		}
	}
}

// lastFour finds the test SSN's last four digits standing on their own, not inside a
// generated id that happens to contain them.
var lastFour = regexp.MustCompile(`(^|[^0-9A-Za-z])6789([^0-9A-Za-z]|$)`)

// The API lists a contact's SSN masked to its last four digits. Reading the one contact
// returns the full number to a person at the firm and logs that view.
func TestContactAPIMasksListsAndLogsFullReads(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	c, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ada", FamilyName: "Reed", SSNEIN: "123-45-6789"})
	if err != nil {
		t.Fatal(err)
	}
	status, list := getAPI(t, f.svc, f.staff, "/api/v1/contacts")
	if status != 200 || strings.Contains(list, "123-45-6789") || !strings.Contains(list, "***-**-6789") {
		t.Fatalf("list %d %s", status, list)
	}
	views := func() int {
		rows, err := f.svc.History(ctx, f.attorney, "contact", c.ID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, h := range rows {
			if h.Field == "ssn_ein_viewed" {
				n++
			}
		}
		return n
	}
	if views() != 0 {
		t.Fatal("a list read was logged as a view")
	}
	status, one := getAPI(t, f.svc, f.staff, "/api/v1/contacts/"+string(c.ID))
	if status != 200 || !strings.Contains(one, `"identifier":"123-45-6789"`) {
		t.Fatalf("get %d %s", status, one)
	}
	if got := views(); got != 1 {
		t.Fatalf("views after one read: %d", got)
	}
	h := testHandler(t, f.svc)
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, authReq(http.MethodGet, "/api/v1/contacts/"+string(c.ID), nil, f.staff))
	if cc := res.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("full read Cache-Control %q", cc)
	}
	res = httptest.NewRecorder()
	h.Routes().ServeHTTP(res, authReq(http.MethodHead, "/api/v1/contacts/"+string(c.ID), nil, f.staff))
	if got := views(); got != 2 {
		t.Fatalf("HEAD logged a view: %d views", got)
	}
	// Sending the mask back keeps the number; another mask is refused.
	if status, body := patchJSON(t, f.svc, f.staff, "/api/v1/contacts/"+string(c.ID), map[string]any{"identifier": "***-**-6789"}); status != 200 {
		t.Fatalf("same mask %d %s", status, body)
	}
	if got, err := f.svc.RevealIdentifier(ctx, f.staff, c.ID); err != nil || got != "123-45-6789" {
		t.Fatalf("after mask round trip: %q %v", got, err)
	}
	if status, body := patchJSON(t, f.svc, f.staff, "/api/v1/contacts/"+string(c.ID), map[string]any{"identifier": "***-**-1111"}); status != 422 && status != 400 {
		t.Fatalf("other mask %d %s", status, body)
	}
	if got, _ := f.svc.RevealIdentifier(ctx, f.staff, c.ID); got != "123-45-6789" {
		t.Fatalf("a mask replaced the number: %q", got)
	}
}

func TestAfterResponseHoldsTheIdentifierView(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	c, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ada", FamilyName: "Reed", SSNEIN: "123-45-6789"})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, f.svc)
	wctx, after := domain.WithAfterResponse(ctx)
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, authReq(http.MethodGet, "/api/v1/contacts/"+string(c.ID), nil, f.staff).WithContext(wctx))
	count := func() int {
		rows, err := f.svc.History(ctx, f.attorney, "contact", c.ID)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, h := range rows {
			if h.Field == "ssn_ein_viewed" {
				n++
			}
		}
		return n
	}
	if res.Code != 200 || count() != 0 {
		t.Fatalf("view logged before the wrapper answered: %d, %d", res.Code, count())
	}
	if err := after.Run(ctx); err != nil || count() != 1 {
		t.Fatalf("queued view: %v, %d", err, count())
	}
}

// A Show whose page fails to load records no view.
func TestShowWithAFailedPageLogsNoView(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	c, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ada", FamilyName: "Reed", SSNEIN: "123-45-6789"})
	if err != nil {
		t.Fatal(err)
	}
	token, _ := csrf(t, f.svc, f.staff, "/practice/contacts")
	form := url.Values{"csrf": {token}}
	h := testHandler(t, f.svc)
	h.PhoneItems = func(*http.Request, domain.Principal, domain.ID) ([]PhoneRow, error) {
		return nil, errors.New("synthetic phone module failure")
	}
	req := authReq(http.MethodPost, "/practice/contacts/"+string(c.ID)+"/identifier/show", strings.NewReader(form.Encode()), f.staff)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, req)
	if res.Code == http.StatusOK || strings.Contains(res.Body.String(), "123-45-6789") {
		t.Fatalf("failed page %d showed the number", res.Code)
	}
	rows, err := f.svc.History(ctx, f.attorney, "contact", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Field == "ssn_ein_viewed" {
			t.Fatal("a page that never loaded logged a view")
		}
	}
}

// hideIdentity arranges every page as declared, with the contact identity panel hidden.
type hideIdentity struct{}

func (hideIdentity) Arrange(_ *http.Request, _ domain.Principal, pg pagelayout.Page, back string) (pagelayout.Arrangement, error) {
	a := pagelayout.Default(pg, back)
	for i := range a.Panels {
		if a.Panels[i].ID == ContactPanelIdentity {
			a.Panels[i].Hidden = true
		}
	}
	return a, nil
}

// A Show sent from an older tab after the viewer hid the identity panel draws the
// page without the number and logs no view.
func TestShowWithTheIdentityPanelHiddenLogsNoView(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	c, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, GivenName: "Ada", FamilyName: "Reed", SSNEIN: "123-45-6789"})
	if err != nil {
		t.Fatal(err)
	}
	token, _ := csrf(t, f.svc, f.staff, "/practice/contacts")
	form := url.Values{"csrf": {token}}
	h := testHandler(t, f.svc)
	h.Layouts = hideIdentity{}
	req := authReq(http.MethodPost, "/practice/contacts/"+string(c.ID)+"/identifier/show", strings.NewReader(form.Encode()), f.staff)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, req)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "123-45-6789") {
		t.Fatalf("hidden panel page %d showed the number", res.Code)
	}
	rows, err := f.svc.History(ctx, f.attorney, "contact", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Field == "ssn_ein_viewed" {
			t.Fatal("a page that drew no number logged a view")
		}
	}
}
