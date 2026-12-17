package portableexport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func normalizeContacts(ctx context.Context, contacts []Contact) ([]Contact, error) {
	out := make([]Contact, 0, len(contacts))
	for _, contact := range contacts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		next, err := normalizeContact(contact)
		if err != nil {
			return nil, err
		}
		out = append(out, next)
	}
	slices.SortFunc(out, func(a, b Contact) int { return strings.Compare(a.ID, b.ID) })
	for i := 1; i < len(out); i++ {
		if out[i].ID == out[i-1].ID {
			return nil, errDuplicate
		}
	}
	return out, nil
}

func normalizeContact(contact Contact) (Contact, error) {
	if err := validID(contact.ID); err != nil {
		return Contact{}, err
	}
	if contact.Kind != "person" && contact.Kind != "organization" {
		return Contact{}, fmt.Errorf("portableexport: kind %q", contact.Kind)
	}
	if contact.Identifier.Included && contact.Identifier.Unavailable {
		return Contact{}, errors.New("portableexport: identifier cannot be both included and unavailable")
	}
	if err := rejectSealed(contact.Identifier.Plain); err != nil {
		return Contact{}, err
	}
	if contact.HistoryUnavailable && (len(contact.Emails) > 0 || len(contact.Phones) > 0 || len(contact.Addresses) > 0 || len(contact.Tags) > 0) {
		return Contact{}, errors.New("portableexport: unavailable history still contains rows")
	}
	for _, value := range []string{
		contact.FullName, contact.GivenName, contact.MiddleName, contact.FamilyName, contact.PreferredName,
		contact.Prefix, contact.Suffix, contact.AlsoKnownAs, contact.EntityType, contact.FormationState,
		contact.Source, contact.CreatedModuleID, contact.CreatedWorkflowID,
	} {
		if err := plainText(value); err != nil {
			return Contact{}, err
		}
	}
	for _, value := range []string{contact.DateOfBirth, contact.DateOfDeath, contact.FormationDate} {
		if err := dateOrEmpty(value); err != nil {
			return Contact{}, err
		}
	}
	created, err := utcTimestamp(contact.CreatedAt)
	if err != nil {
		return Contact{}, fmt.Errorf("portableexport: contact created_at: %w", err)
	}
	updated, err := utcTimestamp(contact.UpdatedAt)
	if err != nil {
		return Contact{}, fmt.Errorf("portableexport: contact updated_at: %w", err)
	}
	if err := validID(contact.CreatedBy); err != nil {
		return Contact{}, err
	}
	contact.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Contact{}, err
	}
	contact.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Contact{}, err
	}
	contact.Emails = slices.Clone(contact.Emails)
	contact.Phones = slices.Clone(contact.Phones)
	contact.Addresses = slices.Clone(contact.Addresses)
	contact.Tags = slices.Clone(contact.Tags)
	contact.CustomFields = slices.Clone(contact.CustomFields)
	if err := normalizeEmails(contact.Emails); err != nil {
		return Contact{}, err
	}
	if err := normalizePhones(contact.Phones); err != nil {
		return Contact{}, err
	}
	if err := normalizeAddresses(contact.Addresses); err != nil {
		return Contact{}, err
	}
	if err := normalizeTags(contact.Tags); err != nil {
		return Contact{}, err
	}
	if err := normalizeFields(contact.CustomFields); err != nil {
		return Contact{}, err
	}
	return contact, nil
}

func normalizeEmails(emails []Email) error {
	slices.SortFunc(emails, func(a, b Email) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]struct{}{}
	for i := range emails {
		if err := validID(emails[i].ID); err != nil {
			return err
		}
		if _, ok := seen[emails[i].ID]; ok {
			return errDuplicate
		}
		seen[emails[i].ID] = struct{}{}
		if err := plainText(emails[i].Label); err != nil {
			return err
		}
		if err := plainText(emails[i].Email); err != nil {
			return err
		}
		if emails[i].Email == "" || strings.ContainsAny(emails[i].Email, " \t") || !strings.Contains(emails[i].Email, "@") {
			return errors.New("portableexport: invalid email")
		}
		if err := dateOrEmpty(emails[i].EffectiveFrom); err != nil {
			return err
		}
		if err := dateOrEmpty(emails[i].EffectiveTo); err != nil {
			return err
		}
	}
	return nil
}

