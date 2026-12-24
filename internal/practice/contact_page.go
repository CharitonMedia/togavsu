package practice

import (
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Contact page panels. Each panel is its own template block ("contact_panel_<name>")
// drawn in a section whose id is "panel-contact-<name>" and whose data-panel is the
// stable panel id below, so a page layout can place and hide them.
var ContactPanels = []string{ContactPanelIdentity, ContactPanelInfo, ContactPanelMatters, ContactPanelCustomFields, ContactPanelHistory}

// ContactScreen is what the new contact form and the contact page draw beyond the
// contact itself.
type ContactScreen struct {
	Kind            string
	Form            url.Values
	Phones          []PhoneLine
	Emails          []domain.ContactEmail
	Addresses       []AddressLine
	ClientMatters   []ContactMatter
	OtherMatters    []ContactMatter
	IdentifierShown bool
	IdentifierSet   bool
	// IdentifierMasked is the SSN or EIN with only its last four digits. IdentifierValue
	// is the full number, set only on the page a Show press draws.
	IdentifierMasked string
	IdentifierValue  string
	CanSetID         bool
	MatterChoices    []MatterChoice
	Roles            []string
	Initials         string
	Subline          string
	EntityTypes      []string
	States           []string
	// Fields are the custom fields the firm defined for contacts, which the new contact
	// form draws in its identity section. The contact page draws them from the page's ContactFields.
	Fields []ShownField
	// CanCapture is true when this person may create contacts, so the paste and drop
	// tool is on the form. Capture is the review of one read, when there is one.
	CanCapture bool
	Capture    *CaptureView
	// CaptureID is the stored review, so choosing another candidate keeps its source.
	CaptureID string
	// FormAction and FormSubmit are the save button. An update that was refused
	// posts back to that contact instead of creating a new one.
	FormAction string
	FormSubmit string
	// More holds emails, phones and addresses past the form's first fields.
	More []ShownInput
	// Updating is an explicit capture update. That form does not offer an SSN,
	// an EIN, or a matter attachment, because this action does not save them.
	Updating bool
	// Layout is the viewer's arrangement of the contact screen's panels, and LayoutID
	// the screen's layout page id (contactlayouts.go).
	Layout   pagelayout.Arrangement
	LayoutID string
}

// DetailsShown reports whether the editable contact form is on the page. A capture
// then submits that form. A hidden form keeps its own snapshot of the review.
func (s ContactScreen) DetailsShown() bool {
	return s.Layout.Visible(NewContactPanelForm)
}

// ShownInput is one extra editable capture field.
type ShownInput struct {
	Label, Name, Value string
}

func extraCaptureInputs(f url.Values) []ShownInput {
	var out []ShownInput
	for n := k2; n <= k8; n++ {
		if n > k2 {
			phone := "phone_" + strconv.Itoa(n)
			if v := f.Get(phone); v != "" {
				out = append(out, ShownInput{"Phone", phone, v})
			}
		}
		email := "email_" + strconv.Itoa(n)
		if v := f.Get(email); v != "" {
			out = append(out, ShownInput{"Email", email, v})
		}
		prefix := "addr_" + strconv.Itoa(n) + "_"
		if f.Get(prefix+"line1") != "" || f.Get(prefix+"city") != "" || f.Get(prefix+"postal_code") != "" {
			for _, part := range []struct{ label, key string }{
				{"Street", "line1"}, {"Apt or suite", "line2"}, {"City", "city"}, {"State", "region"}, {"ZIP", "postal_code"},
			} {
				out = append(out, ShownInput{part.label, prefix + part.key, f.Get(prefix + part.key)})
			}
		}
	}
	return out
}

// Listed reports whether value is one of the choices, so a select can keep a stored
// value the list does not offer instead of dropping it on the next save.
func (ContactScreen) Listed(choices []string, value string) bool {
	return containsString(choices, value)
}

// PhoneLine is a current phone with the module actions beside it.
type PhoneLine struct {
	domain.ContactPhone
	Items []PhoneAction
}

// Display is the phone as people read it: (660) 555-0101 for a US number.
func (p PhoneLine) Display() string { return PhoneDisplay(p.PhoneE164) }

// AddressLine is a current address as the contact page lists it.
type AddressLine struct {
	domain.ContactAddress
}

// FieldName is the form name a custom field's value posts under.
func (ContactScreen) FieldName(f ShownField) string { return "cf_" + string(f.DefinitionID) }

func choices(screen *ContactScreen) {
	screen.EntityTypes, screen.States = EntityTypeChoices, USStates
}

// customInputs are the custom field values a form posted as cf_<definition id>. Blank
// values are left out when skipBlank is set, so a new contact stores only what was given;
// a required field left blank is still refused.
func customInputs(f url.Values, skipBlank bool) []CustomInput {
	var out []CustomInput
	for key, vals := range f {
		if !strings.HasPrefix(key, "cf_") || len(key) == len("cf_") || len(vals) == 0 {
			continue
		}
		if skipBlank && strings.TrimSpace(vals[0]) == "" {
			continue
		}
		out = append(out, CustomInput{DefinitionID: domain.ID(key[len("cf_"):]), Value: vals[0]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DefinitionID < out[j].DefinitionID })
	return out
}

// newContactPage is the create form the Contacts list's New button and the shell's New
// menu open. ?kind=organization opens the organization form.
func (h *Handler) newContactPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	kind := KindPerson
	if r.URL.Query().Get("kind") == KindOrganization {
		kind = KindOrganization
	}
	if id := strings.TrimSpace(r.URL.Query().Get("capture")); id != "" {
		if keptKind, form, view, ok := h.loadCapture(r.Context(), p, id); ok {
			h.renderNewContact(w, r, p, keptKind, form, "", http.StatusOK, view)
			return
		}
	}
	h.renderNewContact(w, r, p, kind, url.Values{}, "", http.StatusOK, nil)
}

func (h *Handler) renderNewContact(w http.ResponseWriter, r *http.Request, p domain.Principal, kind string, form url.Values, msg string, status int, capture *CaptureView) {
	ctx := r.Context()
	if form == nil {
		form = url.Values{}
	}
	if !h.matterAllowed(ctx, p, form.Get("matter")) {
		form = copyForm(form)
		form.Del("matter")
		form.Del("role")
	}
	if form.Get("idempotency_key") == "" {
		form = copyForm(form)
		if id, err := domain.NewID(); err == nil {
			form.Set("idempotency_key", string(id))
		}
	}
	screen := ContactScreen{Kind: kind, Form: form, CanSetID: h.Svc.CanSetIdentifier(ctx, p), CanCapture: h.Svc.CanWriteContact(ctx, p), Capture: capture, CaptureID: r.URL.Query().Get("capture")}
	screen.FormAction = "/practice/contacts"
	screen.FormSubmit = "Create person"
	if kind == KindOrganization {
		screen.FormSubmit = "Create organization"
	}
	if capture != nil && capture.UpdateAction != "" {
		screen.Updating = true
		screen.FormAction = capture.UpdateAction
		name := capture.UpdateName
		if name == "" {
			name = "this contact"
		}
		screen.FormSubmit = "Update " + name
	}
	choices(&screen)
	screen.Fields = h.Svc.NewContactFields(ctx, p)
	for i := range screen.Fields {
		screen.Fields[i].Value = form.Get(screen.FieldName(screen.Fields[i]))
	}
	screen.More = extraCaptureInputs(form)
	screen.MatterChoices, _ = h.Svc.MatterChoices(ctx, p)
	screen.Roles = h.Svc.PartyRoleChoices(ctx)
	title := "New person"
	if kind == KindOrganization {
		title = "New organization"
	}
	var scripts []string
	if screen.CanCapture {
		scripts = []string{"/ui/static/contact-capture.js"}
	}
	back := "/practice/contacts/new"
	q := url.Values{}
	if kind == KindOrganization {
		q.Set("kind", KindOrganization)
	}
	if capture != nil {
		if id := h.keepCapture(p.UserID, r.URL.Query().Get("capture"), kind, form, capture, captureOrigin{}); id != "" {
			q.Set("capture", id)
		}
	}
	if len(q) > 0 {
		back += "?" + q.Encode()
	}
	// The paste and drop panel is offered only to a person who may create contacts.
	keep := func(id string) bool { return id != NewContactPanelCapture || screen.CanCapture }
	if err := h.arrangeContact(r, p, &screen, ContactNewPageID, back, keep); err != nil {
		writeErr(w, err)
		return
	}
	h.renderFramed(w, r, "contact_new.html", page{Title: title, CSRF: h.csrf(w, r), ContactScreen: screen, Error: msg, Status: status}, scripts, false)
}

// createContactPost stores the new contact form. A form the service refuses draws again
// with the message and every value but the SSN or EIN.
func (h *Handler) createContactPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	f := r.PostForm
	kind := strings.TrimSpace(f.Get("kind"))
	if kind == "" {
		kind = KindPerson
	}
	in := postedContact(f)
	if strings.TrimSpace(f.Get("matter")) != "" {
		var err error
		if in.MatterID, err = h.Svc.MatchMatter(r.Context(), p, f.Get("matter")); err != nil {
			h.newContactFailed(w, r, p, kind, f, err)
			return
		}
		in.Role = f.Get("role")
	}
	row, err := h.Svc.CreateContactWith(r.Context(), p, in)
	if err != nil {
		h.newContactFailed(w, r, p, kind, f, err)
		return
	}
	http.Redirect(w, r, "/practice/contacts/"+string(row.ID), http.StatusSeeOther)
}

