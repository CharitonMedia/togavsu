package practice

import (
	"context"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// CreateContact stores a person or organization and writes the audit log.
func (s *Service) CreateContact(ctx context.Context, p domain.Principal, in ContactInput) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.Contact{}, err
	}
	var replay domain.Contact
	hit, hold, err := s.idemBegin(ctx, p, in.IdempotencyKey, "create_contact", "", in, &replay)
	if err != nil {
		return domain.Contact{}, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
	if err := s.requireCustom(ctx, p, RecordContact, domain.ID(""), domain.ID(""), in.Custom); err != nil {
		return domain.Contact{}, err
	}
	row, err := s.buildContact(ctx, p, domain.Contact{}, in, true)
	if err != nil {
		return domain.Contact{}, err
	}
	if err := s.db.InsertContact(ctx, row); err != nil {
		return domain.Contact{}, conflict(err)
	}
	if err := s.saveCustom(ctx, p, RecordContact, row.ID, domain.ID(""), in.Custom); err != nil {
		return domain.Contact{}, err
	}
	if err := s.record(ctx, p, contactChanges(domain.Contact{}, row, "contact.created", "Created contact "+row.FullName)); err != nil {
		return domain.Contact{}, err
	}
	if err := hold.finish(ctx, row); err != nil {
		return domain.Contact{}, err
	}
	return row, nil
}

// UpdateContact edits a contact. A phone number change is a new historical row, not an overwrite.
func (s *Service) UpdateContact(ctx context.Context, p domain.Principal, id domain.ID, in ContactInput) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.readableContact(ctx, p, id); err != nil {
		return domain.Contact{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.Contact{}, err
	}
	prev, err := s.db.Contact(ctx, id)
	if err != nil {
		return domain.Contact{}, missing(err, "contact")
	}
	if err := s.requireCustom(ctx, p, RecordContact, domain.ID(""), prev.ID, in.Custom); err != nil {
		return domain.Contact{}, err
	}
	row, err := s.buildContact(ctx, p, prev, in, false)
	if err != nil {
		return domain.Contact{}, err
	}
	row.ID = prev.ID
	row.CreatedAt = prev.CreatedAt
	row.CreatedBy = prev.CreatedBy
	row.UpdatedAt = s.clock()
	if err := s.db.UpdateContact(ctx, row); err != nil {
		return domain.Contact{}, missing(err, "contact")
	}
	if err := s.saveCustom(ctx, p, RecordContact, row.ID, domain.ID(""), in.Custom); err != nil {
		return domain.Contact{}, err
	}
	if err := s.record(ctx, p, contactChanges(prev, row, "contact.updated", "Updated contact "+row.FullName)); err != nil {
		return domain.Contact{}, err
	}
	return row, nil
}

// ArchiveContact marks a contact archived and keeps the row.
func (s *Service) ArchiveContact(ctx context.Context, p domain.Principal, id domain.ID) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	prev, err := s.db.Contact(ctx, id)
	if err != nil {
		return domain.Contact{}, missing(err, "contact")
	}
	return s.UpdateContact(ctx, p, id, ContactInput{
		Kind: prev.Kind, GivenName: prev.GivenName, MiddleName: prev.MiddleName, FamilyName: prev.FamilyName,
		Prefix: prev.Prefix, Suffix: prev.Suffix, FullName: prev.FullName, PreferredName: prev.PreferredName,
		AlsoKnownAs: prev.AlsoKnownAs, DateOfBirth: prev.DateOfBirth, DateOfDeath: prev.DateOfDeath,
		EntityType: prev.EntityType, FormationState: prev.FormationState, FormationDate: prev.FormationDate,
		Archived: true, Source: prev.Source,
	})
}

// GetContact returns a contact the caller can see. The SSN or EIN comes back to
// attorneys, staff and admins and is removed for every other role.
func (s *Service) GetContact(ctx context.Context, p domain.Principal, id domain.ID) (domain.Contact, error) {
	if err := s.readableContact(ctx, p, id); err != nil {
		return domain.Contact{}, err
	}
	row, err := s.db.Contact(ctx, id)
	if err != nil {
		return domain.Contact{}, missing(err, "contact")
	}
	return s.redactContact(ctx, p, row), nil
}

