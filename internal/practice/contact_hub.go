package practice

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Choices the new contact form and the contact page offer. Stored values are the
// option text itself, except US citizen, which stores "yes" or "no".
var (
	GenderChoices        = []string{"Male", "Female"}
	MaritalStatusChoices = []string{"Single", "Married", "Divorced", "Widowed"}
	EntityTypeChoices    = []string{"LLC", "C-Corp", "S-Corp", "Nonprofit", "Trust", "Revocable trust", "Irrevocable trust",
		"Charity", "Government agency", "Partnership", "Sole proprietorship", "Estate", "Other"}
	USStates = []string{"AL", "AK", "AZ", "AR", "CA", "CO", "CT", "DE", "DC", "FL", "GA", "HI", "ID", "IL", "IN", "IA", "KS",
		"KY", "LA", "ME", "MD", "MA", "MI", "MN", "MS", "MO", "MT", "NE", "NV", "NH", "NJ", "NM", "NY", "NC", "ND", "OH", "OK",
		"OR", "PA", "RI", "SC", "SD", "TN", "TX", "UT", "VT", "VA", "WA", "WV", "WI", "WY"}
)

// checkPersonDetails refuses a gender, marital status or citizenship the form does not offer.
func checkPersonDetails(in ContactInput) error {
	if g := strings.TrimSpace(in.Gender); g != "" && !containsString(GenderChoices, g) {
		return domain.Invalid("gender", "choose a gender from the list")
	}
	if m := strings.TrimSpace(in.MaritalStatus); m != "" && !containsString(MaritalStatusChoices, m) {
		return domain.Invalid("marital_status", "choose a marital status from the list")
	}
	if c := strings.TrimSpace(in.USCitizen); c != "" && c != "yes" && c != "no" {
		return domain.Invalid("us_citizen", "US citizen is yes or no")
	}
	return nil
}

// NewPhone is one phone row on the new contact form.
type NewPhone struct {
	Phone   string
	Label   string
	Primary bool
}

// NewContact is the whole new contact form: the contact, its first phones, email and
// address, and an optional matter to attach it to with a role.
type NewContact struct {
	Contact  ContactInput
	Phones   []NewPhone
	Email    string
	Address  domain.ContactAddress
	MatterID domain.ID
	Role     string
}

// CreateContactWith stores the contact and everything the form gave in one unit, so a
// failed phone, email, address or matter link leaves no half-made contact behind.
func (s *Service) CreateContactWith(ctx context.Context, p domain.Principal, in NewContact) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	// Check every part before the contact exists, so a refused value leaves nothing
	// behind even where the store has no transaction to roll back.
	var phones []NewPhone
	primarySet := false
	for _, ph := range in.Phones {
		if strings.TrimSpace(ph.Phone) == "" {
			continue
		}
		e164, err := NormalizePhone(ph.Phone)
		if err != nil {
			return domain.Contact{}, err
		}
		primary := ph.Primary && !primarySet
		primarySet = primarySet || primary
		phones = append(phones, NewPhone{Phone: e164, Label: strings.TrimSpace(ph.Label), Primary: primary})
	}
	if len(phones) > 0 && !primarySet {
		phones[0].Primary = true
	}
	email := strings.TrimSpace(in.Email)
	if email != "" && !validEmail(email) {
		return domain.Contact{}, domain.Invalid("email", "enter an email address")
	}
	if err := s.checkCounty(ctx, in.Address.CountyID); err != nil {
		return domain.Contact{}, err
	}
	if err := checkPersonDetails(in.Contact); err != nil {
		return domain.Contact{}, err
	}
	if !in.MatterID.IsZero() {
		if err := s.gateMatter(ctx, p, in.MatterID, domain.ActionWrite); err != nil {
			return domain.Contact{}, err
		}
		if !containsString(s.PartyRoleChoices(ctx), in.Role) {
			return domain.Contact{}, domain.Invalid("role", "choose a role from the list")
		}
	}
	row, err := s.CreateContact(ctx, p, in.Contact)
	if err != nil {
		return domain.Contact{}, err
	}
	today := s.today()
	for _, ph := range phones {
		if _, err := s.AddPhone(ctx, p, row.ID, ph.Label, ph.Phone, today, ph.Primary); err != nil {
			return domain.Contact{}, err
		}
	}
	if email != "" {
		if _, err := s.AddEmail(ctx, p, row.ID, "", email, today, true); err != nil {
			return domain.Contact{}, err
		}
	}
	if addressGiven(in.Address) {
		addr := in.Address
		addr.ContactID, addr.Primary, addr.EffectiveFrom = row.ID, true, today
		if addr.Country == "" {
			addr.Country = "US"
		}
		if _, err := s.AddAddress(ctx, p, addr); err != nil {
			return domain.Contact{}, err
		}
	}
	if !in.MatterID.IsZero() {
		if _, err := s.AddParty(ctx, p, in.MatterID, PartyInput{ContactID: row.ID, Role: in.Role}); err != nil {
			return domain.Contact{}, err
		}
	}
	return row, nil
}