func normalizePhones(phones []Phone) error {
	slices.SortFunc(phones, func(a, b Phone) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]struct{}{}
	for i := range phones {
		if err := validID(phones[i].ID); err != nil {
			return err
		}
		if _, ok := seen[phones[i].ID]; ok {
			return errDuplicate
		}
		seen[phones[i].ID] = struct{}{}
		if err := plainText(phones[i].Label); err != nil {
			return err
		}
		canonical, err := domain.ParseE164(phones[i].PhoneE164)
		if err != nil {
			return errors.New("portableexport: invalid phone")
		}
		phones[i].PhoneE164 = canonical
		if err := dateOrEmpty(phones[i].EffectiveFrom); err != nil {
			return err
		}
		if err := dateOrEmpty(phones[i].EffectiveTo); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAddresses(addresses []Address) error {
	slices.SortFunc(addresses, func(a, b Address) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]struct{}{}
	for i := range addresses {
		if err := validID(addresses[i].ID); err != nil {
			return err
		}
		if _, ok := seen[addresses[i].ID]; ok {
			return errDuplicate
		}
		seen[addresses[i].ID] = struct{}{}
		for _, value := range []string{addresses[i].Label, addresses[i].Line1, addresses[i].Line2, addresses[i].City, addresses[i].Region, addresses[i].PostalCode, addresses[i].Country} {
			if err := plainText(value); err != nil {
				return err
			}
		}
		if err := dateOrEmpty(addresses[i].EffectiveFrom); err != nil {
			return err
		}
		if err := dateOrEmpty(addresses[i].EffectiveTo); err != nil {
			return err
		}
	}
	return nil
}

func normalizeTags(tags []Tag) error {
	slices.SortFunc(tags, func(a, b Tag) int { return strings.Compare(a.ID, b.ID) })
	seen := map[string]struct{}{}
	for _, tag := range tags {
		if err := validID(tag.ID); err != nil {
			return err
		}
		if _, ok := seen[tag.ID]; ok {
			return errDuplicate
		}
		seen[tag.ID] = struct{}{}
		if tag.Tag == "" || plainText(tag.Tag) != nil {
			return errors.New("portableexport: invalid tag")
		}
	}
	return nil
}

func normalizeFields(fields []CustomField) error {
	slices.SortFunc(fields, func(a, b CustomField) int { return strings.Compare(a.DefinitionID, b.DefinitionID) })
	seen := map[string]struct{}{}
	for _, field := range fields {
		if err := validID(field.DefinitionID); err != nil {
			return err
		}
		if _, ok := seen[field.DefinitionID]; ok {
			return errDuplicate
		}
		seen[field.DefinitionID] = struct{}{}
		if err := requiredToken("custom field key", field.Key); err != nil {
			return err
		}
		if _, secret := secretKeys[strings.ToLower(field.Key)]; secret {
			return errSecret
		}
		if err := requiredToken("custom field label", field.Label); err != nil {
			return err
		}
		if err := requiredToken("custom field type", field.Type); err != nil {
			return err
		}
		if err := plainText(field.Value); err != nil {
			return err
		}
	}
	return nil
}

var secretKeys = map[string]struct{}{
	"password": {}, "password_hash": {}, "api_token": {}, "api_key": {},
	"session": {}, "totp": {}, "recovery_code": {}, "ssn_ein_ciphertext": {},
	"core_field_key": {}, "core_setup_code": {},
}

func encodeContacts(contacts []Contact) ([]byte, error) {
	var buf []byte
	for _, contact := range contacts {
		line, err := encodeContact(contact)
		if err != nil {
			return nil, err
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	return buf, nil
}

func encodeContact(contact Contact) ([]byte, error) {
	var obj jsonObject
	obj.val("id", contact.ID)
	obj.val("kind", contact.Kind)
	obj.val("full_name", contact.FullName)
	obj.val("given_name", contact.GivenName)
	obj.val("middle_name", contact.MiddleName)
	obj.val("family_name", contact.FamilyName)
	obj.val("preferred_name", contact.PreferredName)
	obj.val("prefix", contact.Prefix)
	obj.val("suffix", contact.Suffix)
	obj.val("also_known_as", contact.AlsoKnownAs)
	obj.val("date_of_birth", contact.DateOfBirth)
	obj.val("date_of_death", contact.DateOfDeath)
	obj.val("entity_type", contact.EntityType)
	obj.val("formation_state", contact.FormationState)
	obj.val("formation_date", contact.FormationDate)
	obj.val("archived", contact.Archived)
	obj.val("source", contact.Source)
	obj.val("created_at", contact.CreatedAt.UTC().Format(time.RFC3339Nano))
	obj.val("updated_at", contact.UpdatedAt.UTC().Format(time.RFC3339Nano))
	obj.val("created_by", contact.CreatedBy)
	obj.val("created_module_id", contact.CreatedModuleID)
	obj.val("created_workflow_id", contact.CreatedWorkflowID)
	if contact.HistoryUnavailable {
		obj.val("history", withheldR{Reason: "unavailable_source"})
	} else {
		obj.val("emails", encodeEmails(contact.Emails))
		obj.val("phones", encodePhones(contact.Phones))
		obj.val("addresses", encodeAddresses(contact.Addresses))
		obj.val("tags", encodeTags(contact.Tags))
	}
	fields, err := encodeFields(contact.CustomFields)
	if err != nil {
		return nil, err
	}
	obj.raw("custom_fields", fields)
	if contact.Identifier.Included && !contact.Identifier.Unavailable && contact.Identifier.Plain != "" {
		obj.val("ssn_ein", contact.Identifier.Plain)
	}
	return obj.bytes()
}

type emailRecord struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Primary       bool   `json:"primary"`
	Email         string `json:"email"`
	EffectiveFrom string `json:"effective_from"`
	EffectiveTo   string `json:"effective_to"`
}

type phoneRecord struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Primary       bool   `json:"primary"`
	PhoneE164     string `json:"phone_e164"`
	EffectiveFrom string `json:"effective_from"`
	EffectiveTo   string `json:"effective_to"`
}

type addressRecord struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Primary       bool   `json:"primary"`
	Line1         string `json:"line1"`
	Line2         string `json:"line2"`
	City          string `json:"city"`
	Region        string `json:"region"`
	PostalCode    string `json:"postal_code"`
	Country       string `json:"country"`
	EffectiveFrom string `json:"effective_from"`
	EffectiveTo   string `json:"effective_to"`
}

type tagRecord struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

func encodeEmails(emails []Email) []emailRecord {
	out := make([]emailRecord, len(emails))
	for i, email := range emails {
		out[i] = emailRecord{ID: email.ID, Label: email.Label, Primary: email.Primary, Email: email.Email, EffectiveFrom: email.EffectiveFrom, EffectiveTo: email.EffectiveTo}
	}
	return out
}

func encodePhones(phones []Phone) []phoneRecord {
	out := make([]phoneRecord, len(phones))
	for i, phone := range phones {
		out[i] = phoneRecord{ID: phone.ID, Label: phone.Label, Primary: phone.Primary, PhoneE164: phone.PhoneE164, EffectiveFrom: phone.EffectiveFrom, EffectiveTo: phone.EffectiveTo}
	}
	return out
}

func encodeAddresses(addresses []Address) []addressRecord {
	out := make([]addressRecord, len(addresses))
	for i, address := range addresses {
		out[i] = addressRecord{
			ID: address.ID, Label: address.Label, Primary: address.Primary, Line1: address.Line1, Line2: address.Line2,
			City: address.City, Region: address.Region, PostalCode: address.PostalCode, Country: address.Country,
			EffectiveFrom: address.EffectiveFrom, EffectiveTo: address.EffectiveTo,
		}
	}
	return out
}

func encodeTags(tags []Tag) []tagRecord {
	out := make([]tagRecord, len(tags))
	for i, tag := range tags {
		out[i] = tagRecord{ID: tag.ID, Tag: tag.Tag}
	}
	return out
}

type shownField struct {
	DefinitionID string `json:"definition_id"`
	Key          string `json:"key"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	Value        string `json:"value"`
}

type withheldField struct {
	DefinitionID string    `json:"definition_id"`
	Key          string    `json:"key"`
	Label        string    `json:"label"`
	Type         string    `json:"type"`
	Withheld     withheldR `json:"withheld"`
}

type withheldR struct {
	Reason string `json:"reason"`
}

func encodeFields(fields []CustomField) ([]byte, error) {
	out := make([]any, len(fields))
	for i, field := range fields {
		if field.Withheld {
			out[i] = withheldField{
				DefinitionID: field.DefinitionID, Key: field.Key, Label: field.Label, Type: field.Type,
				Withheld: withheldR{Reason: "outside_authorized_scope"},
			}
			continue
		}
		out[i] = shownField{DefinitionID: field.DefinitionID, Key: field.Key, Label: field.Label, Type: field.Type, Value: field.Value}
	}
	return marshalJSON(out)
}

func encodeCSV(contacts []Contact) ([]byte, error) {
	columns, err := customColumns(contacts)
	if err != nil {
		return nil, err
	}
	header := []string{"id", "kind", "full_name", "given_name", "middle_name", "family_name", "preferred_name", "primary_email", "primary_phone", "archived"}
	for _, column := range columns {
		header = append(header, column.label+" ["+column.id+"]")
	}
	var csv strings.Builder
	csv.WriteString(csvJoin(header))
	csv.WriteString("\r\n")
	for _, contact := range contacts {
		row := []string{
			contact.ID, contact.Kind, contact.FullName, contact.GivenName, contact.MiddleName, contact.FamilyName,
			contact.PreferredName, primaryEmail(contact), primaryPhone(contact), strconv.FormatBool(contact.Archived),
		}
		for _, column := range columns {
			row = append(row, fieldCell(contact, column.id))
		}
		csv.WriteString(csvJoin(row))
		csv.WriteString("\r\n")
	}
	return []byte(csv.String()), nil
}

type fieldColumn struct{ id, label string }

func customColumns(contacts []Contact) ([]fieldColumn, error) {
	labels := map[string]string{}
	var ids []string
	for _, contact := range contacts {
		for _, field := range contact.CustomFields {
			label, ok := labels[field.DefinitionID]
			if ok {
				if label != field.Label {
					return nil, errors.New("portableexport: custom field label mismatch")
				}
				continue
			}
			labels[field.DefinitionID] = field.Label
			ids = append(ids, field.DefinitionID)
		}
	}
	slices.Sort(ids)
	out := make([]fieldColumn, len(ids))
	for i, id := range ids {
		out[i] = fieldColumn{id: id, label: labels[id]}
	}
	return out, nil
}

func fieldCell(contact Contact, id string) string {
	for _, field := range contact.CustomFields {
		if field.DefinitionID == id {
			if field.Withheld {
				return ""
			}
			return field.Value
		}
	}
	return ""
}

func primaryEmail(contact Contact) string {
	if contact.HistoryUnavailable {
		return ""
	}
	var chosen string
	var id string
	found := false
	for _, email := range contact.Emails {
		if !email.Primary {
			continue
		}
		if !found || email.ID < id {
			chosen = email.Email
			id = email.ID
			found = true
		}
	}
	return chosen
}

func primaryPhone(contact Contact) string {
	if contact.HistoryUnavailable {
		return ""
	}
	var chosen string
	var id string
	found := false
	for _, phone := range contact.Phones {
		if !phone.Primary {
			continue
		}
		if !found || phone.ID < id {
			chosen = phone.PhoneE164
			id = phone.ID
			found = true
		}
	}
	return chosen
}

// csvCell matches the Contacts CSV formula guard. The helper there is unexported.
//
// ponytail: ceiling: the prefix set and quoting are copied from practice.csvCell. Upgrade path: practice exports that helper and this function calls it. trigger: practice.csvCell changes its prefix set or quoting.
func csvCell(col string) string {
	if col != "" {
		switch col[0] {
		case '=', '+', '-', '@', '\t', '\r':
			col = "'" + col
		}
	}
	if strings.ContainsAny(col, ",\"\n\r") {
		return `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
	}
	return col
}

