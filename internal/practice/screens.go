package practice

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/frame"
)

func (h *Handler) form(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return domain.Principal{}, false
	}
	if err := r.ParseForm(); err != nil {
		writeErr(w, domain.Invalid("form", "the form couldn't be read; reload the page and try again"))
		return domain.Principal{}, false
	}
	if err := h.checkCSRF(r); err != nil {
		writeErr(w, err)
		return domain.Principal{}, false
	}
	return p, true
}

func (h *Handler) createMatterPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	row, err := h.Svc.CreateMatter(r.Context(), p, MatterInput{
		Name: r.FormValue("name"), PracticeAreaID: domain.ID(r.FormValue("practice_area_id")),
		BillingType: r.FormValue("billing_type"),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(row.ID), http.StatusSeeOther)
}

func (h *Handler) editMatterPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	name := r.FormValue("name")
	court := r.FormValue("court")
	stage := r.FormValue("stage")
	caseNumber := r.FormValue("case_number")
	// The matter page edits one field at a time (matterFieldPost); this full form stays
	// for scripts and older pages.
	attorney := domain.ID(r.FormValue("responsible_attorney_user_id"))
	if _, err := h.Svc.PatchMatter(r.Context(), p, id, MatterPatch{
		Name: &name, Court: &court, Stage: &stage, CaseNumber: &caseNumber, ResponsibleAttorneyID: &attorney,
	}); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id), http.StatusSeeOther)
}

func (h *Handler) partyPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	// The matter page's picker posts party_contact (chosen by name); contact_id is the
	// older form field, still taken.
	contact := r.FormValue("party_contact")
	if contact == "" {
		contact = r.FormValue("contact_id")
	}
	if _, err := h.Svc.AddParty(r.Context(), p, id, PartyInput{
		ContactID: domain.ID(contact), Role: r.FormValue("role"), Primary: r.FormValue("primary") == "1",
	}); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id)+"?tab="+TabPeople, http.StatusSeeOther)
}

func (h *Handler) matterNotePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	if _, err := h.Svc.CreateNote(r.Context(), p, NoteInput{
		MatterID: id, Title: r.FormValue("title"), Body: r.FormValue("body"),
	}); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id)+"?tab="+TabNotes, http.StatusSeeOther)
}

func (h *Handler) checkPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("matter_id"))
	if _, err := h.Svc.RunConflictCheck(r.Context(), p, id); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(id)+"?tab="+TabConflicts, http.StatusSeeOther)
}

func (h *Handler) decisionPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	checkID := domain.ID(r.PathValue("conflict_check_id"))
	hit, err := h.Svc.DecideConflictOnCheck(r.Context(), p, checkID, domain.ID(r.FormValue("hit_id")), r.FormValue("decision"), r.FormValue("reason"))
	if err != nil {
		if _, unsaved := err.(noGoResultSaveError); unsaved && hit.NoGo != nil {
			http.Error(w, noGoResultUnsaved+" "+strings.Join(hit.NoGo.Errors, " "), http.StatusInternalServerError)
			return
		}
		writeErr(w, err)
		return
	}
	if hit.NoGo != nil && hit.NoGo.OutcomeUnknown {
		writeErr(w, domain.Conflict("The No-Go outcome could not be confirmed. Check audit record "+string(hit.NoGo.AuditRecordID)+" before retrying. "+strings.Join(hit.NoGo.Errors, "; ")))
		return
	}
	if hit.NoGo != nil && !hit.NoGo.Success {
		writeErr(w, domain.Conflict("No-Go sequence failed: "+strings.Join(hit.NoGo.Errors, "; ")))
		return
	}
	run, err := h.Svc.GetConflictCheck(r.Context(), p, checkID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if hit.NoGo != nil && len(hit.NoGo.Errors) > 0 {
		frame.Write(w, r, frame.Page{Title: "Conflict No-Go recorded", Area: "practice", Notice: "No-Go succeeded. " + strings.Join(hit.NoGo.Errors, "; "), Body: template.HTML(`<p><a href="/practice/matters/` + template.HTMLEscapeString(string(run.MatterID)) + `">Return to matter</a></p>`)})
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(run.MatterID)+"?tab="+TabConflicts, http.StatusSeeOther)
}

func (h *Handler) archiveContactPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	if _, err := h.Svc.ArchiveContact(r.Context(), p, id); err != nil {
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/contacts/"+string(id), http.StatusSeeOther)
}

// contactCustomPost saves the contact custom field values a form sent: the custom field
// card's form, or one field's inline edit in the Identity panel (panel=identity), which
// it sends back to.
func (h *Handler) contactCustomPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	panel := "custom-fields"
	if r.PostForm.Get("panel") == "identity" {
		panel = "identity"
	}
	err := h.Svc.SetCustomFields(r.Context(), p, RecordContact, id, domain.ID(""), customInputs(r.PostForm, false))
	h.contactBack(w, r, id, panel, "", err)
}