func (h *Handler) newContactFailed(w http.ResponseWriter, r *http.Request, p domain.Principal, kind string, f url.Values, err error) {
	msg, ok := validationMessage(err)
	if !ok {
		writeErr(w, err)
		return
	}
	keep := url.Values{}
	for k, v := range f {
		if k != "ssn_ein" && k != "csrf" {
			keep[k] = v
		}
	}
	// A refused create keeps the review it was posted from, after the document and
	// the matched contacts are read again. The posted values stay so they can be corrected.
	var view *CaptureView
	if capID := strings.TrimSpace(f.Get("capture")); capID != "" {
		if _, _, kept, ok := h.loadCapture(r.Context(), p, capID); ok {
			view = kept
			q := r.URL.Query()
			q.Set("capture", capID)
			r.URL.RawQuery = q.Encode()
		}
	}
	h.renderNewContact(w, r, p, kind, keep, msg, http.StatusUnprocessableEntity, view)
}

// postedContact reads the new-contact form. A blank idempotency key is ignored.
// source is kept only for a capture review, so a typed form is not labeled as one.
func postedContact(f url.Values) NewContact {
	kind := strings.TrimSpace(f.Get("kind"))
	if kind == "" {
		kind = KindPerson
	}
	in := NewContact{Contact: contactInput(kind, f), Email: f.Get("email"), Address: addressInput(f)}
	for n := k2; n <= k8; n++ {
		if e := strings.TrimSpace(f.Get("email_" + strconv.Itoa(n))); e != "" {
			in.MoreEmails = append(in.MoreEmails, e)
		}
		prefix := "addr_" + strconv.Itoa(n) + "_"
		extra := domain.ContactAddress{Line1: f.Get(prefix + "line1"), Line2: f.Get(prefix + "line2"), City: f.Get(prefix + "city"), Region: f.Get(prefix + "region"), PostalCode: f.Get(prefix + "postal_code")}
		if addressGiven(extra) {
			in.MoreAddresses = append(in.MoreAddresses, extra)
		}
	}
	in.Contact.Custom = customInputs(f, true)
	if f.Get("source") == "capture" {
		in.Contact.Source = "capture"
	}
	if key := strings.TrimSpace(f.Get("update_idempotency_key")); key != "" && len(key) <= k200 {
		in.Contact.IdempotencyKey = key
	} else if key := strings.TrimSpace(f.Get("idempotency_key")); key != "" && len(key) <= k200 {
		in.Contact.IdempotencyKey = key
	}
	primary := f.Get("primary_phone")
	for n := k1; n <= k8; n++ {
		key := strconv.Itoa(n)
		in.Phones = append(in.Phones, NewPhone{Phone: f.Get("phone_" + key), Label: f.Get("phone_" + key + "_label"), Primary: primary == key || (primary == "" && n == k1)})
	}
	return in
}

