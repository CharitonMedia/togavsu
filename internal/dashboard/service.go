package dashboard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Users reads one user. The identity user repository satisfies it.
type Users interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

// Mailer sends one system mail. trust.SMTP satisfies it.
type Mailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

// Notification is one row in the header's notification list.
type Notification struct {
	ID     domain.ID  `json:"id"`
	Kind   string     `json:"kind"`
	Title  string     `json:"title"`
	Link   string     `json:"link"`
	At     time.Time  `json:"created_at"`
	ReadAt *time.Time `json:"read_at"`
}

// NotificationPage is one page of visible notifications and its keyset cursor.
type NotificationPage struct {
	Items      []Notification
	NextCursor string
}

// Notifier is the notifications record set (PRD 8.9). Each call is the viewer's own
// notifications only; the implementation enforces that.
type Notifier interface {
	UnreadCount(ctx context.Context, p domain.Principal) (int, error)
	Notifications(ctx context.Context, p domain.Principal, read *bool, cursor string, limit int) (NotificationPage, error)
	MarkRead(ctx context.Context, p domain.Principal, id domain.ID) (Notification, error)
	MarkAllRead(ctx context.Context, p domain.Principal) (int, error)
}

// SearchHit and SearchGroup are one scope's search answer (PRD 8.10).
type SearchHit struct {
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	RecordType string `json:"record_type"`
	TargetPath string `json:"target_path"`
	// RecordID is the hit's record; a file hit's link carries it for the summary popup.
	RecordID string `json:"-"`
}

// SearchGroup is the hits of one scope.
type SearchGroup struct {
	Scope string      `json:"scope"`
	Hits  []SearchHit `json:"hits"`
}

// Searcher is the practice search service: roles, client scope and attorney-only fields are its
// job. The header box only presents its answer.
type Searcher interface {
	Search(ctx context.Context, p domain.Principal, q, scope string) ([]SearchGroup, error)
}

// TimerRow is one timer in the header's timers panel.
type TimerRow struct {
	ID       domain.ID `json:"id"`
	MatterID domain.ID `json:"matter_id"`
	Matter   string    `json:"matter"`
	Status   string    `json:"status"`
	Minutes  int64     `json:"minutes"`
}

// Timers is the billing timer service, called as the viewer.
type Timers interface {
	Timers(ctx context.Context, p domain.Principal) ([]TimerRow, error)
}

// ModuleNotifyGroup is one enabled module's notification kinds (CORE-03).
type ModuleNotifyGroup struct {
	ModuleID   string
	ModuleName string
	Kinds      []ModuleNotifyKind
}

// ModuleNotifyKind is one module kind in the preferences grid.
type ModuleNotifyKind struct {
	Kind         string
	Label        string
	DefaultInApp bool
	DefaultEmail bool
}

// Deps wires the service. Store and Settings are required.
type QuickCreate struct{ Title, Path string }

type Deps struct {
	ModuleQuickCreates func(context.Context, domain.Principal) []QuickCreate
	Store              Store
	Settings           *settings.Registry
	Users              Users
	// Staff lists active staff users (seat count, problem report recipients).
	Staff    func(ctx context.Context) ([]domain.User, error)
	Catalog  *Catalog
	Notifier Notifier
	Search   Searcher
	Timers   Timers
	Mailer   Mailer
	// Badges are the sidebar counts by entry id, each counting only records p can read.
	Badges map[string]func(ctx context.Context, p domain.Principal) (int, error)
	// HomeAlerts are banners at the top of the home screen for p, such as an admin's
	// warning that the daily Doc Tender notice has not gone out. Nil shows none.
	HomeAlerts func(ctx context.Context, p domain.Principal) ([]string, error)
	// ModuleNotifyKinds lists enabled modules' notification kinds for the prefs grid (CORE-03).
	ModuleNotifyKinds func(ctx context.Context) ([]ModuleNotifyGroup, error)
	Now               func() time.Time
	IDs               func() (domain.ID, error)
	// Audit records layout changes in the same transaction as the write. Nil skips the
	// log, which package tests do.
	Audit *audit.Service
	// Pool is the core pool Audit and PublishEvent join. It is the pool Store uses.
	// Nil skips the transaction and the event.
	Pool *sql.DB
}

// Service is the dashboard application service.
type Service struct {
	d Deps
	// lmu serializes one process's layout writes; the slot constraint guards the rest.
	lmu   sync.Mutex
	navs  *navRegistry
	pages *pageRegistry
}

