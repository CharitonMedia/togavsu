package practice

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Choices the new contact form and the contact page offer for core contact fields. A
// detail the core does not hold, such as gender, marital status or employer, is one of
// the firm's contact custom fields, with the options the firm gave it.
var (
	EntityTypeChoices = []string{"LLC", "C-Corp", "S-Corp", "Nonprofit", "Trust", "Revocable trust", "Irrevocable trust",
		"Charity", "Government agency", "Partnership", "Sole proprietorship", "Estate", "Other"}
	USStates = []string{"AL", "AK", "AZ", "AR", "CA", "CO", "CT", "DE", "DC", "FL", "GA", "HI", "ID", "IL", "IN", "IA", "KS",
		"KY", "LA", "ME", "MD", "MA", "MI", "MN", "MS", "MO", "MT", "NE", "NV", "NH", "NJ", "NM", "NY", "NC", "ND", "OH", "OK",
		"OR", "PA", "RI", "SC", "SD", "TN", "TX", "UT", "VT", "VA", "WA", "WV", "WI", "WY"}
)

// NewPhone is one phone row on the new contact form.
type NewPhone struct {
	Phone   string
	Label   string
	Primary bool
}

// NewContact is the whole new contact form: the contact, its first phones, email and
// address, and an optional matter to attach it to with a role. The form's custom field
// values ride on Contact.Custom; CreateContact checks them before the contact exists and
// saves them with it.
type NewContact struct {
	Contact       ContactInput
	Phones        []NewPhone
	Email         string
	MoreEmails    []string
	Address       domain.ContactAddress
	MoreAddresses []domain.ContactAddress
	MatterID      domain.ID
	Role          string
}