func copyForm(f url.Values) url.Values {
	out := make(url.Values, len(f))
	for k, v := range f {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// validationMessage is the message of a refused value, for a form to show.
// forbidden reports a refusal for the caller's role.
func forbidden(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeForbidden
}

// notAllowed draws the app's not-allowed page for a form the caller's role can't send:
// the message under the title and a link back, with the 403 status kept.
func (h *Handler) notAllowed(w http.ResponseWriter, r *http.Request, msg, back, backLabel string) {
	body := `<p><a href="` + template.HTMLEscapeString(back) + `">` + template.HTMLEscapeString(backLabel) + `</a></p>`
	frame.Write(w, r, frame.Page{Title: "Not available", Area: "practice", Status: http.StatusForbidden, Error: msg, Body: template.HTML(body)})
}

func validationMessage(err error) (string, bool) {
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeValidation {
		return sentence(api.Message), true
	}
	return "", false
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	for i, r := range s {
		s = string(unicode.ToUpper(r)) + s[i+len(string(r)):]
		break
	}
	if s != "" && !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func contactInput(kind string, f url.Values) ContactInput {
	in := ContactInput{
		Kind: kind, AlsoKnownAs: f.Get("also_known_as"), SSNEIN: strings.TrimSpace(f.Get("ssn_ein")),
	}
	if kind == KindOrganization {
		in.FullName = f.Get("organization_name")
		in.EntityType, in.FormationState, in.FormationDate = f.Get("entity_type"), f.Get("formation_state"), f.Get("formation_date")
		return in
	}
	in.Prefix, in.GivenName, in.MiddleName = f.Get("prefix"), f.Get("given_name"), f.Get("middle_name")
	in.FamilyName, in.Suffix, in.PreferredName = f.Get("family_name"), f.Get("suffix"), f.Get("preferred_name")
	in.DateOfBirth = f.Get("date_of_birth")
	return in
}

func addressInput(f url.Values) domain.ContactAddress {
	return domain.ContactAddress{
		Label: f.Get("address_label"), Line1: f.Get("line1"), Line2: f.Get("line2"), City: f.Get("city"),
		Region: f.Get("region"), PostalCode: f.Get("postal_code"), Primary: f.Get("primary") != "",
	}
}

func (h *Handler) contactPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.drawContact(w, r, p, "")
}

// contactIdentifierShowPost is the Show button beside a masked SSN or EIN. It draws the
// contact page with the full number and logs the view in the contact's history.
func (h *Handler) contactIdentifierShowPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	ctx, after := domain.WithAfterResponse(r.Context())
	r = r.WithContext(ctx)
	value, err := h.Svc.RevealIdentifier(ctx, p, id)
	if forbidden(err) {
		h.notAllowed(w, r, "Your role can't see an SSN or EIN.", "/practice/contacts/"+string(id), "Back to the contact")
		return
	}
	if err != nil {
		h.contactBack(w, r, id, "identity", "", err)
		return
	}
	// Draw the page first and log the view only once it is ready, so a page that
	// fails to load records no view; a view that fails to log shows no number.
	page := httptest.NewRecorder()
	shown := h.drawContact(page, r, p, value)
	// A Show from an older tab, after the viewer hid the identity panel, draws the
	// page without the number and logs no view.
	if page.Code == http.StatusOK && shown {
		if err := after.Run(ctx); err != nil {
			h.contactBack(w, r, id, "identity", "", err)
			return
		}
	}
	for k, v := range page.Header() {
		w.Header()[k] = v
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(page.Code)
	_, _ = w.Write(page.Body.Bytes())
}

// drawContact draws the contact page. shownID, when set, is the full SSN or EIN a Show
// press asked for; drawContact reports whether the page drew it.
func (h *Handler) drawContact(w http.ResponseWriter, r *http.Request, p domain.Principal, shownID string) bool {
	ctx := r.Context()
	id := domain.ID(r.PathValue("contact_id"))
	row, err := h.Svc.GetContact(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return false
	}
	// The page draws the SSN or EIN masked to its last four digits. The full number
	// shows only after a Show press, which logs the view.
	row.SSNEINCiphertext = ""
	history, err := h.Svc.History(ctx, p, "contact", id)
	if err != nil {
		writeErr(w, err)
		return false
	}
	loc := h.firmZone(ctx)
	for i := range history {
		history[i].At = history[i].At.In(loc)
	}
	fields, err := h.Svc.CustomFields(ctx, p, RecordContact, id, domain.ID(""))
	if err != nil {
		writeErr(w, err)
		return false
	}
	screen := ContactScreen{Kind: row.Kind, CanSetID: h.Svc.CanSetIdentifier(ctx, p)}
	choices(&screen)
	screen.IdentifierShown, screen.IdentifierSet, screen.IdentifierMasked = h.Svc.IdentifierStatus(ctx, p, id)
	screen.IdentifierValue = shownID
	items := map[domain.ID][]PhoneAction{}
	var phoneRows []PhoneRow
	if h.PhoneItems != nil {
		phoneRows, err = h.PhoneItems(r, p, id)
		if err != nil {
			writeErr(w, err)
			return false
		}
		for _, pr := range phoneRows {
			items[pr.Phone.ID] = pr.Items
		}
	}
	phones, err := h.Svc.CurrentPhones(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return false
	}
	for _, ph := range phones {
		screen.Phones = append(screen.Phones, PhoneLine{ContactPhone: ph, Items: items[ph.ID]})
	}
	if screen.Emails, err = h.Svc.CurrentEmails(ctx, p, id); err != nil {
		writeErr(w, err)
		return false
	}
	addresses, err := h.Svc.CurrentAddresses(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return false
	}
	for _, a := range addresses {
		screen.Addresses = append(screen.Addresses, AddressLine{ContactAddress: a})
	}
	matters, err := h.Svc.ContactMatters(ctx, p, id)
	if err != nil {
		writeErr(w, err)
		return false
	}
	for _, m := range matters {
		if m.Role == "client" {
			screen.ClientMatters = append(screen.ClientMatters, m)
		} else {
			screen.OtherMatters = append(screen.OtherMatters, m)
		}
	}
	screen.MatterChoices, _ = h.Svc.MatterChoices(ctx, p)
	screen.Roles = h.Svc.PartyRoleChoices(ctx)
	screen.Initials = initials(row)
	var city string
	if len(screen.Addresses) > 0 {
		city = screen.Addresses[0].City
		if st := screen.Addresses[0].Region; st != "" && city != "" {
			city += ", " + st
		}
	}
	screen.Subline = contactSubline(row, city, h.Svc.todayDate(ctx))
	if err := h.arrangeContact(r, p, &screen, ContactPageID, "/practice/contacts/"+string(id), nil); err != nil {
		writeErr(w, err)
		return false
	}
	if !screen.Layout.Visible(ContactPanelIdentity) {
		screen.IdentifierValue = ""
	}
	h.render(w, r, "contact.html", page{
		Title: row.FullName, CSRF: h.csrf(w, r), Contact: row, History: history, ContactFields: fields,
		PhoneRows: phoneRows, ContactScreen: screen,
	})
	return screen.IdentifierValue != ""
}

func initials(c domain.Contact) string {
	first, rest := c.GivenName, c.FamilyName
	if c.Kind == KindOrganization || strings.TrimSpace(first+rest) == "" {
		first, rest, _ = strings.Cut(strings.Join(strings.Fields(c.FullName), " "), " ")
	}
	out := firstLetter(first)
	if words := strings.Fields(rest); len(words) >= 1 {
		out += firstLetter(words[len(words)-1])
	}
	return out
}

func firstLetter(s string) string {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return string(unicode.ToUpper(r))
		}
	}
	return ""
}

