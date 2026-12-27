package practice

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// NewMatterScreen is what the new matter form draws beyond the practice areas: what was
// typed, the chosen area and the firm's matter custom fields.
type NewMatterScreen struct {
	Form    url.Values
	Area    domain.ID
	Billing []FieldOption
	Fields  []NewMatterField
	// ByArea is true when some field belongs to only some practice areas, so choosing
	// another area changes which fields show.
	ByArea bool
}

// NewMatterField is one custom field on the new matter form. The form holds the fields of
// every practice area; only the chosen area's are shown, and the rest are disabled.
type NewMatterField struct {
	ShownField
	// Areas are the ids of the practice areas the field applies to, separated by spaces.
	Areas string
	Shown bool
}

// NewMatterFields are the custom fields a new matter in area takes, with no values yet.
// Only a user who may write matters gets them; anyone else gets none.
func (s *Service) NewMatterFields(ctx context.Context, p domain.Principal, area domain.ID) []ShownField {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionWrite}); err != nil {
		return nil
	}
	fields, _ := s.shownFields(ctx, p, RecordMatter, domain.ID(""), area)
	return fields
}

const newMatterForm = "new-matter-form"

func (h *Handler) newMatterScreen(ctx context.Context, p domain.Principal, areas []domain.PracticeArea, form url.Values) *NewMatterScreen {
	screen := &NewMatterScreen{Form: form, Billing: slices.Clone(billingTypes)}
	for i := range screen.Billing {
		screen.Billing[i].Selected = screen.Billing[i].Value == form.Get("billing_type")
	}
	for _, a := range areas {
		if screen.Area.IsZero() || string(a.ID) == form.Get("practice_area_id") {
			screen.Area = a.ID
		}
	}
	at := map[domain.ID]int{}
	uses := map[domain.ID][]string{}
	for _, a := range areas {
		for _, f := range h.Svc.NewMatterFields(ctx, p, a.ID) {
			if _, ok := at[f.DefinitionID]; !ok {
				at[f.DefinitionID] = len(screen.Fields)
				f.Value, f.Form = form.Get("cf_"+string(f.DefinitionID)), newMatterForm
				screen.Fields = append(screen.Fields, NewMatterField{ShownField: f})
			}
			if a.ID == screen.Area {
				screen.Fields[at[f.DefinitionID]].Shown = true
			}
			uses[f.DefinitionID] = append(uses[f.DefinitionID], string(a.ID))
		}
	}
	for i := range screen.Fields {
		on := uses[screen.Fields[i].DefinitionID]
		screen.Fields[i].Areas = strings.Join(on, " ")
		screen.ByArea = screen.ByArea || len(on) < len(areas)
	}
	sort.SliceStable(screen.Fields, func(i, j int) bool {
		a, b := screen.Fields[i], screen.Fields[j]
		if a.SortOrder != b.SortOrder {
			return a.SortOrder < b.SortOrder
		}
		return a.Label < b.Label
	})
	return screen
}

// newMatterPage is the create form the Matters list's New button and the shell's New menu
// open. ?practice_area_id= opens it on that practice area.
func (h *Handler) newMatterPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.renderNewMatter(w, r, p, url.Values{"practice_area_id": {r.URL.Query().Get("practice_area_id")}}, "", http.StatusOK)
}

func (h *Handler) renderNewMatter(w http.ResponseWriter, r *http.Request, p domain.Principal, form url.Values, msg string, status int) {
	areas, err := h.Svc.ListAreas(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	screen := h.newMatterScreen(r.Context(), p, areas, form)
	pg := page{Title: "New matter", CSRF: h.csrf(w, r), Areas: areas, NewMatter: screen, Error: msg, Status: status, CanManageAreas: h.Svc.CanManageAreas(r.Context(), p)}
	if screen.ByArea {
		pg.Scripts = []string{"/ui/static/new-matter.js"}
	}
	h.renderArranged(w, r, p, "matter_new.html", pg)
}

func (h *Handler) createMatterPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	f := r.PostForm
	// Without the script, this button draws the form again with the chosen area's fields.
	if f.Get("show_fields") != "" {
		h.renderNewMatter(w, r, p, f, "", http.StatusOK)
		return
	}
	area := domain.ID(f.Get("practice_area_id"))
	if area.IsZero() {
		msg := "Choose a practice area."
		if areas, err := h.Svc.ListAreas(r.Context(), p); err == nil && len(areas) == 0 {
			msg = "Add a practice area before opening a matter."
		}
		h.renderNewMatter(w, r, p, f, msg, http.StatusUnprocessableEntity)
		return
	}
	takes := map[domain.ID]bool{}
	for _, field := range h.Svc.NewMatterFields(r.Context(), p, area) {
		takes[field.DefinitionID] = true
	}
	custom := slices.DeleteFunc(customInputs(f, true), func(in CustomInput) bool { return !takes[in.DefinitionID] })
	row, err := h.Svc.CreateMatter(r.Context(), p, MatterInput{
		Name: f.Get("name"), PracticeAreaID: area, BillingType: f.Get("billing_type"), Custom: custom,
	})
	if err != nil {
		msg, ok := validationMessage(err)
		if !ok {
			writeErr(w, err)
			return
		}
		h.renderNewMatter(w, r, p, f, msg, http.StatusUnprocessableEntity)
		return
	}
	http.Redirect(w, r, "/practice/matters/"+string(row.ID), http.StatusSeeOther)
}
