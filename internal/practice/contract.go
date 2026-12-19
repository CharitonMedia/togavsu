package practice

import (
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func writeDoc[T any](w http.ResponseWriter, status int, row T, err error, doc func(T) map[string]any) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, status, doc(row))
}

func writeList[T any](w http.ResponseWriter, rows []T, err error, doc func(T) map[string]any) {
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, len(rows))
	for i, row := range rows {
		items[i] = doc(row)
	}
	writeJSON(w, http.StatusOK, listEnvelope(items, len(items), ""))
}

func customQuery(r *http.Request) map[string]string {
	out := map[string]string{}
	for key, values := range r.URL.Query() {
		if strings.HasPrefix(key, "custom[") && strings.HasSuffix(key, "]") && len(values) > 0 {
			out[key[len("custom["):len(key)-1]] = values[0]
		}
	}
	return out
}

func (h *Handler) contactsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	q := r.URL.Query()
	exportCSV := q.Get("format") == "csv"
	exportZIP := q.Get("format") == "zip"
	if exportZIP && !canDownloadContactsArchive(p) {
		writeErr(w, domain.Forbidden("contact archive export requires an administrator"))
		return
	}
	custom := customQuery(r)
	kind := q.Get("kind")
	tag := q.Get("tag")
	query := strings.ToLower(q.Get("q"))
	// CORE-30: service principals may list contacts by exact email or phone only.
	emailExact := strings.TrimSpace(q.Get("email"))
	phoneExact := strings.TrimSpace(q.Get("phone"))
	serviceCall := (p.Source == domain.SourceService || p.Source == domain.SourceModule) && p.ModuleID != "" && p.UserID.IsZero()
	if serviceCall {
		if exportCSV {
			writeErr(w, domain.Forbidden("contact CSV export requires a signed-in user"))
			return
		}
		hasEmail, hasPhone := emailExact != "", phoneExact != ""
		if hasEmail == hasPhone {
			writeErr(w, &domain.APIError{Code: "scope_denied", Message: "listContacts for a service call requires exactly one of email or phone"})
			return
		}
		if kind != "" || tag != "" || query != "" || len(custom) > 0 {
			writeErr(w, &domain.APIError{Code: "scope_denied", Message: "listContacts for a service call allows only email or phone exact match"})
			return
		}
	}
	rows, err := h.Svc.ListContacts(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	var out []map[string]any
	var exportContacts []domain.Contact
	var keepArchived func(bool) bool
	if (exportCSV || exportZIP) && q.Has("archived") {
		keepArchived, err = archivedFilter(r)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	for _, row := range rows {
		if keepArchived != nil && !keepArchived(row.Archived) {
			continue
		}
		if kind != "" && row.Kind != kind {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(row.FullName), query) {
			continue
		}
		if !h.Svc.matchesCustom(row.ID, custom) {
			continue
		}
		if tag != "" {
			found := false
			for _, item := range h.Svc.db.Tags(row.ID) {
				if strings.EqualFold(item.Tag, tag) {
					found = true
				}
			}
			if !found {
				continue
			}
		}
		if emailExact != "" {
			found := false
			for _, e := range h.Svc.db.Emails(row.ID) {
				if e.Email == emailExact {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if phoneExact != "" {
			found := false
			for _, ph := range h.Svc.db.Phones(row.ID) {
				if ph.PhoneE164 == phoneExact {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if exportCSV || exportZIP {
			exportContacts = append(exportContacts, row)
			continue
		}
		doc, err := h.contactDocument(r.Context(), p, row)
		if err != nil {
			writeErr(w, err)
			return
		}
		out = append(out, doc)
	}
	switch {
	case exportCSV:
		h.contactsCSV(w, r, p, exportContacts, rows)
	case exportZIP:
		h.contactsArchive(w, r, p, exportContacts)
	default:
		writeJSON(w, http.StatusOK, listEnvelope(out, len(out), ""))
	}
}

func (h *Handler) contactJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetContact(r.Context(), p, domain.ID(r.PathValue("contact_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	doc, err := h.contactDocument(r.Context(), p, row)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (h *Handler) phonesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListPhones(r.Context(), p, domain.ID(r.URL.Query().Get("contact_id")))
	writeList(w, rows, err, phoneDoc)
}

func (h *Handler) phoneJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetPhone(r.Context(), p, domain.ID(r.PathValue("phone_id")))
	writeDoc(w, http.StatusOK, row, err, phoneDoc)
}

func (h *Handler) updatePhoneJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		E164  string `json:"e164"`
		From  string `json:"effective_from"`
		Label string `json:"label"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.RevisePhone(r.Context(), p, domain.ID(r.PathValue("phone_id")), body.E164, body.From, body.Label)
	writeDoc(w, http.StatusOK, row, err, phoneDoc)
}

func (h *Handler) emailsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListEmails(r.Context(), p, domain.ID(r.URL.Query().Get("contact_id")))
	writeList(w, rows, err, emailDoc)
}

func (h *Handler) emailJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetEmail(r.Context(), p, domain.ID(r.PathValue("email_id")))
	writeDoc(w, http.StatusOK, row, err, emailDoc)
}

func (h *Handler) updateEmailJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Email string `json:"email"`
		Label string `json:"label"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.ReviseEmail(r.Context(), p, domain.ID(r.PathValue("email_id")), body.Email, body.Label)
	writeDoc(w, http.StatusOK, row, err, emailDoc)
}

func (h *Handler) addressesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListAddresses(r.Context(), p, domain.ID(r.URL.Query().Get("contact_id")))
	writeList(w, rows, err, addressDoc)
}

func (h *Handler) addressJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetAddress(r.Context(), p, domain.ID(r.PathValue("address_id")))
	writeDoc(w, http.StatusOK, row, err, addressDoc)
}

func (h *Handler) updateAddressJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Line1 string `json:"line1"`
		Label string `json:"label"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.ReviseAddress(r.Context(), p, domain.ID(r.PathValue("address_id")), body.Line1, body.Label)
	writeDoc(w, http.StatusOK, row, err, addressDoc)
}

func (h *Handler) tagsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListTags(r.Context(), p, domain.ID(r.URL.Query().Get("contact_id")))
	writeList(w, rows, err, tagDoc)
}

func (h *Handler) tagJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetTag(r.Context(), p, domain.ID(r.PathValue("tag_id")))
	writeDoc(w, http.StatusOK, row, err, tagDoc)
}

func (h *Handler) updateTagJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Tag string `json:"tag"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.ReviseTag(r.Context(), p, domain.ID(r.PathValue("tag_id")), body.Tag)
	writeDoc(w, http.StatusOK, row, err, tagDoc)
}

func (h *Handler) markersJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListMarkers(r.Context(), p, domain.ID(r.URL.Query().Get("matter_id")))
	writeList(w, rows, err, markerDoc)
}

func (h *Handler) markerJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetMarker(r.Context(), p, domain.ID(r.PathValue("matter_marker_id")))
	writeDoc(w, http.StatusOK, row, err, markerDoc)
}

func (h *Handler) wallGetJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	id := domain.ID(r.PathValue("matter_id"))
	rows, err := h.Svc.MatterWall(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wallDoc(id, rows))
}

func (h *Handler) partiesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListParties(r.Context(), p, domain.ID(r.URL.Query().Get("matter_id")), domain.ID(r.URL.Query().Get("contact_id")))
	writeList(w, rows, err, partyDoc)
}