// ageOn is the age in whole years on now's calendar day, by month and day so leap years
// do not move a birthday.
func ageOn(dob, now time.Time) int {
	age := now.Year() - dob.Year()
	if now.Month() < dob.Month() || now.Month() == dob.Month() && now.Day() < dob.Day() {
		age--
	}
	return age
}

// contactSubline is the short line under the name: age (or age at death) and city for a
// person; where and
// when an organization was formed.
func contactSubline(c domain.Contact, city string, now time.Time) string {
	var parts []string
	if c.Kind == KindOrganization {
		formed := strings.TrimSpace("Formed " + strings.TrimSpace(c.FormationState+" "+c.FormationDate))
		if formed != "Formed" {
			parts = append(parts, formed)
		}
	} else {
		dob, dobErr := time.Parse("2006-01-02", c.DateOfBirth)
		if dod, err := time.Parse("2006-01-02", c.DateOfDeath); err == nil && !dod.After(now) {
			// A person who has died shows their age at death, not a living age.
			if dobErr == nil && !dob.After(dod) {
				parts = append(parts, "Died at "+strconv.Itoa(ageOn(dob, dod)))
			} else {
				parts = append(parts, "Deceased")
			}
		} else if dobErr == nil && !dob.After(now) {
			parts = append(parts, "Age "+strconv.Itoa(ageOn(dob, now)))
		}
	}
	if city != "" {
		parts = append(parts, city)
	}
	return strings.Join(parts, " · ")
}

