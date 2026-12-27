package practice

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func (h *Handler) practiceRoutes(mux *http.ServeMux) {
	h.bulkRoutes(mux)
	h.definitionRoutes(mux)
	h.mergeRoutes(mux)
	mux.HandleFunc("GET /api/v1/contacts", h.readAPI(h.contactsJSON))
	mux.HandleFunc("POST /api/v1/contacts", h.writeAPI(h.createContactJSON))
	mux.HandleFunc("POST /api/v1/contacts/capture", h.captureContactJSON)
	mux.HandleFunc("GET /api/v1/contacts/{contact_id}", h.readAPI(h.contactJSON))
	mux.HandleFunc("PATCH /api/v1/contacts/{contact_id}", h.writeAPI(h.updateContactJSON))
	mux.HandleFunc("PUT /api/v1/contacts/{contact_id}", h.writeAPI(h.updateContactJSON))
	mux.HandleFunc("POST /api/v1/contacts/{contact_id}/archive", h.writeAPI(h.archiveContactJSON))
	mux.HandleFunc("PUT /api/v1/contacts/{contact_id}/custom-fields", h.writeAPI(h.contactCustomJSON))
	mux.HandleFunc("GET /api/v1/contact-phones", h.readAPI(h.phonesJSON))
	mux.HandleFunc("POST /api/v1/contact-phones", h.writeAPI(h.createPhoneJSON))
	mux.HandleFunc("GET /api/v1/contact-phones/{phone_id}", h.readAPI(h.phoneJSON))
	mux.HandleFunc("PATCH /api/v1/contact-phones/{phone_id}", h.writeAPI(h.updatePhoneJSON))
	mux.HandleFunc("GET /api/v1/contact-emails", h.readAPI(h.emailsJSON))
	mux.HandleFunc("POST /api/v1/contact-emails", h.writeAPI(h.createEmailJSON))
	mux.HandleFunc("GET /api/v1/contact-emails/{email_id}", h.readAPI(h.emailJSON))
	mux.HandleFunc("PATCH /api/v1/contact-emails/{email_id}", h.writeAPI(h.updateEmailJSON))
	mux.HandleFunc("GET /api/v1/contact-addresses", h.readAPI(h.addressesJSON))
	mux.HandleFunc("POST /api/v1/contact-addresses", h.writeAPI(h.createAddressJSON))
	mux.HandleFunc("GET /api/v1/contact-addresses/{address_id}", h.readAPI(h.addressJSON))
	mux.HandleFunc("PATCH /api/v1/contact-addresses/{address_id}", h.writeAPI(h.updateAddressJSON))
	mux.HandleFunc("GET /api/v1/contact-tags", h.readAPI(h.tagsJSON))
	mux.HandleFunc("POST /api/v1/contact-tags", h.writeAPI(h.createTagJSON))
	mux.HandleFunc("GET /api/v1/contact-tags/{tag_id}", h.readAPI(h.tagJSON))
	mux.HandleFunc("PATCH /api/v1/contact-tags/{tag_id}", h.writeAPI(h.updateTagJSON))
	mux.HandleFunc("POST /api/v1/matters", h.writeAPI(h.createMatterJSON))
	mux.HandleFunc("PATCH /api/v1/matters/{matter_id}", h.writeAPI(h.updateMatterJSON))
	mux.HandleFunc("PUT /api/v1/matters/{matter_id}", h.writeAPI(h.updateMatterJSON))
	mux.HandleFunc("GET /api/v1/matter-markers", h.readAPI(h.markersJSON))
	mux.HandleFunc("POST /api/v1/matter-markers", h.writeAPI(h.createMarkerJSON))
	mux.HandleFunc("GET /api/v1/matter-markers/{matter_marker_id}", h.readAPI(h.markerJSON))
	mux.HandleFunc("DELETE /api/v1/matter-markers/{matter_marker_id}", h.writeAPI(h.removeMarkerJSON))
	mux.HandleFunc("GET /api/v1/matters/{matter_id}/close-preview", h.readAPI(h.closePreviewJSON))
	mux.HandleFunc("GET /api/v1/matters/{matter_id}/timeline", h.readAPI(h.timelineJSON))
	mux.HandleFunc("GET /api/v1/worklists/matters-missing-case-number", h.readAPI(h.needsCaseJSON))
	mux.HandleFunc("GET /api/v1/matter-parties", h.readAPI(h.partiesJSON))
	mux.HandleFunc("POST /api/v1/matter-parties", h.writeAPI(h.createPartyJSON))
	mux.HandleFunc("GET /api/v1/matter-parties/{party_id}", h.readAPI(h.partyJSON))
	mux.HandleFunc("PATCH /api/v1/matter-parties/{party_id}", h.writeAPI(h.updatePartyJSON))
	mux.HandleFunc("PUT /api/v1/matter-parties/{party_id}", h.writeAPI(h.updatePartyJSON))
	mux.HandleFunc("DELETE /api/v1/matter-parties/{party_id}", h.writeAPI(h.removePartyJSON))
	mux.HandleFunc("GET /api/v1/notes", h.readAPI(h.notesJSON))
	mux.HandleFunc("POST /api/v1/notes", h.writeAPI(h.createNoteJSON))
	mux.HandleFunc("GET /api/v1/notes/{note_id}", h.readAPI(h.noteJSON))
	mux.HandleFunc("PATCH /api/v1/notes/{note_id}", h.writeAPI(h.updateNoteJSON))
	mux.HandleFunc("POST /api/v1/notes/{note_id}/archive", h.writeAPI(h.archiveNoteJSON))
	mux.HandleFunc("GET /api/v1/conflict-records", h.readAPI(h.conflictsJSON))
	mux.HandleFunc("POST /api/v1/conflict-records", h.writeAPI(h.createConflictJSON))
	mux.HandleFunc("GET /api/v1/conflict-records/{conflict_record_id}", h.readAPI(h.conflictJSON))
	mux.HandleFunc("PATCH /api/v1/conflict-records/{conflict_record_id}", h.writeAPI(h.updateConflictJSON))
	mux.HandleFunc("POST /api/v1/matters/{matter_id}/conflict-checks", h.writeAPI(h.runCheckJSON))
	mux.HandleFunc("GET /api/v1/matters/{matter_id}/conflict-checks", h.readAPI(h.listChecksJSON))
	mux.HandleFunc("GET /api/v1/conflict-checks", h.readAPI(h.allChecksJSON))
	mux.HandleFunc("GET /api/v1/conflict-checks/{conflict_check_id}", h.readAPI(h.checkJSON))
	mux.HandleFunc("POST /api/v1/conflict-checks/{conflict_check_id}/decisions", h.writeAPI(h.decideJSON))
	mux.HandleFunc("GET /api/v1/practice-areas", h.readAPI(h.areasJSON))
	mux.HandleFunc("POST /api/v1/practice-areas", h.writeAPI(h.createAreaJSON))
	mux.HandleFunc("GET /api/v1/practice-areas/{practice_area_id}", h.readAPI(h.areaJSON))
	mux.HandleFunc("PATCH /api/v1/practice-areas/{practice_area_id}", h.writeAPI(h.updateAreaJSON))
	mux.HandleFunc("GET /api/v1/counties", h.readAPI(h.countiesJSON))
	mux.HandleFunc("POST /api/v1/counties", h.writeAPI(h.createCountyJSON))
	mux.HandleFunc("GET /api/v1/counties/{county_id}", h.readAPI(h.countyJSON))
	mux.HandleFunc("PATCH /api/v1/counties/{county_id}", h.writeAPI(h.updateCountyJSON))
	mux.HandleFunc("GET /api/v1/referral-sources", h.readAPI(h.referralsJSON))
	mux.HandleFunc("POST /api/v1/referral-sources", h.writeAPI(h.createReferralJSON))
	mux.HandleFunc("GET /api/v1/referral-sources/{referral_source_id}", h.readAPI(h.referralJSON))
	mux.HandleFunc("PATCH /api/v1/referral-sources/{referral_source_id}", h.writeAPI(h.updateReferralJSON))
	mux.HandleFunc("GET /api/v1/custom-field-definitions", h.readAPI(h.fieldsJSON))
	mux.HandleFunc("POST /api/v1/custom-field-definitions", h.writeAPI(h.createFieldJSON))
	mux.HandleFunc("GET /api/v1/custom-field-definitions/{definition_id}", h.readAPI(h.fieldJSON))
	mux.HandleFunc("PATCH /api/v1/custom-field-definitions/{definition_id}", h.writeAPI(h.updateFieldJSON))
	mux.HandleFunc("POST /api/v1/custom-field-definitions/{definition_id}/retire", h.writeAPI(h.retireFieldJSON))
}