func (h *Handler) partyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetParty(r.Context(), p, domain.ID(r.PathValue("party_id")))
	writeDoc(w, http.StatusOK, row, err, partyDoc)
}

func (h *Handler) updateNoteJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body noteWrite
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.PatchNote(r.Context(), p, domain.ID(r.PathValue("note_id")), body.patch())
	writeDoc(w, http.StatusOK, row, err, h.noteDoc)
}

func (h *Handler) archiveNoteJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.ArchiveNote(r.Context(), p, domain.ID(r.PathValue("note_id")))
	writeDoc(w, http.StatusOK, row, err, h.noteDoc)
}

func (h *Handler) conflictsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListConflicts(r.Context(), p, r.URL.Query().Get("q"))
	writeList(w, rows, err, conflictDoc)
}

func (h *Handler) conflictJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetConflict(r.Context(), p, domain.ID(r.PathValue("conflict_record_id")))
	writeDoc(w, http.StatusOK, row, err, conflictDoc)
}

func (h *Handler) updateConflictJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body conflictWrite
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.UpdateConflict(r.Context(), p, domain.ID(r.PathValue("conflict_record_id")), body.input())
	writeDoc(w, http.StatusOK, row, err, conflictDoc)
}

func (h *Handler) allChecksJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListConflictChecks(r.Context(), p, domain.ID(r.URL.Query().Get("matter_id")))
	writeList(w, rows, err, checkDoc)
}

func (h *Handler) checkJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetConflictCheck(r.Context(), p, domain.ID(r.PathValue("conflict_check_id")))
	writeDoc(w, http.StatusOK, row, err, checkDoc)
}

