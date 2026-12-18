package practice

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableexport"
)

// errUnreadableIdentifier means a stored SSN or EIN could not be opened. The
// text deliberately has no contact id, ciphertext, or plaintext.
var errUnreadableIdentifier = errors.New("portable contact export: a stored identifier could not be read")

// portableExportAfterContacts, when set, runs after the contact list is read
// and before channel and field reads. Tests use it to attempt a concurrent write.
var portableExportAfterContacts func()

// PortableContacts names the dataset an administrator is exporting.
// SourceSystem and DatasetID are copied into the archive. This service does
// not invent them.
type PortableContacts struct {
	ExportID           string
	ApplicationVersion string
	SourceSystem       string
	DatasetID          string
}

// WritePortableContacts lists the contacts this administrator can read and
// writes one canonical contacts archive with portableexport.WriteContacts.
// The caller discards dst when this returns an error. Email, phone, and
// address history includes ended and future-dated rows. Retired custom-field
// definitions keep their stored values. A value this commit cannot store,
// including a retired field or an ended email or phone, stays in the archive
// so approval refuses that contact instead of committing a partial row. A
// stored identifier that cannot be opened fails the export: the canonical
// contact line has no per-contact unavailable marker, so publishing the row
// would commit it as if it had no identifier. A source user id is not a
// destination mapping, so created_by stays empty and the commit service
// records the committing administrator. Contacts, history, tags, and fields
// come from one committed snapshot when the store can take one.
func (s *Service) WritePortableContacts(ctx context.Context, p domain.Principal, in PortableContacts, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !canDownloadContactsArchive(p) {
		return domain.Forbidden("contact archive export requires an administrator")
	}
	if dst == nil {
		return domain.Invalid("archive", "choose where the contact archive is written")
	}
	if in.SourceSystem == "" || in.DatasetID == "" || in.SourceSystem != strings.TrimSpace(in.SourceSystem) || in.DatasetID != strings.TrimSpace(in.DatasetID) {
		return domain.Invalid("source", "name the source system and dataset")
	}
	exportID := in.ExportID
	if exportID == "" {
		id, err := s.id()
		if err != nil {
			return err
		}
		exportID = string(id)
	}
	version := in.ApplicationVersion
	if version == "" {
		version = "dev"
	}
	var buf bytes.Buffer
	publish := func(ctx context.Context, snap *Service) error {
		contacts, err := snap.portableContacts(ctx, p)
		if err != nil {
			return err
		}
		if err := portableexport.WriteContacts(ctx, &buf, portableexport.ContactsRequest{
			ExportID: exportID, ApplicationVersion: version, CreatedAt: snap.clock(),
			Source:   portableexport.SourceIdentity{System: in.SourceSystem, DatasetID: in.DatasetID},
			Contacts: contacts,
		}); err != nil {
			return err
		}
		return snap.record(ctx, p, []change{{
			Entity: "contact_export", EntityID: domain.ID(exportID), Field: "portable_contacts",
			New: strconv.Itoa(len(contacts)), SkipEvent: true,
		}})
	}
	if durable, ok := s.db.(*Durable); ok {
		if err := durable.Transact(ctx, s, func(ctx context.Context, snap *Service) error {
			return publish(ctx, snap)
		}); err != nil {
			return err
		}
	} else if err := publish(ctx, s); err != nil {
		return err
	}
	_, err := io.Copy(dst, &buf)
	return err
}

func (s *Service) portableContacts(ctx context.Context, p domain.Principal) ([]portableexport.Contact, error) {
	rows, err := s.ListContacts(ctx, p)
	if err != nil {
		return nil, err
	}
	if portableExportAfterContacts != nil {
		portableExportAfterContacts()
	}
	visible := make(map[domain.ID]bool, len(rows))
	for _, row := range rows {
		visible[row.ID] = true
	}
	contacts := make([]portableexport.Contact, 0, len(rows))
	for _, row := range rows {
		contact, err := s.portableContact(ctx, p, row, visible)
		if err != nil {
			return nil, err
		}
		contacts = append(contacts, contact)
	}
	return contacts, nil
}