func decodeJSON(w http.ResponseWriter, body io.Reader, dst any) bool {
	if err := json.NewDecoder(body).Decode(dst); err != nil {
		writeErr(w, domain.Invalid("body", "body is invalid"))
		return false
	}
	return true
}

func decodeStrictJSON(w http.ResponseWriter, body io.Reader, dst any) bool {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if field, ok := unknownFieldName(err); ok {
			writeErr(w, domain.Invalid(field, "unknown field "+field))
			return false
		}
		writeErr(w, domain.Invalid("body", "body is invalid"))
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		writeErr(w, domain.Invalid("body", "body must contain one object"))
		return false
	}
	return true
}

func unknownFieldName(err error) (string, bool) {
	const prefix = `json: unknown field "`
	rest, ok := strings.CutPrefix(err.Error(), prefix)
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, `"`)
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

type apiHandler func(http.ResponseWriter, *http.Request, domain.Principal)

func (h *Handler) readAPI(next apiHandler) http.HandlerFunc  { return h.api(false, next) }
func (h *Handler) writeAPI(next apiHandler) http.HandlerFunc { return h.api(true, next) }

func (h *Handler) api(write bool, next apiHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p, ok := h.caller(w, r, write); ok {
			next(w, r, p)
		}
	}
}

func (h *Handler) caller(w http.ResponseWriter, r *http.Request, write bool) (domain.Principal, bool) {
	if write {
		if err := h.requireWriteCSRF(r); err != nil {
			writeErr(w, err)
			return domain.Principal{}, false
		}
	}
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return domain.Principal{}, false
	}
	return p, true
}