// New checks dependencies.
func New(d Deps) (*Service, error) {
	if d.Store == nil {
		return nil, errors.New("dashboard: store is required")
	}
	if d.Settings == nil {
		return nil, errors.New("dashboard: settings registry is required")
	}
	if d.Catalog == nil {
		d.Catalog = NewCatalog(nil, nil)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.IDs == nil {
		d.IDs = domain.NewID
	}
	s := &Service{d: d, navs: newNavRegistry(), pages: newPageRegistry()}
	// The dashboard's own arrangeable pages (the Administrative pages).
	for _, pg := range []pagelayout.Page{pagelayout.AdminLayout(), pagelayout.AdminUserLayout()} {
		if err := s.RegisterPage(pg); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// SetModuleNotifyKinds wires enabled-module notification kinds after the module
// runtime is up (CORE-03).
func (s *Service) SetModuleNotifyKinds(fn func(ctx context.Context) ([]ModuleNotifyGroup, error)) {
	s.d.ModuleNotifyKinds = fn
}

// Catalog is the widget catalog the service loads from.
func (s *Service) Catalog() *Catalog { return s.d.Catalog }

func (s *Service) setting(ctx context.Context, key string) string {
	v, err := s.d.Settings.Get(ctx, key)
	if err != nil {
		return ""
	}
	return v
}

// firmZone is the firm's time zone (firm.time_zone). Blank or unreadable is UTC.
func (s *Service) firmZone(ctx context.Context) *time.Location {
	if loc, err := domain.LoadZone(s.setting(ctx, "firm.time_zone")); err == nil {
		return loc
	}
	return time.UTC
}

// intSetting reads an integer setting; an unreadable value falls back to the
// registry's default for that key.
func (s *Service) intSetting(ctx context.Context, key string) int {
	n, err := strconv.Atoi(s.setting(ctx, key))
	if err != nil {
		return registryInt(key)
	}
	return n
}

// staff is every role but client. The home screen and shell are staff screens.
func staff(p domain.Principal) error {
	if p.UserID.IsZero() {
		return domain.Unauthenticated("sign in is required")
	}
	for _, r := range p.Roles {
		if r != domain.RoleClient {
			return nil
		}
	}
	return domain.Forbidden(domain.ReasonClientScope)
}

func admin(p domain.Principal) error {
	if err := staff(p); err != nil {
		return err
	}
	if !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden(domain.ReasonRole)
	}
	return nil
}

// PrimaryRole is the role whose default layout a user starts from: the first of admin,
// attorney, staff and accountant the user holds.
func PrimaryRole(p domain.Principal) domain.Role {
	for _, r := range allStaff {
		if p.HasRole(r) {
			return r
		}
	}
	return domain.RoleClient
}

// --- Layouts (PRD 8.6, on every page) ---
//
// Home and every other page that presents information share one layout system: a
// working layout per user and page, and up to home.max_saved_layouts named layouts
// ("setups") per user and page, one of them the default. Home places catalog widgets on
// a 12-column grid; other pages place their own panels (internal/pagelayout) in a main
// and a side column, shown or hidden.

func (s *Service) validateWidgets(viewer domain.Principal, ws []LayoutWidget) error {
	if len(ws) > fixed.MaxWidgetsPerLayout {
		return domain.Invalid("widgets", fmt.Sprintf("a layout holds at most %d widgets", fixed.MaxWidgetsPerLayout))
	}
	for i, w := range ws {
		field := fmt.Sprintf("widgets[%d]", i)
		if !s.d.Catalog.Visible(viewer, w.WidgetID) {
			return domain.Invalid(field+".widget_id", "unknown widget or not available to this role: "+w.WidgetID)
		}
		if w.Hidden {
			return domain.Invalid(field+".hidden", "home can't hide a widget; leave it out of widgets instead")
		}
		if w.X < fixed.GridOrigin || w.W < fixed.MinWidgetSize || w.X+w.W > GridColumns {
			return domain.Invalid(field, "widget is outside the 12-column grid")
		}
		if w.Y < fixed.GridOrigin || w.H < fixed.MinWidgetSize || w.H > fixed.MaxWidgetHeight {
			return domain.Invalid(field, "widget height or row is out of range")
		}
	}
	return nil
}

// validate checks a layout for page: catalog widgets on home, the page's own panels
// (or module panels) elsewhere.
func (s *Service) validate(viewer domain.Principal, page string, ws []LayoutWidget) error {
	if page == HomePage {
		return s.validateWidgets(viewer, ws)
	}
	def, ok := s.pages.get(page)
	if !ok {
		return domain.Invalid("page", "page "+page+" doesn't keep layouts; GET /api/v1/layout-pages lists the pages that do")
	}
	if len(ws) > fixed.MaxWidgetsPerLayout {
		return domain.Invalid("widgets", fmt.Sprintf("a layout holds at most %d panels", fixed.MaxWidgetsPerLayout))
	}
	seen := map[string]bool{}
	for i, w := range ws {
		field := fmt.Sprintf("widgets[%d]", i)
		if !def.has(w.WidgetID) {
			return domain.Invalid(field+".widget_id", "this page has no panel "+w.WidgetID)
		}
		if seen[w.WidgetID] {
			return domain.Invalid(field+".widget_id", "panel "+w.WidgetID+" appears twice; list it once")
		}
		seen[w.WidgetID] = true
		if w.X < fixed.GridOrigin || w.W < fixed.MinWidgetSize || w.X+w.W > GridColumns || w.Y < fixed.GridOrigin || w.H < fixed.MinWidgetSize {
			return domain.Invalid(field, "place the panel inside the 12-column grid: x and y 0 or more, w and h 1 or more, and x plus w no more than 12")
		}
		if def.ValidatePanel != nil {
			if (w.X != domain.PanelMainX && w.X != sideX) || w.X > GridColumns || w.W > GridColumns-w.X ||
				(w.X == domain.PanelMainX && w.W > mainW) || w.H > fixed.MaxWidgetHeight {
				return domain.Invalid(field, "place the panel in its column with a supported height")
			}
			if err := def.ValidatePanel(w.WidgetID, panelPreferences(w)); err != nil {
				return err
			}
		}
	}
	return nil
}

// visible drops widgets p can no longer see (role change, module removed); the rest
// keep their places.
func (s *Service) visible(p domain.Principal, ws []LayoutWidget) []LayoutWidget {
	out := []LayoutWidget{}
	for _, w := range ws {
		if s.d.Catalog.Visible(p, w.WidgetID) {
			out = append(out, w)
		}
	}
	return out
}

// visibleOn is visible for any page: on other pages it drops panels the page no
// longer declares. Which panels a viewer may read is the page's call when it arranges.
func (s *Service) visibleOn(p domain.Principal, page string, ws []LayoutWidget) []LayoutWidget {
	if page == HomePage {
		return s.visible(p, ws)
	}
	def, _ := s.pages.get(page)
	out := []LayoutWidget{}
	for _, w := range ws {
		if def.has(w.WidgetID) {
			out = append(out, w)
		}
	}
	return out
}

// pack places widget ids left to right in rows using each widget's default size.
func (s *Service) pack(ids []string) []LayoutWidget {
	type cursor struct{ x, y, rowH int }
	var out []LayoutWidget
	var c cursor
	for _, id := range ids {
		d, ok := s.d.Catalog.Def(id)
		if !ok {
			continue
		}
		if c.x+d.W > GridColumns {
			c = cursor{y: c.y + c.rowH} // next row
		}
		out = append(out, LayoutWidget{WidgetID: id, X: c.x, Y: c.y, W: d.W, H: d.H})
		c.x += d.W
		c.rowH = max(c.rowH, d.H)
	}
	return out
}

// builtinRoleLayout is the layout a role starts with before the admin sets one.
func (s *Service) builtinRoleLayout(role domain.Role) []LayoutWidget {
	if ids, ok := catalog.RoleLayouts[string(role)]; ok {
		return s.pack(ids)
	}
	return []LayoutWidget{}
}

// rolePage is the page a role layout belongs to: home when none is named.
func rolePage(page string) string {
	if page == "" {
		return HomePage
	}
	return page
}

// layoutCommitCtx marks a commitLayout already in progress. A shared write called from
// a module method joins that commit, so the change is audited and published once.
type layoutCommitCtx struct{}

// commitLayout runs write, then records change and, when action is set, publishes that
// event. With a pool they share one transaction, so a failed audit rolls the write
// back and a replay that skips write publishes nothing. A call already inside
// commitLayout only runs write.
func (s *Service) commitLayout(ctx context.Context, p domain.Principal, change audit.Change, action, summary string, write func(context.Context) error) error {
	if ctx.Value(layoutCommitCtx{}) != nil {
		return write(ctx)
	}
	ctx = context.WithValue(ctx, layoutCommitCtx{}, struct{}{})
	run := func(ctx context.Context) error {
		if err := write(ctx); err != nil {
			return err
		}
		if s.d.Audit != nil && change.Entity != "" {
			if _, err := s.d.Audit.Record(ctx, p, change); err != nil {
				return err
			}
		}
		if s.d.Pool == nil || action == "" {
			return nil
		}
		id, err := s.d.IDs()
		if err != nil {
			return err
		}
		now := s.d.Now().UTC()
		by := p.EventActor()
		return db.PublishEvent(ctx, audit.Conn(ctx, s.d.Pool), domain.Event{
			Meta: domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: by}, ModuleID: p.ModuleID,
			ActorKind: p.EventActorKind(), ActorID: by, Action: action, RecordType: change.Entity,
			RecordID: change.EntityID, Summary: summary,
		})
	}
	if s.d.Pool == nil {
		return run(ctx)
	}
	return audit.WithTx(ctx, s.d.Pool, run)
}

func layoutChange(p domain.Principal, entity, field, old, new, reason string) audit.Change {
	return audit.Change{Entity: entity, EntityID: p.UserID, Field: field, Old: old, New: new, Reason: reason}
}

// RoleDefault returns the admin's home layout for role, or the built-in one.
func (s *Service) RoleDefault(ctx context.Context, role domain.Role) (RoleLayout, error) {
	return s.RoleDefaultOn(ctx, role, HomePage)
}

// RoleDefaultOn is the layout role starts with on page: the admin's, else the built-in
// home layout on home and the page's declared order anywhere else.
func (s *Service) RoleDefaultOn(ctx context.Context, role domain.Role, page string) (RoleLayout, error) {
	page = rolePage(page)
	var def pageDef
	if page != HomePage {
		var ok bool
		if def, ok = s.pages.get(page); !ok {
			return RoleLayout{}, domain.Invalid("page", "page "+page+" doesn't keep layouts; GET /api/v1/layout-pages lists the pages that do")
		}
		if len(def.Roles) != 0 && !def.allowsRole(role) {
			return RoleLayout{}, domain.NotFound("page")
		}
	}
	l, ok, err := s.d.Store.RoleLayout(ctx, role, page)
	if err != nil {
		return RoleLayout{}, err
	}
	if ok {
		l.Page = page
		// A module update can remove a panel the role layout still names. The read
		// keeps the surviving panels in their places, so the answer can be saved again.
		if page != HomePage {
			l.Widgets = s.visibleOn(domain.Principal{Roles: []domain.Role{role}}, page, l.Widgets)
		}
		return l, nil
	}
	if page == HomePage {
		return RoleLayout{Role: role, Page: page, Widgets: s.builtinRoleLayout(role)}, nil
	}
	return RoleLayout{Role: role, Page: page, Widgets: def.standard()}, nil
}

// standard is the layout a page starts with: the admin's starting layout for the
// viewer's primary role when one is set, else the built-in role layout on home and the
// page's declared arrangement elsewhere.
func (s *Service) standard(ctx context.Context, p domain.Principal, page string) ([]LayoutWidget, error) {
	rl, err := s.startingLayout(ctx, p, page)
	if err != nil {
		return nil, err
	}
	return rl.Widgets, nil
}

func (s *Service) startingLayout(ctx context.Context, p domain.Principal, page string) (RoleLayout, error) {
	role := PrimaryRole(p)
	if def, ok := s.pages.get(page); ok && len(def.Roles) != 0 {
		role = def.startingRole(p)
	}
	return s.RoleDefaultOn(ctx, role, page)
}

// GetRoleLayout is the admin read of a role's home layout.
func (s *Service) GetRoleLayout(ctx context.Context, p domain.Principal, role string) (RoleLayout, error) {
	return s.GetRoleLayoutOn(ctx, p, role, HomePage)
}

// GetRoleLayoutOn is the admin read of a role's starting layout of page.
func (s *Service) GetRoleLayoutOn(ctx context.Context, p domain.Principal, role, page string) (RoleLayout, error) {
	if err := s.moduleOwns(p, rolePage(page)); err != nil {
		return RoleLayout{}, err
	}
	if err := admin(p); err != nil {
		return RoleLayout{}, err
	}
	if def, ok := s.pages.get(rolePage(page)); ok && len(def.Roles) != 0 && !def.allowsViewer(p) {
		return RoleLayout{}, domain.NotFound("page")
	}
	r, err := domain.ParseRole(role)
	if err != nil {
		return RoleLayout{}, domain.Invalid("role", "unknown role")
	}
	return s.RoleDefaultOn(ctx, r, page)
}

// SetRoleLayout is the admin write of a role's home layout.
func (s *Service) SetRoleLayout(ctx context.Context, p domain.Principal, role string, ws []LayoutWidget) (RoleLayout, error) {
	return s.SetRoleLayoutOn(ctx, p, role, HomePage, ws)
}

// SetRoleLayoutOn is the admin write of the layout role starts with on page. Off home it
// names the page's panels, checked as a user's own layout of the page is; an admin page
// takes a starting layout for the admin role only.
func (s *Service) SetRoleLayoutOn(ctx context.Context, p domain.Principal, role, page string, ws []LayoutWidget) (RoleLayout, error) {
	page = rolePage(page)
	if err := s.moduleOwns(p, page); err != nil {
		return RoleLayout{}, err
	}
	if err := admin(p); err != nil {
		return RoleLayout{}, err
	}
	r, err := domain.ParseRole(role)
	if err != nil {
		return RoleLayout{}, domain.Invalid("role", "unknown role")
	}
	as := domain.Principal{UserID: p.UserID, Roles: []domain.Role{r}}
	if page == HomePage {
		err = s.validateWidgets(as, ws)
	} else {
		def, ok := s.pages.get(page)
		if ok && def.Admin && r != domain.RoleAdmin {
			return RoleLayout{}, domain.Invalid("role", "only admins open this page, so only the admin role has a starting layout of it")
		}
		if ok && len(def.Roles) != 0 && (!def.allowsViewer(p) || !def.allowsRole(r)) {
			return RoleLayout{}, domain.NotFound("page")
		}
		err = s.validate(as, page, ws)
	}
	if err != nil {
		return RoleLayout{}, err
	}
	l := RoleLayout{Role: r, Page: page, Widgets: cloneWidgets(ws), UpdatedAt: s.d.Now().UTC(), UpdatedBy: p.UserID}
	if l.Widgets == nil {
		l.Widgets = []LayoutWidget{}
	}
	prev, _, err := s.d.Store.RoleLayout(ctx, r, page)
	if err != nil {
		return RoleLayout{}, err
	}
	oldRaw, err := encodeWidgets(prev.Widgets)
	if err != nil {
		return RoleLayout{}, err
	}
	newRaw, err := encodeWidgets(l.Widgets)
	if err != nil {
		return RoleLayout{}, err
	}
	if err := s.commitLayout(ctx, p, layoutChange(p, "role_layout", string(r)+"/"+page, oldRaw, newRaw, "setting.updated"),
		"setting.updated", "Starting layout for "+string(r)+" on "+page, func(ctx context.Context) error {
			return s.d.Store.PutRoleLayout(ctx, l)
		}); err != nil {
		return RoleLayout{}, err
	}
	return l, nil
}

// moduleOwns refuses a module principal on any page it did not declare, including
// another module's page, a core page, and home. A staff session has no module id.
func (s *Service) moduleOwns(p domain.Principal, page string) error {
	if p.ModuleID == "" {
		return nil
	}
	mod, _, ok := pagelayout.SplitModulePage(page)
	if !ok || mod != p.ModuleID {
		return domain.Forbidden("a module arranges only the pages it declares")
	}
	return nil
}

// pageOK is the staff check, the module's own pages, and a known page id.
func (s *Service) pageOK(p domain.Principal, page string) error {
	if err := staff(p); err != nil {
		return err
	}
	if err := s.moduleOwns(p, page); err != nil {
		return err
	}
	if page == HomePage {
		return nil
	}
	if def, ok := s.pages.get(page); !ok || !def.allowsViewer(p) {
		return domain.NotFound("page")
	}
	return nil
}

// Working is the home screen's layout; WorkingOn is any page's.
func (s *Service) Working(ctx context.Context, p domain.Principal) ([]LayoutWidget, error) {
	return s.WorkingOn(ctx, p, HomePage)
}

// WorkingOn is the layout a page shows: the user's own working layout, else (off home)
// their default saved setup of the page, else the page's standard one (the role default
// on home, as before pages had setups). Widgets the user can no longer see drop out; the
// rest stay where they were.
func (s *Service) WorkingOn(ctx context.Context, p domain.Principal, page string) ([]LayoutWidget, error) {
	if err := s.pageOK(p, page); err != nil {
		return nil, err
	}
	ws, ok, err := s.d.Store.Working(ctx, p.UserID, page)
	if err != nil {
		return nil, err
	}
	if !ok && page != HomePage {
		ls, err := s.d.Store.Layouts(ctx, p.UserID, page)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			if l.Default {
				ws, ok = l.Widgets, true
			}
		}
	}
	if !ok {
		if ws, err = s.standard(ctx, p, page); err != nil {
			return nil, err
		}
	}
	return s.visibleOn(p, page, ws), nil
}