func (h *Handler) areasJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListAreas(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if active := r.URL.Query().Get("active"); (active == "true" && !row.Active) || (active == "false" && row.Active) {
			continue
		}
		items = append(items, areaReadDoc(p, row, r.Header.Get("X-Togavsu-Public-Step") != ""))
	}
	writeJSON(w, http.StatusOK, listEnvelope(items, len(items), ""))
}

func (h *Handler) createAreaJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name        string   `json:"name"`
		MatterTypes []string `json:"matter_types"`
		Stages      []string `json:"stages"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateArea(r.Context(), p, body.Name, strings.Join(body.MatterTypes, ","), body.Stages)
	writeDoc(w, http.StatusCreated, row, err, areaDoc)
}

func (h *Handler) areaJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetArea(r.Context(), p, domain.ID(r.PathValue("practice_area_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, areaReadDoc(p, row, r.Header.Get("X-Togavsu-Public-Step") != ""))
}

func (h *Handler) updateAreaJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name   string   `json:"name"`
		Stages []string `json:"stages"`
		Active *bool    `json:"active"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.UpdateArea(r.Context(), p, domain.ID(r.PathValue("practice_area_id")), body.Name, body.Stages, body.Active)
	writeDoc(w, http.StatusOK, row, err, areaDoc)
}

func (h *Handler) countiesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListCounties(r.Context(), p)
	writeList(w, rows, err, countyDoc)
}

func (h *Handler) createCountyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateCounty(r.Context(), p, body.Name, body.State)
	writeDoc(w, http.StatusCreated, row, err, countyDoc)
}

func (h *Handler) countyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetCounty(r.Context(), p, domain.ID(r.PathValue("county_id")))
	writeDoc(w, http.StatusOK, row, err, countyDoc)
}

func (h *Handler) updateCountyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.UpdateCounty(r.Context(), p, domain.ID(r.PathValue("county_id")), body.Name, body.State)
	writeDoc(w, http.StatusOK, row, err, countyDoc)
}

func (h *Handler) referralsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListReferrals(r.Context(), p)
	writeList(w, rows, err, referralDoc)
}

func (h *Handler) createReferralJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name      string    `json:"name"`
		Kind      string    `json:"kind"`
		ContactID domain.ID `json:"contact_id"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateReferral(r.Context(), p, body.Name, body.Kind, body.ContactID)
	writeDoc(w, http.StatusCreated, row, err, referralDoc)
}

func (h *Handler) referralJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetReferral(r.Context(), p, domain.ID(r.PathValue("referral_source_id")))
	writeDoc(w, http.StatusOK, row, err, referralDoc)
}

func (h *Handler) updateReferralJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Name   string `json:"name"`
		Kind   string `json:"kind"`
		Active *bool  `json:"active"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.UpdateReferral(r.Context(), p, domain.ID(r.PathValue("referral_source_id")), body.Name, body.Kind, body.Active)
	writeDoc(w, http.StatusOK, row, err, referralDoc)
}

func (h *Handler) fieldsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ListFields(r.Context(), p, r.URL.Query().Get("record_type"), domain.ID(r.URL.Query().Get("practice_area_id")))
	writeList(w, rows, err, fieldDoc)
}

func (h *Handler) createFieldJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		RecordType      string      `json:"record_type"`
		Key             string      `json:"key"`
		Label           string      `json:"label"`
		FieldType       string      `json:"field_type"`
		SortOrder       int         `json:"sort_order"`
		Required        bool        `json:"required"`
		PracticeAreaIDs []domain.ID `json:"practice_area_ids"`
		Options         []string    `json:"options"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateField(r.Context(), p, FieldDef{
		RecordType: body.RecordType, Key: body.Key, Label: body.Label, FieldType: body.FieldType,
		SortOrder: body.SortOrder, Required: body.Required, PracticeAreaIDs: body.PracticeAreaIDs, Options: body.Options,
	})
	writeDoc(w, http.StatusCreated, row, err, fieldDoc)
}

func (h *Handler) fieldJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetField(r.Context(), p, domain.ID(r.PathValue("definition_id")))
	writeDoc(w, http.StatusOK, row, err, fieldDoc)
}

func (h *Handler) updateFieldJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Label           string      `json:"label"`
		Required        *bool       `json:"required"`
		PracticeAreaIDs []domain.ID `json:"practice_area_ids"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.UpdateField(r.Context(), p, domain.ID(r.PathValue("definition_id")), body.Label, body.Required, body.PracticeAreaIDs)
	writeDoc(w, http.StatusOK, row, err, fieldDoc)
}

func (h *Handler) retireFieldJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.RetireField(r.Context(), p, domain.ID(r.PathValue("definition_id")))
	writeDoc(w, http.StatusOK, row, err, fieldDoc)
}