func (h *Handler) createContactJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body contactWrite
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	custom, err := customInputsFrom(body.CustomFields)
	if err != nil {
		writeErr(w, err)
		return
	}
	in := body.input()
	in.Custom = custom
	in.IdempotencyKey = r.Header.Get("Idempotency-Key")
	row, err := h.Svc.CreateContact(r.Context(), p, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	shown, err := h.Svc.GetContact(r.Context(), p, row.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	doc, err := h.contactDocument(r.Context(), p, shown)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

func (h *Handler) updateContactJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body contactWrite
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	custom, err := customInputsFrom(body.CustomFields)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	var row domain.Contact
	if r.Method == http.MethodPatch {
		patch := body.patch()
		patch.Custom = custom
		row, err = h.Svc.PatchContact(r.Context(), p, id, patch)
	} else {
		in := body.input()
		in.Custom = custom
		row, err = h.Svc.UpdateContact(r.Context(), p, id, in)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	shown, err := h.Svc.GetContact(r.Context(), p, row.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	doc, err := h.contactDocument(r.Context(), p, shown)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (h *Handler) archiveContactJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.ArchiveContact(r.Context(), p, domain.ID(r.PathValue("contact_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	shown, err := h.Svc.GetContact(r.Context(), p, row.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	doc, err := h.contactDocument(r.Context(), p, shown)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (h *Handler) contactCustomJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	id := domain.ID(r.PathValue("contact_id"))
	values, err := decodeCustom(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Svc.SetCustomFields(r.Context(), p, RecordContact, id, domain.ID(""), values); err != nil {
		writeErr(w, err)
		return
	}
	row, err := h.Svc.GetContact(r.Context(), p, id)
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

func (h *Handler) createPhoneJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		ContactID domain.ID `json:"contact_id"`
		Label     string    `json:"label"`
		Phone     string    `json:"phone"`
		E164      string    `json:"e164"`
		From      string    `json:"effective_from"`
		Primary   bool      `json:"primary"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	phone := body.E164
	if phone == "" {
		phone = body.Phone
	}
	row, err := h.Svc.AddPhoneOnce(r.Context(), p, r.Header.Get("Idempotency-Key"), body.ContactID, body.Label, phone, body.From, body.Primary)
	writeDoc(w, http.StatusCreated, row, err, phoneDoc)
}

func (h *Handler) createEmailJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		ContactID domain.ID `json:"contact_id"`
		Label     string    `json:"label"`
		Email     string    `json:"email"`
		From      string    `json:"effective_from"`
		Primary   bool      `json:"primary"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.AddEmailOnce(r.Context(), p, r.Header.Get("Idempotency-Key"), body.ContactID, body.Label, body.Email, body.From, body.Primary)
	writeDoc(w, http.StatusCreated, row, err, emailDoc)
}

func (h *Handler) createAddressJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		ContactID domain.ID `json:"contact_id"`
		Label     string    `json:"label"`
		Primary   bool      `json:"primary"`
		Line1     string    `json:"line1"`
		Line2     string    `json:"line2"`
		City      string    `json:"city"`
		Region    string    `json:"region"`
		Postal    string    `json:"postal_code"`
		Country   string    `json:"country"`
		From      string    `json:"effective_from"`
		To        string    `json:"effective_to"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.AddAddressOnce(r.Context(), p, domain.ContactAddress{
		ContactID: body.ContactID, Label: body.Label, Primary: body.Primary, Line1: body.Line1, Line2: body.Line2,
		City: body.City, Region: body.Region, PostalCode: body.Postal, Country: body.Country,
		EffectiveFrom: body.From, EffectiveTo: body.To,
	}, r.Header.Get("Idempotency-Key"))
	writeDoc(w, http.StatusCreated, row, err, addressDoc)
}

func (h *Handler) createTagJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		ContactID domain.ID `json:"contact_id"`
		Tag       string    `json:"tag"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.AddContactTag(r.Context(), p, body.ContactID, body.Tag)
	writeDoc(w, http.StatusCreated, row, err, tagDoc)
}

func (h *Handler) createMatterJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body matterCreateWrite
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	custom, err := customInputsFrom(body.CustomFields)
	if err != nil {
		writeErr(w, err)
		return
	}
	in := body.input()
	in.Custom = custom
	in.IdempotencyKey = r.Header.Get("Idempotency-Key")
	row, err := h.Svc.CreateMatter(r.Context(), p, in)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, row.ID)
	writeDoc(w, http.StatusCreated, view, err, matterItem)
}

func (h *Handler) updateMatterJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body matterWrite
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	custom, err := customInputsFrom(body.CustomFields)
	if err != nil {
		writeErr(w, err)
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	var row domain.Matter
	if r.Method == http.MethodPatch {
		patch := body.patch()
		patch.Custom = custom
		row, err = h.Svc.PatchMatter(r.Context(), p, id, patch)
	} else {
		in := body.input()
		in.Custom = custom
		row, err = h.Svc.UpdateMatter(r.Context(), p, id, in)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := h.Svc.GetMatter(r.Context(), p, row.ID)
	writeDoc(w, http.StatusOK, view, err, matterItem)
}

func (h *Handler) closePreviewJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	matter, warnings, err := h.Svc.PreviewClose(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"matter_id": matter.ID, "warnings": warnings})
}

func (h *Handler) timelineJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Timeline(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		data = append(data, eventDoc(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": pageDoc(len(data))})
}

func (h *Handler) needsCaseJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.NeedsCaseNumber(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		view, err := h.Svc.GetMatter(r.Context(), p, row.ID)
		if err != nil {
			continue
		}
		data = append(data, matterItem(view))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": pageDoc(len(data))})
}

func (h *Handler) createPartyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body partyWrite
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.AddPartyOnce(r.Context(), p, r.Header.Get("Idempotency-Key"), body.MatterID, body.input())
	writeDoc(w, http.StatusCreated, row, err, partyDoc)
}

func (h *Handler) updatePartyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body partyWrite
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	id := domain.ID(r.PathValue("party_id"))
	var row domain.MatterParty
	var err error
	if r.Method == http.MethodPatch {
		row, err = h.Svc.PatchParty(r.Context(), p, id, body.patch())
	} else {
		row, err = h.Svc.UpdateParty(r.Context(), p, id, body.input())
	}
	writeDoc(w, http.StatusOK, row, err, partyDoc)
}

func (h *Handler) removePartyJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	if err := h.Svc.RemoveParty(r.Context(), p, domain.ID(r.PathValue("party_id")), r.URL.Query().Get("reason")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) notesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	q := r.URL.Query()
	var limit int
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < domain.APIPageSizeMin {
			writeErr(w, domain.Invalid("limit", "limit must be a positive integer"))
			return
		}
		if n > domain.NotesPageSizeMax {
			writeErr(w, domain.Invalid("limit", "limit must not exceed notes.page_size maximum ("+strconv.Itoa(domain.NotesPageSizeMax)+")"))
			return
		}
		limit = n
	}
	notes, next, err := h.Svc.ListNotes(r.Context(), p, NoteFilter{
		Query: q.Get("q"), MatterID: domain.ID(q.Get("matter_id")), AuthorID: domain.ID(q.Get("author_id")),
		Tag: q.Get("tag"), From: q.Get("from"), To: q.Get("to"), Cursor: q.Get("cursor"), Limit: limit,
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(notes))
	for _, note := range notes {
		items = append(items, h.noteDoc(note))
	}
	pageLimit := limit
	if pageLimit < domain.APIPageSizeMin {
		pageLimit = h.Svc.intSetting(r.Context(), "notes.page_size", domain.NotesPageSize)
	}
	writeJSON(w, http.StatusOK, listEnvelope(items, pageLimit, next))
}

func (h *Handler) createNoteJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body noteWrite
	if !decodeStrictJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateNoteOnce(r.Context(), p, r.Header.Get("Idempotency-Key"), body.input())
	writeDoc(w, http.StatusCreated, row, err, h.noteDoc)
}

func (h *Handler) noteJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	row, err := h.Svc.GetNote(r.Context(), p, domain.ID(r.PathValue("note_id")))
	writeDoc(w, http.StatusOK, row, err, h.noteDoc)
}