func addressGiven(a domain.ContactAddress) bool {
	return strings.TrimSpace(a.Line1+a.Line2+a.City+a.PostalCode) != ""
}

func (s *Service) today() string { return s.clock().Format("2006-01-02") }

// A US number typed without +: ten digits, or eleven starting with the country code 1.
var (
	usLocal       = regexp.MustCompile(`^[2-9][0-9]{9}$`)
	usWithCountry = regexp.MustCompile(`^1[2-9][0-9]{9}$`)
)

// usStored is a stored US number in E.164, split into area code, exchange and line.
var usStored = regexp.MustCompile(`^\+1([2-9][0-9]{2})([0-9]{3})([0-9]{4})$`)

// PhoneDisplay shows a stored US number as (660) 555-0101. Any other number is shown as
// stored. Links keep the E.164 value.
func PhoneDisplay(e164 string) string {
	if !usStored.MatchString(e164) {
		return e164
	}
	return usStored.ReplaceAllString(e164, "($1) $2-$3")
}

// NormalizePhone turns a typed US or international number into E.164: ten digits get +1,
// eleven starting with 1 get +, a number that starts with + keeps its digits.
func NormalizePhone(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(strings.ToLower(raw), "x#") {
		return "", domain.Invalid("phone", "enter the phone number without an extension")
	}
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	d := digits.String()
	var out string
	switch {
	case strings.HasPrefix(raw, "+"), usWithCountry.MatchString(d):
		out = "+" + d
	case usLocal.MatchString(d):
		out = "+1" + d
	default:
		return "", domain.Invalid("phone", "enter a phone number like (660) 555-0100")
	}
	if _, err := domain.ParseE164(out); err != nil {
		return "", domain.Invalid("phone", "enter a phone number like (660) 555-0100")
	}
	return out, nil
}

// current reports whether a row has not been ended. A row that starts later is not
// ended; the lists below use domain.EffectiveOn, which also leaves it out until it starts.
func current(to, today string) bool { return to == "" || to > today }

// CurrentPhones, CurrentEmails and CurrentAddresses list a contact's rows in effect today
// (started and not ended), primary first. Ended rows stay in the edit history.
func (s *Service) CurrentPhones(ctx context.Context, p domain.Principal, contact domain.ID) ([]domain.ContactPhone, error) {
	rows, err := s.ListPhones(ctx, p, contact)
	if err != nil {
		return nil, err
	}
	today := s.today()
	var out []domain.ContactPhone
	for _, row := range rows {
		if domain.EffectiveOn(row.EffectiveFrom, row.EffectiveTo, today) {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Primary && !out[j].Primary })
	return out, nil
}