// PutWorking saves the user's current home layout (move, resize, add, remove).
func (s *Service) PutWorking(ctx context.Context, p domain.Principal, ws []LayoutWidget) ([]LayoutWidget, error) {
	return s.PutWorkingOn(ctx, p, HomePage, ws)
}

// PutWorkingOn saves the user's current layout of page.
func (s *Service) PutWorkingOn(ctx context.Context, p domain.Principal, page string, ws []LayoutWidget) ([]LayoutWidget, error) {
	if err := s.pageOK(p, page); err != nil {
		return nil, err
	}
	if err := s.validate(p, page, ws); err != nil {
		return nil, err
	}
	if ws == nil {
		ws = []LayoutWidget{}
	}
	prev, _, err := s.d.Store.Working(ctx, p.UserID, page)
	if err != nil {
		return nil, err
	}
	oldRaw, err := encodeWidgets(prev)
	if err != nil {
		return nil, err
	}
	newRaw, err := encodeWidgets(ws)
	if err != nil {
		return nil, err
	}
	if err := s.commitLayout(ctx, p, layoutChange(p, "layout", "working", oldRaw, newRaw, "layout.updated"),
		"layout.updated", "Updated the working layout", func(ctx context.Context) error {
			return s.d.Store.PutWorking(ctx, p.UserID, page, ws, s.d.Now().UTC())
		}); err != nil {
		return nil, err
	}
	return cloneWidgets(ws), nil
}

