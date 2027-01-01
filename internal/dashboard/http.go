package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
)

// Handler serves the dashboard JSON API and the shell screens: home, search,
// notifications, timers, My settings, My profile, Help & Training and the admin page.
type Handler struct {
	PaymentProcessors func(context.Context) ([]PaymentProcessorChoice, error)
	// TrustAccounts lists the active trust accounts for the Payments tab; nil leaves the
	// setting a box for an id.
	TrustAccounts func(context.Context, domain.Principal) ([]PaymentProcessorChoice, error)
	// CheckLawPay asks LawPay about the saved settings and answers in a sentence, as an
	// error when something needs fixing. Nil hides the button.
	CheckLawPay func(context.Context, domain.Principal) (string, error)
	Svc         *Service
	Help        *help.Service
	// Principal authenticates the request (session cookie with CSRF on writes, or a
	// bearer token with the route's scopes). The core supplies it.
	Principal func(*http.Request) (domain.Principal, error)
	// CSRF returns the session's CSRF token for forms and the script's X-CSRF-Token.
	CSRF func(*http.Request) string
	// Static serves web/static under /ui/static/.
	Static fs.FS
	// Accounts backs Users and roles, the Agents and API token panel and My profile.
	Accounts *Accounts
	// Audit is the audit log panel for r's filters, with rows as p may read them.
	Audit func(r *http.Request, p domain.Principal) (*AuditPanel, error)
	// Modules backs the Modules and marketplace tab; nil shows its settings only.
	Modules ModulesAdmin
	// FirstSetup backs the first-time setup page; nil hides it.
	FirstSetup FirstSetup
	// Migration backs the Migration import tab (CORE-37); nil hides the forms.
	Migration MigrationAdmin
	// Backups backs the Backups and Updates tabs' panels; nil shows their settings only.
	Backups BackupsAdmin
	// Banners returns CORE-34 staff banner HTML for the shell; nil skips the slot.
	Banners func(ctx context.Context) (template.HTML, error)
	// AICalls returns the AI call log panel on the AI and inference tab for p (rendered
	// by admin.html under .AICalls); the core's module runtime checks the admin role, as
	// GET /api/v1/ai/calls does. Nil shows the tab's settings only.
	AICalls func(r *http.Request, p domain.Principal) (any, error)
	// AdminNotice is a read-only status line for an admin tab, such as MFA policy or
	// password-reset mail. Nil hides the line.
	AdminNotice func(ctx context.Context, tab string) string
	// EffectiveStages returns Doc Tender's resolved stage models for the AI tab.
	EffectiveStages func(r *http.Request, p domain.Principal) (any, error)
	// Idem runs one write once per caller, operation and Idempotency-Key, replaying the
	// stored JSON as json.RawMessage and refusing a reused key whose body changed.
	// The core sets it to its stored-response table. Nil runs each write directly.
	Idem func(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(context.Context) (int, any, error)) (status int, out any, replay bool, err error)

	// tpl is the parsed set. It never runs: each render runs a clone whose "when" is bound
	// to the request's firm time zone (zoned).
	tpl *template.Template
	// zoned holds one clone of tpl per time zone name. A clone never changes once stored.
	zoned sync.Map
}

// AuditPanel is the System tab's audit log: its filters as sent, their choices, and one
// page of rows with links to the pages either side.
type AuditPanel struct {
	// Who is "user:" or "module:" and an id; People and Modules list the choices.
	Who, Kind, Record, From, To string
	People, Modules             []AuditChoice
	Kinds                       []string
	// ServiceCalls shows modules' API calls, which are hidden by default.
	ServiceCalls bool
	Rows         []AuditRow
	Older, Newer string
	Error        string
}

// AuditChoice is one choice in the audit log's person or module filter.
type AuditChoice struct{ Value, Label string }

// AuditRow is one audit log line on the System tab.
type AuditRow struct {
	At     time.Time
	Actor  string
	Role   string
	Source string
	Entity string
	// RecordPath is the record's page, or "" when it has none or the record is deleted.
	RecordID, RecordPath string
	Field                string
	Old                  string
	New                  string
	Reason               string
	// Redacted marks attorney-only values the viewer may not read; Old and New are then
	// the redaction marker, never the stored values.
	Redacted bool
}