// contactBack sends a contact page post back to the page, with the refusal shown when
// the service refused a value.
func (h *Handler) contactBack(w http.ResponseWriter, r *http.Request, id domain.ID, panel, notice string, err error) {
	q := url.Values{}
	if err != nil {
		if forbidden(err) {
			h.notAllowed(w, r, "You don't have permission to make that change.", "/practice/contacts/"+string(id), "Back to the contact")
			return
		}
		msg, ok := validationMessage(err)
		if !ok {
			writeErr(w, err)
			return
		}
		q.Set("error", msg)
	} else if notice != "" {
		q.Set("notice", notice)
	}
	target := "/practice/contacts/" + string(id)
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	if panel != "" {
		target += "#panel-contact-" + panel
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// editContactPost saves the contact fields a form sent; fields the form leaves out keep
// their value, so each inline edit posts only its own fields.
func (h *Handler) editContactPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	f := r.PostForm
	var patch ContactPatch
	for key, dst := range map[string]**string{
		"prefix": &patch.Prefix, "given_name": &patch.GivenName, "middle_name": &patch.MiddleName,
		"family_name": &patch.FamilyName, "suffix": &patch.Suffix, "preferred_name": &patch.PreferredName,
		"also_known_as": &patch.AlsoKnownAs, "date_of_birth": &patch.DateOfBirth, "date_of_death": &patch.DateOfDeath,
		"organization_name": &patch.FullName,
		"entity_type":       &patch.EntityType, "formation_state": &patch.FormationState, "formation_date": &patch.FormationDate,
	} {
		if vals, sent := f[key]; sent && len(vals) > 0 {
			v := strings.TrimSpace(vals[0])
			*dst = &v
		}
	}
	_, err := h.Svc.PatchContact(r.Context(), p, id, patch)
	h.contactBack(w, r, id, "identity", "", err)
}

func (h *Handler) unarchiveContactPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	no := false
	_, err := h.Svc.PatchContact(r.Context(), p, id, ContactPatch{Archived: &no})
	h.contactBack(w, r, id, "", "", err)
}

