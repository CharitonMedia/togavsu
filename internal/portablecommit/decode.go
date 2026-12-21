package portablecommit

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

const maxProjectionBytes = 1 << 20

// supported projection keys are the contact fields the practice service can
// store on create, plus the source timestamps kept on the provenance row.
var supportedProjectionKeys = map[string]struct{}{
	"id": {}, "kind": {}, "full_name": {}, "given_name": {}, "middle_name": {},
	"family_name": {}, "preferred_name": {}, "prefix": {}, "suffix": {}, "also_known_as": {},
	"date_of_birth": {}, "date_of_death": {}, "entity_type": {}, "formation_state": {},
	"formation_date": {}, "archived": {}, "source": {}, "created_at": {}, "updated_at": {},
	"emails": {}, "phones": {}, "addresses": {}, "tags": {}, "ssn_ein": {},
	"created_by": {}, "created_module_id": {}, "created_workflow_id": {}, "custom_fields": {},
}

type projection struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	FullName       string  `json:"full_name"`
	GivenName      string  `json:"given_name"`
	MiddleName     string  `json:"middle_name"`
	FamilyName     string  `json:"family_name"`
	PreferredName  string  `json:"preferred_name"`
	Prefix         string  `json:"prefix"`
	Suffix         string  `json:"suffix"`
	AlsoKnownAs    string  `json:"also_known_as"`
	DateOfBirth    string  `json:"date_of_birth"`
	DateOfDeath    string  `json:"date_of_death"`
	EntityType     string  `json:"entity_type"`
	FormationState string  `json:"formation_state"`
	FormationDate  string  `json:"formation_date"`
	Archived       bool    `json:"archived"`
	Source         string  `json:"source"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	Emails         []email `json:"emails"`
	Phones         []phone `json:"phones"`
	Addresses      []addr  `json:"addresses"`
	Tags           []tag   `json:"tags"`
	SSN            string  `json:"ssn_ein"`

	CreatedBy         json.RawMessage `json:"created_by"`
	CreatedModuleID   json.RawMessage `json:"created_module_id"`
	CreatedWorkflowID json.RawMessage `json:"created_workflow_id"`
	CustomFields      json.RawMessage `json:"custom_fields"`
}

type email struct {
	ID            string  `json:"id"`
	Label         *string `json:"label"`
	Primary       *bool   `json:"primary"`
	Email         string  `json:"email"`
	EffectiveFrom *string `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
}

type phone struct {
	ID            string  `json:"id"`
	Label         *string `json:"label"`
	Primary       *bool   `json:"primary"`
	PhoneE164     string  `json:"phone_e164"`
	EffectiveFrom *string `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
}

type addr struct {
	ID            string  `json:"id"`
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

type tag struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

func decodeProjection(sourceID string, raw []byte) (projection, error) {
	if len(raw) == 0 || len(raw) > maxProjectionBytes {
		return projection{}, ErrUnsupported
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return projection{}, ErrUnsupported
	}
	for key := range keys {
		if _, ok := supportedProjectionKeys[key]; !ok {
			return projection{}, ErrUnsupported
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var body projection
	if err := dec.Decode(&body); err != nil {
		return projection{}, ErrUnsupported
	}
	if dec.More() {
		return projection{}, ErrUnsupported
	}
	// The exporter emits empty values for optional fields. Only empty
	// metadata can be ignored because populated values require mappings.
	for _, value := range []json.RawMessage{body.CreatedBy, body.CreatedModuleID, body.CreatedWorkflowID} {
		if value != nil && string(value) != `""` {
			return projection{}, ErrUnsupported
		}
	}
	if body.CustomFields != nil && string(body.CustomFields) != "[]" {
		return projection{}, ErrUnsupported
	}
	if body.ID != sourceID {
		return projection{}, ErrConflict
	}
	if !portabledata.ValidContactName(body.FullName) || strings.TrimSpace(body.Kind) != body.Kind {
		return projection{}, ErrUnsupported
	}
	if err := onePrimary(emailFlags(body.Emails), phoneFlags(body.Phones), addressFlags(body.Addresses)); err != nil {
		return projection{}, err
	}
	for _, row := range body.Emails {
		if row.Email == "" || strings.TrimSpace(row.Email) != row.Email || text(row.EffectiveTo) != "" {
			return projection{}, ErrUnsupported
		}
	}
	for _, row := range body.Phones {
		if row.PhoneE164 == "" || text(row.EffectiveTo) != "" {
			return projection{}, ErrUnsupported
		}
	}
	for _, row := range body.Tags {
		if row.Tag == "" || strings.TrimSpace(row.Tag) != row.Tag {
			return projection{}, ErrUnsupported
		}
	}
	return body, nil
}

func emailFlags(rows []email) []bool {
	out := make([]bool, len(rows))
	for i, row := range rows {
		out[i] = flag(row.Primary)
	}
	return out
}

func phoneFlags(rows []phone) []bool {
	out := make([]bool, len(rows))
	for i, row := range rows {
		out[i] = flag(row.Primary)
	}
	return out
}

func addressFlags(rows []addr) []bool {
	out := make([]bool, len(rows))
	for i, row := range rows {
		out[i] = flag(row.Primary)
	}
	return out
}

func onePrimary(groups ...[]bool) error {
	for _, flags := range groups {
		var seen bool
		for _, on := range flags {
			if !on {
				continue
			}
			if seen {
				return ErrUnsupported
			}
			seen = true
		}
	}
	return nil
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func flag(value *bool) bool {
	return value != nil && *value
}
