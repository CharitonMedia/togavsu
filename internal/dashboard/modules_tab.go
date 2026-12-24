package dashboard

import (
	"net/http"
	"net/url"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// ModulesAdmin backs the Modules and marketplace admin tab (PRD 8.7, 9.3, 10.5): the
// installed modules with install, configure, permissions, enable, disable, update and
// remove; which module replaces time, trust or calendar; trusted local signing keys;
// marketplace browsing and alerts. The core supplies it from the module runtime and the
// marketplace component, whose services check the admin role, so the tab, the API and
// MCP give the same answer.
type ModulesAdmin interface {
	// Panel is the tab's data for p (rendered by admin.html under .Modules).
	Panel(r *http.Request, p domain.Principal) (any, error)
	// Act runs one tab action and returns the notice to show. module is set when the
	// action may have made that module ready to link to another; the tab then offers it.
	Act(r *http.Request, p domain.Principal, action string) (notice, module string, err error)
}

// ModulesActionPrefix is where the tab's forms post. Its install and update forms are
// multipart (a module package file); the body is capped before sign-in reads the CSRF
// field, as for the profile picture.
const ModulesActionPrefix = "/admin/modules/"

// ModulesUploadBytes caps a tab form's body: the largest signed package file plus room
// for the form fields.
const ModulesUploadBytes = 64 << 20

// ModulesReadyParam names the module just installed, turned on or approved, so the tab
// offers the links it is ready for.
const ModulesReadyParam = "ready"

func (h *Handler) modulesRoutes(m *http.ServeMux) {
	m.HandleFunc("POST "+ModulesActionPrefix+"{action}", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, ModulesUploadBytes)
		h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
			back := "/admin?tab=" + settings.TabModules
			if err := admin(p); err != nil {
				return back, "", err
			}
			if h.Modules == nil {
				return back, "", domain.NotFound("modules")
			}
			notice, module, err := h.Modules.Act(r, p, r.PathValue("action"))
			if module != "" {
				back += "&" + ModulesReadyParam + "=" + url.QueryEscape(module)
			}
			return back, notice, err
		})(w, r)
	})
}