func (h *Handler) contactIdentifierPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	_, err := h.Svc.SetIdentifier(r.Context(), p, id, r.PostForm.Get("ssn_ein"))
	if forbidden(err) {
		h.notAllowed(w, r, "Your role can't add or replace an SSN or EIN.", "/practice/contacts/"+string(id), "Back to the contact")
		return
	}
	h.contactBack(w, r, id, "identity", "Number saved.", err)
}

func (h *Handler) contactPhonePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	f := r.PostForm
	ctx := r.Context()
	var err error
	if phoneID := domain.ID(r.PathValue("phone_id")); !phoneID.IsZero() {
		if err = h.ownedPhone(r, p, id, phoneID); err == nil {
			_, err = h.Svc.EditPhone(ctx, p, phoneID, f.Get("phone"), f.Get("label"), f.Get("primary") != "")
		}
	} else {
		var e164 string
		if e164, err = NormalizePhone(f.Get("phone")); err == nil {
			_, err = h.Svc.AddPhone(ctx, p, id, strings.TrimSpace(f.Get("label")), e164, h.Svc.today(ctx), f.Get("primary") != "")
		}
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) contactPhoneRemovePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id, phoneID := domain.ID(r.PathValue("contact_id")), domain.ID(r.PathValue("phone_id"))
	err := h.ownedPhone(r, p, id, phoneID)
	if err == nil {
		_, err = h.Svc.EndPhone(r.Context(), p, phoneID)
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) ownedPhone(r *http.Request, p domain.Principal, contact, id domain.ID) error {
	row, err := h.Svc.GetPhone(r.Context(), p, id)
	if err == nil && row.ContactID != contact {
		err = domain.NotFound("phone")
	}
	if err == nil && !current(row.EffectiveTo, h.Svc.today(r.Context())) {
		err = domain.Invalid("phone", "this phone was already removed")
	}
	return err
}