// NewHandler parses the shell, dashboard and admin templates (web/templates/shell,
// dashboard and admin). Every fs must hold *.html at its root.
func NewHandler(svc *Service, hs *help.Service, principal func(*http.Request) (domain.Principal, error), csrf func(*http.Request) string, static fs.FS, templates ...fs.FS) (*Handler, error) {
	h := &Handler{Svc: svc, Help: hs, Principal: principal, CSRF: csrf, Static: static}
	t := template.New("ui").Funcs(funcs).Funcs(zoneFuncs(time.UTC))
	for _, f := range templates {
		var err error
		if t, err = t.ParseFS(f, "*.html"); err != nil {
			return nil, err
		}
	}
	h.tpl = t
	return h, nil
}

// Routes returns the dashboard mux. JSON routes follow the contract paths.
func (h *Handler) Routes() *http.ServeMux {
	m := http.NewServeMux()
	api := func(pattern string, fn func(http.ResponseWriter, *http.Request, domain.Principal)) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			p, err := h.Principal(r)
			if err != nil {
				help.WriteErr(w, err)
				return
			}
			fn(w, r, p)
		})
	}
	api("GET /api/v1/nav/context", h.navJSON)
	api("GET /api/v1/me/sidebar", h.sidebarJSON)
	api("PUT /api/v1/me/sidebar", h.putSidebarJSON)
	api("GET /api/v1/me/settings", h.meSettingsJSON)
	api("PATCH /api/v1/me/settings", h.patchMeSettingsJSON)
	api("GET /api/v1/me/notification-preferences", h.notifyPrefsJSON)
	api("PUT /api/v1/me/notification-preferences", h.putNotifyPrefsJSON)
	api("GET /api/v1/widgets", h.widgetsJSON)
	api("GET /api/v1/widgets/{widget_id}", h.widgetJSON)
	api("GET /api/v1/me/layout", h.workingJSON)
	api("PUT /api/v1/me/layout", h.putWorkingJSON)
	api("GET /api/v1/me/layouts", h.layoutsJSON)
	api("POST /api/v1/me/layouts", h.createLayoutJSON)
	api("GET /api/v1/me/layouts/{layout_id}", h.layoutJSON)
	api("PATCH /api/v1/me/layouts/{layout_id}", h.patchLayoutJSON)
	api("DELETE /api/v1/me/layouts/{layout_id}", h.deleteLayoutJSON)
	api("POST /api/v1/me/layouts/{layout_id}/default", h.defaultLayoutJSON)
	api("POST /api/v1/me/layouts/{layout_id}/apply", h.applyLayoutJSON)
	api("POST /api/v1/me/layout/panels/{panel}/{op}", h.movePanelJSON)
	api("GET /api/v1/me/layout-reset-options", h.resetOptionsJSON)
	api("GET /api/v1/layout-pages", h.layoutPagesJSON)
	api("GET /api/v1/role-layouts/{role}", h.roleLayoutJSON)
	api("PUT /api/v1/role-layouts/{role}", h.putRoleLayoutJSON)
	api("GET /api/v1/settings/appearance", h.appearanceJSON)
	api("PUT /api/v1/settings/appearance", h.putAppearanceJSON)
	api("GET /api/v1/problem-reports", h.problemsJSON)
	api("POST /api/v1/problem-reports", h.createProblemJSON)
	api("GET /api/v1/problem-reports/{problem_report_id}", h.problemJSON)
	h.pageRoutes(m)
	h.modulesRoutes(m)
	h.firstSetupRoutes(m)
	h.migrationRoutes(m)
	h.backupsRoutes(m)
	return m
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request, rows any) {
	switch v := rows.(type) {
	case []Layout:
		help.ListPage(w, r, h.Svc.d.Settings, v)
	case []WidgetDef:
		help.ListPage(w, r, h.Svc.d.Settings, v)
	case []ProblemReport:
		help.ListPage(w, r, h.Svc.d.Settings, v)
	case []LayoutPage:
		help.ListPage(w, r, h.Svc.d.Settings, v)
	}
}

func (h *Handler) navJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	nc, err := h.Svc.Nav(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, nc)
}

func (h *Handler) sidebarJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	st, err := h.Svc.Sidebar(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, st)
}

func (h *Handler) putSidebarJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in SidebarState
	if err := help.Decode(r, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	st, err := h.Svc.PutSidebar(r.Context(), p, in)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, st)
}

func (h *Handler) meSettingsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	m, err := h.Svc.MySettings(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, m)
}

func (h *Handler) patchMeSettingsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in MeSettingsPatch
	if err := help.Decode(r, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	m, err := h.Svc.UpdateMySettings(r.Context(), p, in)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, m)
}

func (h *Handler) notifyPrefsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.NotificationPrefs(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, map[string]any{"items": rows})
}