// Layouts lists the user's saved home layouts in slot order.
func (s *Service) Layouts(ctx context.Context, p domain.Principal) ([]Layout, error) {
	return s.LayoutsOn(ctx, p, HomePage)
}

// LayoutsOn lists the user's saved layouts of page in slot order.
func (s *Service) LayoutsOn(ctx context.Context, p domain.Principal, page string) ([]Layout, error) {
	if err := s.pageOK(p, page); err != nil {
		return nil, err
	}
	ls, err := s.d.Store.Layouts(ctx, p.UserID, page)
	if err != nil {
		return nil, err
	}
	for i := range ls {
		ls[i].Widgets = s.visibleOn(p, page, ls[i].Widgets)
	}
	return ls, nil
}

// Layout returns one of the user's saved layouts, of any page.
func (s *Service) Layout(ctx context.Context, p domain.Principal, id domain.ID) (Layout, error) {
	l, err := s.raw(ctx, p, id)
	if err != nil {
		return Layout{}, err
	}
	l.Widgets = s.visibleOn(p, l.Page, l.Widgets)
	return l, nil
}

// raw returns a saved layout exactly as stored, for apply.
func (s *Service) raw(ctx context.Context, p domain.Principal, id domain.ID) (Layout, error) {
	if err := staff(p); err != nil {
		return Layout{}, err
	}
	ls, err := s.d.Store.Layouts(ctx, p.UserID, "")
	if err != nil {
		return Layout{}, err
	}
	for _, l := range ls {
		if l.ID == id {
			// A setup of a page the user may not arrange now (an admin page after
			// the user loses the admin role) is not theirs to read or change.
			if err := s.pageOK(p, l.Page); err != nil {
				return Layout{}, domain.NotFound("layout")
			}
			return l, nil
		}
	}
	return Layout{}, domain.NotFound("layout")
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", domain.Invalid("name", "a saved layout needs a name")
	}
	if utf8.RuneCountInString(name) > fixed.LayoutNameMax {
		return "", domain.Invalid("name", fmt.Sprintf("a layout name is at most %d characters", fixed.LayoutNameMax))
	}
	return name, nil
}

