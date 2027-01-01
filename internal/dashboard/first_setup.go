package dashboard

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
)

// FirstSetup backs the first-time setup page: one page where a new firm picks modules and
// fills in its details, and the short list of what is left on the admin page. The core
// supplies it; nil (the public demo) hides both.
type FirstSetup interface {
	// Page is the whole page. Opening it is what marks it as seen.
	Page(r *http.Request, p domain.Principal) (any, error)
	// Save stores what was typed. A refused field is named with the reason, and the rest
	// is saved all the same.
	Save(r *http.Request, p domain.Principal) (refused map[string]string, err error)
	// Install starts installing the picked modules in the background.
	Install(r *http.Request, p domain.Principal) error
	// Progress is what each module is doing, for the page's script.
	Progress(r *http.Request, p domain.Principal) (any, error)
	// Access is what the picked modules could see and change.
	Access(r *http.Request, p domain.Principal) (any, error)
	// Left is the admin page's list, nil when there is nothing on it.
	Left(r *http.Request, p domain.Principal) (any, error)
	// TakeOff takes one line off that list.
	TakeOff(r *http.Request, p domain.Principal, item string) error
}

// FirstSetupPath is the page, and where its form posts. The form can carry the firm's
// logo, so its body is capped before sign-in reads the CSRF field.
const FirstSetupPath = "/admin/setup"

// FirstSetupLogoBytes is the largest logo the page takes, which is also the largest an
// invoice prints. The form's text needs far less than the room left beside it.
const (
	FirstSetupLogoBytes = 8 << 20
	firstSetupBodyBytes = FirstSetupLogoBytes + 1<<20
)

func (h *Handler) firstSetupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET "+FirstSetupPath, h.screen(func(_ http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
		if err := h.firstSetupFor(p); err != nil {
			return "", "", nil, err
		}
		v, err := h.FirstSetup.Page(r, p)
		return "first_setup.html", "Set up your firm", v, err
	}))
	m.HandleFunc("GET /ui/setup/access", h.partial(func(r *http.Request, p domain.Principal) (string, any, error) {
		if err := h.firstSetupFor(p); err != nil {
			return "", nil, err
		}
		v, err := h.FirstSetup.Access(r, p)
		return "first-setup-access", v, err
	}))
	m.HandleFunc("GET /ui/setup/modules", h.firstSetupJSON(func(r *http.Request, p domain.Principal) (any, error) {
		return h.FirstSetup.Progress(r, p)
	}))
	m.HandleFunc("POST "+FirstSetupPath+"/install", h.firstSetupJSON(func(r *http.Request, p domain.Principal) (any, error) {
		if err := h.FirstSetup.Install(r, p); err != nil {
			return nil, err
		}
		return h.FirstSetup.Progress(r, p)
	}))
	m.HandleFunc("POST "+FirstSetupPath, h.firstSetupSave)
	m.HandleFunc("POST "+FirstSetupPath+"/left", h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		if err := h.firstSetupFor(p); err != nil {
			return "/admin", "", err
		}
		return "/admin", "", h.FirstSetup.TakeOff(r, p, r.FormValue("item"))
	}))
}

func (h *Handler) firstSetupFor(p domain.Principal) error {
	if err := admin(p); err != nil {
		return err
	}
	if h.FirstSetup == nil {
		return domain.NotFound("setup page")
	}
	return nil
}

// firstSetupJSON answers the page's script.
func (h *Handler) firstSetupJSON(fn func(r *http.Request, p domain.Principal) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := h.Principal(r)
		if err == nil {
			err = h.firstSetupFor(p)
		}
		var v any
		if err == nil {
			v, err = fn(r, p)
		}
		if err != nil {
			help.WriteErr(w, err)
			return
		}
		help.WriteJSON(w, http.StatusOK, v)
	}
}

// firstSetupSave answers the script with the refused fields, and a plain form post with
// the page again or the admin page.
func (h *Handler) firstSetupSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, firstSetupBodyBytes)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		h.firstSetupJSON(func(r *http.Request, p domain.Principal) (any, error) {
			refused, err := h.FirstSetup.Save(r, p)
			if refused == nil {
				refused = map[string]string{}
			}
			return map[string]any{"refused": refused}, err
		})(w, r)
		return
	}
	h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
		if err := h.firstSetupFor(p); err != nil {
			return "/admin", "", err
		}
		refused, err := h.FirstSetup.Save(r, p)
		if err != nil {
			return FirstSetupPath, "", err
		}
		if len(refused) > 0 {
			var why []string
			for _, msg := range refused {
				why = append(why, msg)
			}
			return FirstSetupPath, "", domain.Invalid("form", "The rest is saved. "+strings.Join(why, " "))
		}
		if r.FormValue("then") == "admin" {
			return "/admin", "Saved.", nil
		}
		return FirstSetupPath + "?" + url.Values{"saved": {"1"}}.Encode(), "", nil
	})(w, r)
}