func (s *Service) portableContact(ctx context.Context, p domain.Principal, row domain.Contact, visible map[domain.ID]bool) (portableexport.Contact, error) {
	stored, err := s.db.Contact(ctx, row.ID)
	if err != nil {
		return portableexport.Contact{}, missing(err, "contact")
	}
	emails, err := s.ListEmails(ctx, p, row.ID)
	if err != nil {
		return portableexport.Contact{}, err
	}
	phones, err := s.ListPhones(ctx, p, row.ID)
	if err != nil {
		return portableexport.Contact{}, err
	}
	addresses, err := s.ListAddresses(ctx, p, row.ID)
	if err != nil {
		return portableexport.Contact{}, err
	}
	tags, err := s.ListTags(ctx, p, row.ID)
	if err != nil {
		return portableexport.Contact{}, err
	}
	fields, err := s.portableCustomFields(ctx, p, row.ID, visible)
	if err != nil {
		return portableexport.Contact{}, err
	}
	contact := portableexport.Contact{
		ID: row.ID.String(), Kind: row.Kind, FullName: row.FullName,
		GivenName: row.GivenName, MiddleName: row.MiddleName, FamilyName: row.FamilyName,
		PreferredName: row.PreferredName, Prefix: row.Prefix, Suffix: row.Suffix, AlsoKnownAs: row.AlsoKnownAs,
		DateOfBirth: row.DateOfBirth, DateOfDeath: row.DateOfDeath, EntityType: row.EntityType,
		FormationState: row.FormationState, FormationDate: row.FormationDate, Archived: row.Archived,
		Source: row.Source, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		CreatedModuleID: row.CreatedModuleID, CreatedWorkflowID: row.CreatedWorkflowID,
		Emails: portableEmails(emails), Phones: portablePhones(phones), Addresses: portableAddresses(addresses),
		Tags: portableTags(tags), CustomFields: fields,
	}
	switch {
	case row.SSNEINCiphertext != "":
		contact.Identifier = portableexport.Identifier{Plain: row.SSNEINCiphertext, Included: true}
	case stored.SSNEINCiphertext != "":
		// The canonical line cannot say this contact's identifier is unavailable.
		// Omitting it would let approval commit the contact with no identifier.
		return portableexport.Contact{}, errUnreadableIdentifier
	}
	return contact, nil
}

func (s *Service) portableCustomFields(ctx context.Context, p domain.Principal, id domain.ID, visible map[domain.ID]bool) ([]portableexport.CustomField, error) {
	defs, err := s.ListFields(ctx, p, RecordContact, "")
	if err != nil {
		return nil, err
	}
	stored := map[domain.ID]string{}
	for _, value := range s.db.Values(id) {
		if value.RecordType != "" && value.RecordType != RecordContact {
			continue
		}
		stored[value.DefinitionID] = value.Value
	}
	var out []portableexport.CustomField
	for _, def := range defs {
		if def.RecordType != RecordContact {
			continue
		}
		value, ok := stored[def.ID]
		if !ok || value == "" {
			continue
		}
		projected := portableexport.CustomField{
			DefinitionID: string(def.ID), Key: def.Key, Label: def.Label, Type: def.FieldType,
		}
		if def.FieldType == FieldContact && !visible[domain.ID(value)] {
			projected.Withheld = true
		} else {
			projected.Value = value
		}
		out = append(out, projected)
	}
	return out, nil
}

func portableEmails(rows []domain.ContactEmail) []portableexport.Email {
	out := make([]portableexport.Email, len(rows))
	for i, row := range rows {
		out[i] = portableexport.Email{
			ID: string(row.ID), Label: row.Label, Primary: row.Primary, Email: row.Email,
			EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo,
		}
	}
	return out
}

func portablePhones(rows []domain.ContactPhone) []portableexport.Phone {
	out := make([]portableexport.Phone, len(rows))
	for i, row := range rows {
		out[i] = portableexport.Phone{
			ID: string(row.ID), Label: row.Label, Primary: row.Primary, PhoneE164: row.PhoneE164,
			EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo,
		}
	}
	return out
}

func portableAddresses(rows []domain.ContactAddress) []portableexport.Address {
	out := make([]portableexport.Address, len(rows))
	for i, row := range rows {
		out[i] = portableexport.Address{
			ID: string(row.ID), Label: row.Label, Primary: row.Primary,
			Line1: row.Line1, Line2: row.Line2, City: row.City, Region: row.Region,
			PostalCode: row.PostalCode, Country: row.Country,
			EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo,
		}
	}
	return out
}

func portableTags(rows []domain.ContactTag) []portableexport.Tag {
	out := make([]portableexport.Tag, len(rows))
	for i, row := range rows {
		out[i] = portableexport.Tag{ID: string(row.ID), Tag: row.Tag}
	}
	return out
}