func csvJoin(cols []string) string {
	out := make([]string, len(cols))
	for i, col := range cols {
		out[i] = csvCell(col)
	}
	return strings.Join(out, ",")
}

func validID(id string) error {
	if id == "" || id != strings.TrimSpace(id) || strings.ContainsAny(id, "\r\n\x00") {
		return errors.New("portableexport: id required")
	}
	return rejectSealed(id)
}

func plainText(value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("portableexport: invalid text")
	}
	return rejectSealed(value)
}

func dateOrEmpty(value string) error {
	if value == "" {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, value); err != nil {
		return fmt.Errorf("portableexport: date %q", value)
	}
	return nil
}

type jsonObject struct {
	buf bytes.Buffer
	n   int
	err error
}

// The object builder stores raw JSON. Keys are ASCII field names.
func (o *jsonObject) val(key string, value any) {
	if o.err != nil {
		return
	}
	raw, err := marshalJSON(value)
	if err != nil {
		o.err = err
		return
	}
	o.raw(key, raw)
}

func (o *jsonObject) raw(key string, raw []byte) {
	if o.n > 0 {
		o.buf.WriteByte(',')
	}
	o.n++
	o.buf.WriteString(strconv.Quote(key))
	o.buf.WriteByte(':')
	o.buf.Write(raw)
}

func (o *jsonObject) bytes() ([]byte, error) {
	if o.err != nil {
		return nil, o.err
	}
	out := make([]byte, 0, o.buf.Len()+2)
	out = append(out, '{')
	out = append(out, o.buf.Bytes()...)
	out = append(out, '}')
	return out, nil
}