func (h *Handler) putNotifyPrefsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Items []NotificationPref `json:"items"`
	}
	if err := help.Decode(r, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	rows, err := h.Svc.PutNotificationPrefs(r.Context(), p, in.Items)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, map[string]any{"items": rows})
}

func (h *Handler) widgetsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	defs, err := h.Svc.Widgets(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.list(w, r, defs)
}

func widgetFilters(r *http.Request) map[string]string {
	f := map[string]string{}
	for _, k := range []string{"from_date", "to_date", "matter_id"} {
		if v := r.URL.Query().Get(k); v != "" {
			f[k] = v
		}
	}
	return f
}

func (h *Handler) widgetJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	wd, err := h.Svc.LoadWidget(r.Context(), p, r.PathValue("widget_id"), widgetFilters(r))
	if err != nil {
		if IsUnavailable(err) {
			help.WriteErr(w, domain.NotFound("widget data"))
			return
		}
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, wd)
}

// workingLayout is the working layout in the contract HomeLayout shape.
func (h *Handler) workingLayout(r *http.Request, p domain.Principal, page string, ws []LayoutWidget) Layout {
	return Layout{ID: RoleOptionID, Page: page, Name: "Current layout", CreatedBy: p.UserID, CreatedAt: h.Svc.d.Now().UTC(), UpdatedAt: h.Svc.d.Now().UTC(), Widgets: ws}
}

// pageParam is the layout API's ?page=, home when absent.
func pageParam(r *http.Request) string {
	if v := strings.TrimSpace(r.URL.Query().Get("page")); v != "" {
		return v
	}
	return HomePage
}

// layoutPagesJSON lists the pages other than home that keep per-user layouts, with
// their tabs and core panels, so a script can name panels in PUT /me/layout?page=.
func (h *Handler) layoutPagesJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	if err := staff(p); err != nil {
		help.WriteErr(w, err)
		return
	}
	h.list(w, r, layoutPages(h.Svc.PagesFor(p)))
}

func (h *Handler) workingJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	page := pageParam(r)
	ws, err := h.Svc.WorkingOn(r.Context(), p, page)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, h.workingLayout(r, p, page, ws))
}

type layoutWrite struct {
	Name    *string         `json:"name"`
	Widgets *[]LayoutWidget `json:"widgets"`
}

func (h *Handler) putWorkingJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	raw, ok := readJSON(w, r)
	if !ok {
		return
	}
	var in layoutWrite
	if err := decodeJSON(raw, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	if in.Widgets == nil {
		help.WriteErr(w, domain.Invalid("widgets", "widgets is required"))
		return
	}
	page := pageParam(r)
	canon, err := json.Marshal(struct {
		Page string          `json:"page"`
		Body json.RawMessage `json:"body"`
	}{page, raw})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "putWorking", canon, func(ctx context.Context) (int, any, error) {
		ws, err := h.Svc.PutWorkingOn(ctx, p, page, *in.Widgets)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, h.workingLayout(r, p, page, ws), nil
	})
}

func (h *Handler) layoutsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	ls, err := h.Svc.LayoutsOn(r.Context(), p, pageParam(r))
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.list(w, r, ls)
}

func (h *Handler) createLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	raw, ok := readJSON(w, r)
	if !ok {
		return
	}
	var in layoutWrite
	if err := decodeJSON(raw, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	if in.Name == nil || in.Widgets == nil {
		help.WriteErr(w, domain.Invalid("body", "name and widgets are required"))
		return
	}
	page := pageParam(r)
	canon, err := json.Marshal(struct {
		Page string          `json:"page"`
		Body json.RawMessage `json:"body"`
	}{page, raw})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "createLayout", canon, func(ctx context.Context) (int, any, error) {
		l, err := h.Svc.SaveLayoutOn(ctx, p, page, *in.Name, *in.Widgets)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusCreated, l, nil
	})
}

func (h *Handler) layoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	l, err := h.Svc.Layout(r.Context(), p, domain.ID(r.PathValue("layout_id")))
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, l)
}

func (h *Handler) patchLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	raw, ok := readJSON(w, r)
	if !ok {
		return
	}
	var in layoutWrite
	if err := decodeJSON(raw, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	id := r.PathValue("layout_id")
	canon, err := json.Marshal(struct {
		ID   string          `json:"id"`
		Body json.RawMessage `json:"body"`
	}{id, raw})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "patchLayout", canon, func(ctx context.Context) (int, any, error) {
		l, err := h.Svc.UpdateLayout(ctx, p, domain.ID(id), in.Name, in.Widgets)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, l, nil
	})
}

