package dashboard

import (
	"bytes"
	"context"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// Page layouts outside home. A page's panels sit in two columns: main (x 0, width 8)
// and side (x 8, width 4). y is the panel's place in its column; Hidden keeps its place.
const (
	mainW = domain.PanelMainW
	sideX = domain.PanelSideX
	sideW = domain.PanelSideW
	// unplaced puts a panel the saved layout does not name after the named ones, in
	// the page's own order.
	unplaced      = domain.PanelUnplaced
	panelNotFound = -1 // slices.IndexFunc sentinel, not a layout setting
)

type pageDef struct{ pagelayout.Page }

func (d pageDef) allowsRole(role domain.Role) bool {
	return (!d.Admin || role == domain.RoleAdmin) &&
		(len(d.Roles) == 0 || slices.Contains(d.Roles, role))
}

func (d pageDef) allowsViewer(p domain.Principal) bool {
	if d.Admin && !p.HasRole(domain.RoleAdmin) {
		return false
	}
	// Opt-in core pages belong to people, not module or job principals. A
	// delegated staff role alone must not make a private core page discoverable.
	if len(d.Roles) != 0 && !pagelayout.IsModulePage(d.ID) &&
		(p.UserID.IsZero() || p.ModuleID != "" || (p.Source != domain.SourceUI && p.Source != domain.SourceAPIToken)) {
		return false
	}
	for _, role := range d.Roles {
		if p.HasRole(role) {
			return true
		}
	}
	return len(d.Roles) == 0
}

func (d pageDef) startingRole(p domain.Principal) domain.Role {
	for _, role := range allStaff {
		if d.allowsRole(role) && p.HasRole(role) {
			return role
		}
	}
	return domain.RoleClient
}

func panelPreferences(w LayoutWidget) pagelayout.PanelPreferences {
	return pagelayout.PanelPreferences{Width: w.W, Height: w.H, Filters: maps.Clone(w.Filters)}
}

// has reports a panel the page declares. The matter page also accepts a module panel,
// because installed modules add those per request. Every other page, including a module
// screen whose panels are fixed by its manifest, accepts only the panels it declares.
func (d pageDef) has(id string) bool {
	for _, p := range d.Panels {
		if p.ID == id {
			return true
		}
	}
	return d.ID == "matter" && pagelayout.IsModulePanel(id)
}

// tabOf is the tab a panel sits on; a module panel sits on the page's first tab.
func (d pageDef) tabOf(id string) string {
	for _, p := range d.Panels {
		if p.ID == id {
			return p.Tab
		}
	}
	if len(d.Tabs) > 0 {
		return d.Tabs[0].ID
	}
	return ""
}

func place(id string, side, hidden bool, y int) LayoutWidget {
	if side {
		return LayoutWidget{WidgetID: id, X: sideX, Y: y, W: sideW, H: domain.PanelHeight, Hidden: hidden}
	}
	return LayoutWidget{WidgetID: id, X: domain.PanelMainX, Y: y, W: mainW, H: domain.PanelHeight, Hidden: hidden}
}

func isSide(w LayoutWidget) bool { return w.X >= sideX }

// standard is the page's declared arrangement.
func (d pageDef) standard() []LayoutWidget {
	out := []LayoutWidget{}
	var mainY, sideY int
	for _, p := range d.Panels {
		y := &mainY
		if p.Side {
			y = &sideY
		}
		out = append(out, place(p.ID, p.Side, p.Hidden, *y))
		*y++
	}
	return out
}

type pageRegistry struct {
	mu    sync.RWMutex
	pages map[string]pageDef
}

func newPageRegistry() *pageRegistry { return &pageRegistry{pages: map[string]pageDef{}} }

func (r *pageRegistry) get(id string) (pageDef, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.pages[id]
	return d, ok
}

// RegisterPage declares a page whose panels users arrange. The core registers each
// staff page at start so a layout form posted before the page is first drawn still
// validates. Module panels are not registered: pages add them per request.
func (s *Service) RegisterPage(pg pagelayout.Page) error {
	if !pagelayout.ValidPageID(pg.ID) || pg.ID == HomePage {
		return domain.Invalid("page", "page id must be a slug other than home")
	}
	var roles []domain.Role
	for _, role := range pg.Roles {
		if !slices.Contains(allStaff, role) || (pg.Admin && role != domain.RoleAdmin) || slices.Contains(roles, role) {
			return domain.Invalid("roles", "layout roles must be unique permitted staff roles")
		}
		roles = append(roles, role)
	}
	core := pagelayout.Page{ID: pg.ID, Title: pg.Title, Tabs: slices.Clone(pg.Tabs), Admin: pg.Admin,
		Roles: roles, ValidatePanel: pg.ValidatePanel}
	for _, p := range pg.Panels {
		if p.Module == "" && !pagelayout.IsModulePanel(p.ID) {
			core.Panels = append(core.Panels, p)
		}
	}
	s.pages.mu.Lock()
	s.pages.pages[pg.ID] = pageDef{core}
	s.pages.mu.Unlock()
	return nil
}

// Pages lists the registered pages, for the guide and the follow-up pages.
func (s *Service) Pages() []pagelayout.Page {
	s.pages.mu.RLock()
	defer s.pages.mu.RUnlock()
	var out []pagelayout.Page
	for _, d := range s.pages.pages {
		pg := d.Page
		pg.Tabs, pg.Panels, pg.Roles = slices.Clone(pg.Tabs), slices.Clone(pg.Panels), slices.Clone(pg.Roles)
		out = append(out, pg)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// PagesFor lists the registered pages p may keep layouts of: an admin page only for
// an admin.
func (s *Service) PagesFor(p domain.Principal) []pagelayout.Page {
	var out []pagelayout.Page
	for _, pg := range s.Pages() {
		if (pageDef{pg}).allowsViewer(p) {
			out = append(out, pg)
		}
	}
	return out
}

// LayoutPage is a page that keeps per-user layouts, as GET /api/v1/layout-pages lists
// it. A panel's place in a layout is a LayoutWidget: x 0 and w 8 for the main column,
// x 8 and w 4 for the side column, y its order, h 1. Module panels are named
// module.<module>.<item> and come and go with the modules a matter shows.
type LayoutPage struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Tabs   []LayoutTab   `json:"tabs"`
	Panels []LayoutPanel `json:"panels"`
}

// LayoutTab is one tab of a LayoutPage.
type LayoutTab struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// LayoutPanel is one core panel of a LayoutPage, with its standard place.
type LayoutPanel struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Tab    string `json:"tab"`
	Side   bool   `json:"side"`
	Hidden bool   `json:"hidden"`
}

func layoutPages(pages []pagelayout.Page) []LayoutPage {
	out := make([]LayoutPage, 0, len(pages))
	for _, pg := range pages {
		lp := LayoutPage{ID: pg.ID, Title: pg.Title, Tabs: []LayoutTab{}, Panels: []LayoutPanel{}}
		for _, t := range pg.Tabs {
			lp.Tabs = append(lp.Tabs, LayoutTab{ID: t.ID, Title: t.Title})
		}
		for _, p := range pg.Panels {
			lp.Panels = append(lp.Panels, LayoutPanel{ID: p.ID, Title: p.Title, Tab: p.Tab, Side: p.Side, Hidden: p.Hidden})
		}
		out = append(out, lp)
	}
	return out
}

// Arrange places the panels of pg (only those the viewer may read, module panels
// included) as p's working layout of the page has them. Panels the layout does not
// name, such as one a module added since, take their declared place after the rest.
func (s *Service) Arrange(ctx context.Context, p domain.Principal, pg pagelayout.Page) ([]pagelayout.Placed, error) {
	def, ok := s.pages.get(pg.ID)
	if !ok {
		if err := s.RegisterPage(pg); err != nil {
			return nil, err
		}
		def, _ = s.pages.get(pg.ID)
	}
	ws, err := s.WorkingOn(ctx, p, pg.ID)
	if err != nil {
		return nil, err
	}
	saved := map[string]LayoutWidget{}
	for _, w := range ws {
		saved[w.WidgetID] = w
	}
	type row struct {
		pagelayout.Placed
		y, i int
	}
	rows := make([]row, 0, len(pg.Panels))
	for i, panel := range pg.Panels {
		r := row{Placed: pagelayout.Placed{Panel: panel}, y: unplaced + i, i: i}
		w, ok := saved[panel.ID]
		if ok {
			r.Side, r.Hidden, r.y = isSide(w), w.Hidden, w.Y
		} else {
			w = place(panel.ID, panel.Side, panel.Hidden, r.y)
		}
		if def.ValidatePanel != nil {
			r.PanelPreferences = panelPreferences(w)
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(a, b int) bool {
		if rows[a].Side != rows[b].Side {
			return !rows[a].Side
		}
		if rows[a].y != rows[b].y {
			return rows[a].y < rows[b].y
		}
		return rows[a].i < rows[b].i
	})
	out := make([]pagelayout.Placed, len(rows))
	var mainN, sideN int
	for i, r := range rows {
		n := &mainN
		if r.Side {
			n = &sideN
		}
		r.Order = *n
		*n++
		out[i] = r.Placed
	}
	return out, nil
}

// Panel operations a page's Customize mode posts.
const (
	PanelHide = "hide"
	PanelShow = "show"
	PanelUp   = "up"
	PanelDown = "down"
	PanelSide = "side"
	PanelMain = "main"
)

// MovePanel changes one panel of p's working layout of page: hide or show it, move it
// up or down among the shown panels of its tab and column, or to the other column.
func (s *Service) MovePanel(ctx context.Context, p domain.Principal, page, panel, op string) error {
	return s.MovePanelPast(ctx, p, page, panel, op, "")
}

// MovePanelPast is MovePanel for a page that names the neighbor its viewer sees: up or
// down swaps with that panel, skipping panels between them that are hidden or that this
// viewer is not shown. With no neighbor, or one not in the same tab and column, up and
// down swap with the next shown panel there.
func (s *Service) MovePanelPast(ctx context.Context, p domain.Principal, page, panel, op, past string) error {
	if page == HomePage {
		return domain.Invalid("page", "Home has no panels to move. Use Edit layout on the home screen.")
	}
	if err := s.pageOK(p, page); err != nil {
		return err
	}
	def, _ := s.pages.get(page)
	if !def.has(panel) {
		return domain.Invalid("panel", "Togavsu couldn't find that panel on this page. Reload the page and try again.")
	}
	// The read and the replacement share one lock, so two moves of the same
	// arrangement cannot each restore the other's panel.
	return s.withLayoutLock(ctx, func(ctx context.Context) error {
		return s.movePanelLocked(ctx, p, page, panel, op, past, def)
	})
}

func (s *Service) movePanelLocked(ctx context.Context, p domain.Principal, page, panel, op, past string, def pageDef) error {
	ws, err := s.WorkingOn(ctx, p, page)
	if err != nil {
		return err
	}
	// Every declared panel, and the one moved, gets a place before the move.
	named := map[string]bool{}
	for _, w := range ws {
		named[w.WidgetID] = true
	}
	for i, w := range def.standard() {
		if !named[w.WidgetID] {
			w.Y = unplaced + i
			ws = append(ws, w)
			named[w.WidgetID] = true
		}
	}
	if !named[panel] {
		ws = append(ws, place(panel, false, false, 2*unplaced))
	}
	sort.SliceStable(ws, func(a, b int) bool {
		if isSide(ws[a]) != isSide(ws[b]) {
			return !isSide(ws[a])
		}
		return ws[a].Y < ws[b].Y
	})
	renumber := func() {
		var mainY, sideY int
		for i := range ws {
			y := &mainY
			if isSide(ws[i]) {
				y = &sideY
			}
			ws[i].Y = *y
			*y++
		}
	}
	renumber()
	beforeSnap := cloneWidgets(ws)
	at := -1
	for i, w := range ws {
		if w.WidgetID == panel {
			at = i
		}
	}
	cur := ws[at]
	switch op {
	case PanelHide, PanelShow:
		ws[at].Hidden = op == PanelHide
	case PanelSide, PanelMain:
		side := op == PanelSide
		if isSide(cur) != side {
			last := -1
			for _, w := range ws {
				if isSide(w) == side {
					last = max(last, w.Y)
				}
			}
			ws[at] = place(panel, side, cur.Hidden, last+1)
			if def.ValidatePanel != nil {
				// Keep presentation preferences; only narrow to the destination's
				// width when the old panel cannot fit there.
				ws[at].W = min(ws[at].W, cur.W)
				ws[at].H, ws[at].Filters = cur.H, cur.Filters
			}
		}
	case PanelUp, PanelDown:
		tab := def.tabOf(panel)
		step := -1
		if op == PanelDown {
			step = -step
		}
		peer := func(j int) bool {
			return isSide(ws[j]) == isSide(cur) && def.tabOf(ws[j].WidgetID) == tab && !ws[j].Hidden
		}
		var swap int
		found := false
		for j := at + step; uint(j) < uint(len(ws)); j += step {
			if ws[j].WidgetID == past && peer(j) {
				swap, found = j, true
				break
			}
		}
		for j := at + step; !found && uint(j) < uint(len(ws)); j += step {
			if peer(j) {
				swap, found = j, true
			}
		}
		if found {
			ws[at].Y, ws[swap].Y = ws[swap].Y, ws[at].Y
		}
	default:
		return domain.Invalid("op", "Togavsu couldn't make that panel change. Reload the page and try again.")
	}
	before, err := encodeWidgets(beforeSnap)
	if err != nil {
		return err
	}
	after, err := encodeWidgets(ws)
	if err != nil {
		return err
	}
	return s.commitLayout(ctx, p, layoutChange(p, "layout", page+"/"+panel+"/"+op, before, after, "layout.updated"),
		"layout.updated", "Panel "+panel+" "+op+" on "+page, func(ctx context.Context) error {
			_, err := s.PutWorkingOn(ctx, p, page, ws)
			return err
		})
}

// CustomizePanel saves only one panel's width, height and presentation filters,
// leaving its place, visibility, and other panels alone. The current viewer owns
// the working arrangement; there is no subject parameter to change another user's.
func (s *Service) CustomizePanel(ctx context.Context, p domain.Principal, page, panel string, prefs pagelayout.PanelPreferences) error {
	if err := s.pageOK(p, page); err != nil {
		return err
	}
	def, ok := s.pages.get(page)
	if !ok || def.ValidatePanel == nil || !def.has(panel) {
		return domain.NotFound("panel")
	}
	return s.withLayoutLock(ctx, func(ctx context.Context) error {
		ws, err := s.WorkingOn(ctx, p, page)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(ws, func(w LayoutWidget) bool { return w.WidgetID == panel })
		if at == panelNotFound {
			for i, w := range def.standard() {
				if w.WidgetID == panel {
					w.Y = unplaced + i
					at = len(ws)
					ws = append(ws, w)
					break
				}
			}
		}
		if at == panelNotFound {
			return domain.NotFound("panel")
		}
		ws = cloneWidgets(ws)
		ws[at].W, ws[at].H, ws[at].Filters = prefs.Width, prefs.Height, maps.Clone(prefs.Filters)
		_, err = s.PutWorkingOn(ctx, p, page, ws)
		return err
	})
}

// --- The setup bar a page draws (pagelayout.Layouts) ---

// layoutBar is what the layout-setups and layout-manage templates draw.
type layoutBar struct {
	Base    string
	Back    string
	CSRF    string
	Noun    string
	Page    string
	Layouts []Layout
	Options []Layout
	Limit   int
	CanSave bool
	Editing bool
	EditURL string
	DoneURL string
	Home    bool
	// RoleTargets are the roles an admin may give this page's current arrangement as
	// their starting layout, offered while the admin customizes the page. Empty for
	// everyone else and on home, whose role layouts are set on the admin page.
	RoleTargets []roleTarget
}

// roleTarget is one role in the setup bar's "Use as the starting layout for" picker.
type roleTarget struct{ Role, Label string }

func (h *Handler) bar(r *http.Request, p domain.Principal, page, back string) (layoutBar, error) {
	ctx := r.Context()
	ls, err := h.Svc.LayoutsOn(ctx, p, page)
	if err != nil {
		return layoutBar{}, err
	}
	opts, err := h.Svc.ResetOptionsOn(ctx, p, page)
	if err != nil {
		return layoutBar{}, err
	}
	limit := h.Svc.LayoutLimit(ctx)
	if page != HomePage {
		cur, err := h.Svc.WorkingOn(ctx, p, page)
		if err != nil {
			return layoutBar{}, err
		}
		for i := range opts {
			if sameArrangement(opts[i].Widgets, cur) {
				opts[i].Current = true
				break
			}
		}
	}
	b := layoutBar{Back: back, Noun: "setup", Page: page, Layouts: ls, Options: opts, Limit: limit, CanSave: len(ls) < limit,
		Editing: r.URL.Query().Get("edit") == "1", Base: "/pages/" + page}
	if page == HomePage {
		b.Base, b.Noun, b.Home = "/home", "layout", true
	} else if b.Editing && p.HasRole(domain.RoleAdmin) {
		def, _ := h.Svc.pages.get(page)
		for _, role := range allStaff {
			if def.allowsRole(role) {
				b.RoleTargets = append(b.RoleTargets, roleTarget{Role: string(role), Label: capitalize(string(role))})
			}
		}
	}
	if h.CSRF != nil {
		b.CSRF = h.CSRF(r)
	}
	b.EditURL, b.DoneURL = withQuery(back, "edit", "1"), back
	return b, nil
}

// sameArrangement reports two layouts that place every panel alike, whatever order
// they list them in.
func sameArrangement(a, b []LayoutWidget) bool {
	if len(a) != len(b) {
		return false
	}
	byID := make(map[string]LayoutWidget, len(b))
	for _, w := range b {
		byID[w.WidgetID] = w
	}
	if len(byID) != len(b) {
		return false
	}
	for _, w := range a {
		other, ok := byID[w.WidgetID]
		if !ok || w.X != other.X || w.Y != other.Y || w.W != other.W || w.H != other.H ||
			w.Hidden != other.Hidden || !maps.Equal(w.Filters, other.Filters) {
			return false
		}
		delete(byID, w.WidgetID)
	}
	return true
}

// Current is the name of the setup the page shows now, or "" for unsaved changes.
func (b layoutBar) Current() string {
	for _, o := range b.Options {
		if o.Current {
			return o.Name
		}
	}
	return ""
}

// withQuery sets k=v on a same-site path.
func withQuery(path, k, v string) string {
	u, err := url.Parse(pathOnly(path))
	if err != nil {
		return "/"
	}
	q := u.Query()
	q.Set(k, v)
	u.RawQuery = q.Encode()
	return u.String()
}

// Arrange is pagelayout.Layouts: the viewer's arrangement of pg and its setup bar.
func (h *Handler) Arrange(r *http.Request, p domain.Principal, pg pagelayout.Page, back string) (pagelayout.Arrangement, error) {
	if err := staff(p); err != nil {
		return pagelayout.Arrangement{}, err
	}
	placed, err := h.Svc.Arrange(r.Context(), p, pg)
	if err != nil {
		return pagelayout.Arrangement{}, err
	}
	back = pathOnly(back)
	b, err := h.bar(r, p, pg.ID, back)
	if err != nil {
		return pagelayout.Arrangement{}, err
	}
	var buf bytes.Buffer
	if err := h.execute(r, &buf, "layout-setups", b); err != nil {
		return pagelayout.Arrangement{}, err
	}
	return pagelayout.Arrangement{Panels: placed, Editing: b.Editing, Base: b.Base, Back: back, Tools: template.HTML(buf.String())}, nil
}

// pageFromPath is the page id of a layout form route: home's own routes, or
// /pages/{page}/.
func pageFromPath(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/home/") {
		return HomePage
	}
	return r.PathValue("page")
}

// backFor is where a layout form returns: home's screen, or the page path the form
// carries.
func backFor(r *http.Request, page string) string {
	if page == HomePage {
		return "/"
	}
	return pathOnly(r.FormValue("back"))
}

// roleStartPost saves the admin's current arrangement of a page as the layout a role
// starts with there. The service refuses anyone but an admin.
func (h *Handler) roleStartPost(r *http.Request, p domain.Principal) (string, string, error) {
	page := r.PathValue("page")
	back := withQuery(backFor(r, page), "edit", "1")
	ws, err := h.Svc.WorkingOn(r.Context(), p, page)
	if err != nil {
		return back, "", err
	}
	rl, err := h.Svc.SetRoleLayoutOn(r.Context(), p, r.FormValue("role"), page, ws)
	if err != nil {
		return back, "", err
	}
	return back, "Saved as the starting layout for " + string(rl.Role) + ". People with that role who have not arranged this page now see it this way.", nil
}

func (h *Handler) panelPost(r *http.Request, p domain.Principal) (string, string, error) {
	page := r.PathValue("page")
	back := withQuery(backFor(r, page), "edit", "1")
	op := r.PathValue("op")
	if err := h.Svc.MovePanelPast(r.Context(), p, page, r.PathValue("panel"), op, r.FormValue("past")); err != nil {
		return back, "", err
	}
	notices := map[string]string{PanelHide: "Panel hidden.", PanelShow: "Panel shown.", PanelUp: "Panel moved up.",
		PanelDown: "Panel moved down.", PanelSide: "Panel moved to the side column.", PanelMain: "Panel moved to the main column."}
	return back, notices[op], nil
}