// CreateContactWith stores the contact and everything the form gave in one unit, so a
// failed phone, email, address or matter link leaves no half-made contact behind.
func (s *Service) CreateContactWith(ctx context.Context, p domain.Principal, in NewContact) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	// The form's idempotency key covers the contact and its phones, email and address.
	// CreateContact would claim the same key for the contact row alone, and a second
	// submit would then add those rows again.
	key := in.Contact.IdempotencyKey
	in.Contact.IdempotencyKey = ""
	var replay domain.Contact
	hit, hold, err := s.idemBegin(ctx, p, key, "create_contact_form", "", in, &replay)
	if err != nil {
		return domain.Contact{}, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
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
		return domain.Contact{}, domain.Invalid("email", "enter a full email address, like name@example.com")
	}
	var moreEmails []string
	for _, extra := range in.MoreEmails {
		extra = strings.TrimSpace(extra)
		if extra == "" {
			continue
		}
		if !validEmail(extra) {
			return domain.Contact{}, domain.Invalid("email", "enter a full email address, like name@example.com")
		}
		moreEmails = append(moreEmails, extra)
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
	today := s.today(ctx)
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
	for _, extra := range moreEmails {
		if _, err := s.AddEmail(ctx, p, row.ID, "", extra, today, false); err != nil {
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
	for _, extra := range in.MoreAddresses {
		if !addressGiven(extra) {
			continue
		}
		extra.ContactID, extra.Primary, extra.EffectiveFrom = row.ID, false, today
		if extra.Country == "" {
			extra.Country = "US"
		}
		if _, err := s.AddAddress(ctx, p, extra); err != nil {
			return domain.Contact{}, err
		}
	}
	if !in.MatterID.IsZero() {
		if _, err := s.AddParty(ctx, p, in.MatterID, PartyInput{ContactID: row.ID, Role: in.Role}); err != nil {
			return domain.Contact{}, err
		}
	}
	if err := hold.finish(ctx, row); err != nil {
		return domain.Contact{}, err
	}
	return row, nil
}

func addressGiven(a domain.ContactAddress) bool {
	return strings.TrimSpace(a.Line1+a.Line2+a.City+a.PostalCode) != ""
}

// today is the date in the firm's time zone, so a contact row changed late in the
// evening is stamped with the firm's date, not the UTC date.
func (s *Service) today(ctx context.Context) string {
	return domain.FirmDate(s.clock(), s.setting(ctx, "firm.time_zone", ""))
}

// todayDate is today as the calendar date other stored dates parse to, for counting days
// and years between them.
func (s *Service) todayDate(ctx context.Context) time.Time {
	day, err := time.Parse(time.DateOnly, s.today(ctx))
	if err != nil {
		return s.clock()
	}
	return day
}

// firmZone is the firm's time zone. Unreadable is UTC.
func (s *Service) firmZone(ctx context.Context) *time.Location {
	if loc, err := domain.LoadZone(s.setting(ctx, "firm.time_zone", "UTC")); err == nil {
		return loc
	}
	return time.UTC
}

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
	today := s.today(ctx)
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
	today := s.today(ctx)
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
	today := s.today(ctx)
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
	if !current(prev.EffectiveTo, s.today(ctx)) {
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
	today := s.today(ctx)
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges(change{
		ContactID: row.ContactID, Entity: "contact_phone", EntityID: row.ID,
		Action: "contact.phone_removed", Summary: "Removed phone " + row.PhoneE164,
	}, row.EffectiveTo, today, row.Primary)
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdatePhone(ctx, row); err != nil {
		return domain.ContactPhone{}, err
	}
	return row, s.record(ctx, p, changes)
}

// EditEmail changes an email's address, label and primary flag. A new address ends the
// old row today and adds a new one with the label and primary flag, so the history keeps
// both (PRD 5); a label or primary change alone edits the row in place.
func (s *Service) EditEmail(ctx context.Context, p domain.Principal, id domain.ID, email, label string, primary bool) (_ domain.ContactEmail, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	email = strings.TrimSpace(email)
	if email == "" {
		return domain.ContactEmail{}, domain.Invalid("email", "enter an email address")
	}
	row, err := s.GetEmail(ctx, p, id)
	if err != nil {
		return domain.ContactEmail{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactEmail{}, err
	}
	today := s.today(ctx)
	if !current(row.EffectiveTo, today) {
		return domain.ContactEmail{}, domain.Invalid("email", "this email was removed; add it again instead")
	}
	// On this form a blank label means clear it.
	label = strings.TrimSpace(label)
	if email != row.Email {
		if !validEmail(email) {
			return domain.ContactEmail{}, domain.Invalid("email", "enter a full email address, like name@example.com")
		}
		oldTo, wasPrimary, oldEmail := row.EffectiveTo, row.Primary, row.Email
		row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
		if err := s.db.UpdateEmail(ctx, row); err != nil {
			return domain.ContactEmail{}, err
		}
		if err := s.record(ctx, p, endChanges(change{
			ContactID: row.ContactID, Entity: "contact_email", EntityID: row.ID,
			Action: "contact.email_updated", Summary: "Replaced email " + oldEmail,
		}, oldTo, today, wasPrimary)); err != nil {
			return domain.ContactEmail{}, err
		}
		return s.AddEmail(ctx, p, row.ContactID, label, email, today, primary)
	}
	if primary && !row.Primary {
		if err := s.clearPrimaryEmail(ctx, p, row.ContactID); err != nil {
			return domain.ContactEmail{}, err
		}
	}
	prev := row
	row.Label, row.Primary = label, primary
	changes := changedFields("contact_email", row.ID, row.ContactID, "contact.email_updated", "Updated an email", [][3]string{
		{"label", prev.Label, row.Label},
		{"primary", boolText(prev.Primary), boolText(row.Primary)},
	})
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
	today := s.today(ctx)
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges(change{
		ContactID: row.ContactID, Entity: "contact_email", EntityID: row.ID,
		Action: "contact.email_removed", Summary: "Removed email " + row.Email,
	}, row.EffectiveTo, today, row.Primary)
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdateEmail(ctx, row); err != nil {
		return domain.ContactEmail{}, err
	}
	return row, s.record(ctx, p, changes)
}

// EditAddress changes an address, its label and its primary flag. A change to any part
// of the address ends the old row today and adds a new one with the label and primary
// flag, so the history keeps where the contact lived before (PRD 5); a label or primary
// change alone edits the row in place.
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
	today := s.today(ctx)
	if !current(row.EffectiveTo, today) {
		return domain.ContactAddress{}, domain.Invalid("line1", "this address was removed; add it again instead")
	}
	if !addressGiven(next) {
		return domain.ContactAddress{}, domain.Invalid("line1", "enter a street, city, or ZIP")
	}
	next.Label, next.Line1, next.Line2 = strings.TrimSpace(next.Label), strings.TrimSpace(next.Line1), strings.TrimSpace(next.Line2)
	next.City, next.Region, next.PostalCode = strings.TrimSpace(next.City), strings.TrimSpace(next.Region), strings.TrimSpace(next.PostalCode)
	if next.Country = strings.TrimSpace(next.Country); next.Country == "" {
		next.Country = row.Country
	}
	if next.Line1 != row.Line1 || next.Line2 != row.Line2 || next.City != row.City || next.Region != row.Region ||
		next.PostalCode != row.PostalCode || next.Country != row.Country {
		oldTo, wasPrimary := row.EffectiveTo, row.Primary
		row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
		if err := s.db.UpdateAddress(ctx, row); err != nil {
			return domain.ContactAddress{}, err
		}
		if err := s.record(ctx, p, endChanges(change{
			ContactID: row.ContactID, Entity: "contact_address", EntityID: row.ID,
			Action: "contact.address_updated", Summary: "Replaced an address",
		}, oldTo, today, wasPrimary)); err != nil {
			return domain.ContactAddress{}, err
		}
		return s.AddAddress(ctx, p, domain.ContactAddress{
			ContactID: row.ContactID, Label: next.Label, Primary: next.Primary,
			Line1: next.Line1, Line2: next.Line2, City: next.City, Region: next.Region,
			PostalCode: next.PostalCode, Country: next.Country, EffectiveFrom: today,
		})
	}
	if next.Primary && !row.Primary {
		if err := s.clearPrimaryAddress(ctx, p, row.ContactID); err != nil {
			return domain.ContactAddress{}, err
		}
	}
	prev := row
	row.Label, row.Primary = next.Label, next.Primary
	changes := changedFields("contact_address", row.ID, row.ContactID, "contact.address_updated", "Updated an address", [][3]string{
		{"label", prev.Label, row.Label},
		{"primary", boolText(prev.Primary), boolText(row.Primary)},
	})
	if len(changes) == 0 {
		return row, nil
	}
	row.UpdatedAt = s.clock()
	if err := s.db.UpdateAddress(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	return row, s.record(ctx, p, changes)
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
	today := s.today(ctx)
	if !current(row.EffectiveTo, today) {
		return row, nil
	}
	changes := endChanges(change{
		ContactID: row.ContactID, Entity: "contact_address", EntityID: row.ID,
		Action: "contact.address_removed", Summary: "Removed an address",
	}, row.EffectiveTo, today, row.Primary)
	row.EffectiveTo, row.Primary, row.UpdatedAt = today, false, s.clock()
	if err := s.db.UpdateAddress(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	return row, s.record(ctx, p, changes)
}

// endChanges records ending a phone, email or address row. ended names the row and
// carries the removal event's Action and Summary; the action is written as an
// Action: literal at each caller so the contract's event registry finds it.
func endChanges(ended change, oldTo, today string, wasPrimary bool) []change {
	ended.Field, ended.Old, ended.New, ended.Kind = "effective_to", oldTo, today, "update"
	out := []change{ended}
	if wasPrimary {
		out = append(out, change{
			ContactID: ended.ContactID, Entity: ended.Entity, EntityID: ended.EntityID, Field: "primary",
			Old: "true", New: "false", Kind: "update", SkipEvent: true,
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

// NewContactFields are the firm's contact custom fields the new contact form draws, with
// no values yet. Like the contact page's custom field card, only a user who may write
// contacts gets them; anyone else gets none.
func (s *Service) NewContactFields(ctx context.Context, p domain.Principal) []ShownField {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return nil
	}
	fields, _ := s.shownFields(ctx, p, RecordContact, domain.ID(""), domain.ID(""))
	return fields
}

// IdentifierStatus says whether p may see the contact's SSN or EIN, whether one is on
// file, and the number masked to its last four digits. The full number comes only from
// RevealIdentifier, which logs the view.
func (s *Service) IdentifierStatus(ctx context.Context, p domain.Principal, id domain.ID) (shown, onFile bool, masked string) {
	if s.readableContact(ctx, p, id) != nil {
		return false, false, ""
	}
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
	if err != nil || d.Redact || !d.Allow {
		return false, false, ""
	}
	row, err := s.db.Contact(ctx, id)
	if err != nil {
		return false, false, ""
	}
	if row.SSNEINCiphertext == "" {
		return true, false, ""
	}
	plain, err := openIdentifier(s.key, row.SSNEINCiphertext)
	if err != nil {
		return true, true, "On file"
	}
	return true, true, MaskIdentifier(row.Kind, plain)
}

// MaskIdentifier shows an SSN or EIN with all but its last four digits hidden:
// ***-**-6789 for a person, **-***6789 for an organization.
// identifierOnFile stands in for a stored number too short to mask.
const identifierOnFile = "On file"

// isMaskedIdentifier reports whether v is a masked SSN or EIN as MaskIdentifier
// writes it, not a number someone typed.
func isMaskedIdentifier(v string) bool {
	return strings.Contains(v, "*") || v == identifierOnFile
}

func MaskIdentifier(kind, plain string) string {
	var digits []rune
	for _, r := range plain {
		if r >= '0' && r <= '9' {
			digits = append(digits, r)
		}
	}
	if len(digits) < 4 {
		return identifierOnFile
	}
	last := string(digits[len(digits)-4:])
	if kind == KindOrganization {
		return "**-***" + last
	}
	return "***-**-" + last
}

// RevealIdentifier returns the contact's full SSN or EIN to anyone who may read it, an
// attorney, staff member or admin, and writes one row to the contact's edit history
// for each view, so the firm can see who looked and when.
func (s *Service) RevealIdentifier(ctx context.Context, p domain.Principal, id domain.ID) (string, error) {
	if err := s.readableContact(ctx, p, id); err != nil {
		return "", err
	}
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
	if err != nil {
		return "", err
	}
	if d.Redact || !d.Allow {
		return "", domain.Forbidden("your role can't see an SSN or EIN")
	}
	row, err := s.db.Contact(ctx, id)
	if err != nil {
		return "", missing(err, "contact")
	}
	if row.SSNEINCiphertext == "" {
		return "", domain.NotFound("ssn_ein")
	}
	plain, err := openIdentifier(s.key, row.SSNEINCiphertext)
	if err != nil {
		return "", domain.Conflict("the stored SSN or EIN can't be opened with this install's key")
	}
	if after := domain.AfterResponseFrom(ctx); after != nil {
		// The caller logs the view once its page is ready to go out.
		after.Add(func(ctx context.Context) error { return s.logIdentifierView(ctx, p, row) })
	} else if err := s.logIdentifierView(ctx, p, row); err != nil {
		return "", err
	}
	return plain, nil
}

// logIdentifierView writes one history row saying p saw the contact's full SSN or EIN.
func (s *Service) logIdentifierView(ctx context.Context, p domain.Principal, row domain.Contact) error {
	label := "SSN"
	if row.Kind == KindOrganization {
		label = "EIN"
	}
	return s.record(ctx, p, []change{{
		ContactID: row.ID, Entity: "contact", EntityID: row.ID, Field: "ssn_ein_viewed", New: label + " viewed", Kind: "view",
		Action: "contact.identifier_viewed", Summary: label + " viewed",
	}})
}

// CanSetIdentifier reports whether p may store an SSN or EIN.
func (s *Service) CanSetIdentifier(ctx context.Context, p domain.Principal) bool {
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionWrite})
	return err == nil && d.Allow && !d.Redact
}

// SetIdentifier seals and stores an SSN or EIN. Attorneys, staff and admins may set it.
func (s *Service) SetIdentifier(ctx context.Context, p domain.Principal, id domain.ID, value string) (domain.Contact, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return domain.Contact{}, domain.Invalid("ssn_ein", "enter the SSN or EIN")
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
// matters first. A matter p cannot read is left out.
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

// MatterChoices lists open matters p can read and write, for the matter picker's
// suggestions. Only a user who may write contacts gets any, since only they can link one.
// ponytail: ceiling: the suggestions are PickerMatters' pickable list, so they stop at
// api.max_page_size readable open matters in list order (newest opened first) and an older
// matter is not suggested; MatchMatter still finds it when its number or name is typed in
// full. Upgrade path: a writable filter on LookupMatters and the shared matter-pick.js
// search behind the picker, as the other matter pickers have.
// Trigger: a firm reports a matter it cannot find in the picker, or the contact page's p95
// passes 300 ms with the cap in place.
func (s *Service) MatterChoices(ctx context.Context, p domain.Principal) ([]MatterChoice, error) {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return nil, nil
	}
	lists, err := s.PickerMatters(ctx, p)
	if err != nil {
		return nil, err
	}
	out := make([]MatterChoice, 0, len(lists.Pickable.Choices))
	for _, c := range lists.Pickable.Choices {
		if s.gateMatter(ctx, p, c.ID, domain.ActionWrite) == nil {
			out = append(out, c)
		}
	}
	return out, nil
}

// MatchMatter finds the open matter p can read and write that the picker's text names: its
// full label, its number or its name, as ResolveMatterChoice reads it. It looks through
// every matter, not only the suggestions, so a matter past the picker's cap still resolves.
func (s *Service) MatchMatter(ctx context.Context, p domain.Principal, text string) (domain.ID, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return domain.ID(""), nil
	}
	choices, err := s.writableMatters(ctx, p, MatterQuery{Bare: true, Keep: func(m domain.Matter) bool {
		if !pickableMatter(m) {
			return false
		}
		exact, fits := choiceFits(matterLabel(m), text)
		return exact || fits
	}})
	if err != nil {
		return domain.ID(""), err
	}
	return ResolveMatterChoice(choices, text)
}

// pickableMatter leaves closed, archived and no-go matters out of the picker.
func pickableMatter(m domain.Matter) bool {
	return !m.Archived && m.Status != StatusClosed && m.Status != StatusConflictNoGo
}

func (s *Service) writableMatters(ctx context.Context, p domain.Principal, q MatterQuery) ([]MatterChoice, error) {
	rows, _, err := s.ListMattersPage(ctx, p, q)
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

// choiceFits reports whether text is a choice's full label (exact) or its number or name
// alone (fits), case aside.
func choiceFits(label, text string) (exact, fits bool) {
	if strings.EqualFold(label, text) {
		return true, true
	}
	number, name, _ := strings.Cut(label, " · ")
	if name == "" {
		name = number
	}
	return false, strings.EqualFold(number, text) || strings.EqualFold(name, text)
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
		exact, fits := choiceFits(c.Label, text)
		if exact {
			return c.ID, nil
		}
		if fits {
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
