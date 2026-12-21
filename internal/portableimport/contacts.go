package portableimport

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

// Contact staging uses the canonical contacts export shape. display_name is the
// older alias of full_name. A record that carries both with different text is
// held. Unknown fields are held too, so contact data is not dropped to make
// the rest of the record ready.

var contactPhone = regexp.MustCompile(`^\+[1-9][0-9]{1,14}$`)

type contactInput struct {
	ID                *string               `json:"id"`
	Kind              *string               `json:"kind"`
	DisplayName       *string               `json:"display_name"`
	FullName          *string               `json:"full_name"`
	GivenName         *string               `json:"given_name"`
	MiddleName        *string               `json:"middle_name"`
	FamilyName        *string               `json:"family_name"`
	PreferredName     *string               `json:"preferred_name"`
	Prefix            *string               `json:"prefix"`
	Suffix            *string               `json:"suffix"`
	AlsoKnownAs       *string               `json:"also_known_as"`
	DateOfBirth       *string               `json:"date_of_birth"`
	DateOfDeath       *string               `json:"date_of_death"`
	EntityType        *string               `json:"entity_type"`
	FormationState    *string               `json:"formation_state"`
	FormationDate     *string               `json:"formation_date"`
	Archived          *bool                 `json:"archived"`
	Source            *string               `json:"source"`
	CreatedAt         *string               `json:"created_at"`
	UpdatedAt         *string               `json:"updated_at"`
	CreatedBy         *string               `json:"created_by"`
	CreatedModuleID   *string               `json:"created_module_id"`
	CreatedWorkflowID *string               `json:"created_workflow_id"`
	Emails            *[]contactEmail       `json:"emails"`
	Phones            *[]contactPhoneRecord `json:"phones"`
	Addresses         *[]contactAddress     `json:"addresses"`
	Tags              *[]contactTag         `json:"tags"`
	CustomFields      *[]contactCustomField `json:"custom_fields"`
	History           *contactWithheld      `json:"history"`
	UnresolvedFields  json.RawMessage       `json:"unresolved_source_fields"`
	SSNEIN            *string               `json:"ssn_ein"`
}

type contactEmail struct {
	ID            *string `json:"id"`
	Label         *string `json:"label"`
	Primary       *bool   `json:"primary"`
	Email         *string `json:"email"`
	EffectiveFrom *string `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
}

type contactPhoneRecord struct {
	ID            *string `json:"id"`
	Label         *string `json:"label"`
	Primary       *bool   `json:"primary"`
	PhoneE164     *string `json:"phone_e164"`
	EffectiveFrom *string `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
}