// ListContacts returns contacts the caller can see, active before archived.
func (s *Service) ListContacts(ctx context.Context, p domain.Principal) ([]domain.Contact, error) {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionRead}); err != nil {
		return nil, err
	}
	var out []domain.Contact
	for _, row := range s.db.Contacts() {
		if s.readableContact(ctx, p, row.ID) != nil {
			continue
		}
		out = append(out, s.redactContact(ctx, p, row))
	}
	sortContacts(out)
	return out, nil
}

// AddPhone stores an E.164 phone. The previous primary stays in history when a new primary is set.
func (s *Service) AddPhone(ctx context.Context, p domain.Principal, contact domain.ID, label, phone, from string, primary bool) (_ domain.ContactPhone, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.readableContact(ctx, p, contact); err != nil {
		return domain.ContactPhone{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactPhone{}, err
	}
	e164, err := domain.ParseE164(phone)
	if err != nil {
		return domain.ContactPhone{}, domain.Invalid("phone", "enter the phone number with its country code and no spaces or dashes, like +16605550100")
	}
	if !validDate(from) {
		return domain.ContactPhone{}, domain.Invalid("effective_from", "enter the start date as YYYY-MM-DD, like 2026-03-14")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ContactPhone{}, err
	}
	if primary {
		if err := s.clearPrimaryPhone(ctx, p, contact); err != nil {
			return domain.ContactPhone{}, err
		}
	}
	row := domain.ContactPhone{Meta: meta, ContactID: contact, Label: label, Primary: primary, PhoneE164: e164, EffectiveFrom: from}
	if err := s.db.InsertPhone(ctx, row); err != nil {
		return domain.ContactPhone{}, err
	}
	if err := s.record(ctx, p, []change{{
		ContactID: contact, Entity: "contact_phone", EntityID: row.ID, Field: "phone_e164", New: e164, Kind: "create",
		Action: "contact.phone_added", Summary: "Added phone " + e164,
	}}); err != nil {
		return domain.ContactPhone{}, err
	}
	return row, nil
}

// ChangePhone closes the current row and inserts the new number so history is kept.
func (s *Service) ChangePhone(ctx context.Context, p domain.Principal, id domain.ID, phone, from, label string) (_ domain.ContactPhone, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	prev, err := s.db.Phone(ctx, id)
	if err != nil {
		return domain.ContactPhone{}, missing(err, "phone")
	}
	if err := s.readableContact(ctx, p, prev.ContactID); err != nil {
		return domain.ContactPhone{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactPhone{}, err
	}
	e164, err := domain.ParseE164(phone)
	if err != nil {
		return domain.ContactPhone{}, domain.Invalid("phone", "enter the phone number with its country code and no spaces or dashes, like +16605550100")
	}
	if e164 == prev.PhoneE164 {
		return prev, nil
	}
	if from == "" {
		from = s.today(ctx)
	}
	if !validDate(from) {
		return domain.ContactPhone{}, domain.Invalid("effective_from", "enter the start date as YYYY-MM-DD, like 2026-03-14")
	}
	oldTo := prev.EffectiveTo
	wasPrimary := prev.Primary
	prev.EffectiveTo = from
	prev.Primary = false
	prev.UpdatedAt = s.clock()
	if err := s.db.UpdatePhone(ctx, prev); err != nil {
		return domain.ContactPhone{}, err
	}
	var closed []change
	if oldTo != from {
		closed = append(closed, change{
			ContactID: prev.ContactID, Entity: "contact_phone", EntityID: prev.ID, Field: "effective_to",
			Old: oldTo, New: from, Kind: "update",
		})
	}
	if wasPrimary {
		closed = append(closed, change{
			ContactID: prev.ContactID, Entity: "contact_phone", EntityID: prev.ID, Field: "primary",
			Old: "true", New: "false", Kind: "update",
		})
	}
	if len(closed) > 0 {
		closed[0].Action = "contact.phone_changed"
		closed[0].Summary = "Closed phone " + prev.PhoneE164
		for i := 1; i < len(closed); i++ {
			closed[i].SkipEvent = true
		}
		if err := s.record(ctx, p, closed); err != nil {
			return domain.ContactPhone{}, err
		}
	}
	nextLabel := prev.Label
	if strings.TrimSpace(label) != "" {
		nextLabel = strings.TrimSpace(label)
	}
	row, err := s.AddPhone(ctx, p, prev.ContactID, nextLabel, e164, from, wasPrimary)
	if err != nil {
		return domain.ContactPhone{}, err
	}
	if nextLabel != prev.Label {
		if err := s.record(ctx, p, []change{{
			ContactID: row.ContactID, Entity: "contact_phone", EntityID: row.ID, Field: "label",
			Old: prev.Label, New: nextLabel, Kind: "create", SkipEvent: true,
		}}); err != nil {
			return domain.ContactPhone{}, err
		}
	}
	return row, nil
}

// AddEmail stores an email without overwriting an earlier one.
func (s *Service) AddEmail(ctx context.Context, p domain.Principal, contact domain.ID, label, email, from string, primary bool) (_ domain.ContactEmail, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.readableContact(ctx, p, contact); err != nil {
		return domain.ContactEmail{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactEmail{}, err
	}
	email = strings.TrimSpace(email)
	if !validEmail(email) {
		return domain.ContactEmail{}, domain.Invalid("email", "enter an email address")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ContactEmail{}, err
	}
	if primary {
		if err := s.clearPrimaryEmail(ctx, p, contact); err != nil {
			return domain.ContactEmail{}, err
		}
	}
	row := domain.ContactEmail{Meta: meta, ContactID: contact, Label: label, Primary: primary, Email: email, EffectiveFrom: from}
	if err := s.db.InsertEmail(ctx, row); err != nil {
		return domain.ContactEmail{}, err
	}
	if err := s.record(ctx, p, []change{{
		ContactID: contact, Entity: "contact_email", EntityID: row.ID, Field: "email", New: email, Kind: "create",
		Action: "contact.email_added", Summary: "Added email " + email,
	}}); err != nil {
		return domain.ContactEmail{}, err
	}
	return row, nil
}

// AddAddress stores an address without overwriting an earlier one.
func (s *Service) AddAddress(ctx context.Context, p domain.Principal, row domain.ContactAddress) (domain.ContactAddress, error) {
	return s.AddAddressOnce(ctx, p, row, "")
}

// AddAddressOnce is AddAddress for a request with an Idempotency-Key: the same key and
// address answer the first row, and a different address conflicts. Module tokens share one
// actor, so the key is also bound to the module.
func (s *Service) AddAddressOnce(ctx context.Context, p domain.Principal, row domain.ContactAddress, key string) (_ domain.ContactAddress, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.readableContact(ctx, p, row.ContactID); err != nil {
		return domain.ContactAddress{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactAddress{}, err
	}
	var replay domain.ContactAddress
	hit, hold, err := s.idemBegin(ctx, p, key, "create_contact_address", p.ModuleID, row, &replay)
	if err != nil {
		return domain.ContactAddress{}, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ContactAddress{}, err
	}
	if row.Primary {
		if err := s.clearPrimaryAddress(ctx, p, row.ContactID); err != nil {
			return domain.ContactAddress{}, err
		}
	}
	row.Meta = meta
	if err := s.db.InsertAddress(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	if err := s.record(ctx, p, []change{{
		ContactID: row.ContactID, Entity: "contact_address", EntityID: row.ID, Field: "line1", New: row.Line1, Kind: "create",
		Action: "contact.address_added", Summary: "Added an address",
	}}); err != nil {
		return domain.ContactAddress{}, err
	}
	if err := hold.finish(ctx, row); err != nil {
		return domain.ContactAddress{}, err
	}
	return row, nil
}

// AddContactTag adds a free tag.
func (s *Service) AddContactTag(ctx context.Context, p domain.Principal, contact domain.ID, tag string) (_ domain.ContactTag, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.readableContact(ctx, p, contact); err != nil {
		return domain.ContactTag{}, err
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite}); err != nil {
		return domain.ContactTag{}, err
	}
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return domain.ContactTag{}, domain.Invalid("tag", "enter a tag")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ContactTag{}, err
	}
	row := domain.ContactTag{Meta: meta, ContactID: contact, Tag: tag}
	if err := s.db.InsertTag(ctx, row); err != nil {
		return domain.ContactTag{}, err
	}
	if err := s.record(ctx, p, []change{{
		ContactID: contact, Entity: "contact_tag", EntityID: row.ID, Field: "tag", New: tag, Kind: "create",
		Action: "contact.tag_added", Summary: "Tagged the contact " + tag,
	}}); err != nil {
		return domain.ContactTag{}, err
	}
	return row, nil
}

func (s *Service) buildContact(ctx context.Context, p domain.Principal, prev domain.Contact, in ContactInput, create bool) (domain.Contact, error) {
	kind := in.Kind
	if kind == "" {
		kind = prev.Kind
	}
	if kind != KindPerson && kind != KindOrganization {
		return domain.Contact{}, domain.Invalid("kind", "choose person or organization")
	}
	for _, d := range []struct{ value, name string }{
		{in.DateOfBirth, "date of birth"}, {in.DateOfDeath, "date of death"}, {in.FormationDate, "formation date"},
	} {
		if !validDate(d.value) {
			return domain.Contact{}, domain.Invalid("date", "enter the "+d.name+" as YYYY-MM-DD, like 2026-03-14")
		}
	}
	full := strings.TrimSpace(in.FullName)
	if kind == KindPerson && full == "" {
		full = strings.TrimSpace(strings.Join([]string{in.Prefix, in.GivenName, in.MiddleName, in.FamilyName, in.Suffix}, " "))
		full = strings.Join(strings.Fields(full), " ")
	}
	if full == "" {
		if kind == KindOrganization {
			return domain.Contact{}, domain.Invalid("name", "enter the organization's name")
		}
		return domain.Contact{}, domain.Invalid("name", "enter the person's name")
	}
	ssn := prev.SSNEINCiphertext
	if masked := strings.TrimSpace(in.SSNEIN); masked != "" && isMaskedIdentifier(masked) {
		// Lists and write responses send the number masked. A client that sends the
		// same mask back keeps the stored number; any other mask is refused, so a
		// mask never replaces a real number.
		current := ""
		if prev.SSNEINCiphertext != "" {
			current, _ = openIdentifier(s.key, prev.SSNEINCiphertext)
		}
		if current == "" || MaskIdentifier(kind, current) != masked {
			return domain.Contact{}, domain.Invalid("ssn_ein", "enter the full SSN or EIN; the masked number can't be saved")
		}
		in.SSNEIN = ""
	}
	if in.SSNEIN != "" {
		if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionWrite}); err != nil {
			return domain.Contact{}, err
		}
		sealed, err := s.sealSSN(in.SSNEIN)
		if err != nil {
			return domain.Contact{}, err
		}
		ssn = sealed
	}
	meta := prev.Meta
	if create {
		var err error
		meta, err = s.meta(p)
		if err != nil {
			return domain.Contact{}, err
		}
	}
	module, workflow := prev.CreatedModuleID, prev.CreatedWorkflowID
	if create && p.UserID.IsZero() && p.ModuleID != "" && p.PublicWorkflowID != "" {
		module, workflow = p.ModuleID, p.PublicWorkflowID
	}
	return domain.Contact{
		CreatedModuleID: module, CreatedWorkflowID: workflow,
		Meta: meta, Kind: kind, GivenName: in.GivenName, MiddleName: in.MiddleName, FamilyName: in.FamilyName,
		Prefix: in.Prefix, Suffix: in.Suffix, FullName: full, PreferredName: in.PreferredName, AlsoKnownAs: in.AlsoKnownAs,
		DateOfBirth: in.DateOfBirth, DateOfDeath: in.DateOfDeath, SSNEINCiphertext: ssn, EntityType: in.EntityType,
		FormationState: in.FormationState, FormationDate: in.FormationDate, Archived: in.Archived, Source: in.Source,
	}, nil
}

func (s *Service) sealSSN(plain string) (string, error) {
	if len(s.key) != 32 {
		return "", domain.Invalid("ssn_ein", "the SSN or EIN couldn't be stored; check it and enter it again")
	}
	sealed, err := sealIdentifier(s.key, plain)
	if err != nil {
		return "", domain.Invalid("ssn_ein", "the SSN or EIN couldn't be stored; check it and enter it again")
	}
	if !strings.HasPrefix(plain, sealPrefix) && strings.Contains(sealed, plain) {
		return "", domain.Invalid("ssn_ein", "the SSN or EIN couldn't be stored; check it and enter it again")
	}
	return sealed, nil
}

func (s *Service) redactContact(ctx context.Context, p domain.Principal, row domain.Contact) domain.Contact {
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResSensitiveContact, Action: domain.ActionRead})
	if err != nil || d.Redact || !d.Allow {
		row.SSNEINCiphertext = ""
		return row
	}
	if row.SSNEINCiphertext == "" {
		return row
	}
	plain, err := openIdentifier(s.key, row.SSNEINCiphertext)
	if err != nil {
		row.SSNEINCiphertext = ""
		return row
	}
	row.SSNEINCiphertext = plain
	return row
}