func (h *Handler) contactEmailPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	f := r.PostForm
	ctx := r.Context()
	var err error
	if emailID := domain.ID(r.PathValue("email_id")); !emailID.IsZero() {
		if err = h.ownedEmail(r, p, id, emailID); err == nil {
			_, err = h.Svc.EditEmail(ctx, p, emailID, f.Get("email"), f.Get("label"), f.Get("primary") != "")
		}
	} else {
		_, err = h.Svc.AddEmail(ctx, p, id, strings.TrimSpace(f.Get("label")), f.Get("email"), h.Svc.today(ctx), f.Get("primary") != "")
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) contactEmailRemovePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id, emailID := domain.ID(r.PathValue("contact_id")), domain.ID(r.PathValue("email_id"))
	err := h.ownedEmail(r, p, id, emailID)
	if err == nil {
		_, err = h.Svc.EndEmail(r.Context(), p, emailID)
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) ownedEmail(r *http.Request, p domain.Principal, contact, id domain.ID) error {
	row, err := h.Svc.GetEmail(r.Context(), p, id)
	if err == nil && row.ContactID != contact {
		err = domain.NotFound("email")
	}
	if err == nil && !current(row.EffectiveTo, h.Svc.today(r.Context())) {
		err = domain.Invalid("email", "this email was already removed")
	}
	return err
}

func (h *Handler) contactAddressPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	addr := addressInput(r.PostForm)
	ctx := r.Context()
	var err error
	if addressID := domain.ID(r.PathValue("address_id")); !addressID.IsZero() {
		if err = h.ownedAddress(r, p, id, addressID); err == nil {
			_, err = h.Svc.EditAddress(ctx, p, addressID, addr)
		}
	} else if !addressGiven(addr) {
		err = domain.Invalid("line1", "enter a street, city, or ZIP")
	} else {
		addr.ContactID, addr.EffectiveFrom, addr.Country = id, h.Svc.today(ctx), "US"
		_, err = h.Svc.AddAddress(ctx, p, addr)
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) contactAddressRemovePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id, addressID := domain.ID(r.PathValue("contact_id")), domain.ID(r.PathValue("address_id"))
	err := h.ownedAddress(r, p, id, addressID)
	if err == nil {
		_, err = h.Svc.EndAddress(r.Context(), p, addressID)
	}
	h.contactBack(w, r, id, "info", "", err)
}

func (h *Handler) ownedAddress(r *http.Request, p domain.Principal, contact, id domain.ID) error {
	row, err := h.Svc.GetAddress(r.Context(), p, id)
	if err == nil && row.ContactID != contact {
		err = domain.NotFound("address")
	}
	if err == nil && !current(row.EffectiveTo, h.Svc.today(r.Context())) {
		err = domain.Invalid("address", "this address was already removed")
	}
	return err
}

// contactMatterPost links the contact to a matter the picker names, with a role.
func (h *Handler) contactMatterPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := domain.ID(r.PathValue("contact_id"))
	matter, err := h.Svc.MatchMatter(ctx, p, r.PostForm.Get("matter"))
	if err == nil && matter.IsZero() {
		err = domain.Invalid("matter", "pick a matter from the list")
	}
	if err == nil {
		_, err = h.Svc.AddParty(ctx, p, matter, PartyInput{ContactID: id, Role: r.PostForm.Get("role")})
	}
	h.contactBack(w, r, id, "matters", "", err)
}
