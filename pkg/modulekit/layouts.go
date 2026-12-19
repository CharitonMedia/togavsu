package modulekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Module screen layouts (PRD 8.6). A module lists its arrangeable screens under
// layout_pages in its manifest; the core keeps each user's arrangement and saved setups
// of them, as it does for core screens. The module draws a screen in its frame in the
// order LayoutClient.Arrangement gives, with LayoutView's setup bar and Customize
// buttons; those are plain forms that post to the module's LayoutFormHandler, which
// makes the change through LayoutClient and sends the frame back to the screen. See
// docs/modules/LAYOUTS.md.

// LayoutPage, LayoutPageTab and LayoutPagePanel are manifest layout_pages entries.
type (
	LayoutPage      = modules.LayoutPage
	LayoutPageTab   = modules.LayoutPageTab
	LayoutPagePanel = modules.LayoutPagePanel
)

// LayoutArrangement is the viewer's arrangement of one module page: Panels in display
// order (main column first, then side, hidden ones included), the viewer's saved
// Setups, the Reset Options, the Current setup's name ("" for unsaved changes),
// SetupLimit and CanSave.
type LayoutArrangement = dashboard.ModuleArrangement

// LayoutPanel is one panel as the viewer arranged it; LayoutSetup is a saved setup or a
// Reset choice; LayoutTab is one tab of the page.
type (
	LayoutPanel = dashboard.ModulePanel
	LayoutSetup = dashboard.ModuleSetup
	LayoutTab   = dashboard.LayoutTab
	LayoutRole  = dashboard.ModuleRole
)

// LayoutStandard is the setup id of the page's standard layout, the one the manifest
// declares. Apply or reset to it to put the page back as the module ships it.
const LayoutStandard = dashboard.RoleOptionID

// Panel changes PanelOp takes.
const (
	PanelHide = dashboard.PanelHide
	PanelShow = dashboard.PanelShow
	PanelUp   = dashboard.PanelUp
	PanelDown = dashboard.PanelDown
	PanelSide = dashboard.PanelSide
	PanelMain = dashboard.PanelMain
)

// CoreStylesheet is the core's stylesheet. A frame that links it draws LayoutView's
// controls the way the core's screens draw theirs.
const CoreStylesheet = "/ui/static/app.css"

// LayoutPageID is the page id the core keeps a module page's layouts under, as
// GET /api/v1/layout-pages lists it: m.<module>.<page>.
func LayoutPageID(module, page string) string { return pagelayout.ModulePageID(module, page) }

// LayoutClient calls the core's module layout API as one module. Core is the core's
// base URL and Token the module's API token (togavsu_api_token); HTTP nil uses
// http.DefaultClient. Every call takes the frame's context token, so it reads or changes
// the layout of the user looking at the frame, and answers the arrangement after the
// call. A refusal is an error whose Code (modulekit.Code) is the core's problem code:
// not_found for a page the manifest doesn't declare, forbidden for another module's
// page, unauthenticated for an expired context token, layout_limit when the viewer's
// setups of the page are full.
type LayoutClient struct {
	Core   string
	Token  string
	Module string
	HTTP   *http.Client
}

// Arrangement reads the viewer's arrangement of page.
func (c LayoutClient) Arrangement(ctx context.Context, contextToken, page string) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodGet, contextToken, page, "", nil)
}

// PanelOp changes one panel: PanelHide, PanelShow, PanelUp, PanelDown, PanelSide or
// PanelMain. past is the shown panel the viewer sees next to it in the move's
// direction (LayoutView fills it); "" moves past the next shown panel of its column.
func (c LayoutClient) PanelOp(ctx context.Context, contextToken, page, panel, op, past string) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/panels/"+url.PathEscape(panel)+"/"+url.PathEscape(op), map[string]any{"past": past})
}

// SaveSetup saves the viewer's current arrangement of page under name, and makes it
// their default for the page when makeDefault is set.
func (c LayoutClient) SaveSetup(ctx context.Context, contextToken, page, name string, makeDefault bool) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/setups", map[string]any{"name": name, "default": makeDefault})
}

// ApplySetup opens one of the viewer's saved setups, or LayoutStandard.
func (c LayoutClient) ApplySetup(ctx context.Context, contextToken, page string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/setups/"+url.PathEscape(string(setup))+"/apply", nil)
}

// DefaultSetup makes a saved setup the viewer's default for page and opens it.
func (c LayoutClient) DefaultSetup(ctx context.Context, contextToken, page string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/setups/"+url.PathEscape(string(setup))+"/default", nil)
}

