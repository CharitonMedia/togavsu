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
	// Home is the tab: a card per module (admin/modules.html).
	Home(r *http.Request, p domain.Principal) (any, error)
	// Cards is the part of Home that follows a running setup.
	Cards(r *http.Request, p domain.Principal) (any, error)
	// ModulePage is one module's own page and its title.
	ModulePage(r *http.Request, p domain.Principal, id string) (page any, title string, err error)
	// Plan is the page that says what an install would do and asks for the yes.
	Plan(r *http.Request, p domain.Principal) (any, error)
	// Panel is the data of the tab's advanced view (admin.html under .Modules).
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

// modulesView is the tab's advanced view; the plain tab is the cards.
const modulesView = "advanced"

func (h *Handler) modulesScreen(fn func(r *http.Request, p domain.Principal) (string, string, any, error)) http.HandlerFunc {
	return h.screen(func(_ http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
		if err := admin(p); err != nil {
			return "", "", nil, err
		}
		if h.Modules == nil {
			return "", "", nil, domain.NotFound("modules")
		}
		return fn(r, p)
	})
}

func (h *Handler) modulesPartial(name string, fn func(r *http.Request, p domain.Principal) (any, error)) http.HandlerFunc {
	return h.partial(func(r *http.Request, p domain.Principal) (string, any, error) {
		if err := admin(p); err != nil {
			return "", nil, err
		}
		if h.Modules == nil {
			return "", nil, domain.NotFound("modules")
		}
		v, err := fn(r, p)
		return name, v, err
	})
}

func (h *Handler) modulesRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /admin/modules/add", h.modulesScreen(func(r *http.Request, p domain.Principal) (string, string, any, error) {
		v, err := h.Modules.Plan(r, p)
		return "module_add.html", "Add modules", v, err
	}))
	m.HandleFunc("GET /admin/modules/{module_id}", h.modulesScreen(func(r *http.Request, p domain.Principal) (string, string, any, error) {
		v, title, err := h.Modules.ModulePage(r, p, r.PathValue("module_id"))
		return "module_page.html", title, v, err
	}))
	// The two parts a running install redraws (web/static/modules.js).
	m.HandleFunc("GET /ui/modules/cards", h.modulesPartial("module-cards", func(r *http.Request, p domain.Principal) (any, error) { return h.Modules.Cards(r, p) }))
	m.HandleFunc("GET /ui/modules/{module_id}/status", h.modulesPartial("module-status", func(r *http.Request, p domain.Principal) (any, error) {
		v, _, err := h.Modules.ModulePage(r, p, r.PathValue("module_id"))
		return v, err
	}))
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
			// The advanced view and a module's own page name themselves in their forms, so
			// each comes back to where the click was. A failed yes comes back to its page.
			switch from := r.FormValue("from"); {
			case from == modulesView:
				back += "&view=" + modulesView
			case from == "add" && err != nil:
				back = "/admin/modules/add?" + url.Values{"id": r.Form["id"]}.Encode()
			case from != "" && from == r.FormValue("module_id") && (err != nil || r.PathValue("action") != "uninstall"):
				back = "/admin/modules/" + url.PathEscape(from)
			}
			if module != "" && r.FormValue("from") == "" {
				back = "/admin/modules/" + url.PathEscape(module)
			}
			return back, notice, err
		})(w, r)
	})
}