func (s *Service) readableContact(ctx context.Context, p domain.Principal, id domain.ID) error {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionRead}); err != nil {
		return err
	}
	if _, err := s.db.Contact(ctx, id); err != nil {
		return missing(err, "contact")
	}
	parties := s.db.Parties(domain.ID(""), id)
	if len(parties) == 0 {
		return nil
	}
	for _, party := range parties {
		if s.visibleMatter(ctx, p, party.MatterID) {
			return nil
		}
	}
	return domain.NotFound("contact")
}

func (s *Service) clearPrimaryPhone(ctx context.Context, p domain.Principal, contact domain.ID) error {
	for _, phone := range s.db.Phones(contact) {
		if !phone.Primary {
			continue
		}
		phone.Primary = false
		phone.UpdatedAt = s.clock()
		if err := s.db.UpdatePhone(ctx, phone); err != nil {
			return err
		}
		if err := s.record(ctx, p, []change{{
			ContactID: contact, Entity: "contact_phone", EntityID: phone.ID, Field: "primary",
			Old: "true", New: "false", Kind: "update", SkipEvent: true,
		}}); err != nil {
			return err
		}
	}
	return nil
}

func contactChanges(prev, next domain.Contact, action, summary string) []change {
	pairs := [][2]string{
		{"kind", prev.Kind + "\x00" + next.Kind},
		{"given_name", prev.GivenName + "\x00" + next.GivenName},
		{"middle_name", prev.MiddleName + "\x00" + next.MiddleName},
		{"family_name", prev.FamilyName + "\x00" + next.FamilyName},
		{"prefix", prev.Prefix + "\x00" + next.Prefix},
		{"suffix", prev.Suffix + "\x00" + next.Suffix},
		{"full_name", prev.FullName + "\x00" + next.FullName},
		{"preferred_name", prev.PreferredName + "\x00" + next.PreferredName},
		{"also_known_as", prev.AlsoKnownAs + "\x00" + next.AlsoKnownAs},
		{"date_of_birth", prev.DateOfBirth + "\x00" + next.DateOfBirth},
		{"date_of_death", prev.DateOfDeath + "\x00" + next.DateOfDeath},
		{"entity_type", prev.EntityType + "\x00" + next.EntityType},
		{"formation_state", prev.FormationState + "\x00" + next.FormationState},
		{"formation_date", prev.FormationDate + "\x00" + next.FormationDate},
		{"source", prev.Source + "\x00" + next.Source},
		{"archived", boolText(prev.Archived) + "\x00" + boolText(next.Archived)},
		{"ssn_ein_ciphertext", ssnAuditPair(prev.SSNEINCiphertext, next.SSNEINCiphertext)},
	}
	var out []change
	first := true
	for _, pair := range pairs {
		old, neu, _ := strings.Cut(pair[1], "\x00")
		if old == neu {
			continue
		}
		ch := change{
			ContactID: next.ID, Entity: "contact", EntityID: next.ID, Field: pair[0], Old: old, New: neu,
			Kind: kindOf(old, neu), AttorneyOnly: pair[0] == "ssn_ein_ciphertext",
		}
		if first {
			ch.Action = action
			ch.Summary = summary
			first = false
		} else {
			ch.SkipEvent = true
		}
		out = append(out, ch)
	}
	return out
}

// ssnAuditPair records that an identifier changed. The value itself stays out of the audit log.
func ssnAuditPair(prev, next string) string {
	if prev == next {
		return "\x00"
	}
	old, neu := "", ""
	if prev != "" {
		old = "previous"
	}
	if next != "" {
		neu = "changed"
	}
	return old + "\x00" + neu
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func kindOf(old, neu string) string {
	if old == "" && neu != "" {
		return "create"
	}
	if neu == "" && old != "" {
		return "delete"
	}
	return "update"
}

// sortContacts is a stable sort, like the quadratic insertion sort it replaced.
func sortContacts(rows []domain.Contact) {
	sort.SliceStable(rows, func(i, j int) bool { return contactLess(rows[i], rows[j]) })
}

func contactLess(a, b domain.Contact) bool {
	if a.Archived != b.Archived {
		return !a.Archived
	}
	return strings.ToLower(a.FullName) < strings.ToLower(b.FullName)
}