func (h *Handler) deleteLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	id := r.PathValue("layout_id")
	page := strings.TrimSpace(r.URL.Query().Get("page"))
	canon, err := json.Marshal(struct {
		ID   string `json:"id"`
		Page string `json:"page"`
	}{id, page})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "deleteLayout", canon, func(ctx context.Context) (int, any, error) {
		if err := h.Svc.DeleteLayout(ctx, p, domain.ID(id)); err != nil {
			return 0, nil, err
		}
		return http.StatusNoContent, nil, nil
	})
}

func (h *Handler) defaultLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	// page= names the page the layout must be of; without it the id alone decides.
	page := strings.TrimSpace(r.URL.Query().Get("page"))
	id := r.PathValue("layout_id")
	canon, err := json.Marshal(struct {
		ID   string `json:"id"`
		Page string `json:"page"`
	}{id, page})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "defaultLayout", canon, func(ctx context.Context) (int, any, error) {
		l, err := h.Svc.SetDefaultLayoutOn(ctx, p, page, domain.ID(id))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, l, nil
	})
}

func (h *Handler) applyLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	// page= names the page the layout must be of; without it the id alone decides.
	page := strings.TrimSpace(r.URL.Query().Get("page"))
	id := r.PathValue("layout_id")
	canon, err := json.Marshal(struct {
		ID   string `json:"id"`
		Page string `json:"page"`
	}{id, page})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "applyLayout", canon, func(ctx context.Context) (int, any, error) {
		l, err := h.Svc.ApplyLayoutOn(ctx, p, page, domain.ID(id))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, l, nil
	})
}

// readJSON reads a request body up to 1 MB. A too-large body is already answered.
func readJSON(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		help.WriteErr(w, domain.Invalid("body", "request body is too large"))
		return nil, false
	}
	return raw, true
}

// decodeJSON decodes raw with the same rules as help.Decode.
func decodeJSON(raw []byte, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return domain.Invalid("body", "request body must be a JSON object with the documented fields")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.Invalid("body", "request body must be a JSON object with the documented fields")
	}
	return nil
}

// finishJSON runs a layout write once per Idempotency-Key. The same key and body replay
// the stored answer and do not audit or publish again. A different body conflicts.
func (h *Handler) finishJSON(w http.ResponseWriter, r *http.Request, p domain.Principal, op string, canon []byte, run func(context.Context) (int, any, error)) {
	var status int
	var out any
	var replay bool
	var err error
	if h.Idem != nil {
		status, out, replay, err = h.Idem(r.Context(), p, op, r.Header.Get("Idempotency-Key"), canon, run)
	} else {
		status, out, err = run(r.Context())
	}
	if err == nil && replay {
		err = h.checkLayoutReplay(p, op, status, out)
	}
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	if op == "putRoleLayout" {
		help.WriteJSON(w, status, out)
		return
	}
	h.writeLayoutResult(w, p, status, out)
}

// checkLayoutReplay checks the current principal before releasing an old answer.
// The matched stored reply records the actual page even when the URL only names a
// setup ID. A delete replay has no arrangement to release and the setup is gone.
func (h *Handler) checkLayoutReplay(p domain.Principal, op string, status int, out any) error {
	if op == "putRoleLayout" {
		if err := admin(p); err != nil {
			return err
		}
	}
	if status == http.StatusNoContent {
		return staff(p)
	}
	var target struct {
		Page string `json:"page"`
	}
	raw, ok := out.(json.RawMessage)
	if !ok || json.Unmarshal(raw, &target) != nil || target.Page == "" {
		return errors.New("dashboard: cached layout answer has no page")
	}
	return h.Svc.pageOK(p, target.Page)
}

// moduleReadsLayout reports whether a delegated module may see an arrangement.
// Staff and other tokens are unchanged. A module needs layouts:read.
func moduleReadsLayout(p domain.Principal) bool {
	if p.Source != domain.SourceModule {
		return true
	}
	for _, scope := range p.Scopes {
		if scope == "layouts:read" {
			return true
		}
	}
	return false
}

// writeLayoutResult answers a layout write. A write-only module gets an
// acknowledgement, including when a stored replay still holds the arrangement.
func (h *Handler) writeLayoutResult(w http.ResponseWriter, p domain.Principal, status int, out any) {
	if !moduleReadsLayout(p) {
		help.WriteJSON(w, http.StatusOK, map[string]bool{"acknowledged": true})
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	help.WriteJSON(w, status, out)
}

func (h *Handler) resetOptionsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	ls, err := h.Svc.ResetOptionsOn(r.Context(), p, pageParam(r))
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.list(w, r, ls)
}

