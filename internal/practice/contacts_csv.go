package practice

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func (h *Handler) contactsCSV(w http.ResponseWriter, r *http.Request, p domain.Principal, contacts []domain.Contact) {
	ctx := r.Context()
	var csv strings.Builder
	csv.WriteString("id,kind,full_name,given_name,middle_name,family_name,preferred_name,primary_email,primary_phone,archived\r\n")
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
		csv.WriteString(csvJoin([]string{
			string(contact.ID), contact.Kind, contact.FullName, contact.GivenName, contact.MiddleName,
			contact.FamilyName, contact.PreferredName, primaryEmail, primaryPhone, strconv.FormatBool(contact.Archived),
		}))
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