// DeleteSetup deletes one of the viewer's saved setups of page.
func (c LayoutClient) DeleteSetup(ctx context.Context, contextToken, page string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodDelete, contextToken, page, "/setups/"+url.PathEscape(string(setup)), nil)
}

// Reset applies a Reset choice: setup, or with "" the viewer's default setup, else the
// standard layout.
func (c LayoutClient) Reset(ctx context.Context, contextToken, page string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/reset", map[string]any{"setup_id": setup})
}

// RenameSetup renames one of the viewer's saved setups of page.
func (c LayoutClient) RenameSetup(ctx context.Context, contextToken, page, name string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/setups/"+url.PathEscape(string(setup))+"/rename", map[string]any{"name": name})
}

// OverwriteSetup replaces one saved setup with the viewer's current arrangement of page.
func (c LayoutClient) OverwriteSetup(ctx context.Context, contextToken, page string, setup domain.ID) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/setups/"+url.PathEscape(string(setup))+"/overwrite", map[string]any{})
}

// SetRoleLayout saves the viewer's current arrangement as the layout role starts from.
// The core refuses anyone but an admin.
func (c LayoutClient) SetRoleLayout(ctx context.Context, contextToken, page, role string) (LayoutArrangement, error) {
	return c.call(ctx, http.MethodPost, contextToken, page, "/role-layout", map[string]any{"role": role})
}

func (c LayoutClient) call(ctx context.Context, method, contextToken, page, sub string, body any) (LayoutArrangement, error) {
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	if strings.TrimSpace(contextToken) == "" {
		return LayoutArrangement{}, fmt.Errorf("modulekit: layout: the frame's context token is required")
	}
	u := strings.TrimRight(c.Core, "/") + "/api/v1/modules/" + url.PathEscape(c.Module) + "/layout-pages/" + url.PathEscape(page) + sub
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return LayoutArrangement{}, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return LayoutArrangement{}, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set(modules.ContextHeader, contextToken)
	res, err := client.Do(req)
	if err != nil {
		return LayoutArrangement{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return LayoutArrangement{}, err
	}
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &problem)
		return LayoutArrangement{}, fmt.Errorf("modulekit: layout: status %d: %w", res.StatusCode, &domain.APIError{Code: problem.Code, Message: problem.Message})
	}
	var out LayoutArrangement
	if err := json.Unmarshal(raw, &out); err != nil {
		return LayoutArrangement{}, fmt.Errorf("modulekit: layout: %w", err)
	}
	return out, nil
}

// --- Drawing the controls in a frame ---

// Query parameters a module screen reads: ContextParam is the context token the core
// adds to every frame address, EditParam=1 shows the Customize buttons, NoticeParam is
// the line LayoutFormHandler sends back after a change.
const (
	ContextParam = "context"
	EditParam    = "edit"
	NoticeParam  = "layout_notice"
)

// LayoutView draws a module screen's layout controls. Action is where its forms post:
// the frame address of the module's LayoutFormHandler, such as /m/<module>/layout.
// Back is the screen's frame address without edit or layout_notice; the forms return
// there. Context is the frame's context token, carried in each form. CSRF, when set,
// goes in each form as csrf.
type LayoutView struct {
	Arrangement LayoutArrangement
	Page        string
	Action      string
	Back        string
	Context     string
	CSRF        string
	Editing     bool
	Notice      string
}

// LayoutViewFor reads the viewer's arrangement of page for the screen request r: the
// context token, edit mode and notice from r's query, Back from r's address. action is
// the frame address forms post to; the screen is served at r's path under
// /m/<module>, the frame address the browser shows.
func LayoutViewFor(r *http.Request, c LayoutClient, page, action string) (LayoutView, error) {
	q := r.URL.Query()
	v := LayoutView{Page: page, Action: action, Context: q.Get(ContextParam), Editing: q.Get(EditParam) == "1", Notice: q.Get(NoticeParam),
		CSRF: r.Header.Get(FrameSessionCSRFHeader)}
	q.Del(EditParam)
	q.Del(NoticeParam)
	back := "/m/" + c.Module + r.URL.Path
	if enc := q.Encode(); enc != "" {
		back += "?" + enc
	}
	v.Back = back
	a, err := c.Arrangement(r.Context(), v.Context, page)
	if err != nil {
		return LayoutView{}, err
	}
	v.Arrangement = a
	return v, nil
}

