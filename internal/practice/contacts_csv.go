package practice

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func (h *Handler) contactsCSV(w http.ResponseWriter, r *http.Request, p domain.Principal, matches func(*Service, domain.Contact) bool) {
	var contents string
	refresh := h.RefreshPrincipal
	if refresh == nil {
		refresh = h.principal
	}
	build := func(ctx context.Context, snap *Service) error {
		recheck := func() error {
			current, err := refresh(r.WithContext(ctx))
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(current, p) {
				return domain.Forbidden("Contact export access changed. Request a new export.")
			}
			_, err = snap.gate(ctx, current, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionRead})
			return err
		}
		if err := recheck(); err != nil {
			return err
		}
		csv, count, err := snap.buildContactsCSV(ctx, p, matches)
		if err != nil {
			return err
		}
		if err := recheck(); err != nil {
			return err
		}
		exportID, err := domain.NewID()
		if err != nil {
			return err
		}
		contents = csv
		return snap.record(ctx, p, []change{{
			Entity: "contact_export", EntityID: exportID, Field: "download",
			New: strconv.Itoa(count), SkipEvent: true,
		}})
	}
	var err error
	if durable, ok := h.Svc.db.(*Durable); ok {
		err = durable.transactAuditSnapshot(r.Context(), h.Svc, build)
	} else {
		err = build(r.Context(), h.Svc)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="contacts.csv"`)
	_, _ = w.Write([]byte(contents))
}

func (s *Service) buildContactsCSV(ctx context.Context, p domain.Principal, matches func(*Service, domain.Contact) bool) (string, int, error) {
	allVisible, err := s.ListContacts(ctx, p)
	if err != nil {
		return "", 0, err
	}
	definitions, err := s.shownFields(ctx, p, RecordContact, "", "")
	if err != nil {
		return "", 0, err
	}
	columns := []string{"id", "kind", "full_name", "given_name", "middle_name", "family_name",
		"preferred_name", "primary_email", "primary_phone", "archived"}
	for _, def := range definitions {
		columns = append(columns, def.Label+" ["+string(def.DefinitionID)+"]")
	}
	visible := make(map[domain.ID]bool, len(allVisible))
	for _, contact := range allVisible {
		visible[contact.ID] = true
	}
	var csv strings.Builder
	csv.WriteString(csvJoin(columns))
	csv.WriteString("\r\n")
	var count int
	for _, contact := range allVisible {
		if !matches(s, contact) {
			continue
		}
		emails, err := s.CurrentEmails(ctx, p, contact.ID)
		if err != nil {
			return "", 0, err
		}
		phones, err := s.CurrentPhones(ctx, p, contact.ID)
		if err != nil {
			return "", 0, err
		}
		var primaryEmail, primaryPhone string
		if len(emails) > 0 && emails[0].Primary {
			primaryEmail = emails[0].Email
		}
		if len(phones) > 0 && phones[0].Primary {
			primaryPhone = phones[0].PhoneE164
		}
		fields, err := s.CustomFields(ctx, p, RecordContact, contact.ID, "")
		if err != nil {
			return "", 0, err
		}
		values := make(map[domain.ID]string, len(fields))
		for _, field := range fields {
			if field.FieldType != FieldContact || visible[domain.ID(field.Value)] {
				values[field.DefinitionID] = field.Value
			}
		}
		row := []string{
			string(contact.ID), contact.Kind, contact.FullName, contact.GivenName, contact.MiddleName,
			contact.FamilyName, contact.PreferredName, primaryEmail, primaryPhone, strconv.FormatBool(contact.Archived),
		}
		for _, def := range definitions {
			row = append(row, values[def.DefinitionID])
		}
		csv.WriteString(csvJoin(row))
		csv.WriteString("\r\n")
		count++
	}
	return csv.String(), count, nil
}
