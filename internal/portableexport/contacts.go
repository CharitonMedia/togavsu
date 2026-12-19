package portableexport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func contactOrder(ctx context.Context, contacts []Contact) ([]int, error) {
	if len(contacts) > maxStreamIDs {
		return nil, errors.New("portableexport: record stream exceeds id limit")
	}
	order := make([]int, len(contacts))
	seen := make(map[string]struct{}, len(contacts))
	var idBytes int
	for i := range contacts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := validateContact(contacts[i]); err != nil {
			return nil, err
		}
		idBytes += len(contacts[i].ID)
		if idBytes > maxStreamIDBytes {
			return nil, errors.New("portableexport: record stream exceeds id limit")
		}
		if _, ok := seen[contacts[i].ID]; ok {
			return nil, errDuplicate
		}
		seen[contacts[i].ID] = struct{}{}
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(contacts[a].ID, contacts[b].ID) })
	return order, nil
}

func validateContact(contact Contact) error {
	if err := validID(contact.ID); err != nil {
		return err
	}
	if contact.Kind != "person" && contact.Kind != "organization" {
		return errors.New("portableexport: kind must be person or organization")
	}
	if contact.Identifier.Included && contact.Identifier.Unavailable {
		return errors.New("portableexport: identifier cannot be both included and unavailable")
	}
	if contact.Identifier.Included {
		if err := rejectSealed(contact.Identifier.Plain); err != nil {
			return err
		}
	}
	for _, value := range []string{
		contact.FullName, contact.GivenName, contact.MiddleName, contact.FamilyName, contact.PreferredName,
		contact.Prefix, contact.Suffix, contact.AlsoKnownAs, contact.EntityType, contact.FormationState,
		contact.Source, contact.CreatedModuleID, contact.CreatedWorkflowID,
	} {
		if err := plainText(value); err != nil {
			return err
		}
	}
	for _, value := range []string{contact.DateOfBirth, contact.DateOfDeath, contact.FormationDate} {
		if err := dateOrEmpty(value); err != nil {
			return err
		}
	}
	if _, err := utcTimestamp(contact.CreatedAt); err != nil {
		return fmt.Errorf("portableexport: contact created_at: %w", err)
	}
	if _, err := utcTimestamp(contact.UpdatedAt); err != nil {
		return fmt.Errorf("portableexport: contact updated_at: %w", err)
	}
	// An empty created_by is optional provenance. A claimed source user still
	// has to be a real id so it cannot pass as an empty field.
	if contact.CreatedBy != "" {
		if err := validID(contact.CreatedBy); err != nil {
			return err
		}
	}
	if !contact.HistoryUnavailable {
		if err := normalizeEmails(contact.Emails); err != nil {
			return err
		}
		if err := normalizePhones(contact.Phones); err != nil {
			return err
		}
		if err := normalizeAddresses(contact.Addresses); err != nil {
			return err
		}
		if err := normalizeTags(contact.Tags); err != nil {
			return err
		}
	}
	if err := normalizeFields(contact.CustomFields); err != nil {
		return err
	}
	return nil
}

func normalizeEmails(emails []Email) error {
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
		if _, err := domain.ParseE164(phones[i].PhoneE164); err != nil {
			return errors.New("portableexport: invalid phone")
		}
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
		if !field.Withheld {
			if err := fieldValue(field.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

var secretKeys = map[string]struct{}{
	"password": {}, "password_hash": {}, "api_token": {}, "api_key": {},
	"session": {}, "totp": {}, "recovery_code": {}, "ssn_ein_ciphertext": {},
	"core_field_key": {}, "core_setup_code": {},
}

func writeJSONL(ctx context.Context, w io.Writer, contacts []Contact, order []int) error {
	for _, index := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := encodeContact(contacts[index])
		if err != nil {
			return err
		}
		if len(line) > maxRecordLine {
			return errors.New("portableexport: record exceeds size limit")
		}
		line = append(line, '\n')
		if err := writeAll(w, line); err != nil {
			return err
		}
	}
	return nil
}

func idOrder(n int, id func(int) string) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return strings.Compare(id(a), id(b)) })
	return idx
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
	order := idOrder(len(emails), func(i int) string { return emails[i].ID })
	out := make([]emailRecord, len(order))
	for n, i := range order {
		email := emails[i]
		out[n] = emailRecord{ID: email.ID, Label: email.Label, Primary: email.Primary, Email: email.Email, EffectiveFrom: email.EffectiveFrom, EffectiveTo: email.EffectiveTo}
	}
	return out
}