// Column lists the shown panels of one tab ("" on a page without tabs) and column, in
// the viewer's order.
func (v LayoutView) Column(tab string, side bool) []LayoutPanel {
	var out []LayoutPanel
	for _, p := range v.Arrangement.Panels {
		if p.Tab == tab && p.Side == side && !p.Hidden {
			out = append(out, p)
		}
	}
	return out
}

// Visible reports whether a panel is shown.
func (v LayoutView) Visible(panel string) bool {
	for _, p := range v.Arrangement.Panels {
		if p.ID == panel {
			return !p.Hidden
		}
	}
	return false
}

// EditURL and DoneURL open and close Customize.
func (v LayoutView) EditURL() string { return withParam(v.Back, EditParam, "1") }
func (v LayoutView) DoneURL() string { return v.Back }

func withParam(path, k, val string) string {
	u, err := url.Parse(path)
	if err != nil {
		return path
	}
	q := u.Query()
	q.Set(k, val)
	u.RawQuery = q.Encode()
	return u.String()
}

// Bar is the setup bar above the panels (setup picker, Customize or Done, Save as,
// Reset and Manage setups), the notice line, and in Customize the hint. It uses the
// core's class names, so CoreStylesheet styles it.
func (v LayoutView) Bar() template.HTML { return v.render("bar", v) }

// Buttons are one panel's Customize buttons (Move up, Move down, Move to the other
// column, Hide), or nothing outside Customize. Draw them in the panel's header.
func (v LayoutView) Buttons(panel string) template.HTML {
	if !v.Editing {
		return ""
	}
	var me LayoutPanel
	found := false
	for _, p := range v.Arrangement.Panels {
		if p.ID == panel {
			me, found = p, true
		}
	}
	if !found || me.Hidden {
		return ""
	}
	col := v.Column(me.Tab, me.Side)
	b := panelButtons{View: v, Panel: me}
	for i, p := range col {
		if p.ID != panel {
			continue
		}
		if i > int(0) {
			b.Prev = col[i-1].ID
		}
		if i < len(col)-1 {
			b.Next = col[i+1].ID
		}
	}
	return v.render("buttons", b)
}

// HiddenPanels is the Customize list of the hidden panels of one tab with their Show
// buttons, or nothing outside Customize.
func (v LayoutView) HiddenPanels(tab string) template.HTML {
	if !v.Editing {
		return ""
	}
	var hidden []LayoutPanel
	for _, p := range v.Arrangement.Panels {
		if p.Tab == tab && p.Hidden {
			hidden = append(hidden, p)
		}
	}
	return v.render("hidden", struct {
		View   LayoutView
		Hidden []LayoutPanel
	}{v, hidden})
}

// panelOp is one Customize form.
type panelOp struct {
	View            LayoutView
	Panel           LayoutPanel
	Op, Label, Past string
}

type panelButtons struct {
	View       LayoutView
	Panel      LayoutPanel
	Prev, Next string
}

func (v LayoutView) render(name string, data any) template.HTML {
	var buf bytes.Buffer
	if err := layoutTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		return template.HTML(template.HTMLEscapeString("Togavsu couldn't draw the layout controls: " + err.Error()))
	}
	return template.HTML(buf.String())
}

