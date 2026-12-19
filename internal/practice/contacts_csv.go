package practice

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func (h *Handler) contactsCSV(w http.ResponseWriter, r *http.Request, p domain.Principal, contacts, allVisible []domain.Contact) {
	ctx := r.Context()
	definitions, err := h.Svc.shownFields(ctx, p, RecordContact, "", "")
	if err != nil {
		writeErr(w, err)
		return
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
	for _, contact := range contacts {
		emails, err := h.Svc.CurrentEmails(ctx, p, contact.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		phones, err := h.Svc.CurrentPhones(ctx, p, contact.ID)
		if err != nil {
			writeErr(w, err)
			return
		}
		var primaryEmail, primaryPhone string
		if len(emails) > 0 && emails[0].Primary {
			primaryEmail = emails[0].Email
		}
		if len(phones) > 0 && phones[0].Primary {
			primaryPhone = phones[0].PhoneE164
		}
		fields, err := h.Svc.CustomFields(ctx, p, RecordContact, contact.ID, "")
		if err != nil {
			writeErr(w, err)
			return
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
	}
	exportID, err := domain.NewID()
	if err == nil {
		err = h.Svc.record(ctx, p, []change{{
			Entity: "contact_export", EntityID: exportID, Field: "download",
			New: strconv.Itoa(len(contacts)), SkipEvent: true,
		}})
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="contacts.csv"`)
	_, _ = w.Write([]byte(csv.String()))
}