func encodePhones(phones []Phone) []phoneRecord {
	order := idOrder(len(phones), func(i int) string { return phones[i].ID })
	out := make([]phoneRecord, len(order))
	for n, i := range order {
		phone := phones[i]
		out[n] = phoneRecord{ID: phone.ID, Label: phone.Label, Primary: phone.Primary, PhoneE164: phone.PhoneE164, EffectiveFrom: phone.EffectiveFrom, EffectiveTo: phone.EffectiveTo}
	}
	return out
}

func encodeAddresses(addresses []Address) []addressRecord {
	order := idOrder(len(addresses), func(i int) string { return addresses[i].ID })
	out := make([]addressRecord, len(order))
	for n, i := range order {
		address := addresses[i]
		out[n] = addressRecord{
			ID: address.ID, Label: address.Label, Primary: address.Primary, Line1: address.Line1, Line2: address.Line2,
			City: address.City, Region: address.Region, PostalCode: address.PostalCode, Country: address.Country,
			EffectiveFrom: address.EffectiveFrom, EffectiveTo: address.EffectiveTo,
		}
	}
	return out
}

func encodeTags(tags []Tag) []tagRecord {
	order := idOrder(len(tags), func(i int) string { return tags[i].ID })
	out := make([]tagRecord, len(order))
	for n, i := range order {
		out[n] = tagRecord{ID: tags[i].ID, Tag: tags[i].Tag}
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
	order := idOrder(len(fields), func(i int) string { return fields[i].DefinitionID })
	out := make([]any, len(order))
	for n, i := range order {
		field := fields[i]
		if field.Withheld {
			out[n] = withheldField{
				DefinitionID: field.DefinitionID, Key: field.Key, Label: field.Label, Type: field.Type,
				Withheld: withheldR{Reason: "outside_authorized_scope"},
			}
			continue
		}
		out[n] = shownField{DefinitionID: field.DefinitionID, Key: field.Key, Label: field.Label, Type: field.Type, Value: field.Value}
	}
	return marshalJSON(out)
}

func writeCSV(ctx context.Context, w io.Writer, contacts []Contact, order []int) error {
	columns, err := customColumns(contacts)
	if err != nil {
		return err
	}
	header := []string{"id", "kind", "full_name", "given_name", "middle_name", "family_name", "preferred_name", "primary_email", "primary_phone", "archived"}
	for _, column := range columns {
		header = append(header, column.label+" ["+column.id+"]")
	}
	if err := writeAll(w, []byte(csvJoin(header)+"\r\n")); err != nil {
		return err
	}
	for _, index := range order {
		if err := ctx.Err(); err != nil {
			return err
		}
		contact := contacts[index]
		row := []string{
			contact.ID, contact.Kind, contact.FullName, contact.GivenName, contact.MiddleName, contact.FamilyName,
			contact.PreferredName, primaryEmail(contact), primaryPhone(contact), strconv.FormatBool(contact.Archived),
		}
		for _, column := range columns {
			row = append(row, fieldCell(contact, column.id))
		}
		if err := writeAll(w, []byte(csvJoin(row)+"\r\n")); err != nil {
			return err
		}
	}
	return nil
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

// fieldValue accepts the newlines practice stores in text and long-text custom
// fields. JSON escapes them and the CSV writer quotes the cell. A NUL byte is
// still refused, and a sealed value is still refused.
func fieldValue(value string) error {
	if strings.Contains(value, "\x00") {
		return errors.New("portableexport: invalid text")
	}
	return rejectSealed(value)
}

func dateOrEmpty(value string) error {
	if value == "" {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, value); err != nil {
		return errors.New("portableexport: invalid date")
	}
	return nil
}

type jsonObject struct {
	buf   bytes.Buffer
	comma bool
	err   error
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
	if o.comma {
		o.buf.WriteByte(',')
	}
	o.comma = true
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