func (s *Service) CurrentEmails(ctx context.Context, p domain.Principal, contact domain.ID) ([]domain.ContactEmail, error) {
	rows, err := s.ListEmails(ctx, p, contact)
	if err != nil {
		return nil, err
	}
	today := s.today()
	var out []domain.ContactEmail
	for _, row := range rows {
		if domain.EffectiveOn(row.EffectiveFrom, row.EffectiveTo, today) {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Primary && !out[j].Primary })
	return out, nil
}

func (s *Service) CurrentAddresses(ctx context.Context, p domain.Principal, contact domain.ID) ([]domain.ContactAddress, error) {
	rows, err := s.ListAddresses(ctx, p, contact)
	if err != nil {
		return nil, err
	}
	today := s.today()
	var out []domain.ContactAddress
	for _, row := range rows {
		if domain.EffectiveOn(row.EffectiveFrom, row.EffectiveTo, today) {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Primary && !out[j].Primary })
	return out, nil
}

// EditPhone changes a phone's number, label and primary flag. A new number closes the
// old row and adds a new one, so the history keeps both.
func (s *Service) EditPhone(ctx context.Context, p domain.Principal, id domain.ID, phone, label string, primary bool) (_ domain.ContactPhone, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	e164, err := NormalizePhone(phone)
	if err != nil {
		return domain.ContactPhone{}, err
	}
	prev, err := s.GetPhone(ctx, p, id)
	if err != nil {
		return domain.ContactPhone{}, err
	}
	if !current(prev.EffectiveTo, s.today()) {
		return domain.ContactPhone{}, domain.Invalid("phone", "this phone was removed; add it again instead")
	}
	row, err := s.RevisePhone(ctx, p, id, e164, "", strings.TrimSpace(label))
	if err != nil {
		return domain.ContactPhone{}, err
	}
	if row.Primary == primary {
		return row, nil
	}
	if primary {
		if err := s.clearPrimaryPhone(ctx, p, row.ContactID); err != nil {
			return domain.ContactPhone{}, err
		}
	}
	row, err = s.db.Phone(ctx, row.ID)
	if err != nil {
		return domain.ContactPhone{}, missing(err, "phone")
	}
	row.Primary = primary
	row.UpdatedAt = s.clock()
	if err := s.db.UpdatePhone(ctx, row); err != nil {
		return domain.ContactPhone{}, err
	}
	if err := s.record(ctx, p, []change{{
		ContactID: row.ContactID, Entity: "contact_phone", EntityID: row.ID, Field: "primary",
		Old: boolText(!primary), New: boolText(primary), Kind: "update", Action: "contact.phone_updated", Summary: "Updated a phone",
	}}); err != nil {
		return domain.ContactPhone{}, err
	}
	return row, nil
}

