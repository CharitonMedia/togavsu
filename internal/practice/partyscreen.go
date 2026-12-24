package practice

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// partyClient is the party role that gives a contact portal access and holds trust money.
const partyClient = "client"

// partyCell is one person in a People panel, for the party-row template.
type partyCell struct {
	PartyLine
	Matter domain.ID
	CSRF   string
	Tab    string
	Roles  []FieldOption
	// Error is why the last change to this person was refused.
	Error string
}

// partyField names a person in a refused change's link, as a Details row's key does.
func partyField(id domain.ID) string { return "party-" + string(id) }

// Party is one person on the matter as the panel on tab draws them.
func (c panelCell) Party(line PartyLine, tab string) partyCell {
	out := partyCell{PartyLine: line, Matter: c.Pg.Matter.Matter.ID, CSRF: c.Pg.CSRF, Tab: tab}
	listed := false
	for _, role := range c.Pg.PartyRoles {
		listed = listed || role == line.Role
		out.Roles = append(out.Roles, FieldOption{Value: role, Label: role, Selected: role == line.Role})
	}
	if !listed {
		out.Roles = append(out.Roles, FieldOption{Value: line.Role, Label: line.Role, Selected: true})
	}
	if c.M.Edit == partyField(line.ID) {
		out.Error = c.M.EditError
	}
	return out
}

// partyEditPost saves a person's role and primary flag. PatchParty carries over the
// service address, notes and role details the form doesn't show.
func (h *Handler) partyEditPost(w http.ResponseWriter, r *http.Request) {
	h.changeParty(w, r, "Saved the change.", func(p domain.Principal, id domain.ID) error {
		role, primary := r.PostForm.Get("role"), r.PostForm.Get("primary") != ""
		_, err := h.Svc.PatchParty(r.Context(), p, id, PartyPatch{Role: &role, Primary: &primary})
		return err
	})
}

func (h *Handler) partyRemovePost(w http.ResponseWriter, r *http.Request) {
	h.changeParty(w, r, "Removed from the matter.", func(p domain.Principal, id domain.ID) error {
		return h.Svc.RemoveParty(r.Context(), p, id, r.PostForm.Get("reason"))
	})
}

// changeParty runs change on a party of the matter in the address and returns to the panel
// it was posted from. A refusal the person can act on shows beside that party.
func (h *Handler) changeParty(w http.ResponseWriter, r *http.Request, notice string, change func(domain.Principal, domain.ID) error) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	matter, id := domain.ID(r.PathValue("matter_id")), domain.ID(r.PathValue("party_id"))
	tab := TabPeople
	if r.PostForm.Get("tab") == TabOverview {
		tab = TabOverview
	}
	row, err := h.Svc.db.Party(r.Context(), id)
	if err != nil || row.MatterID != matter {
		writeErr(w, domain.NotFound("party"))
		return
	}
	page := "/practice/matters/" + string(matter)
	err = change(p, id)
	if err == nil {
		http.Redirect(w, r, page+"?"+url.Values{"tab": {tab}, "notice": {notice}}.Encode(), http.StatusSeeOther)
		return
	}
	var api *domain.APIError
	switch {
	case errors.As(err, &api) && api.Code == domain.CodeForbidden:
		h.notAllowed(w, r, "You don't have permission to change this matter.", page, "Back to the matter")
	case errors.As(err, &api) && (api.Code == domain.CodeValidation || api.Code == domain.CodeConflict):
		msg, key := sentence(api.Message), partyField(id)
		q := url.Values{"tab": {tab}, "field": {key}, "field_error": {msg}, "field_check": {fieldErrorCheck(matter, key, msg)}}
		http.Redirect(w, r, page+"?"+q.Encode()+"#party-"+string(id), http.StatusSeeOther)
	default:
		writeErr(w, err)
	}
}