// LayoutLimit is the per-user cap on each page, home.max_saved_layouts (default 10).
// Inside a transaction it reads on that connection, so a pool of one connection
// can still save a layout.
func (s *Service) LayoutLimit(ctx context.Context) int {
	if s.d.Pool != nil {
		var value string
		err := audit.Conn(ctx, s.d.Pool).QueryRowContext(ctx, `SELECT value FROM settings WHERE key = $1`, "home.max_saved_layouts").Scan(&value)
		if err == nil {
			if n, conv := strconv.Atoi(value); conv == nil {
				return n
			}
		}
		return registryInt("home.max_saved_layouts")
	}
	return s.intSetting(ctx, "home.max_saved_layouts")
}

// SaveLayout saves home widgets under a new name.
func (s *Service) SaveLayout(ctx context.Context, p domain.Principal, name string, ws []LayoutWidget) (Layout, error) {
	return s.SaveLayoutOn(ctx, p, HomePage, name, ws)
}

// SaveLayoutOn saves a layout of page under a new name. Past the cap it is refused
// with layout_limit and nothing is written.
func (s *Service) SaveLayoutOn(ctx context.Context, p domain.Principal, page, name string, ws []LayoutWidget) (Layout, error) {
	return s.saveLayout(ctx, p, page, name, ws, "")
}