// movePanelJSON is one Customize step for an agent: hide, show, up, down, side or main
// on one panel of the page that page= names, with an optional {"past": "<panel id>"}
// naming the neighbor to swap with. It answers the working layout after the change.
func (h *Handler) movePanelJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Past string `json:"past"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(fixed.PanelMoveBodyMax)))
	if err != nil {
		help.WriteErr(w, domain.Invalid("body", "request body is too large"))
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			help.WriteErr(w, domain.Invalid("body", `the body is optional; when sent it is {"past": "<panel id>"}`))
			return
		}
	}
	page := pageParam(r)
	panel, op := r.PathValue("panel"), r.PathValue("op")
	body := raw
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}
	canon, err := json.Marshal(struct {
		Page  string          `json:"page"`
		Panel string          `json:"panel"`
		Op    string          `json:"op"`
		Body  json.RawMessage `json:"body"`
	}{page, panel, op, body})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.finishJSON(w, r, p, "movePanel", canon, func(ctx context.Context) (int, any, error) {
		if err := h.Svc.MovePanelPast(ctx, p, page, panel, op, strings.TrimSpace(in.Past)); err != nil {
			return 0, nil, err
		}
		ws, err := h.Svc.WorkingOn(ctx, p, page)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, h.workingLayout(r, p, page, ws), nil
	})
}

func (h *Handler) roleLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	l, err := h.Svc.GetRoleLayoutOn(r.Context(), p, r.PathValue("role"), pageParam(r))
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, l)
}

func (h *Handler) putRoleLayoutJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		help.WriteErr(w, domain.Invalid("body", "request body is too large"))
		return
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		help.WriteErr(w, domain.Invalid("widgets", "widgets is required"))
		return
	}
	var probe struct {
		Role    string          `json:"role"`
		Page    string          `json:"page"`
		Widgets json.RawMessage `json:"widgets"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&probe); err != nil {
		help.WriteErr(w, domain.Invalid("body", "the body is not a role layout"))
		return
	}
	// An omitted widgets field is a mistake. An empty list is a deliberate clear.
	if len(bytes.TrimSpace(probe.Widgets)) == 0 || string(probe.Widgets) == "null" {
		help.WriteErr(w, domain.Invalid("widgets", "widgets is required"))
		return
	}
	var in RoleLayout
	if err := json.Unmarshal(raw, &in); err != nil {
		help.WriteErr(w, domain.Invalid("body", "the body is not a role layout"))
		return
	}
	if in.Role != "" && string(in.Role) != r.PathValue("role") {
		help.WriteErr(w, domain.Invalid("role", "the body role must match the path"))
		return
	}
	page := pageParam(r)
	if in.Page != "" && in.Page != page {
		help.WriteErr(w, domain.Invalid("page", "the body page must match page="))
		return
	}
	body := raw
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}
	canon, err := json.Marshal(struct {
		Role string          `json:"role"`
		Page string          `json:"page"`
		Body json.RawMessage `json:"body"`
	}{r.PathValue("role"), page, body})
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	role := r.PathValue("role")
	h.finishJSON(w, r, p, "putRoleLayout", canon, func(ctx context.Context) (int, any, error) {
		l, err := h.Svc.SetRoleLayoutOn(ctx, p, role, page, in.Widgets)
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, l, nil
	})
}

func (h *Handler) appearanceJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	a, err := h.Svc.GetAppearance(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, a)
}

func (h *Handler) putAppearanceJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in Appearance
	if err := help.Decode(r, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	a, err := h.Svc.SetAppearance(r.Context(), p, in)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusOK, a)
}

func (h *Handler) problemsJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Problems(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	h.list(w, r, rows)
}

func (h *Handler) problemJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	rows, err := h.Svc.Problems(r.Context(), p)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	for _, row := range rows {
		if string(row.ID) == r.PathValue("problem_report_id") {
			help.WriteJSON(w, http.StatusOK, row)
			return
		}
	}
	help.WriteErr(w, domain.NotFound("problem report"))
}

func (h *Handler) createProblemJSON(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	var in struct {
		Page    string `json:"page"`
		Message string `json:"message"`
	}
	if err := help.Decode(r, &in); err != nil {
		help.WriteErr(w, err)
		return
	}
	rep, _, err := h.Svc.ReportProblem(r.Context(), p, in.Page, in.Message)
	if err != nil {
		help.WriteErr(w, err)
		return
	}
	help.WriteJSON(w, http.StatusCreated, rep)
}

// pathOnly keeps a same-site path for redirects and the problem form's page field.
func pathOnly(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") {
		return "/"
	}
	return s
}
