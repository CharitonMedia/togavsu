package modules

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const smsSendContract = "sms.send.v1"

// authorizeAutomatedSMS applies core policy to the authenticated consumer. The
// approved contract grants this check without granting general core API reads.
func (s *Service) authorizeAutomatedSMS(ctx context.Context, consumer domain.Principal, body []byte) []byte {
	var envelope map[string]json.RawMessage
	if uniqueEventKeys(body) != nil || json.Unmarshal(body, &envelope) != nil {
		return smsRefusal("invalid_input", "The body must be exactly request_id and input.")
	}
	request, raw := envelope["request_id"], envelope["input"]
	delete(envelope, "request_id")
	delete(envelope, "input")
	if request == nil || raw == nil || len(envelope) != 0 {
		return smsRefusal("invalid_input", "The body must be exactly request_id and input.")
	}
	var requestID string
	if json.Unmarshal(request, &requestID) != nil || requestID == "" {
		return smsRefusal("invalid_input", "A request_id is required.")
	}

	var input map[string]json.RawMessage
	if uniqueEventKeys(raw) != nil || json.Unmarshal(raw, &input) != nil {
		return smsRefusal("invalid_input", "The input must be a single object with unique fields.")
	}
	// Texting decodes into a Go struct, so reject aliases that could resolve to a
	// different matter or contact there than in this check.
	for key := range input {
		if (strings.EqualFold(key, "matter_id") && key != "matter_id") ||
			(strings.EqualFold(key, "contact_id") && key != "contact_id") {
			return smsRefusal("invalid_input", "Use matter_id and contact_id.")
		}
	}
	matter, matterOK := smsRecordID(input["matter_id"])
	contact, contactOK := smsRecordID(input["contact_id"])
	if !matterOK || !contactOK {
		return smsRefusal("invalid_input", "A valid matter_id and contact_id are required.")
	}

	if s.d.SMSParties == nil || s.d.Contacts == nil {
		return smsRefusal("unavailable", "Togavsu couldn't verify the matter and contact. Try again.")
	}
	if consumer.UserID.IsZero() {
		consumer.Source = domain.SourceService
		consumer.Roles = []domain.Role{domain.RoleStaff}
	}
	parties, err := s.d.SMSParties(ctx, consumer, matter, contact)
	if err != nil {
		return smsAccessRefusal(err)
	}
	if len(parties) == 0 {
		return smsRefusal("invalid_input", "The contact isn't a party on the matter.")
	}
	if _, err := s.d.Contacts.GetContact(ctx, consumer, contact); err != nil {
		return smsAccessRefusal(err)
	}
	return nil
}

func smsRecordID(raw json.RawMessage) (domain.ID, bool) {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	id, err := domain.ParseID(value)
	return id, err == nil
}

func smsAccessRefusal(err error) []byte {
	var apiErr *domain.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case domain.CodeNotFound, domain.CodeForbidden, domain.CodeUnauthenticated:
			return smsRefusal("not_allowed", "The matter or contact isn't available to this caller.")
		}
	}
	return smsRefusal("unavailable", "Togavsu couldn't verify the matter and contact. Try again.")
}

func smsRefusal(code, message string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"ok":    false,
		"error": map[string]string{"code": code, "message": message},
	})
	return raw
}