// layoutTemplates mirror the core's layout-setups templates
// (web/templates/dashboard/partials.html) with the module's form fields.
var layoutTemplates = template.Must(template.New("layout").Funcs(template.FuncMap{
	"op": func(b panelButtons, op, label, past string) panelOp {
		return panelOp{View: b.View, Panel: b.Panel, Op: op, Label: label, Past: past}
	},
	"show": func(v LayoutView, p LayoutPanel) panelOp {
		return panelOp{View: v, Panel: p, Op: PanelShow, Label: "Show"}
	},
}).Parse(`
{{define "fields"}}<input type="hidden" name="context" value="{{.Context}}"><input type="hidden" name="page" value="{{.Page}}"><input type="hidden" name="back" value="{{.Back}}">{{with .CSRF}}<input type="hidden" name="csrf" value="{{.}}">{{end}}{{end}}
{{define "bar"}}<div class="page-setups" id="page-setups" data-page="{{.Arrangement.Page}}">
  <form method="post" action="{{.Action}}/reset" class="inline setup-picker" id="setup-picker">{{template "fields" .}}
    <label for="setup-choice">Page setup</label>
    <select id="setup-choice" name="setup_id">{{range .Arrangement.Options}}<option value="{{.ID}}"{{if .Current}} selected{{end}}>{{.Name}}{{if .Default}} (default){{end}}</option>{{end}}</select>
    <button type="submit">Open</button>
    <span class="muted" id="setup-current">{{with .Arrangement.Current}}Showing {{.}}{{else}}Unsaved changes{{end}}</span>
  </form>
  {{if .Editing}}<a class="button primary" href="{{.DoneURL}}" id="edit-done">Done</a>{{else}}<a class="button" href="{{.EditURL}}" id="edit-layout">Customize</a>{{end}}
  {{if and .Editing .Arrangement.Roles}}<form method="post" action="{{.Action}}/role" class="inline setup-picker" id="role-start">{{template "fields" .}}<input type="hidden" name="edit" value="1">
    <label for="role-start-choice">Use as the starting layout for</label>
    <select id="role-start-choice" name="role">{{range .Arrangement.Roles}}<option value="{{.Role}}">{{.Label}}</option>{{end}}</select>
    <button type="submit">Set starting layout</button>
  </form>{{end}}
  <details class="menu layouts" id="save-as"><summary class="button">Save as</summary>
    <div class="panel">{{if .Arrangement.CanSave}}
      <form method="post" action="{{.Action}}/save" id="save-as-form">{{template "fields" .}}
        <label for="layout-name">Setup name</label><input id="layout-name" name="name" required maxlength="80">
        <label class="check"><input type="checkbox" name="default"> Make this my default</label>
        <button type="submit">Save setup</button>
      </form>{{else}}<p>You have {{.Arrangement.SetupLimit}} saved setups, the most allowed. Delete one under Manage setups.</p>{{end}}
    </div></details>
  <details class="menu layouts" id="reset"><summary class="button">Reset</summary>
    <div class="panel"><p>Restore a setup exactly as it was saved:</p>
      <ul class="menu-list">{{range .Arrangement.Options}}<li><form method="post" action="{{$.Action}}/reset">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><button type="submit" class="link">{{.Name}}{{if .Default}} (your default){{end}}</button></form></li>{{end}}</ul>
    </div></details>
  <details class="menu layouts" id="manage-setups"><summary class="button">Manage setups</summary>
    <div class="panel wide"><section class="card saved-layouts" aria-labelledby="saved-h">
      <h2 id="saved-h">Saved setups <span class="muted">({{len .Arrangement.Setups}} of {{.Arrangement.SetupLimit}})</span></h2>
      {{if .Arrangement.Setups}}<table><thead><tr><th>Name</th><th></th></tr></thead><tbody>
      {{range .Arrangement.Setups}}<tr><td>{{.Name}}{{if .Default}} <span class="tag">Default</span>{{end}}</td><td class="actions">
        <form method="post" action="{{$.Action}}/apply" class="inline">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><button type="submit">Open</button></form>
        {{if not .Default}}<form method="post" action="{{$.Action}}/default" class="inline">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><button type="submit">Make default</button></form>{{end}}
        <form method="post" action="{{$.Action}}/overwrite" class="inline">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><button type="submit">Overwrite</button></form>
        <form method="post" action="{{$.Action}}/rename" class="inline">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><label class="visually-hidden" for="rn-{{.ID}}">New name</label><input id="rn-{{.ID}}" name="name" value="{{.Name}}" maxlength="80" size="12"><button type="submit">Rename</button></form>
        <form method="post" action="{{$.Action}}/delete" class="inline">{{template "fields" $}}<input type="hidden" name="setup_id" value="{{.ID}}"><button type="submit" class="danger">Delete</button></form>
      </td></tr>{{end}}</tbody></table>{{else}}<p class="hint">No saved setups yet. Click Save as to keep the current setup under a name.</p>{{end}}
    </section></div></details>
</div>
{{with .Notice}}<p class="notice" role="status" id="layout-notice">{{.}}</p>{{end}}
{{if .Editing}}<p class="customize-hint" id="customize-hint">Use the buttons on each panel to move it or hide it; each click saves right away. Only you see this arrangement. To keep it under a name, click Save as.</p>{{end}}{{end}}
{{define "op"}}<form method="post" action="{{.View.Action}}/panel" class="inline panel-op">{{template "fields" .View}}<input type="hidden" name="edit" value="1"><input type="hidden" name="panel" value="{{.Panel.ID}}"><input type="hidden" name="op" value="{{.Op}}">{{with .Past}}<input type="hidden" name="past" value="{{.}}">{{end}}<button type="submit" class="link" aria-label="{{.Label}}: {{.Panel.Title}}">{{.Label}}</button></form>{{end}}
{{define "buttons"}}<div class="panel-ops">{{with .Prev}}{{template "op" (op $ "up" "Move up" .)}}{{end}}{{with .Next}}{{template "op" (op $ "down" "Move down" .)}}{{end}}{{if .Panel.Side}}{{template "op" (op $ "main" "Move to main column" "")}}{{else}}{{template "op" (op $ "side" "Move to side column" "")}}{{end}}{{template "op" (op $ "hide" "Hide" "")}}</div>{{end}}
{{define "hidden"}}<section class="card hidden-panels" id="hidden-panels" aria-labelledby="hidden-h">
  <h2 id="hidden-h">Hidden panels</h2>
  {{if .Hidden}}<ul>{{range .Hidden}}<li>{{.Title}} {{template "op" (show $.View .)}}</li>{{end}}</ul>{{else}}<p class="muted">No hidden panels on this page.</p>{{end}}
</section>{{end}}`))