type contactAddress struct {
	ID            *string `json:"id"`
	Label         *string `json:"label"`
	Primary       *bool   `json:"primary"`
	Line1         *string `json:"line1"`
	Line2         *string `json:"line2"`
	City          *string `json:"city"`
	Region        *string `json:"region"`
	PostalCode    *string `json:"postal_code"`
	Country       *string `json:"country"`
	EffectiveFrom *string `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
}

type contactTag struct {
	ID  *string `json:"id"`
	Tag *string `json:"tag"`
}

type contactCustomField struct {
	DefinitionID *string          `json:"definition_id"`
	Key          *string          `json:"key"`
	Label        *string          `json:"label"`
	Type         *string          `json:"type"`
	Value        *string          `json:"value"`
	Withheld     *contactWithheld `json:"withheld"`
}

type contactWithheld struct {
	Reason string `json:"reason"`
}

type stagedEmail struct {
	ID            string  `json:"id"`
	Label         *string `json:"label,omitempty"`
	Primary       *bool   `json:"primary,omitempty"`
	Email         string  `json:"email"`
	EffectiveFrom *string `json:"effective_from,omitempty"`
	EffectiveTo   *string `json:"effective_to,omitempty"`
}

type stagedPhone struct {
	ID            string  `json:"id"`
	Label         *string `json:"label,omitempty"`
	Primary       *bool   `json:"primary,omitempty"`
	PhoneE164     string  `json:"phone_e164"`
	EffectiveFrom *string `json:"effective_from,omitempty"`
	EffectiveTo   *string `json:"effective_to,omitempty"`
}

type stagedAddress struct {
	ID            string  `json:"id"`
	Label         *string `json:"label,omitempty"`
	Primary       *bool   `json:"primary,omitempty"`
	Line1         *string `json:"line1,omitempty"`
	Line2         *string `json:"line2,omitempty"`
	City          *string `json:"city,omitempty"`
	Region        *string `json:"region,omitempty"`
	PostalCode    *string `json:"postal_code,omitempty"`
	Country       *string `json:"country,omitempty"`
	EffectiveFrom *string `json:"effective_from,omitempty"`
	EffectiveTo   *string `json:"effective_to,omitempty"`
}

type stagedTag struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

type stagedField struct {
	DefinitionID string           `json:"definition_id"`
	Key          string           `json:"key"`
	Label        string           `json:"label"`
	Type         string           `json:"type"`
	Value        *string          `json:"value,omitempty"`
	Withheld     *contactWithheld `json:"withheld,omitempty"`
}

func decodeContact(line []byte) (*decoded, error) {
	var row contactInput
	if field, err := decodeStrict(line, &row); err != nil {
		return heldDecode("contacts", line, field, err)
	}
	body, message := normalizeContact(row)
	if message != "" {
		id := ""
		if row.ID != nil {
			id = *row.ID
		}
		return heldRow("contacts", id, "malformed_record", message), nil
	}
	id, _ := body["id"].(string)
	return accepted("contacts", id, body, nil, false)
}

// Contact-link custom fields can reference source contacts even though
// the destination cannot apply the fields themselves.
func contactLinkDependencies(line []byte) ([]depRef, bool) {
	fields, err := portabledata.ReadJSONObject(line, "contact record")
	if err != nil || fields["custom_fields"] == nil {
		return nil, true
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(fields["custom_fields"], &rows); err != nil {
		return nil, false
	}
	var deps []depRef
	valid := true
	for _, raw := range rows {
		field, err := portabledata.ReadJSONObject(raw, "contact custom field")
		if err != nil {
			// With duplicate or unreadable fields we cannot establish
			// whether a required contact reference was supplied.
			valid = false
			continue
		}
		var kind string
		if json.Unmarshal(field["type"], &kind) != nil || kind != "contact" {
			continue
		}
		var target *string
		valueErr := json.Unmarshal(field["value"], &target)
		var withheld *contactWithheld
		if raw, present := field["withheld"]; present {
			if _, err := decodeStrict(raw, &withheld); err != nil {
				valid = false
				continue
			}
		}
		switch {
		case valueErr == nil && target != nil && writerID(*target) && withheld == nil:
			deps = append(deps, depRef{entity: "contacts", id: *target})
		case (field["value"] == nil || (valueErr == nil && target == nil)) && withheld != nil && withheldReason(withheld.Reason):
			// An explicitly withheld value has no target to resolve.
		default:
			valid = false
		}
	}
	return deps, valid
}

func normalizeContact(row contactInput) (map[string]any, string) {
	if row.ID == nil || !writerID(*row.ID) || row.Kind == nil || (*row.Kind != "person" && *row.Kind != "organization") {
		return nil, "contact fields are invalid"
	}
	fullName, nameProblem := contactName(row.DisplayName, row.FullName)
	if nameProblem != "" {
		return nil, nameProblem
	}
	if !textPtr(row.GivenName) || !textPtr(row.MiddleName) || !textPtr(row.FamilyName) || !textPtr(row.PreferredName) || !textPtr(row.Prefix) || !textPtr(row.Suffix) || !textPtr(row.AlsoKnownAs) || !textPtr(row.EntityType) || !textPtr(row.FormationState) || !textPtr(row.Source) || !textPtr(row.SSNEIN) {
		return nil, "contact fields are invalid"
	}
	if !datePtr(row.DateOfBirth) || !datePtr(row.DateOfDeath) || !datePtr(row.FormationDate) || !timestampPtr(row.CreatedAt) || !timestampPtr(row.UpdatedAt) {
		return nil, "contact fields are invalid"
	}
	if !presentWriterID(row.CreatedBy) || !textPtr(row.CreatedModuleID) || !textPtr(row.CreatedWorkflowID) {
		return nil, "contact fields are invalid"
	}
	channels := row.Emails != nil || row.Phones != nil || row.Addresses != nil || row.Tags != nil
	if row.History != nil && channels {
		return nil, "contact history contradicts channel lists"
	}
	if row.History != nil && !withheldReason(row.History.Reason) {
		return nil, "contact fields are invalid"
	}
	emails, ok := stageEmails(row.Emails)
	if !ok {
		return nil, "contact fields are invalid"
	}
	phones, ok := stagePhones(row.Phones)
	if !ok {
		return nil, "contact fields are invalid"
	}
	addresses, ok := stageAddresses(row.Addresses)
	if !ok {
		return nil, "contact fields are invalid"
	}
	tags, ok := stageTags(row.Tags)
	if !ok {
		return nil, "contact fields are invalid"
	}
	fields, fieldProblem := stageFields(row.CustomFields)
	if fieldProblem != "" {
		return nil, fieldProblem
	}
	body := map[string]any{"id": *row.ID, "kind": *row.Kind, "full_name": fullName}
	putText(body, "given_name", row.GivenName)
	putText(body, "middle_name", row.MiddleName)
	putText(body, "family_name", row.FamilyName)
	putText(body, "preferred_name", row.PreferredName)
	putText(body, "prefix", row.Prefix)
	putText(body, "suffix", row.Suffix)
	putText(body, "also_known_as", row.AlsoKnownAs)
	putText(body, "date_of_birth", row.DateOfBirth)
	putText(body, "date_of_death", row.DateOfDeath)
	putText(body, "entity_type", row.EntityType)
	putText(body, "formation_state", row.FormationState)
	putText(body, "formation_date", row.FormationDate)
	if row.Archived != nil {
		body["archived"] = *row.Archived
	}
	putText(body, "source", row.Source)
	putText(body, "created_at", row.CreatedAt)
	putText(body, "updated_at", row.UpdatedAt)
	putText(body, "created_by", row.CreatedBy)
	putText(body, "created_module_id", row.CreatedModuleID)
	putText(body, "created_workflow_id", row.CreatedWorkflowID)
	if row.History != nil {
		body["history"] = row.History
	}
	if emails != nil {
		body["emails"] = emails
	}
	if phones != nil {
		body["phones"] = phones
	}
	if addresses != nil {
		body["addresses"] = addresses
	}
	if tags != nil {
		body["tags"] = tags
	}
	if fields != nil {
		body["custom_fields"] = fields
	}
	if row.UnresolvedFields != nil {
		var fields []string
		if json.Unmarshal(row.UnresolvedFields, &fields) != nil || len(fields) == 0 {
			return nil, "contact unresolved fields are invalid"
		}
		for i, field := range fields {
			if (field != "archived" && field != "phones") || slices.Contains(fields[:i], field) {
				return nil, "contact unresolved fields are invalid"
			}
		}
		body["unresolved_source_fields"] = fields
	}
	putText(body, "ssn_ein", row.SSNEIN)
	return body, ""
}

func contactName(display, full *string) (string, string) {
	switch {
	case display == nil && full == nil:
		return "", "contact fields are invalid"
	case display != nil && full != nil && *display != *full:
		return "", "contact name fields contradict"
	case full != nil:
		if strings.TrimSpace(*full) == "" || strings.TrimSpace(*full) != *full || !writerText(*full) {
			return "", "contact fields are invalid"
		}
		return *full, ""
	default:
		if strings.TrimSpace(*display) == "" || !validText(*display, false) {
			return "", "contact fields are invalid"
		}
		return *display, ""
	}
}

func stageEmails(rows *[]contactEmail) ([]stagedEmail, bool) {
	if rows == nil {
		return nil, true
	}
	out := make([]stagedEmail, 0, len(*rows))
	seen := map[string]struct{}{}
	for _, row := range *rows {
		if row.ID == nil || !writerID(*row.ID) || row.Email == nil || !contactEmailText(*row.Email) || !textPtr(row.Label) || !datePtr(row.EffectiveFrom) || !datePtr(row.EffectiveTo) || duplicate(seen, *row.ID) {
			return nil, false
		}
		out = append(out, stagedEmail{ID: *row.ID, Label: row.Label, Primary: row.Primary, Email: *row.Email, EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo})
	}
	return out, true
}

func stagePhones(rows *[]contactPhoneRecord) ([]stagedPhone, bool) {
	if rows == nil {
		return nil, true
	}
	out := make([]stagedPhone, 0, len(*rows))
	seen := map[string]struct{}{}
	for _, row := range *rows {
		if row.ID == nil || !writerID(*row.ID) || row.PhoneE164 == nil || !contactPhone.MatchString(*row.PhoneE164) || !textPtr(row.Label) || !datePtr(row.EffectiveFrom) || !datePtr(row.EffectiveTo) || duplicate(seen, *row.ID) {
			return nil, false
		}
		out = append(out, stagedPhone{ID: *row.ID, Label: row.Label, Primary: row.Primary, PhoneE164: *row.PhoneE164, EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo})
	}
	return out, true
}

func stageAddresses(rows *[]contactAddress) ([]stagedAddress, bool) {
	if rows == nil {
		return nil, true
	}
	out := make([]stagedAddress, 0, len(*rows))
	seen := map[string]struct{}{}
	for _, row := range *rows {
		if row.ID == nil || !writerID(*row.ID) || !textPtr(row.Label) || !textPtr(row.Line1) || !textPtr(row.Line2) || !textPtr(row.City) || !textPtr(row.Region) || !textPtr(row.PostalCode) || !textPtr(row.Country) || !datePtr(row.EffectiveFrom) || !datePtr(row.EffectiveTo) || duplicate(seen, *row.ID) {
			return nil, false
		}
		out = append(out, stagedAddress{
			ID: *row.ID, Label: row.Label, Primary: row.Primary, Line1: row.Line1, Line2: row.Line2,
			City: row.City, Region: row.Region, PostalCode: row.PostalCode, Country: row.Country,
			EffectiveFrom: row.EffectiveFrom, EffectiveTo: row.EffectiveTo,
		})
	}
	return out, true
}

func stageTags(rows *[]contactTag) ([]stagedTag, bool) {
	if rows == nil {
		return nil, true
	}
	out := make([]stagedTag, 0, len(*rows))
	seen := map[string]struct{}{}
	for _, row := range *rows {
		if row.ID == nil || !writerID(*row.ID) || row.Tag == nil || *row.Tag == "" || !writerText(*row.Tag) || duplicate(seen, *row.ID) {
			return nil, false
		}
		out = append(out, stagedTag{ID: *row.ID, Tag: *row.Tag})
	}
	return out, true
}

func stageFields(rows *[]contactCustomField) ([]stagedField, string) {
	if rows == nil {
		return nil, ""
	}
	out := make([]stagedField, 0, len(*rows))
	seen := map[string]struct{}{}
	for _, row := range *rows {
		if row.DefinitionID == nil || !writerID(*row.DefinitionID) || !writerToken(row.Key) || !writerToken(row.Label) || !writerToken(row.Type) || duplicate(seen, *row.DefinitionID) {
			return nil, "contact fields are invalid"
		}
		switch {
		case row.Value != nil && row.Withheld != nil:
			return nil, "custom field shape contradicts"
		case row.Value != nil:
			if !contactValue(*row.Value) {
				return nil, "contact fields are invalid"
			}
			out = append(out, stagedField{DefinitionID: *row.DefinitionID, Key: *row.Key, Label: *row.Label, Type: *row.Type, Value: row.Value})
		case row.Withheld != nil:
			if !withheldReason(row.Withheld.Reason) {
				return nil, "contact fields are invalid"
			}
			out = append(out, stagedField{DefinitionID: *row.DefinitionID, Key: *row.Key, Label: *row.Label, Type: *row.Type, Withheld: row.Withheld})
		default:
			return nil, "contact fields are invalid"
		}
	}
	return out, ""
}

// writerText matches portableexport plainText: CR, LF, NUL, and a sealed
// value are refused. Tabs and whitespace are kept.
func writerText(value string) bool {
	return portabledata.ValidContactText(value)
}

func writerID(value string) bool {
	if value == "" || len(value) > 1<<10 || value != strings.TrimSpace(value) {
		return false
	}
	return writerText(value)
}

func contactEmailText(value string) bool {
	return value != "" && !strings.ContainsAny(value, " \t") && strings.Contains(value, "@") && writerText(value)
}

func contactValue(value string) bool {
	return !strings.Contains(value, "\x00") && !strings.Contains(value, "enc:v1:")
}

func withheldReason(value string) bool {
	return strings.TrimSpace(value) != "" && writerText(value)
}

func textPtr(value *string) bool {
	return value == nil || writerText(*value)
}

func datePtr(value *string) bool {
	return value == nil || optionalDate(*value)
}

func timestampPtr(value *string) bool {
	if value == nil {
		return true
	}
	if _, err := time.Parse(time.RFC3339Nano, *value); err != nil || !strings.HasSuffix(*value, "Z") {
		return false
	}
	return true
}

func presentWriterID(value *string) bool {
	// The contacts exporter writes created_by as "" when the source user is
	// unknown. That is not an id and does not need a destination mapping.
	return value == nil || *value == "" || writerID(*value)
}

func writerToken(value *string) bool {
	return value != nil && *value != "" && *value == strings.TrimSpace(*value) && writerText(*value)
}

func duplicate(seen map[string]struct{}, id string) bool {
	if _, ok := seen[id]; ok {
		return true
	}
	seen[id] = struct{}{}
	return false
}

func putText(body map[string]any, key string, value *string) {
	if value != nil {
		body[key] = *value
	}
}