func (h *Handler) createConflictJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body conflictWrite
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	row, err := h.Svc.CreateConflictOnce(r.Context(), p, r.Header.Get("Idempotency-Key"), body.input())
	writeDoc(w, http.StatusCreated, row, err, conflictDoc)
}

func (h *Handler) runCheckJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		Names []string `json:"names"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, domain.Invalid("body", "body is invalid"))
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		writeErr(w, domain.Invalid("body", "body must contain one object"))
		return
	}
	row, err := h.Svc.RunConflictCheck(r.Context(), p, domain.ID(r.PathValue("matter_id")), body.Names...)
	writeDoc(w, http.StatusCreated, row, err, checkDoc)
}

func (h *Handler) listChecksJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.ConflictChecks(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, checkDoc(row))
	}
	writeJSON(w, http.StatusOK, listEnvelope(items, len(items), ""))
}

func (h *Handler) decideJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		HitID    domain.ID `json:"hit_id"`
		Decision string    `json:"decision"`
		Reason   string    `json:"reason"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	hit, err := h.Svc.DecideConflictOnCheck(r.Context(), p, domain.ID(r.PathValue("conflict_check_id")), body.HitID, body.Decision, body.Reason)
	if err != nil {
		writeErr(w, err)
		return
	}
	run, err := h.Svc.GetConflictCheck(r.Context(), p, domain.ID(r.PathValue("conflict_check_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	out := checkDoc(run)
	if hit.NoGo != nil {
		out["no_go"] = hit.NoGo
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) createMarkerJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var body struct {
		MatterID       domain.ID `json:"matter_id"`
		MarkerID       domain.ID `json:"marker_id"`
		Label          string    `json:"label"`
		PracticeAreaID domain.ID `json:"practice_area_id"`
	}
	if !decodeJSON(w, r.Body, &body) {
		return
	}
	var row MatterMarker
	var err error
	if body.MarkerID != "" {
		row, err = h.Svc.PinMarkerID(r.Context(), p, body.MatterID, body.MarkerID, body.PracticeAreaID)
	} else {
		row, err = h.Svc.PinMarker(r.Context(), p, body.MatterID, body.Label, body.PracticeAreaID)
	}
	writeDoc(w, http.StatusCreated, row, err, markerDoc)
}

func (h *Handler) removeMarkerJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	if err := h.Svc.RemoveMarkerID(r.Context(), p, domain.ID(r.PathValue("matter_marker_id"))); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}