// saveLayout saves a layout of page. preset, when set, is the setup id the caller
// already chose so a surrounding commit can record that id.
func (s *Service) saveLayout(ctx context.Context, p domain.Principal, page, name string, ws []LayoutWidget, preset domain.ID) (Layout, error) {
	if err := s.pageOK(p, page); err != nil {
		return Layout{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return Layout{}, err
	}
	if err := s.validate(p, page, ws); err != nil {
		return Layout{}, err
	}
	if ws == nil {
		ws = []LayoutWidget{}
	}
	var saved Layout
	err = s.withLayoutLock(ctx, func(ctx context.Context) error {
		limit := s.LayoutLimit(ctx)
		id := preset
		if id.IsZero() {
			var err error
			id, err = s.d.IDs()
			if err != nil {
				return err
			}
		}
		now := s.d.Now().UTC()
		for attempt := 0; attempt < fixed.SaveAttempts; attempt++ {
			existing, err := s.d.Store.Layouts(ctx, p.UserID, page)
			if err != nil {
				return err
			}
			used := map[int]bool{}
			for _, l := range existing {
				if strings.EqualFold(l.Name, name) {
					return domain.Conflict("a saved layout already has that name")
				}
				used[l.Slot] = true
			}
			slot, free := freeSlot(used, limit)
			if !free || len(existing) >= limit {
				return &domain.APIError{Code: CodeLayoutLimit, Message: fmt.Sprintf("You can save up to %d layouts on each page, and this page is full. Delete or overwrite one of its layouts first.", limit)}
			}
			l := Layout{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: p.UserID, UserID: p.UserID, Page: page, Name: name, Slot: slot, Widgets: cloneWidgets(ws)}
			// The setup's own id is the audit and event record, so a later rename
			// or delete is the same setup. The summary does not carry the name.
			change := audit.Change{Entity: "layout", EntityID: id, Field: "save", Old: "", New: name, Reason: "layout.created"}
			err = s.commitLayout(ctx, p, change, "layout.created", "Saved a layout setup", func(ctx context.Context) error {
				return s.d.Store.InsertLayout(ctx, l)
			})
			if errors.Is(err, ErrSlotTaken) {
				continue
			}
			if err != nil {
				return err
			}
			saved = l
			return nil
		}
		return domain.Conflict("another save took the last free layout place; try again")
	})
	if err != nil {
		return Layout{}, err
	}
	return saved, nil
}

// withLayoutLock serializes a layout or preference write. A database takes its
// connection first and then a transaction lock, so a save never holds the
// process lock while waiting for a connection. Memory tests keep the process lock.
func (s *Service) withLayoutLock(ctx context.Context, fn func(context.Context) error) error {
	if s.d.Pool == nil {
		s.lmu.Lock()
		defer s.lmu.Unlock()
		return fn(ctx)
	}
	return audit.WithTx(ctx, s.d.Pool, func(ctx context.Context) error {
		if _, err := audit.Tx(ctx, s.d.Pool).ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, "togavsu-layout-save"); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// freeSlot is the lowest slot below limit no saved layout holds.
func freeSlot(used map[int]bool, limit int) (int, bool) {
	for i := 0; i < limit; i++ {
		if !used[i] {
			return i, true
		}
	}
	return limit, false
}

// UpdateLayout renames and/or overwrites a saved layout of any page.
func (s *Service) UpdateLayout(ctx context.Context, p domain.Principal, id domain.ID, name *string, ws *[]LayoutWidget) (Layout, error) {
	var out Layout
	err := s.withLayoutLock(ctx, func(ctx context.Context) error {
		l, err := s.raw(ctx, p, id)
		if err != nil {
			return err
		}
		beforeName := l.Name
		beforeWidgets := cloneWidgets(l.Widgets)
		if name != nil {
			n, err := cleanName(*name)
			if err != nil {
				return err
			}
			others, err := s.d.Store.Layouts(ctx, p.UserID, l.Page)
			if err != nil {
				return err
			}
			for _, o := range others {
				if o.ID != id && strings.EqualFold(o.Name, n) {
					return domain.Conflict("a saved layout already has that name")
				}
			}
			l.Name = n
		}
		if ws != nil {
			if err := s.validate(p, l.Page, *ws); err != nil {
				return err
			}
			l.Widgets = cloneWidgets(*ws)
			if l.Widgets == nil {
				l.Widgets = []LayoutWidget{}
			}
		}
		l.UpdatedAt = s.d.Now().UTC()
		prevRaw, err := encodeWidgets(beforeWidgets)
		if err != nil {
			return err
		}
		nextRaw, err := encodeWidgets(l.Widgets)
		if err != nil {
			return err
		}
		field, old, next := "widgets", prevRaw, nextRaw
		if name != nil && beforeName != l.Name && ws == nil {
			field, old, next = "name", beforeName, l.Name
		} else if name != nil && beforeName != l.Name {
			field, old, next = "setup", beforeName+"\n"+prevRaw, l.Name+"\n"+nextRaw
		}
		change := audit.Change{Entity: "layout", EntityID: id, Field: field, Old: old, New: next, Reason: "layout.updated"}
		if err := s.commitLayout(ctx, p, change, "layout.updated", "Updated a saved layout", func(ctx context.Context) error {
			err := s.d.Store.UpdateLayout(ctx, l)
			if errors.Is(err, ErrNotFound) {
				return domain.NotFound("layout")
			}
			return err
		}); err != nil {
			return err
		}
		out = l
		return nil
	})
	if err != nil {
		return Layout{}, err
	}
	return out, nil
}

// DeleteLayout removes a saved layout. Staff can still clear a setup of a legacy
// page they can no longer arrange, but role-scoped pages preserve hidden setups.
// A module can delete only a setup of a page it declares.
func (s *Service) DeleteLayout(ctx context.Context, p domain.Principal, id domain.ID) error {
	if p.ModuleID != "" {
		if _, err := s.raw(ctx, p, id); err != nil {
			return err
		}
	} else if err := staff(p); err != nil {
		return err
	}
	old := ""
	rows, err := s.d.Store.Layouts(ctx, p.UserID, "")
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		// On pages that opt into role-based layout visibility, a user
		// cannot act on a hidden setup after losing an eligible role.
		if def, ok := s.pages.get(row.Page); ok && len(def.Roles) != 0 && !def.allowsViewer(p) {
			return domain.NotFound("layout")
		}
		raw, err := encodeWidgets(row.Widgets)
		if err != nil {
			return err
		}
		old = row.Name + "\n" + raw
		break
	}
	change := audit.Change{Entity: "layout", EntityID: id, Field: "delete", Old: old, New: "", Reason: "layout.deleted"}
	return s.commitLayout(ctx, p, change, "layout.deleted", "Deleted a saved layout", func(ctx context.Context) error {
		err := s.d.Store.DeleteLayout(ctx, p.UserID, id)
		if errors.Is(err, ErrNotFound) {
			return domain.NotFound("layout")
		}
		return err
	})
}

// SetDefaultLayout marks one saved layout as the user's default for its page: the
// layout the page opens with when the user has no working layout of it.
func (s *Service) SetDefaultLayout(ctx context.Context, p domain.Principal, id domain.ID) (Layout, error) {
	return s.SetDefaultLayoutOn(ctx, p, "", id)
}

// SetDefaultLayoutOn is SetDefaultLayout for a caller that names the page: a saved
// layout of another page is not_found. An empty page takes the layout's own page.
func (s *Service) SetDefaultLayoutOn(ctx context.Context, p domain.Principal, page string, id domain.ID) (Layout, error) {
	l, err := s.raw(ctx, p, id)
	if err != nil {
		return Layout{}, err
	}
	if page != "" && l.Page != page {
		return Layout{}, domain.NotFound("layout")
	}
	if err := s.commitLayout(ctx, p, layoutChange(p, "layout", "default", "", string(id), "layout.default_set"), "layout.default_set", "Set the default layout", func(ctx context.Context) error {
		err := s.d.Store.SetDefault(ctx, p.UserID, l.Page, id, s.d.Now().UTC())
		if errors.Is(err, ErrNotFound) {
			return domain.NotFound("layout")
		}
		return err
	}); err != nil {
		return Layout{}, err
	}
	return s.Layout(ctx, p, id)
}

// RoleOptionID is the reset option id that stands for the role default layout on home
// and the standard layout on other pages.
const RoleOptionID domain.ID = "00000000-0000-0000-0000-000000000000"

// ApplyLayout copies a saved layout into its page's working layout exactly as it was
// saved; RoleOptionID applies the home role default.
func (s *Service) ApplyLayout(ctx context.Context, p domain.Principal, id domain.ID) (Layout, error) {
	return s.ApplyLayoutOn(ctx, p, "", id)
}

// ApplyLayoutOn is ApplyLayout for page: RoleOptionID applies that page's standard
// layout, and a saved layout of another page is not_found. An empty page lets the id
// decide: a saved layout applies to its own page, RoleOptionID to home.
func (s *Service) ApplyLayoutOn(ctx context.Context, p domain.Principal, page string, id domain.ID) (Layout, error) {
	named := page != ""
	var l Layout
	if id == RoleOptionID {
		// The standard layout is home's when the caller does not name a page.
		if !named {
			page = HomePage
		}
		if err := s.pageOK(p, page); err != nil {
			return Layout{}, err
		}
		var err error
		if l, err = s.standardOption(ctx, p, page); err != nil {
			return Layout{}, err
		}
	} else {
		// A saved setup names its own page. Resolve it before any home fallback,
		// so a module can apply its own setup by id.
		var err error
		if l, err = s.raw(ctx, p, id); err != nil {
			return Layout{}, err
		}
		if named && l.Page != page {
			return Layout{}, domain.NotFound("layout")
		}
		page = l.Page
		if err := s.pageOK(p, page); err != nil {
			return Layout{}, err
		}
	}
	// Drop widgets the catalog or the page no longer offers before validation, and
	// keep the order and place of the ones that remain.
	l.Widgets = s.visibleOn(p, page, l.Widgets)
	if err := s.commitLayout(ctx, p, layoutChange(p, "layout", "apply", "", string(id), "layout.applied"), "layout.applied", "Opened a saved layout", func(ctx context.Context) error {
		_, err := s.PutWorkingOn(ctx, p, page, l.Widgets)
		return err
	}); err != nil {
		return Layout{}, err
	}
	l.Widgets = s.visibleOn(p, page, l.Widgets)
	return l, nil
}

func (s *Service) standardOption(ctx context.Context, p domain.Principal, page string) (Layout, error) {
	rl, err := s.startingLayout(ctx, p, page)
	if err != nil {
		return Layout{}, err
	}
	if page == HomePage {
		return s.roleOption(p, rl), nil
	}
	if def, ok := s.pages.get(page); ok && len(def.Roles) != 0 && !rl.UpdatedAt.IsZero() {
		option := s.roleOption(p, rl)
		option.Page = page
		return option, nil
	}
	return Layout{ID: RoleOptionID, Page: page, Name: "Standard layout", UserID: p.UserID, Widgets: rl.Widgets}, nil
}

func (s *Service) roleOption(p domain.Principal, rl RoleLayout) Layout {
	return Layout{ID: RoleOptionID, Page: HomePage, Name: "Role default (" + capitalize(string(rl.Role)) + ")", CreatedBy: "", UserID: p.UserID, Widgets: cloneWidgets(rl.Widgets), CreatedAt: rl.UpdatedAt, UpdatedAt: rl.UpdatedAt}
}

// ResetOptions is the home screen's Reset list.
func (s *Service) ResetOptions(ctx context.Context, p domain.Principal) ([]Layout, error) {
	return s.ResetOptionsOn(ctx, p, HomePage)
}

// ResetOptionsOn is a page's Reset list: the user's default saved layout first, then
// their other saved layouts, then the standard layout (the role default on home). With
// no saved layouts it is the standard layout alone, which Reset applies straight away.
func (s *Service) ResetOptionsOn(ctx context.Context, p domain.Principal, page string) ([]Layout, error) {
	ls, err := s.LayoutsOn(ctx, p, page)
	if err != nil {
		return nil, err
	}
	var out []Layout
	for _, l := range ls {
		if l.Default {
			out = append(out, l)
		}
	}
	for _, l := range ls {
		if !l.Default {
			out = append(out, l)
		}
	}
	opt, err := s.standardOption(ctx, p, page)
	if err != nil {
		return nil, err
	}
	opt.Widgets = s.visibleOn(p, page, opt.Widgets)
	return append(out, opt), nil
}

// LoadWidget runs one widget as p. Filters come from the layout; the click-through
// target carries them.
func (s *Service) LoadWidget(ctx context.Context, p domain.Principal, id string, filters map[string]string) (Widget, error) {
	if err := staff(p); err != nil {
		return Widget{}, err
	}
	return s.d.Catalog.Load(ctx, p, id, filters)
}

// Widgets lists the widget picker for p.
func (s *Service) Widgets(ctx context.Context, p domain.Principal) ([]WidgetDef, error) {
	if err := staff(p); err != nil {
		return nil, err
	}
	return s.d.Catalog.For(p), nil
}

func (s *Service) SetModuleQuickCreates(fn func(context.Context, domain.Principal) []QuickCreate) {
	s.d.ModuleQuickCreates = fn
}