// EndPhone removes a phone from the contact by ending it today. The row stays in history.
func (s *Service) EndPhone(ctx context.Context, p domain.Principal, id domain.ID) (_ domain.ContactPhone, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, err := s.GetPhone(ctx, p, id)
	if err != nil {
		return domain.ContactPhone{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactPhone{}, err
	}
	today := s.today()
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges("contact_phone", row.ID, row.ContactID, row.EffectiveTo, today, row.Primary,
		"contact.phone_removed", "Removed phone "+row.PhoneE164)
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdatePhone(ctx, row); err != nil {
		return domain.ContactPhone{}, err
	}
	return row, s.record(ctx, p, changes)
}

// EditEmail changes an email's address, label and primary flag in place.
func (s *Service) EditEmail(ctx context.Context, p domain.Principal, id domain.ID, email, label string, primary bool) (_ domain.ContactEmail, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if strings.TrimSpace(email) == "" {
		return domain.ContactEmail{}, domain.Invalid("email", "enter an email address")
	}
	prev, err := s.GetEmail(ctx, p, id)
	if err != nil {
		return domain.ContactEmail{}, err
	}
	if !current(prev.EffectiveTo, s.today()) {
		return domain.ContactEmail{}, domain.Invalid("email", "this email was removed; add it again instead")
	}
	label = strings.TrimSpace(label)
	row, err := s.ReviseEmail(ctx, p, id, email, label)
	if err != nil {
		return domain.ContactEmail{}, err
	}
	// ReviseEmail keeps the old label when the new one is blank; on this form a
	// blank label means clear it.
	var changes []change
	if label == "" && row.Label != "" {
		changes = append(changes, change{
			ContactID: row.ContactID, Entity: "contact_email", EntityID: row.ID, Field: "label",
			Old: row.Label, New: "", Kind: "update", Action: "contact.email_updated", Summary: "Updated an email",
		})
		row.Label = ""
	}
	if row.Primary != primary {
		if primary {
			if err := s.clearPrimaryEmail(ctx, p, row.ContactID); err != nil {
				return domain.ContactEmail{}, err
			}
		}
		ch := change{
			ContactID: row.ContactID, Entity: "contact_email", EntityID: row.ID, Field: "primary",
			Old: boolText(!primary), New: boolText(primary), Kind: "update", Action: "contact.email_updated", Summary: "Updated an email",
		}
		if len(changes) != 0 {
			ch.Action, ch.Summary, ch.SkipEvent = "", "", true
		}
		changes = append(changes, ch)
		row.Primary = primary
	}
	if len(changes) == 0 {
		return row, nil
	}
	row.UpdatedAt = s.clock()
	if err := s.db.UpdateEmail(ctx, row); err != nil {
		return domain.ContactEmail{}, err
	}
	return row, s.record(ctx, p, changes)
}

// EndEmail removes an email from the contact by ending it today. The row stays in history.
func (s *Service) EndEmail(ctx context.Context, p domain.Principal, id domain.ID) (_ domain.ContactEmail, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, err := s.GetEmail(ctx, p, id)
	if err != nil {
		return domain.ContactEmail{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactEmail{}, err
	}
	today := s.today()
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges("contact_email", row.ID, row.ContactID, row.EffectiveTo, today, row.Primary,
		"contact.email_removed", "Removed email "+row.Email)
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdateEmail(ctx, row); err != nil {
		return domain.ContactEmail{}, err
	}
	return row, s.record(ctx, p, changes)
}

// EditAddress changes every part of an address in place, including its county and
// primary flag.
func (s *Service) EditAddress(ctx context.Context, p domain.Principal, id domain.ID, next domain.ContactAddress) (_ domain.ContactAddress, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, err := s.GetAddress(ctx, p, id)
	if err != nil {
		return domain.ContactAddress{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactAddress{}, err
	}
	if !current(row.EffectiveTo, s.today()) {
		return domain.ContactAddress{}, domain.Invalid("line1", "this address was removed; add it again instead")
	}
	if !addressGiven(next) {
		return domain.ContactAddress{}, domain.Invalid("line1", "enter a street, city or ZIP")
	}
	if err := s.checkCounty(ctx, next.CountyID); err != nil {
		return domain.ContactAddress{}, err
	}
	if next.Primary && !row.Primary {
		if err := s.clearPrimaryAddress(ctx, p, row.ContactID); err != nil {
			return domain.ContactAddress{}, err
		}
	}
	prev := row
	row.Label, row.Line1, row.Line2 = strings.TrimSpace(next.Label), strings.TrimSpace(next.Line1), strings.TrimSpace(next.Line2)
	row.City, row.Region, row.PostalCode = strings.TrimSpace(next.City), strings.TrimSpace(next.Region), strings.TrimSpace(next.PostalCode)
	row.CountyID, row.Primary = next.CountyID, next.Primary
	if c := strings.TrimSpace(next.Country); c != "" {
		row.Country = c
	}
	row.UpdatedAt = s.clock()
	if err := s.db.UpdateAddress(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	return row, s.record(ctx, p, changedFields("contact_address", row.ID, row.ContactID, "contact.address_updated", "Updated an address", [][3]string{
		{"label", prev.Label, row.Label}, {"line1", prev.Line1, row.Line1}, {"line2", prev.Line2, row.Line2},
		{"city", prev.City, row.City}, {"region", prev.Region, row.Region}, {"postal_code", prev.PostalCode, row.PostalCode},
		{"country", prev.Country, row.Country}, {"county_id", string(prev.CountyID), string(row.CountyID)},
		{"primary", boolText(prev.Primary), boolText(row.Primary)},
	}))
}

// EndAddress removes an address from the contact by ending it today. The row stays in history.
func (s *Service) EndAddress(ctx context.Context, p domain.Principal, id domain.ID) (_ domain.ContactAddress, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, err := s.GetAddress(ctx, p, id)
	if err != nil {
		return domain.ContactAddress{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactAddress{}, err
	}
	today := s.today()
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges("contact_address", row.ID, row.ContactID, row.EffectiveTo, today, row.Primary,
		"contact.address_removed", "Removed an address")
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdateAddress(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	return row, s.record(ctx, p, changes)
}

func endChanges(entity string, id, contact domain.ID, oldTo, today string, wasPrimary bool, action, summary string) []change {
	out := []change{{
		ContactID: contact, Entity: entity, EntityID: id, Field: "effective_to", Old: oldTo, New: today,
		Kind: "update", Action: action, Summary: summary,
	}}
	if wasPrimary {
		out = append(out, change{
			ContactID: contact, Entity: entity, EntityID: id, Field: "primary", Old: "true", New: "false",
			Kind: "update", SkipEvent: true,
		})
	}
	return out
}

func (s *Service) clearPrimaryEmail(ctx context.Context, p domain.Principal, contact domain.ID) error {
	for _, row := range s.db.Emails(contact) {
		if !row.Primary {
			continue
		}
		row.Primary = false
		row.UpdatedAt = s.clock()
		if err := s.db.UpdateEmail(ctx, row); err != nil {
			return err
		}
		if err := s.record(ctx, p, []change{{
			ContactID: contact, Entity: "contact_email", EntityID: row.ID, Field: "primary",
			Old: "true", New: "false", Kind: "update", SkipEvent: true,
		}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) clearPrimaryAddress(ctx context.Context, p domain.Principal, contact domain.ID) error {
	for _, row := range s.db.Addresses(contact) {
		if !row.Primary {
			continue
		}
		row.Primary = false
		row.UpdatedAt = s.clock()
		if err := s.db.UpdateAddress(ctx, row); err != nil {
			return err
		}
		if err := s.record(ctx, p, []change{{
			ContactID: contact, Entity: "contact_address", EntityID: row.ID, Field: "primary",
			Old: "true", New: "false", Kind: "update", SkipEvent: true,
		}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) checkCounty(ctx context.Context, id domain.ID) error {
	if id.IsZero() {
		return nil
	}
	if _, err := s.db.County(ctx, id); err != nil {
		return domain.Invalid("county_id", "choose a county from the list")
	}
	return nil
}

// IdentifierStatus says whether p may see that an SSN or EIN is on file (attorney-only
// access) and whether one is. The value itself is never part of it.
func (s *Service) IdentifierStatus(ctx context.Context, p domain.Principal, id domain.ID) (shown, onFile bool) {
	if s.readableContact(ctx, p, id) != nil {
		return false, false
	}
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
	if err != nil || d.Redact || !d.Allow {
		return false, false
	}
	row, err := s.db.Contact(ctx, id)
	if err != nil {
		return false, false
	}
	return true, row.SSNEINCiphertext != ""
}

// CanSetIdentifier reports whether p may store an SSN or EIN.
func (s *Service) CanSetIdentifier(ctx context.Context, p domain.Principal) bool {
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionWrite})
	return err == nil && d.Allow && !d.Redact
}

// SetIdentifier seals and stores an SSN or EIN. Only attorney-only access may write it.
func (s *Service) SetIdentifier(ctx context.Context, p domain.Principal, id domain.ID, value string) (domain.Contact, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return domain.Contact{}, domain.Invalid("ssn_ein", "enter the number")
	}
	return s.PatchContact(ctx, p, id, ContactPatch{SSNEIN: &value})
}

// ContactMatter is one matter a contact is a party on, as the contact page lists it.
type ContactMatter struct {
	MatterID domain.ID
	Number   string
	Name     string
	Status   string
	Role     string
	Primary  bool
}

// ContactMatters lists the matters p can read that the contact is a party on, open
// matters first. A walled matter p cannot read is left out.
func (s *Service) ContactMatters(ctx context.Context, p domain.Principal, contact domain.ID) ([]ContactMatter, error) {
	if err := s.readableContact(ctx, p, contact); err != nil {
		return nil, err
	}
	var out []ContactMatter
	for _, party := range s.db.Parties(domain.ID(""), contact) {
		if !s.visibleMatter(ctx, p, party.MatterID) {
			continue
		}
		m, err := s.db.Matter(ctx, party.MatterID)
		if err != nil {
			continue
		}
		out = append(out, ContactMatter{MatterID: m.ID, Number: m.Number, Name: m.Name, Status: m.Status, Role: party.Role, Primary: party.Primary})
	}
	sort.SliceStable(out, func(i, j int) bool {
		oi, oj := out[i].Status != StatusClosed, out[j].Status != StatusClosed
		if oi != oj {
			return oi
		}
		return out[i].Number > out[j].Number
	})
	return out, nil
}

// MatterChoice is a matter the matter picker offers, by its number and name.
type MatterChoice struct {
	ID    domain.ID
	Label string
}

// MatterChoices lists the matters p can read and write, for the matter picker. Closed
// and archived matters are left out.
func (s *Service) MatterChoices(ctx context.Context, p domain.Principal) ([]MatterChoice, error) {
	rows, _, err := s.ListMattersPage(ctx, p, MatterQuery{Bare: true, Keep: func(m domain.Matter) bool {
		return !m.Archived && m.Status != StatusClosed && m.Status != StatusConflictNoGo
	}})
	if err != nil {
		return nil, err
	}
	out := make([]MatterChoice, 0, len(rows))
	for _, row := range rows {
		if s.gateMatter(ctx, p, row.Matter.ID, domain.ActionWrite) != nil {
			continue
		}
		out = append(out, MatterChoice{ID: row.Matter.ID, Label: matterLabel(row.Matter)})
	}
	return out, nil
}

func matterLabel(m domain.Matter) string {
	if m.Number == "" {
		return m.Name
	}
	return m.Number + " · " + m.Name
}

// ResolveMatterChoice finds the matter the picker's text names: its full label, its
// number or its name. Text that fits no matter, or more than one, is refused.
func ResolveMatterChoice(choices []MatterChoice, text string) (domain.ID, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return domain.ID(""), nil
	}
	var hits []domain.ID
	for _, c := range choices {
		number, name, _ := strings.Cut(c.Label, " · ")
		if name == "" {
			name = number
		}
		if strings.EqualFold(c.Label, text) {
			return c.ID, nil
		}
		if strings.EqualFold(number, text) || strings.EqualFold(name, text) {
			hits = append(hits, c.ID)
		}
	}
	if len(hits) == 0 {
		return domain.ID(""), domain.Invalid("matter", "pick a matter from the list")
	}
	for _, id := range hits {
		if id != hits[0] {
			return domain.ID(""), domain.Invalid("matter", "more than one matter fits; pick one from the list")
		}
	}
	return hits[0], nil
}

// PartyRoleChoices are the active party roles a matter link can use.
func (s *Service) PartyRoleChoices(ctx context.Context) []string {
	return s.listSetting(ctx, "practice.party_roles", domain.DefaultPartyRoles())
}