// --- The forms' handler ---

// LayoutFormHandler handles the forms LayoutView draws. Mount it in the module's server
// at the path LayoutView.Action names (the frame address without /m/<module>), for
// example mux.Handle("/layout/", modulekit.LayoutFormHandler(client)) with Action
// "/m/<module>/layout". It reads the form, makes the change through c as the viewer
// the form's context token names, and sends the frame back to the screen with a short
// notice; panel changes return to Customize.
func LayoutFormHandler(c LayoutClient) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "the form could not be read", http.StatusBadRequest)
			return
		}
		ctx, tok, page := r.Context(), r.PostFormValue("context"), r.PostFormValue("page")
		setup := domain.ID(r.PostFormValue("setup_id"))
		back := safeBack(r.PostFormValue("back"))
		action := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var notice string
		var err error
		switch action {
		case "panel":
			op := r.PostFormValue("op")
			_, err = c.PanelOp(ctx, tok, page, r.PostFormValue("panel"), op, r.PostFormValue("past"))
			notice = panelNotices[op]
		case "save":
			name := strings.TrimSpace(r.PostFormValue("name"))
			_, err = c.SaveSetup(ctx, tok, page, name, r.PostFormValue("default") == "on")
			notice = "Saved setup " + name + "."
		case "apply":
			_, err = c.ApplySetup(ctx, tok, page, setup)
			notice = "Opened the setup."
		case "default":
			_, err = c.DefaultSetup(ctx, tok, page, setup)
			notice = "That setup is your default and is open now."
		case "delete":
			_, err = c.DeleteSetup(ctx, tok, page, setup)
			notice = "Deleted the saved setup."
		case "reset":
			_, err = c.Reset(ctx, tok, page, setup)
			notice = "Opened the setup."
		case "rename":
			name := strings.TrimSpace(r.PostFormValue("name"))
			_, err = c.RenameSetup(ctx, tok, page, name, setup)
			notice = "Renamed to " + name + "."
		case "overwrite":
			_, err = c.OverwriteSetup(ctx, tok, page, setup)
			notice = "Overwrote the saved setup with the current one."
		case "role":
			role := r.PostFormValue("role")
			_, err = c.SetRoleLayout(ctx, tok, page, role)
			notice = "Saved as the starting layout for " + role + "."
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			notice = layoutErrorNotice(err)
		}
		if r.PostFormValue("edit") == "1" {
			back = withParam(back, EditParam, "1")
		}
		http.Redirect(w, r, withParam(back, NoticeParam, notice), http.StatusSeeOther)
	})
}

var panelNotices = map[string]string{PanelHide: "Panel hidden.", PanelShow: "Panel shown.", PanelUp: "Panel moved up.",
	PanelDown: "Panel moved down.", PanelSide: "Panel moved to the side column.", PanelMain: "Panel moved to the main column."}

// layoutErrorNotice is the line a refused change shows: the core's message, which is
// written for the person, or a plain line for a failure that has none.
func layoutErrorNotice(err error) string {
	var api *domain.APIError
	if errors.As(err, &api) && strings.TrimSpace(api.Message) != "" {
		return api.Message
	}
	return "Togavsu couldn't change the layout. Reload the page and try again."
}

// safeBack keeps a form's back address on this site: a path that starts with one
// slash, or the site root.
func safeBack(back string) string {
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n") {
		return "/"
	}
	return back
}
