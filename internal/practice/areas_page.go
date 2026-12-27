package practice

import (
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// areasPage lists the firm's practice areas and, for an admin, the form that adds one.
// A fresh install has none, so New matter sends the user here by name.
func (h *Handler) areasPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	h.renderAreas(w, r, p, "", http.StatusOK)
}

func (h *Handler) renderAreas(w http.ResponseWriter, r *http.Request, p domain.Principal, msg string, status int) {
	areas, err := h.Svc.ListAreas(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	pg := page{
		Title: "Practice areas", CSRF: h.csrf(w, r), Areas: areas, Error: msg, Status: status,
		CanManageAreas: h.Svc.CanManageAreas(r.Context(), p),
	}
	h.render(w, r, "areas.html", pg)
}

func (h *Handler) createAreaPost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	stages := splitStages(r.FormValue("stages"))
	if name != "" && h.Svc.CanManageAreas(r.Context(), p) {
		areas, err := h.Svc.ListAreas(r.Context(), p)
		if err != nil {
			writeErr(w, err)
			return
		}
		for _, area := range areas {
			if strings.EqualFold(strings.TrimSpace(area.Name), name) {
				http.Redirect(w, r, "/practice/areas", http.StatusSeeOther)
				return
			}
		}
	}
	if _, err := h.Svc.CreateArea(r.Context(), p, name, "", stages); err != nil {
		if forbidden(err) {
			h.notAllowed(w, r, "Only an admin can add a practice area.", "/practice/areas", "Practice areas")
			return
		}
		msg, ok := validationMessage(err)
		if !ok {
			writeErr(w, err)
			return
		}
		h.renderAreas(w, r, p, msg, http.StatusUnprocessableEntity)
		return
	}
	http.Redirect(w, r, "/practice/areas", http.StatusSeeOther)
}

func splitStages(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}
