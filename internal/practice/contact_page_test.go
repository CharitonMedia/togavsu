package practice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// postPage posts a form and returns the status, the redirect target and the body.
func postPage(t *testing.T, svc *Service, p domain.Principal, path string, form url.Values) (int, string, string) {
	t.Helper()
	token, _ := csrf(t, svc, p, "/practice/contacts")
	form.Set("csrf", token)
	h := testHandler(t, svc)
	req := authReq(http.MethodPost, path, strings.NewReader(form.Encode()), p)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
	res := httptest.NewRecorder()
	h.Routes().ServeHTTP(res, req)
	return res.Code, res.Header().Get("Location"), res.Body.String()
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
	county                 domain.County
	matter, other          domain.Matter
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
	county, err := svc.CreateCounty(context.Background(), f.admin, "Adair", "MO")
	if err != nil {
		t.Fatal(err)
	}
	f.county = county
	f.matter = makeMatter(t, svc, f.attorney, f.area, "Estate of Vale", "")
	f.other = makeMatter(t, svc, f.attorney, f.area, "Guardianship of Reyes", "")
	return f
}

func TestNewContactFormCreatesPersonWithDetails(t *testing.T) {
	f := newContactFixture(t)
	ctx := context.Background()
	const secret = "123-45-6789"
	form := getHTML(t, f.svc, f.attorney, "/practice/contacts/new")
	for _, want := range []string{"Create person", "Prefix", "Middle name", "Marital status", "US citizen", "Employer", `name="ssn_ein"`, "Attach to a matter with a role", "Estate of Vale", "Adair"} {
		if !strings.Contains(form, want) {
			t.Fatalf("new person form lacks %q", want)
		}
	}
	if staffForm := getHTML(t, f.svc, f.staff, "/practice/contacts/new"); strings.Contains(staffForm, `name="ssn_ein"`) {
		t.Fatal("staff form offers the SSN")
	}
	code, location, body := postPage(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"person"}, "prefix": {"Ms."}, "given_name": {"Ida"}, "middle_name": {"June"}, "family_name": {"Vale"},
		"suffix": {"Jr."}, "preferred_name": {"Junie"}, "also_known_as": {"Ida Marsh"}, "date_of_birth": {"1961-03-04"},
		"gender": {"Female"}, "marital_status": {"Widowed"}, "us_citizen": {"yes"}, "employer": {"Kirksville Schools"},
		"employer_title": {"Teacher"}, "ssn_ein": {secret}, "email": {"ida@example.com"},
		"phone_1": {"(660) 555-0101"}, "phone_1_label": {"cell"}, "phone_2": {"660 555 0102"}, "phone_2_label": {"work"},
		"primary_phone": {"2"}, "line1": {"9 Oak St"}, "city": {"Kirksville"}, "county_id": {string(f.county.ID)},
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
		stored.DateOfBirth != "1961-03-04" || stored.Gender != "Female" || stored.MaritalStatus != "Widowed" ||
		stored.USCitizen != "yes" || stored.Employer != "Kirksville Schools" || stored.EmployerTitle != "Teacher" {
		t.Fatalf("%+v", stored)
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
		len(addresses) != 1 || addresses[0].CountyID != f.county.ID || addresses[0].City != "Kirksville" || !addresses[0].Primary {
		t.Fatalf("%+v %+v", emails, addresses)
	}
	parties, err := f.svc.ListParties(ctx, f.attorney, f.matter.ID, id)
	if err != nil || len(parties) != 1 || parties[0].Role != "client" {
		t.Fatal(err, parties)
	}
	page := getHTML(t, f.svc, f.attorney, "/practice/contacts/"+string(id))
	for _, want := range []string{`data-panel="contact.identity"`, `data-panel="contact.info"`, `data-panel="contact.matters"`,
		`data-panel="contact.custom_fields"`, `data-panel="contact.history"`, "Goes by Junie", "Widowed", "Kirksville Schools",
		"On file", "Estate of Vale", "Adair County", "16605550102", "ida@example.com", "Save contact", "Archive contact", "Edit history"} {
		if !strings.Contains(page, want) {
			t.Fatalf("contact page lacks %q", want)
		}
	}
	if strings.Contains(page, secret) || strings.Contains(page, "6789") {
		t.Fatal("attorney page shows the SSN")
	}
	staffPage := getHTML(t, f.svc, f.staff, "/practice/contacts/"+string(id))
	if strings.Contains(staffPage, secret) || strings.Contains(staffPage, "6789") || !strings.Contains(staffPage, "Attorney only") || strings.Contains(staffPage, "On file") {
		t.Fatal("staff page shows the SSN or its status")
	}
	status, api := getAPI(t, f.svc, f.attorney, "/api/v1/contacts/"+string(id))
	if status != 200 || !strings.Contains(api, `"marital_status":"Widowed"`) || !strings.Contains(api, `"employer_title":"Teacher"`) || !strings.Contains(api, `"prefix":"Ms."`) {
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
	page := getHTML(t, f.svc, f.attorney, "/practice/contacts/"+string(id))
	for _, want := range []string{"Organization · LLC", "DBA Vale Farms", "Formed MO 2015-04-01", "EIN", "On file", "office@valefarms.example"} {
		if !strings.Contains(page, want) {
			t.Fatalf("organization page lacks %q", want)
		}
	}
	if strings.Contains(page, secret) || strings.Contains(page, "3456789") {
		t.Fatal("page shows the EIN")
	}
}

func TestNewContactFormRefusalKeepsValuesButNeverTheSSN(t *testing.T) {
	f := newContactFixture(t)
	const secret = "987-65-4321"
	code, _, body := postPage(t, f.svc, f.attorney, "/practice/contacts", url.Values{
		"kind": {"person"}, "given_name": {"Rhoda"}, "family_name": {"Quill"}, "ssn_ein": {secret}, "phone_1": {"12"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, `value="Rhoda"`) || !strings.Contains(body, "Enter a phone number") {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, secret) || strings.Contains(body, "4321") {
		t.Fatal("refused form echoes the SSN")
	}
	for _, row := range f.svc.db.Contacts() {
		if row.FullName == "Rhoda Quill" {
			t.Fatal("refused form left a contact behind")
		}
	}
	code, _, body = postPage(t, f.svc, f.staff, "/practice/contacts", url.Values{
		"kind": {"person"}, "given_name": {"Rhoda"}, "family_name": {"Quill"}, "ssn_ein": {secret},
	})
	if code == http.StatusSeeOther || strings.Contains(body, secret) {
		t.Fatalf("staff set an SSN: %d %s", code, body)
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

	post("/addresses", url.Values{"line1": {"4 Elm St"}, "city": {"Kirksville"}, "region": {"MO"}, "postal_code": {"63501"}, "county_id": {string(f.county.ID)}})
	addresses, _ := f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(addresses) != 1 || addresses[0].CountyID != f.county.ID {
		t.Fatalf("%+v", addresses)
	}
	post("/addresses/"+string(addresses[0].ID), url.Values{"line1": {"40 Elm St"}, "line2": {"Apt 2"}, "city": {"Kirksville"}, "region": {"MO"}, "postal_code": {"63501"}, "primary": {"1"}})
	addresses, _ = f.svc.CurrentAddresses(ctx, f.staff, row.ID)
	if len(addresses) != 1 || addresses[0].Line1 != "40 Elm St" || addresses[0].Line2 != "Apt 2" || !addresses[0].CountyID.IsZero() || !addresses[0].Primary {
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
	post("", url.Values{"marital_status": {"Married"}})
	got, err := f.svc.GetContact(ctx, f.staff, row.ID)
	if err != nil || got.DateOfBirth != "1970-01-02" || got.MaritalStatus != "Married" || got.FullName != "Otto Brand" {
		t.Fatal(err, got)
	}
	code, location, _ := postPage(t, f.svc, f.staff, base, url.Values{"date_of_birth": {"02/01/1970"}})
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
	if code, _, _ := postPage(t, f.svc, f.staff, openPath+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}}); code != http.StatusForbidden {
		t.Fatalf("staff set an SSN: %d", code)
	}
	code, location, _ = postPage(t, f.svc, f.attorney, openPath+"/identifier", url.Values{"ssn_ein": {"111-22-3333"}})
	if code != http.StatusSeeOther || strings.Contains(location, "error=") {
		t.Fatalf("attorney set %d %s", code, location)
	}
	for _, p := range []domain.Principal{f.attorney, f.admin, f.staff} {
		page := getHTML(t, f.svc, p, openPath)
		if strings.Contains(page, "111-22-3333") || strings.Contains(page, "3333") {
			t.Fatalf("%v sees the SSN", p.Roles)
		}
	}
	if page := getHTML(t, f.svc, f.attorney, openPath); !strings.Contains(page, "On file") || !strings.Contains(page, "Replace") {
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
